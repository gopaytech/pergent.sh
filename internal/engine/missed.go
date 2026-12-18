package engine

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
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

// missedListTimeout bounds one list call, with all its pages and tries. An
// instance that does not answer then holds the loop for this long at most. A
// variable so tests can shorten it.
var missedListTimeout = 15 * time.Second

// sweepMissedPushes lists the open changes of each repository that is switched
// on and not paused, the one checked longest ago first, while missedBudget
// lasts. A change updated since the last check is queued as a push
// (Store.QueueMissedPush) unless it is in its grace or is a draft its
// repository does not review. Then pushes_checked_at moves only as far as the
// list was read and handled. A repository whose list or store call fails keeps
// its pushes_checked_at, so the next check sees the same changes again.
//
// Any failed list (a 403 or 404 too) records the time of the try in
// missedTried, so the repository waits one round and then comes first again
// (missedOrder). Only a list that times out, can't connect, or gets a 5xx or a
// rate limit says the instance is in trouble: the check then skips the rest of
// that instance's repositories. A 403 or 404 is the repository's own trouble
// and skips nothing else. Call it from the engine loop only: it alone touches
// pullETags and missedTried.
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
	down := map[string]bool{} // the instances that did not answer in this check
	for i, p := range e.missedOrder(projects) {
		if termOver(ctx) {
			return
		}
		if i > 0 && time.Since(started) >= missedBudget {
			e.log().Info("missed-push check: out of time; the next check starts with the rest", "left", len(projects)-i)
			return
		}
		if down[p.Instance] {
			continue
		}
		if e.sweepProjectPushes(ctx, p) {
			down[p.Instance] = true
		}
	}
}

// missedOrder sorts the repositories by the later of the time of their last
// failed list (missedTried) and the time of their last check
// (pushes_checked_at, or review_from when it was never checked), oldest first.
// The sort is stable, so equal times keep the order of the store. A failed
// list keeps pushes_checked_at, so without missedTried a repository whose list
// always fails would stay first, and the others of its instance would never be
// checked. With it, a repository that failed waits until the others were
// checked after its try, and then comes first again: no repository waits
// forever, even when the healthy ones fill the whole budget.
//
// pushes_checked_at and missedTried both come from the clock of the database.
// pushes_checked_at can be a little in the future: it can be the updated_at of
// the last change read, or that time plus 1 s when GitLab shows many changes
// with the same updated_at. That is fine for the order.
//
// It also drops the entries of repositories that are not in the list any more
// (removed or paused), so the map can't grow without end.
func (e *Engine) missedOrder(projects []store.Project) []store.Project {
	if len(e.missedTried) == 0 {
		return projects
	}
	listed := make(map[repoKey]bool, len(projects))
	at := make(map[repoKey]time.Time, len(projects))
	for _, p := range projects {
		k := keyOf(p.Instance, p.Path)
		listed[k] = true
		var t time.Time
		switch {
		case p.PushesCheckedAt != nil:
			t = *p.PushesCheckedAt
		case p.ReviewFrom != nil:
			t = *p.ReviewFrom
		}
		if tried, ok := e.missedTried[k]; ok && tried.After(t) {
			t = tried
		}
		at[k] = t
	}
	for k := range e.missedTried {
		if !listed[k] {
			delete(e.missedTried, k)
		}
	}
	out := slices.Clone(projects)
	sort.SliceStable(out, func(i, j int) bool {
		return at[keyOf(out[i].Instance, out[i].Path)].Before(at[keyOf(out[j].Instance, out[j].Path)])
	})
	return out
}

// sweepProjectPushes is the check of one repository. It reports whether the
// instance is in trouble, so the check skips its other repositories.
func (e *Engine) sweepProjectPushes(ctx context.Context, p store.Project) (down bool) {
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
		return false // paused since it was listed
	}
	repo, ok, err := e.settings().Get(ctx, p.Instance, p.Path)
	if err != nil {
		warn("couldn't load the repository settings", err)
		return false
	}
	if !ok {
		// Switched off or paused since the last reconcile, which takes it out.
		return false
	}
	plat, ok := e.Platforms.Get(p.Instance)
	switch {
	case ok && plat.isGitHub() && plat.GitHub != nil && plat.GitHub.App != nil:
		return e.sweepGitHubPushes(ctx, plat, repo, p, warn)
	case ok && !plat.isGitHub() && plat.GitLab != nil:
		return e.sweepGitLabPushes(ctx, plat, repo, p, warn)
	default:
		warn("the instance is not connected", nil)
		return false
	}
}

// listChanges runs list, one list call with all its pages and tries, under
// its own missedListTimeout. The timeout comes from ctx, so the end of the
// term still ends the list. The store calls before and after stay on ctx, so
// the timeout never cuts a transaction. listedAt is the time of the database
// (missedWindow); a failed list stores it in missedTried. ok is false when the
// list failed: then down reports whether the instance is in trouble (missedInstanceDown).
func (e *Engine) listChanges(ctx context.Context, p store.Project, warn func(string, error),
	listedAt time.Time, list func(context.Context) error) (ok, down bool) {
	listCtx, cancel := context.WithTimeout(ctx, missedListTimeout)
	err := list(listCtx)
	timedOut := errors.Is(listCtx.Err(), context.DeadlineExceeded)
	cancel()
	k := keyOf(p.Instance, p.Path)
	if err == nil {
		delete(e.missedTried, k)
		return true, false
	}
	if termOver(ctx) {
		return false, false // the end of the term, not the repository's trouble
	}
	if e.missedTried == nil {
		e.missedTried = map[repoKey]time.Time{}
	}
	e.missedTried[k] = listedAt
	if !missedInstanceDown(timedOut, err) {
		warn("couldn't list the open changes", err)
		return false, false
	}
	msg := "missed-push check: couldn't list the open changes"
	if timedOut {
		msg = "missed-push check: the list of open changes took longer than " + missedListTimeout.String()
	}
	e.warnEvery("missed pushes instance "+p.Instance,
		msg+"; the other repositories of the instance wait for the next check",
		"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID, "error", e.redact(err.Error()))
	return false, true
}

// missedInstanceDown reports whether a failed list says its instance is in
// trouble: the list timed out, no answer came, or the answer was a 5xx or a
// rate limit (a 429, or a GitHub 403 that GitHub sends as a rate limit). A
// 403, a 404 or another 4xx is about the repository alone.
func missedInstanceDown(timedOut bool, err error) bool {
	if timedOut {
		return true
	}
	var gle *gitlab.APIError
	if errors.As(err, &gle) {
		return gle.Status == http.StatusTooManyRequests || gle.Status >= 500
	}
	var ghe *github.APIError
	if errors.As(err, &ghe) {
		return ghe.RateLimited || ghe.Status == http.StatusTooManyRequests || ghe.Status >= 500
	}
	var ie *github.InstallationError
	if errors.As(err, &ie) {
		// Status 0: no answer to the request for the installation's token.
		return ie.Status == 0 || ie.Status == http.StatusTooManyRequests || ie.Status >= 500
	}
	return gitlab.ConnectionFailed(err) || github.ConnectionFailed(err)
}

// missedWindow reads the database's clock right before a list. listedAt is
// that time: the grace, Store.QueueMissedPush and pushes_checked_at compare
// it with times the database set, so it must not come from the pod's clock.
// since is where the list starts: the last check (or review_from) less the
// overlap, but never before review_from, and not more than missedLookback
// back. After a resume, the overlap would otherwise reach into the pause, and
// a push made then would be reviewed.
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
	if since.Before(*p.ReviewFrom) {
		since = *p.ReviewFrom
	}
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
// when the pages ran out, so far that the next check goes on from the last
// change read (missedResume). A change left by the grace comes back with the
// overlap. It reports whether the instance is in trouble.
func (e *Engine) sweepGitLabPushes(ctx context.Context, plat Platform, repo settings.Effective, p store.Project, warn func(string, error)) (down bool) {
	since, listedAt, err := e.missedWindow(ctx, p)
	if err != nil {
		warn("couldn't read the database's clock", err)
		return false
	}
	var mrs []gitlab.MergeRequest
	var complete bool
	ok, down := e.listChanges(ctx, p, warn, listedAt, func(ctx context.Context) (err error) {
		mrs, complete, err = plat.GitLab.MergeRequestsUpdatedSince(ctx, p.ProjectID, since, missedPages)
		return err
	})
	if !ok {
		return down
	}
	changes := make([]listedChange, 0, len(mrs))
	for _, mr := range mrs {
		changes = append(changes, listedChange{
			iid: mr.IID, head: mr.SHA, target: mr.TargetBranch, draft: mr.Draft || mr.WorkInProgress,
			created: mr.CreatedAt, updated: mr.UpdatedAt,
		})
	}
	if _, failed := e.handleListed(ctx, repo, p, listedAt, changes, warn); failed {
		return false
	}
	at := listedAt
	if !complete && len(mrs) > 0 {
		updated := make([]time.Time, 0, len(mrs))
		for _, mr := range mrs {
			updated = append(updated, mr.UpdatedAt)
		}
		next, stuck := missedResume(since, listedAt, updated)
		if stuck {
			e.warnEvery("missed pushes stuck "+p.Instance+" "+strconv.FormatInt(p.ProjectID, 10),
				"missed-push check: more changes in one second than one check reads; the next check starts a second later, and the rest of them are not checked",
				"instance", p.Instance, "project", p.Path, "project_id", p.ProjectID, "pages", missedPages)
		}
		// The next check subtracts the overlap again.
		at = next.Add(missedOverlap)
	}
	if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, at); err != nil {
		warn("couldn't record the check", err)
	}
	return false
}

// missedResume is where the next GitLab list starts when the pages ran out.
// updated holds the times of the changes read. next is the time of the last
// change read, or of the first change left by the grace when that is
// earlier: the next list must not start after a change that was not handled.
// GitLab reads updated_after to the second. When next is not in a later
// second than since, the next list would read the same changes again, as
// more of them changed in one second than one check reads. Then next is the
// start of the second after since, the changes not read in that second are
// not checked, and stuck is true.
func missedResume(since, listedAt time.Time, updated []time.Time) (next time.Time, stuck bool) {
	next = updated[len(updated)-1]
	for _, u := range updated {
		if u.After(listedAt.Add(-missedGrace)) && u.Before(next) {
			next = u
		}
	}
	if s := since.Truncate(time.Second); !next.Truncate(time.Second).After(s) {
		return s.Add(time.Second), true
	}
	return next, false
}

// sweepGitHubPushes lists the pull requests, newest change first, down to the
// window's start, through the review App's installation. The first page goes
// with the ETag of the last full read: a 304 means nothing changed since, and
// the ETag stays. pushes_checked_at moves to the time of the list. A new ETag
// is kept only when every change on the list was handled: a change left by the
// grace, or a failed store call, must not hide behind a later 304. It
// reports whether the instance is in trouble.
func (e *Engine) sweepGitHubPushes(ctx context.Context, plat Platform, repo settings.Effective, p store.Project, warn func(string, error)) (down bool) {
	owner, name, ok := strings.Cut(p.Path, "/")
	if !ok || owner == "" || name == "" || p.InstallationID == 0 {
		warn("the review App's installation is not known yet", nil)
		return false
	}
	since, listedAt, err := e.missedWindow(ctx, p)
	if err != nil {
		warn("couldn't read the database's clock", err)
		return false
	}
	k := keyOf(p.Instance, p.Path)
	var prs []github.PullRequest
	var etag string
	var notModified, complete bool
	ok, down = e.listChanges(ctx, p, warn, listedAt, func(ctx context.Context) (err error) {
		prs, etag, notModified, complete, err = plat.GitHub.App.Client(p.InstallationID).
			OpenPullsUpdatedSince(ctx, owner, name, since, e.pullETags[k], missedPages)
		return err
	})
	if !ok {
		return down
	}
	if notModified {
		if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, listedAt); err != nil {
			warn("couldn't record the check", err)
		}
		return false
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
		return false
	}
	if err := e.Store.SetPushesChecked(ctx, p.Instance, p.ProjectID, listedAt); err != nil {
		warn("couldn't record the check", err)
		return false
	}
	if !left && etag != "" {
		if e.pullETags == nil {
			e.pullETags = map[repoKey]string{}
		}
		e.pullETags[k] = etag
	}
	return false
}
