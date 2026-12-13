package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/callback"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The endpoints that `pergent actor-run` calls from a run on Substrate. The
// client gives up on one answer after 30 seconds. It asks for a bundle again
// only on a 409. It posts a status again only on a 429, a 5xx or no answer.

const (
	// actorTailBytes is how much of the end of a log tail is kept.
	actorTailBytes = 32768
	// maxActorStatus is the largest status taken: a full tail, each byte of it
	// written as a 6 byte escape, and the rest of the JSON.
	maxActorStatus = 6*actorTailBytes + 4096

	// actorGatewayWait is how long an actor waits after its git rule was
	// removed. The egress gateway may use the old policy for 10 seconds more.
	actorGatewayWait = 12

	// actorAuthTimeout bounds the check of the token. actorWorkTimeout bounds
	// what follows it, but not the end of a run whose git rule could not be
	// removed: the backend bounds that one. Together they stay well inside the
	// client's 30 seconds.
	actorAuthTimeout = 5 * time.Second
	actorWorkTimeout = 12 * time.Second

	actorKindSecurity = "security"
	actorStepCheckout = "checkout"
)

// actorSteps are the steps an actor reports.
var actorSteps = map[string]bool{"bundle": true, actorStepCheckout: true, "exit": true}

// ActorBackend is the part of the Substrate backend that the actor endpoints
// need (substrate.Runner).
type ActorBackend interface {
	// Bundle is what the actor name needs to do its work, as JSON. It holds no
	// secret.
	Bundle(ctx context.Context, name string) ([]byte, error)
	// RemoveGit removes the git credential of the actor name. No error means
	// that it is gone.
	RemoveGit(ctx context.Context, name string) error
	// StopGitNotRemoved ends a when its git credential could not be removed. It
	// returns store.ErrActorClosed or store.ErrActorUnknown when a is over
	// already.
	StopGitNotRemoved(ctx context.Context, a store.ActorRun, cause error) error
}

// actorStore is the part of the store the actor endpoints need.
type actorStore interface {
	ActorRun(ctx context.Context, name string) (a store.ActorRun, found bool, err error)
	ActorOwner(ctx context.Context, name string) (store.ActorOwner, error)
	PutActorStatus(ctx context.Context, name string, tokenHash []byte, st store.ActorStatus) error
}

// actorHandler serves the 2 actor endpoints. Each one answers, in this order:
//   - 404 when there is no backend (Substrate is not set up);
//   - 405 for another method;
//   - 401 with no bearer token, for every name;
//   - 404 for a name that no actor has;
//   - 401 for a token that is not the one of that actor;
//   - 410 for an actor that is closed.
//
// The name comes from the path, and nothing of a run is read before its token
// matched. A token, its hash, a log tail and the content of a bundle are never
// logged.
type actorHandler struct {
	backend ActorBackend
	store   actorStore
	now     func() time.Time // nil means time.Now
	log     *slog.Logger     // nil means slog.Default
}

// routes adds the endpoints to mux. The patterns have no method: another method
// gets the 405 here, and no backend the 404, not the dashboard's app behind "/".
func (h *actorHandler) routes(mux *http.ServeMux) {
	mux.HandleFunc("/actors/{name}/bundle", h.bundle)
	mux.HandleFunc("/actors/{name}/status", h.status)
}

// authorize does the checks that both endpoints share. It answers the request
// when ok is false.
func (h *actorHandler) authorize(w http.ResponseWriter, r *http.Request, method string) (a store.ActorRun, ok bool) {
	if h.backend == nil {
		http.NotFound(w, r)
		return a, false
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return a, false
	}
	token, ok := callback.Bearer(r.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return a, false
	}
	name := r.PathValue("name")
	ctx, cancel := context.WithTimeout(r.Context(), actorAuthTimeout)
	defer cancel()
	a, found, err := h.store.ActorRun(ctx, name)
	if err != nil {
		h.fail(w, "reading an actor run failed", name, err)
		return a, false
	}
	if !found {
		http.NotFound(w, r)
		return a, false
	}
	hash := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(hash[:], a.TokenHash) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return a, false
	}
	if a.Closed {
		gone(w)
		return a, false
	}
	return a, true
}

// bundle serves GET /actors/{name}/bundle: the work of the actor, 200 with
// JSON. It is 409 while the engine has not recorded the actor as the Job of a
// run, and the actor asks again. It is 410 when that run does not run any more.
func (h *actorHandler) bundle(w http.ResponseWriter, r *http.Request) {
	a, ok := h.authorize(w, r, http.MethodGet)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actorWorkTimeout)
	defer cancel()
	owner, err := h.store.ActorOwner(ctx, a.Name)
	switch {
	case err != nil:
		h.fail(w, "finding the run of an actor failed", a.Name, err)
		return
	case !owner.Recorded:
		http.Error(w, "the run is not recorded yet", http.StatusConflict)
		return
	case !owner.Running:
		gone(w)
		return
	}
	body, err := h.backend.Bundle(ctx, a.Name)
	if err != nil {
		h.fail(w, "making an actor's bundle failed", a.Name, err)
		return
	}
	writeActorJSON(w, body)
}

// status serves POST /actors/{name}/status: how a step of the actor ended. It
// stores it and answers 200 with the seconds the actor must wait before it goes
// on. A body over the limit is 413, and one that is not a status is 400.
//
// After a checkout that worked, the git credential is removed first, then the
// status is stored, then the wait is answered. Each part can be done again: the
// actor posts again when it got a 5xx or no answer. When the credential can't
// be removed, the run is ended and the answer is 409, so the actor stops and
// never starts the agent.
func (h *actorHandler) status(w http.ResponseWriter, r *http.Request) {
	a, ok := h.authorize(w, r, http.MethodPost)
	if !ok {
		return
	}
	raw, ok := callback.ReadBody(w, r, maxActorStatus)
	if !ok {
		return
	}
	st, reason := parseActorStatus(raw)
	if reason != "" {
		http.Error(w, reason, http.StatusBadRequest)
		return
	}
	st.UpdatedAt = h.clock()

	// Not the request's context: an actor that hung up posts again, and that
	// must not look like a credential that can't be removed.
	base := context.WithoutCancel(r.Context())
	ctx, cancel := context.WithTimeout(base, actorWorkTimeout)
	defer cancel()
	wait := 0
	// A security scan has no checkout and no git credential.
	if st.Step == actorStepCheckout && st.ExitCode == 0 && a.Kind != actorKindSecurity {
		if err := h.backend.RemoveGit(ctx, a.Name); err != nil {
			h.gitNotRemoved(w, r, base, a, err)
			return
		}
		wait = actorGatewayWait
	}
	if err := h.store.PutActorStatus(ctx, a.Name, a.TokenHash, st); err != nil {
		if !over(w, r, err) {
			h.fail(w, "storing an actor's status failed", a.Name, err)
		}
		return
	}
	writeActorJSON(w, []byte(`{"wait_seconds":`+strconv.Itoa(wait)+`}`))
}

// gitNotRemoved ends the run of a and answers so that the actor stops.
func (h *actorHandler) gitNotRemoved(w http.ResponseWriter, r *http.Request, ctx context.Context, a store.ActorRun, cause error) {
	if over(w, r, cause) {
		return
	}
	h.logger().Error("actor: its git credential couldn't be removed; its run ends", "actor", a.Name, "error", cause.Error())
	if err := h.backend.StopGitNotRemoved(ctx, a, cause); err != nil {
		if over(w, r, err) {
			return
		}
		// The 409 stops the actor all the same.
		h.logger().Error("actor: stopping it failed", "actor", a.Name, "error", err.Error())
	}
	http.Error(w, "the git credential couldn't be removed", http.StatusConflict)
}

// parseActorStatus reads a status. reason says why it is not one.
func parseActorStatus(raw []byte) (st store.ActorStatus, reason string) {
	var in struct {
		Step     string `json:"step"`
		ExitCode *int   `json:"exit_code"`
		LogTail  string `json:"log_tail"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return st, "the body is not a valid status" // the error could repeat the body
	}
	if !actorSteps[in.Step] {
		return st, "step must be bundle, checkout or exit"
	}
	// -1 is a process that a signal ended. Codes outside the range are ours.
	if in.ExitCode == nil || *in.ExitCode < -1 || *in.ExitCode > 255 {
		return st, "exit_code must be a number from -1 to 255"
	}
	return store.ActorStatus{Step: in.Step, ExitCode: *in.ExitCode, LogTail: logTail(in.LogTail)}, ""
}

// logTail is the last actorTailBytes bytes of s, without the part of a
// character that the cut may leave at the start.
func logTail(s string) string {
	if len(s) <= actorTailBytes {
		return s
	}
	s = s[len(s)-actorTailBytes:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// over answers for an actor that ended since its token was checked, and says
// whether err was that.
func over(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, store.ErrActorClosed):
		gone(w)
	case errors.Is(err, store.ErrActorUnknown):
		http.NotFound(w, r)
	default:
		return false
	}
	return true
}

func gone(w http.ResponseWriter) { http.Error(w, "the run is over", http.StatusGone) }

func writeActorJSON(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// fail logs err and answers 500 without it.
func (h *actorHandler) fail(w http.ResponseWriter, what, name string, err error) {
	h.logger().Error("actor: "+what, "actor", name, "error", err.Error())
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (h *actorHandler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *actorHandler) logger() *slog.Logger {
	if h.log != nil {
		return h.log
	}
	return slog.Default()
}
