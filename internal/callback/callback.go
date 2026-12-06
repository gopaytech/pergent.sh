// Package callback receives the result a review Job posts when it is done.
// The Job holds a one-time bearer token; the token is checked before anything
// else, so a bad token can never fail anyone's run. Every result route checks
// it before it reads a byte of the body (readBody), so a caller without the
// live token can't make pergent.sh hold a body.
package callback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/result"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/usage"
)

// maxBodyBytes is a little above the 10 MB cap pergent puts on its result.
const maxBodyBytes = 11 << 20

const unusable = "pergent sent a result pergent.sh couldn't use: "

// usageTimeout bounds writing one result's usage.
const usageTimeout = 30 * time.Second

// Results is the part of the store the handler needs.
type Results interface {
	// RunTokenOK is the cheap read-only check of the token, before the
	// body is read; StoreResult checks it again.
	RunTokenOK(ctx context.Context, id, token string, now time.Time) (bool, error)
	Run(ctx context.Context, id string) (store.Run, bool, error)
	StoreResult(ctx context.Context, id, token string, body []byte, now time.Time) (store.ResultOutcome, error)
	ReportFailure(ctx context.Context, id string, f store.Failure, now time.Time) (bool, error)
	ReplaceWithFailure(ctx context.Context, id string, f store.Failure) error
	IsJudgeRun(ctx context.Context, id string) (bool, error)
	usage.Recorder
}

// Handler serves POST /runs/{id}/result.
type Handler struct {
	Results Results
	Now     func() time.Time
	// Wake nudges the publisher after a result or failure was recorded. May be nil.
	Wake func()
	Log  *slog.Logger
	// Background, when set, counts the usage writes that outlive a request,
	// so whoever owns the store can wait for them before closing or dropping
	// it. Nil: the handler counts them itself (usageWork).
	Background *sync.WaitGroup

	// usageWork counts the usage writes still running, so a test can wait.
	usageWork sync.WaitGroup
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.PathValue("id")
	token, ok := bearer(r.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	live, err := h.Results.RunTokenOK(ctx, id, token, h.now())
	switch {
	case err != nil:
		h.log().Error("check result token", "run", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	case !live:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, ok := readBody(w, r, maxBodyBytes)
	if !ok {
		return
	}

	now := h.now()
	// The token is checked again, under the run's lock, on the raw body.
	outcome, err := h.Results.StoreResult(ctx, id, token, body, now)
	switch {
	case errors.Is(err, store.ErrInvalidResult):
		// The token was good, but the body is not JSON: the run gets a failure.
		h.invalid(w, ctx, id, now, "the body is not valid JSON")
		return
	case err != nil:
		h.log().Error("store result", "run", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	switch outcome {
	case store.ResultUnauthorized:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case store.ResultConflict:
		http.Error(w, "result already received", http.StatusConflict)
	case store.ResultDiscarded:
		w.WriteHeader(http.StatusOK)
	case store.ResultStored:
		h.stored(w, ctx, id, body)
	default:
		h.log().Error("unknown result outcome", "run", id, "outcome", int(outcome))
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// stored checks a result that was just stored and turns an unusable one into a
// failure, so the run is never published as a pass.
func (h *Handler) stored(w http.ResponseWriter, ctx context.Context, id string, body []byte) {
	reason, err := h.check(ctx, id, body)
	if err != nil {
		h.log().Error("check result", "run", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if reason != "" {
		if err := h.Results.ReplaceWithFailure(ctx, id, store.Failure{Reason: unusable + reason, Step: "delivery"}); err != nil {
			h.log().Error("replace result with failure", "run", id, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		h.log().Warn("unusable result", "run", id, "reason", reason)
		h.wake()
		http.Error(w, "unusable result: "+reason, http.StatusBadRequest)
		return
	}
	h.wake()
	h.recordUsageLater(ctx, id, body)
	w.WriteHeader(http.StatusOK)
}

// recordUsageLater writes the usage without holding up publishing or the
// answer to the Job. It outlives the request, so a Job that hangs up once it
// has its answer doesn't lose it; a write lost to a restart is picked up by
// the background fill at the next start.
func (h *Handler) recordUsageLater(ctx context.Context, id string, body []byte) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageTimeout)
	work := backgroundOr(h.Background, &h.usageWork)
	work.Add(1)
	go func() {
		defer work.Done()
		defer cancel()
		// Outside the request, net/http no longer stops a panic from
		// ending the process.
		defer func() {
			if p := recover(); p != nil {
				h.log().Error("recording a result's usage panicked", "run", id, "panic", p)
			}
		}()
		h.recordUsage(ctx, id, body)
	}()
}

// recordUsage stores what the accepted result's skills used (usage.Rows).
// A multi review's judge run adds its tokens to the rows its reviewers made,
// with one judge row per skill (usage.Usage.Record). Usage is for the admin
// views and the quota only: a failure is logged and never changes the
// review.
func (h *Handler) recordUsage(ctx context.Context, id string, body []byte) {
	run, found, err := h.Results.Run(ctx, id)
	if err != nil || !found {
		h.log().Warn("couldn't record the result's usage", "run", id, "found", found, "error", errText(err))
		return
	}
	judge, err := h.Results.IsJudgeRun(ctx, id)
	if err != nil {
		// Not marked: the background fill at the next start records it.
		h.log().Warn("couldn't record the result's usage", "run", id, "error", err.Error())
		return
	}
	u, err := usage.Rows(body, run, judge)
	if err != nil {
		// The run is still marked, so it isn't read again later.
		h.log().Warn("couldn't read the result's usage", "run", id, "error", err.Error())
	}
	if err := u.Record(ctx, h.Results, id); err != nil {
		h.log().Warn("couldn't record the result's usage", "run", id, "error", err.Error())
	}
}

// backgroundOr is shared, or own when shared is nil.
func backgroundOr(shared, own *sync.WaitGroup) *sync.WaitGroup {
	if shared != nil {
		return shared
	}
	return own
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// check returns why a stored result cannot be used, or "".
func (h *Handler) check(ctx context.Context, id string, body []byte) (string, error) {
	res, err := result.Parse(body)
	if err != nil {
		return err.Error(), nil
	}
	// Before the run is read, as it always was: a result with merge fields
	// fails even when its run is gone.
	if reason := checkMerge(res); reason != "" {
		return reason, nil
	}
	run, found, err := h.Results.Run(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("run %s vanished after its result was stored", id)
	}
	return checkResult(res, run), nil
}

// checkResult returns why the parsed result res of a Job of run cannot be
// used, or "": it carries merge fields, it is for another commit, or its
// skills are not those the Job was started with. A review Job and a
// reviewer's Job are checked the same way.
func checkResult(res *result.Result, run store.Run) string {
	if reason := checkMerge(res); reason != "" {
		return reason
	}
	if res.Base != run.BaseSHA || res.Head != run.HeadSHA {
		return "the result is for a different commit than the one this run reviews"
	}
	return checkSkills(res, run)
}

// CheckStored checks the stored result body of a Job of run as the handlers
// check a result when it arrives, and returns it parsed. ok is false, with
// the failure to record in its place, when it does not parse or checkResult
// refuses it. The engine checks a reviewer's stored result with it again
// before the member counts as done, so a result stored but not yet checked
// (the handler stores, then checks) never reaches the judge Job.
func CheckStored(body []byte, run store.Run) (res *result.Result, f store.Failure, ok bool) {
	res, err := result.Parse(body)
	if err != nil {
		return nil, unusableFailure(err.Error()), false
	}
	if reason := checkResult(res, run); reason != "" {
		return nil, unusableFailure(reason), false
	}
	return res, store.Failure{}, true
}

// unusableFailure is the failure of a result that can't be used.
func unusableFailure(reason string) store.Failure {
	return store.Failure{Reason: unusable + reason, Step: "delivery"}
}

// checkMerge returns why res carries merge fields, or "".
func checkMerge(res *result.Result) string {
	if res.Merged || res.MergeNote != "" {
		// Only pergent.sh marks a result as merged, after it merged it.
		return "the result carries merge fields, which only pergent.sh sets"
	}
	return ""
}

// checkSkills returns why the skills of a completed result are not those the
// Job was started with, or "". A skill is reported once; a name repeated
// can't stand in for another that is missing. The dispatched skills are the
// run's subset or, for a whole review, the skills recorded at dispatch; a run
// with neither recorded (older, or recording failed) is not compared.
func checkSkills(res *result.Result, run store.Run) string {
	if res.Status != "completed" {
		return ""
	}
	got := map[string]bool{}
	for _, s := range res.Skills {
		if got[s.Name] {
			return "the result reports a skill more than once"
		}
		got[s.Name] = true
	}
	// The linked repositories' check is not one of the skills, unless the
	// repository dispatched a skill of that name: that one is ordinary.
	check := result.IsImpactCheck(result.ImpactSkill, run.SkillSources)
	if check {
		if got[result.ImpactSkill] && len(run.LinkedRepos) == 0 {
			return "the result has skills the Job was not started with"
		}
		delete(got, result.ImpactSkill)
	}
	want := map[string]bool{}
	if len(run.SkillSubset) > 0 {
		for _, n := range run.SkillSubset {
			want[n] = true
		}
	} else if run.SkillSources != nil {
		for n := range run.SkillSources {
			want[n] = true
		}
	} else {
		return ""
	}
	if check {
		delete(want, result.ImpactSkill)
	}
	for n := range want {
		if !got[n] {
			return fmt.Sprintf("the result lacks the skills the Job was started with (%q)", n)
		}
	}
	for n := range got {
		// (The names are the Job's, kept out of the failure text.)
		if !want[n] {
			return "the result has skills the Job was not started with"
		}
	}
	return ""
}

func (h *Handler) invalid(w http.ResponseWriter, ctx context.Context, id string, now time.Time, reason string) {
	if _, err := h.Results.ReportFailure(ctx, id, store.Failure{Reason: unusable + reason, Step: "delivery"}, now); err != nil {
		h.log().Error("report failure", "run", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.log().Warn("unusable result", "run", id, "reason", reason)
	h.wake()
	http.Error(w, "unusable result: "+reason, http.StatusBadRequest)
}

// readBody reads the body of a request whose token was checked, at most
// limit bytes. A Content-Length over limit is answered 413 before a byte is
// read, a body that grows past limit 413 too, and one that can't be read 400;
// ok is false after any of them. A handler that must act on a body that is
// too large reads it with readBodyOr.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) (body []byte, ok bool) {
	return readBodyOr(w, r, limit, nil)
}

// readBodyOr is readBody that calls tooLarge, when set, before it answers
// 413.
func readBodyOr(w http.ResponseWriter, r *http.Request, limit int64, tooLarge func()) (body []byte, ok bool) {
	var err error
	if r.ContentLength > limit {
		err = &http.MaxBytesError{Limit: limit}
	} else {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		if tooLarge != nil {
			tooLarge()
		}
		http.Error(w, "result too large", http.StatusRequestEntityTooLarge)
		return nil, false
	case err != nil:
		http.Error(w, "could not read the body", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

// bearer extracts the token of an "Authorization: Bearer <token>" header.
func bearer(header string) (string, bool) {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(header[len(prefix):])
	return token, token != ""
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Handler) wake() {
	if h.Wake != nil {
		h.Wake()
	}
}

func (h *Handler) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}
