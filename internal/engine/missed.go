package engine

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The missed-push check (sweepMissedPushes). GitLab does not send a webhook
// again when a delivery fails, and none comes while pergent.sh or Postgres is
// down. So the leader lists the open changes of each repository from time to
// time and queues a review of each push that no webhook reported.
const (
	// missedInterval is how often the check runs. It also runs once after the
	// first pass of every term (Run).
	missedInterval = 10 * time.Minute
	// missedGrace: a change updated less than this long before the list is
	// left, as its webhook may still be on its way.
	missedGrace = 1 * time.Minute
	// missedOverlap is how far before the last check a list starts, so a
	// change left by the grace comes back.
	missedOverlap = 5 * time.Minute
	// missedPages is the most pages of 100 changes one list reads.
	missedPages = 5
	// missedLookback is the most a list goes back.
	missedLookback = 7 * 24 * time.Hour
)

// missedBudget bounds one check: it starts no repository after it, so the
// check can't hold up the loop it shares with dispatch. The first repository
// always starts. A variable so tests can shorten it.
var missedBudget = 30 * time.Second

// sweepMissedPushes lists the open changes of each repository that is switched
// on and not paused, the one checked longest ago first, while missedBudget
// lasts. A change updated since the last check is queued as a push
// (Store.QueueMissedPush) unless it is in its grace or is a draft its
// repository does not review. Then pushes_checked_at moves only as far as the
// list was read and handled. A repository whose list or store call fails keeps
// its pushes_checked_at, so the next check sees the same changes again. Call it
// from the engine loop only: it alone touches pullETags.
func (e *Engine) sweepMissedPushes(ctx context.Context) {
	if termOver(ctx) {
		return
	}
	projects, err := e.Store.ProjectsToSweep(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log().Error("missed-push check: couldn't list the repositories", "error", e.redact(err.Error()))
		}
		return
	}
	started := time.Now()
	for i, p := range projects {
		if termOver(ctx) {
			return
		}
		if i > 0 && time.Since(started) >= missedBudget {
			e.log().Info("missed-push check: out of time; the next check starts with the rest", "left", len(projects)-i)
			return
		}
		e.sweepProjectPushes(ctx, p)
	}
}

// sweepProjectPushes is the check of one repository.
func (e *Engine) sweepProjectPushes(ctx context.Context, p store.Project) {
	key := "missed pushes " + p.Instance + " " + strconv.FormatInt(p.ProjectID, 10)
	warn := func(msg string, err error) {
		if termOver(ctx) {
			return // the end of the term is not the repository's trouble
		}
		args := []any{"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID}
		if err != nil {
			args = append(args, "error", e.redact(err.Error()))
		}
		e.warnEvery(key, "missed-push check: "+msg+"; the next check tries again", args...)
	}
	if p.ReviewFrom == nil {
		return // paused since it was listed
	}
	repo, ok, err := e.settings().Get(ctx, p.Instance, p.Path)
	if err != nil {
		warn("couldn't load the repository settings", err)
		return
	}
	if !ok {
		// Switched off or paused since the last reconcile, which takes it out.
		return
	}
	plat, ok := e.Platforms.Get(p.Instance)
	switch {
	case ok && plat.isGitHub() && plat.GitHub != nil && plat.GitHub.App != nil:
		e.sweepGitHubPushes(ctx, plat, repo, p, warn)
	case ok && !plat.isGitHub() && plat.GitLab != nil:
		e.sweepGitLabPushes(ctx, plat, repo, p, warn)
	default:
		warn("the instance is not connected", nil)
	}
}

// missedWindow reads the database's clock right before a list. listedAt is
// that time: the grace, Store.QueueMissedPush and pushes_checked_at compare
// it with times the database set, so it must not come from the pod's clock.
// since is where the list starts: the last check (or review_from) less the
// overlap, but not more than missedLookback back.
func (e *Engine) missedWindow(ctx context.Context, p store.Project) (since, listedAt time.Time, err error) {
	listedAt, err = e.Store.Now(ctx)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	from := *p.ReviewFrom
	if p.PushesCheckedAt != nil {
		from = *p.PushesCheckedAt
	}
	since = from.Add(-missedOverlap)
	if oldest := listedAt.Add(-missedLookback); since.Before(oldest) {
		since = oldest
	}
	return since, listedAt, nil
}

// listedChange is one open change as a list showed it.
type listedChange struct {
	iid              int64
	head, target     string
	draft            bool
	created, updated time.Time
}

// handleListed queues the pushes of changes that no webhook reported. It
// reports whether it left a change for its grace, and whether a store call
// failed, which ends it.
func (e *Engine) handleListed(ctx context.Context, repo settings.Effective, p store.Project, listedAt time.Time,
	changes []listedChange, warn func(string, error)) (left, failed bool) {
	for _, c := range changes {
		if c.updated.After(listedAt.Add(-missedGrace)) {
			left = true
			continue
		}
		if c.head == "" || (c.draft && !repo.ReviewDrafts) {
			continue
		}
		out, id, err := e.Store.QueueMissedPush(ctx, store.MissedPush{
			MR:          store.MRKey{Instance: p.Instance, ProjectID: p.ProjectID, IID: c.iid},
			ProjectPath: repo.Project, Head: c.head, Target: c.target, Draft: c.draft,
			CreatedAt: c.created, ListedAt: listedAt, ReviewFrom: *p.ReviewFrom,
		})
		if err != nil {
			warn("couldn't check a change", err)
			return left, true
		}
		args := []any{"instance", p.Instance, "project", repo.Project, "mr", c.iid, "head", c.head}
		switch out {
		case store.MissedQueued:
			e.log().Info("queued a review of a push that no webhook reported", append(args, "run", id)...)
			e.Wake()
		case store.MissedRepublished:
			e.log().Info("published again a review held for a draft that no webhook said was ready", args...)
			e.Wake()
		}
	}
	return left, false
}

// sweepGitLabPushes lists the merge requests updated since the window's start,
// oldest change first. pushes_checked_at moves to the time of the list, or,
// when the pages ran out, to the last change read: the next check goes on
// from there. A change left by the grace comes back with the overlap.
func (e *Engine) sweepGitLabPushes(ctx context.Context, plat Platform, repo settings.Effective, p store.Project, warn func(string, error)) {
	since, listedAt, err := e.missedWindow(ctx, p)
	if err != nil {
		warn("couldn't read the database's clock", err)
		return
	}
	mrs, complete, err := plat.GitLab.MergeRequestsUpdatedSince(ctx, p.ProjectID, since, missedPages)
	if err != nil {
		warn("couldn't list the open changes", err)
		return
	}
	changes := make([]listedChange, 0, len(mrs))
	for _, mr := range mrs {
		changes = append(changes, listedChange{
			iid: mr.IID, head: mr.SHA, target: mr.TargetBranch, draft: mr.Draft || mr.WorkInProgress,
			created: mr.CreatedAt, updated: mr.UpdatedAt,
		})
	}
	if _, failed := e.handleListed(ctx, repo, p, listedAt, changes, warn); failed {
		return
	}
	at := listedAt
	if !complete && len(mrs) > 0 {
		at = mrs[len(mrs)-1].UpdatedAt
	}
	if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, at); err != nil {
		warn("couldn't record the check", err)
	}
}

// sweepGitHubPushes lists the pull requests, newest change first, down to the
// window's start, through the review App's installation. The first page goes
// with the ETag of the last full read: a 304 means nothing changed since, and
// the ETag stays. pushes_checked_at moves to the time of the list. A new ETag
// is kept only when every change on the list was handled: a change left by the
// grace, or a failed store call, must not hide behind a later 304.
func (e *Engine) sweepGitHubPushes(ctx context.Context, plat Platform, repo settings.Effective, p store.Project, warn func(string, error)) {
	owner, name, ok := strings.Cut(p.Path, "/")
	if !ok || owner == "" || name == "" || p.InstallationID == 0 {
		warn("the review App's installation is not known yet", nil)
		return
	}
	since, listedAt, err := e.missedWindow(ctx, p)
	if err != nil {
		warn("couldn't read the database's clock", err)
		return
	}
	k := keyOf(p.Instance, p.Path)
	prs, etag, notModified, complete, err := plat.GitHub.App.Client(p.InstallationID).
		OpenPullsUpdatedSince(ctx, owner, name, since, e.pullETags[k], missedPages)
	if err != nil {
		warn("couldn't list the open changes", err)
		return
	}
	if notModified {
		if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, listedAt); err != nil {
			warn("couldn't record the check", err)
		}
		return
	}
	if !complete {
		e.log().Warn("missed-push check: more pull requests changed than it reads at once; the older ones are not checked",
			"instance", p.Instance, "project", p.Path, "pages", missedPages)
	}
	changes := make([]listedChange, 0, len(prs))
	for _, pr := range prs {
		changes = append(changes, listedChange{
			iid: pr.Number, head: pr.Head.SHA, target: pr.Base.Ref, draft: pr.Draft,
			created: pr.CreatedAt, updated: pr.UpdatedAt,
		})
	}
	left, failed := e.handleListed(ctx, repo, p, listedAt, changes, warn)
	if left || failed || etag == "" {
		delete(e.pullETags, k)
	}
	if failed {
		return
	}
	if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, listedAt); err != nil {
		warn("couldn't record the check", err)
		return
	}
	if !left && etag != "" {
		if e.pullETags == nil {
			e.pullETags = map[repoKey]string{}
		}
		e.pullETags[k] = etag
	}
}
