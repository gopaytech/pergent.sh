// Package webhook receives GitLab and GitHub webhooks. It authenticates them,
// turns merge request events into queued review runs and comments into stored
// commands, and replies fast; the engine does the work.
package webhook

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/instances"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/syncmap"
)

const (
	maxBodyBytes      = 5 << 20
	mrHookEvent       = "Merge Request Hook"
	noteHookEvent     = "Note Hook"
	pipelineHookEvent = "Pipeline Hook"
	jobHookEvent      = "Job Hook"
	tokenHeader       = "X-Gitlab-Token"
	eventHeader       = "X-Gitlab-Event"
	mrObjectKind      = "merge_request"
	noteKind          = "note"
	instancePath      = "instance"
	outcomeIgnore     = "ignored"
)

// fatesRequestTimeout bounds recording the end of a change, or a CI event, which
// the answer to the webhook waits for.
const fatesRequestTimeout = 5 * time.Second

// Queue is the part of the store the handler needs.
type Queue interface {
	EnqueueRun(ctx context.Context, mr store.MRKey, projectPath, headSHA, targetBranch string) (string, bool, error)
	SupersedeMR(ctx context.Context, mr store.MRKey) (int, error)
	RequestFates(ctx context.Context, mr store.MRKey, projectPath string, merged bool, at time.Time) error
	SupersedeDraftMR(ctx context.Context, mr store.MRKey, headSHA, targetBranch string) (int, error)
	Republish(ctx context.Context, mr store.MRKey, headSHA, targetBranch string) (bool, error)
}

// Repositories looks up a repository switched on, in the config or the
// dashboard (settings.Resolver). project is matched ignoring case.
type Repositories interface {
	Get(ctx context.Context, instance, project string) (settings.Effective, bool, error)
}

// ProjectStore finds a project by its ID, as reconciling stored it.
type ProjectStore interface {
	Project(ctx context.Context, instance string, projectID int64) (store.Project, bool, error)
}

// sameProject reports whether a payload's project ID may go with the path that
// picked the repository's settings. The path decides the settings and the ID
// decides what is reviewed and approved, so a payload that pairs them wrongly
// would review one project under another's. An ID nothing is stored for passes
// here: dispatch fails such a run, and says why.
func sameProject(ctx context.Context, projects ProjectStore, instance string, id int64, path string) (bool, error) {
	if projects == nil {
		return true, nil
	}
	p, found, err := projects.Project(ctx, instance, id)
	if err != nil {
		return false, err
	}
	return !found || strings.EqualFold(p.Path, path), nil
}

// repositories is h's Repos, or the config's repositories alone when nil.
func repositories(repos Repositories, cfg *config.Config, reg *instances.Registry) Repositories {
	if repos != nil {
		return repos
	}
	return &settings.Resolver{Config: cfg, Instances: reg}
}

// Handler serves POST /webhooks/gitlab/{instance}.
type Handler struct {
	Config *config.Config
	// Instances tells which GitLab instances exist; nil means the
	// config's alone.
	Instances *instances.Registry
	// Secrets maps an instance name to its webhook secret; an instance
	// without one is not connected, and its webhooks are refused.
	Secrets *syncmap.Map[string]
	Queue   Queue
	// Repos finds the repositories switched on; nil means the config's.
	Repos Repositories
	// Projects tells which project an ID is; nil skips that check.
	Projects ProjectStore
	// Commands keeps the commands found in merge request comments; Bots
	// tells which comments are the bots' own and what mention addresses the
	// review bot. Without either, comments are ignored.
	Commands CommandStore
	Bots     Bots
	// Wake nudges the dispatcher after a new run or command was queued. May
	// be nil.
	Wake func()
	// CI is told of Pipeline and Job events of repositories that choose CI
	// jobs. Nil ignores them.
	CI  CINotifier
	Log *slog.Logger
}

// CINotifier is told that CI changed on a head of a project. It only stores the
// change, and the check comes later. An error means that it is not stored.
type CINotifier interface {
	CIChanged(ctx context.Context, instance, project, head string) error
	// CIChangedMR is for a merged-results pipeline, whose sha is the merge
	// commit's: it names the merge request.
	CIChangedMR(ctx context.Context, instance, project string, iid int64) error
}

// ciEvent holds only the fields of a Pipeline Hook or Job Hook that are read.
type ciEvent struct {
	ObjectKind string `json:"object_kind"`
	// SHA is the Job Hook's commit.
	SHA string `json:"sha"`
	// BuildName is the Job Hook's job name.
	BuildName string `json:"build_name"`
	Ref       string `json:"ref"`
	ProjectID int64  `json:"project_id"`
	Project   struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	// MergeRequest is set on a merge request pipeline's Pipeline Hook.
	MergeRequest *struct {
		IID int64 `json:"iid"`
	} `json:"merge_request"`
	ObjectAttributes struct {
		// SHA is the Pipeline Hook's commit.
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"object_attributes"`
}

// noteEvent holds only the fields of a Note Hook that are read.
type noteEvent struct {
	ObjectKind string `json:"object_kind"`
	User       struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
	Project struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		ID           int64  `json:"id"`
		Note         string `json:"note"`
		NoteableType string `json:"noteable_type"`
		// Type is null for a plain comment, DiffNote for one on a line and
		// DiscussionNote for a reply in a thread.
		Type *string `json:"type"`
		// DiscussionID names the thread a note belongs to.
		DiscussionID string `json:"discussion_id"`
		// Action is create or update; GitLab before 14 doesn't send it.
		Action string `json:"action"`
		System bool   `json:"system"`
	} `json:"object_attributes"`
	MergeRequest struct {
		IID int64 `json:"iid"`
	} `json:"merge_request"`
}

// mergeRequestEvent holds only the fields of a Merge Request Hook that are read.
type mergeRequestEvent struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		IID    int64  `json:"iid"`
		Action string `json:"action"`
		// Draft is the draft flag, which GitLab before 14 calls
		// work_in_progress.
		Draft          bool   `json:"draft"`
		WorkInProgress bool   `json:"work_in_progress"`
		OldRev         string `json:"oldrev"`
		TargetBranch   string `json:"target_branch"`
		LastCommit     struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes"`
	Changes struct {
		TargetBranch *struct {
			Previous string `json:"previous"`
			Current  string `json:"current"`
		} `json:"target_branch"`
		Draft          *boolChange `json:"draft"`
		WorkInProgress *boolChange `json:"work_in_progress"`
	} `json:"changes"`
}

type boolChange struct {
	Previous bool `json:"previous"`
	Current  bool `json:"current"`
}

// retargeted reports whether an update event changed the target branch.
func (ev *mergeRequestEvent) retargeted() bool {
	tb := ev.Changes.TargetBranch
	return tb != nil && tb.Previous != tb.Current
}

// markedReady reports whether an update event took the merge request out of
// draft. GitLab before 14 calls the flag work_in_progress.
func (ev *mergeRequestEvent) markedReady() bool {
	ready := func(c *boolChange) bool { return c != nil && c.Previous && !c.Current }
	return ready(ev.Changes.Draft) || ready(ev.Changes.WorkInProgress)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log := h.logger().With("instance", r.PathValue(instancePath))

	name := r.PathValue(instancePath)
	if platform, _ := h.registry().Platform(name); platform != config.PlatformGitLab {
		log.Info("webhook rejected", "outcome", "unknown_instance")
		http.Error(w, "unknown instance", http.StatusNotFound)
		return
	}
	if !tokenMatches(h.secret(name), r.Header.Get(tokenHeader)) {
		log.Warn("webhook rejected", "outcome", "bad_token")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	event := r.Header.Get(eventHeader)
	log = log.With("event", event)
	if event != mrHookEvent && event != noteHookEvent && event != pipelineHookEvent && event != jobHookEvent {
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "other_event")
		w.WriteHeader(http.StatusOK)
		return
	}

	body, release, ok := readBody(w, r, log)
	if !ok {
		return
	}
	defer release()
	if event == noteHookEvent {
		h.note(w, r, log, name, body)
		return
	}
	if event == pipelineHookEvent || event == jobHookEvent {
		h.ci(w, r, log, name, event, body)
		return
	}
	var ev mergeRequestEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		unusable(w, log, "malformed_json")
		return
	}
	if ev.ObjectKind != mrObjectKind {
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "other_object_kind")
		w.WriteHeader(http.StatusOK)
		return
	}

	attrs := ev.ObjectAttributes
	log = log.With("project", ev.Project.PathWithNamespace, "iid", attrs.IID, "action", attrs.Action)
	repo, ok, err := lookup(r.Context(), repositories(h.Repos, h.Config, h.registry()), config.PlatformGitLab, name, ev.Project.PathWithNamespace)
	if err != nil {
		log.Error("webhook failed", "outcome", "lookup_error", "err", err)
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	if !ok {
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "unknown_project")
		w.WriteHeader(http.StatusOK)
		return
	}

	project := repo.Project
	republish := false
	switch attrs.Action {
	case "open", "reopen":
	case "update":
		// A push carries oldrev. A retarget doesn't, but changes the base
		// the head is reviewed against: both queue a review, whose publish
		// reads the draft flag. A draft marked ready on its own decides the
		// head's published review again. Any other edit changes nothing.
		if attrs.OldRev == "" && !ev.retargeted() {
			if !ev.markedReady() {
				log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "not_a_push")
				w.WriteHeader(http.StatusOK)
				return
			}
			republish = true
		}
	case "close", "merge":
	default:
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "action")
		w.WriteHeader(http.StatusOK)
		return
	}

	if ev.Project.ID <= 0 || attrs.IID <= 0 {
		unusable(w, log, "missing_ids")
		return
	}
	mr := store.MRKey{Instance: name, ProjectID: ev.Project.ID, IID: attrs.IID}
	if same, err := sameProject(r.Context(), h.Projects, name, ev.Project.ID, project); err != nil {
		log.Error("webhook failed", "outcome", "lookup_error", "err", err)
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	} else if !same {
		unusable(w, log, "project_id_mismatch")
		return
	}

	if attrs.Action == "close" || attrs.Action == "merge" {
		n, err := h.Queue.SupersedeMR(r.Context(), mr)
		if err != nil {
			log.Error("webhook failed", "outcome", "supersede_error", "err", err)
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		// Only recorded here; the engine works the fates out later. A failure
		// must not change the answer, and the hourly sweep catches a change
		// it missed. The runs are already superseded, so a platform hanging
		// up must not cancel the record, and a database that doesn't answer
		// must not hold the answer.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), fatesRequestTimeout)
		err = h.Queue.RequestFates(fctx, mr, project, attrs.Action == "merge", time.Now())
		cancel()
		if err != nil {
			log.Warn("recording the change's end failed", "err", err)
		}
		log.Info("webhook handled", "outcome", "superseded", "runs", n)
		w.WriteHeader(http.StatusOK)
		return
	}

	head := attrs.LastCommit.ID
	if !validSHA(head) {
		unusable(w, log, "bad_head_sha")
		return
	}

	// A draft is not reviewed while the repository doesn't review drafts. It
	// is reviewed when it is marked ready, which is handled below. Its runs
	// of an older head or target are superseded, as a new push's run would
	// have done, so none is shown or posted as the current review.
	if (attrs.Draft || attrs.WorkInProgress) && !repo.ReviewDrafts {
		n, err := h.Queue.SupersedeDraftMR(r.Context(), mr, head, attrs.TargetBranch)
		if err != nil {
			log.Error("webhook failed", "outcome", "supersede_error", "err", err)
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		log.Info("webhook handled", "outcome", "draft_skipped", "runs", n)
		w.WriteHeader(http.StatusOK)
		return
	}
	if republish {
		ok, err := h.Queue.Republish(r.Context(), mr, head, attrs.TargetBranch)
		if err != nil {
			log.Error("webhook failed", "outcome", "republish_error", "err", err)
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		if ok {
			if h.Wake != nil {
				h.Wake()
			}
			log.Info("webhook handled", "outcome", "marked_ready", "result", "republished")
			w.WriteHeader(http.StatusOK)
			return
		}
		// The head has no review to decide again (none was queued while it
		// was a draft): review it now. A run already queued or running for
		// this head is kept.
	}
	id, created, err := h.Queue.EnqueueRun(r.Context(), mr, project, head, attrs.TargetBranch)
	if err != nil {
		log.Error("webhook failed", "outcome", "enqueue_error", "err", err)
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	if created && h.Wake != nil {
		h.Wake()
	}
	if republish {
		log.Info("webhook handled", "outcome", "marked_ready", "result", "enqueued", "run", id, "created", created)
	} else {
		log.Info("webhook handled", "outcome", "enqueued", "run", id, "created", created)
	}
	w.WriteHeader(http.StatusOK)
}

// ci handles a Pipeline Hook or Job Hook: a repository that chooses CI jobs
// has its waiting and published runs of the head checked again. Nothing here
// calls GitLab, and the payload's text is never kept.
func (h *Handler) ci(w http.ResponseWriter, r *http.Request, log *slog.Logger, instance, event string, body []byte) {
	ignore := func(reason string) {
		log.Debug("webhook handled", "outcome", outcomeIgnore, "reason", reason)
		w.WriteHeader(http.StatusOK)
	}
	failed := func(outcome string, err error) {
		log.Error("webhook failed", "outcome", outcome, "err", err)
		w.WriteHeader(http.StatusOK)
	}
	if h.CI == nil {
		ignore("ci_off")
		return
	}
	var ev ciEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		unusable(w, log, "malformed_json")
		return
	}
	head, ref, path, id := ev.SHA, ev.Ref, ev.Project.PathWithNamespace, ev.Project.ID
	if event == pipelineHookEvent {
		head, ref = ev.ObjectAttributes.SHA, ev.ObjectAttributes.Ref
	}
	iid := mergeRequestRef(ref)
	// A merge request pipeline names its merge request, whatever its ref is.
	if event == pipelineHookEvent && ev.MergeRequest != nil && ev.MergeRequest.IID > 0 {
		iid = ev.MergeRequest.IID
	}
	if id == 0 {
		id = ev.ProjectID
	}
	if path == "" && id != 0 && h.Projects != nil {
		p, found, err := h.Projects.Project(r.Context(), instance, id)
		if err != nil {
			failed("lookup_error", err)
			return
		}
		if found {
			path = p.Path
		}
	}
	if path == "" || (iid == 0 && !validSHA(head)) {
		ignore("no_project_or_head")
		return
	}
	eff, ok, err := lookup(r.Context(), repositories(h.Repos, h.Config, h.registry()), config.PlatformGitLab, instance, path)
	if err != nil {
		failed("lookup_error", err)
		return
	}
	if !ok || len(eff.CIJobs.Jobs) == 0 {
		ignore("no_ci_jobs")
		return
	}
	// A job not chosen changes nothing that is read. A Pipeline Hook always
	// counts: a pipeline ending can end the wait.
	if event == jobHookEvent && !chosenJob(eff.CIJobs.Jobs, ev.BuildName) {
		ignore("job_not_chosen")
		return
	}
	// No sameProject check: the event is only a signal to read again, and
	// the API read decides, so a mismatched ID and path cost one read.
	// Nothing reports the event again, so a platform hanging up must not cancel
	// the write.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), fatesRequestTimeout)
	defer cancel()
	if iid != 0 {
		err = h.CI.CIChangedMR(cctx, instance, eff.Project, iid)
	} else {
		err = h.CI.CIChanged(cctx, instance, eff.Project, head)
	}
	if err != nil {
		failed("ci_store_error", err)
		return
	}
	log.Debug("webhook handled", "outcome", "ci_changed", "project", eff.Project)
	w.WriteHeader(http.StatusOK)
}

// mergeRequestRef is the merge request a merged-results pipeline's ref
// (refs/merge-requests/<iid>/merge or /head) names, 0 for any other ref.
func mergeRequestRef(ref string) int64 {
	rest, ok := strings.CutPrefix(ref, "refs/merge-requests/")
	if !ok {
		return 0
	}
	num, kind, ok := strings.Cut(rest, "/")
	if !ok || (kind != "merge" && kind != "head") {
		return 0
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// note handles a Note Hook: a new plain comment on a merge request may carry
// a command, which is stored for the engine. Nothing here calls GitLab.
func (h *Handler) note(w http.ResponseWriter, r *http.Request, log *slog.Logger, instance string, body []byte) {
	var ev noteEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		unusable(w, log, "malformed_json")
		return
	}
	attrs := ev.ObjectAttributes
	// A new comment by a person on a merge request counts: a plain one, or a
	// reply in a thread (a note on a line, or in a discussion, that says which
	// discussion it is in). Not an edit, or a system note ("added 1 commit").
	typ := ""
	if attrs.Type != nil {
		typ = *attrs.Type
	}
	inThread := (typ == "DiffNote" || typ == "DiscussionNote") && attrs.DiscussionID != ""
	discussion := ""
	if inThread {
		discussion = attrs.DiscussionID
	}
	switch {
	case ev.ObjectKind != noteKind:
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "other_object_kind")
	case attrs.NoteableType != "MergeRequest":
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "not_a_merge_request")
	case attrs.Action != "" && attrs.Action != "create":
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "action")
	case attrs.System, typ != "" && !inThread:
		log.Info("webhook handled", "outcome", outcomeIgnore, "reason", "not_a_plain_note")
	default:
		outcome, reason, err := commands{Bots: h.Bots, Store: h.Commands, Projects: h.Projects,
			Repos: repositories(h.Repos, h.Config, h.registry()), Wake: h.Wake}.receive(r.Context(), comment{
			Platform: config.PlatformGitLab, Instance: instance, Project: ev.Project.PathWithNamespace,
			ProjectID: ev.Project.ID, IID: ev.MergeRequest.IID, CommentID: attrs.ID,
			Author: ev.User.Username, AuthorID: ev.User.ID, Body: attrs.Note,
			Discussion: discussion,
		})
		log = log.With("project", ev.Project.PathWithNamespace, "iid", ev.MergeRequest.IID)
		if err != nil {
			log.Error("webhook failed", "outcome", outcome, "err", err)
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		log.Info("webhook handled", "outcome", outcome, "reason", reason)
	}
	w.WriteHeader(http.StatusOK)
}

// unusable answers an authenticated hook whose payload can't be used. It is
// 200, not 4xx: GitLab counts failed deliveries toward disabling the hook,
// and sending the same payload again would not help. The warning is how an
// operator hears of it.
func unusable(w http.ResponseWriter, log *slog.Logger, outcome string) {
	log.Warn("webhook ignored: unusable payload", "outcome", outcome)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) logger() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// lookup returns path on instance, spelled as the config or the dashboard
// has it, with its settings, when that repository is switched on there for
// platform. Paths are matched ignoring case on both platforms.
func lookup(ctx context.Context, repos Repositories, platform, instance, path string) (settings.Effective, bool, error) {
	eff, ok, err := repos.Get(ctx, instance, path)
	if err != nil || !ok || eff.Platform != platform {
		return settings.Effective{}, false, err
	}
	return eff, true, nil
}

// chosenJob reports whether name is one of jobs' names, exactly as the
// reader matches them.
func chosenJob(jobs []store.CIJob, name string) bool {
	for _, j := range jobs {
		if j.Name == name {
			return true
		}
	}
	return false
}

// registry is Instances, or the config's instances alone when it is nil.
func (h *Handler) registry() *instances.Registry {
	if h.Instances != nil {
		return h.Instances
	}
	return instances.New(h.Config, nil, nil)
}

// secret is the webhook secret of instance name, "" when it has none.
func (h *Handler) secret(name string) string {
	s, _ := h.Secrets.Get(name)
	return s
}

// tokenMatches compares in constant time. Both sides are hashed first so the
// length of the secret does not leak. An unset secret never matches.
func tokenMatches(secret, got string) bool {
	if secret == "" {
		return false
	}
	a := sha256.Sum256([]byte(secret))
	b := sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// validSHA reports whether s is a full lowercase hex object id (sha1 or sha256).
func validSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
