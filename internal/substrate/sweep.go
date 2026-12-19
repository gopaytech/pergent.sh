package substrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const (
	// sweepAfter is how old an actor must be before the sweep looks at it. A
	// launch and the record of its run take far less.
	sweepAfter = 15 * time.Minute
	// sweepLogTime is how long an actor is left after it reported its exit. The
	// engine takes the log of a run in that time, and needs the credentials to
	// hide them in it.
	sweepLogTime = 5 * time.Minute
	// sweepExitTime is how long an actor whose run ended is left without an
	// exit: it reports that a moment after the result.
	sweepExitTime = time.Minute
	// sweepLateTime is how long an actor is left after its deadline. The engine
	// ends the run and takes the log in that time.
	sweepLateTime = 5 * time.Minute
	// sweepBudget bounds one sweep: it runs in the loop that watches every run.
	// The first step gets at most two thirds of it.
	sweepBudget = 30 * time.Second
	// actorPrefix starts the name of every actor of pergent.sh.
	actorPrefix = "pergent-"
)

// Sweep deletes what no delete reached:
//   - each actor run that was opened more than 15 minutes ago and whose run does
//     not run, with its actor and its objects, once its log had time to be kept.
//     No object exists without an open actor run, so this finds them all, also
//     when pergent.sh stopped during a launch;
//   - each of those actor runs that is past its deadline by 5 minutes, whatever
//     the actor reported and also when its run still runs. Substrate has no
//     deadline of its own, and what is in the actor must not be able to stay. A
//     deadline that is missing or can't be read counts as passed long ago;
//   - each actor of the current atespace with a name of pergent.sh and no open
//     actor run. An atespace must belong to one pergent.sh only.
//
// An actor that this process launches, starts or deletes now is left alone. One
// item that fails does not stop the others, and the next sweep tries it last:
// one that gets no answer must not use up the time of every sweep. What is left
// when the time is up is for the next one.
func (r *Runner) Sweep(ctx context.Context, now time.Time) error {
	r.sweepMu.Lock()
	defer r.sweepMu.Unlock()
	budget := r.sweepTime
	if budget <= 0 {
		budget = sweepBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	runsCtx, done := context.WithTimeout(ctx, budget*2/3)
	err := r.sweepRuns(runsCtx, now)
	done()
	if ctx.Err() == nil {
		err = errors.Join(err, r.sweepActors(ctx, now))
	}
	if ctx.Err() != nil {
		err = errors.Join(err, fmt.Errorf("sweep actors: stopped before the end: %w", ctx.Err()))
	}
	return err
}

// ForgetLastTerm empties what the Runner remembers from one look to the next:
// what the sweep saw and tried, and which address did not answer. The engine
// calls it at the start of a term. Another leader may have run an actor of the
// same name since, and the time since an earlier one ended must not count for
// it. What runs now (launches, deletes and starts) stays.
func (r *Runner) ForgetLastTerm() {
	r.sweepMu.Lock()
	r.failedRuns, r.failedActors, r.over = nil, nil, nil
	r.sweepMu.Unlock()
	r.mu.Lock()
	r.silent = nil
	r.mu.Unlock()
}

// triedLast is names with those that failed in an earlier sweep at the end, the
// one that waits the longest first. It forgets the names that are gone.
func triedLast(names []string, failed map[string]time.Time) ([]string, map[string]time.Time) {
	kept := known(names, failed)
	names = slices.Clone(names)
	slices.SortStableFunc(names, func(a, b string) int { return kept[a].Compare(kept[b]) })
	return names, kept
}

// known is the part of m that is about names. It is never nil.
func known(names []string, m map[string]time.Time) map[string]time.Time {
	kept := map[string]time.Time{}
	for _, n := range names {
		if at, ok := m[n]; ok {
			kept[n] = at
		}
	}
	return kept
}

// sweepRuns deletes the open actors whose run no longer runs.
func (r *Runner) sweepRuns(ctx context.Context, now time.Time) error {
	names, err := r.Store.OpenActorsOlderThan(ctx, now.Add(-sweepAfter))
	if err != nil {
		return fmt.Errorf("sweep actors: list the open ones: %w", err)
	}
	names, r.failedRuns = triedLast(names, r.failedRuns)
	r.over = known(names, r.over)
	var errs []error
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		if err := r.sweepRun(ctx, name, now); err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: %w", err))
			r.failedRuns[name] = now
		} else {
			delete(r.failedRuns, name)
		}
	}
	return errors.Join(errs...)
}

// sweepRun deletes the open actor name if its run is over and its log had time
// to be kept, or if it is long past its deadline.
func (r *Runner) sweepRun(ctx context.Context, name string, now time.Time) error {
	done, ok := r.claim(name)
	if !ok {
		return nil
	}
	defer done()
	// First: nothing that an actor reports, and no run that is never ended,
	// keeps it longer than this.
	deadline, found, err := r.deadline(ctx, name)
	if err != nil {
		return err
	}
	if found && now.Sub(deadline) > sweepLateTime {
		return r.delete(ctx, name, true)
	}
	owner, err := r.Store.ActorOwner(ctx, name)
	if err != nil {
		return fmt.Errorf("find the run of actor %s: %w", name, err)
	}
	if owner.Running {
		delete(r.over, name)
		return nil
	}
	statuses, err := r.statuses(ctx, name)
	if err != nil {
		return err
	}
	if exit, ok := statuses[stepExit]; ok {
		if now.Sub(exit.UpdatedAt) <= sweepLogTime {
			return nil
		}
	} else if owner.Recorded {
		// When the run ended isn't known, so the time counts from the first
		// sweep that sees it.
		if _, seen := r.over[name]; !seen {
			r.over[name] = now
		}
		if now.Sub(r.over[name]) < sweepExitTime {
			return nil
		}
	}
	return r.delete(ctx, name, true)
}

// sweepActors deletes the actors that Substrate has and the store does not.
func (r *Runner) sweepActors(ctx context.Context, now time.Time) error {
	set, err := r.settings(ctx)
	if err != nil {
		return fmt.Errorf("sweep actors: %w", err)
	}
	if set.Atespace == "" {
		return nil // Substrate is not set up, and an empty one lists every atespace
	}
	var errs []error
	// The whole list first, then the store: a launch records its actor before
	// it creates it, so an actor in the list has its row by then.
	uids, err := r.listActors(ctx, set.Address, set.Atespace, now)
	if err != nil {
		errs = append(errs, err)
	}
	var names []string
	names, r.failedActors = triedLast(slices.Sorted(maps.Keys(uids)), r.failedActors)
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		if err := r.sweepActor(ctx, name, set.Address, set.Atespace, uids[name]); err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: %w", err))
			r.failedActors[name] = now
		} else {
			delete(r.failedActors, name)
		}
	}
	return errors.Join(errs...)
}

// sweepActor deletes the listed actor name if it has no open actor run. A launch
// opens that before the actor exists, and it stays open until the delete.
func (r *Runner) sweepActor(ctx context.Context, name, address, atespace, uid string) error {
	done, ok := r.claim(name)
	if !ok {
		return nil
	}
	defer done()
	run, found, err := r.Store.ActorRun(ctx, name)
	if err != nil {
		return fmt.Errorf("read actor run %s: %w", name, err)
	}
	if found && !run.Closed {
		return nil
	}
	return r.deleteActor(ctx, name, address, atespace, uid)
}

// listActors lists the actors with a name of pergent.sh that are not young, as
// name and UID. With an error it returns those of the pages before it.
func (r *Runner) listActors(ctx context.Context, address, atespace string, now time.Time) (map[string]string, error) {
	uids := map[string]string{}
	for token := ""; ; {
		var page *ateapi.ListActorsResponse
		err := r.call(ctx, address, callTimeout, func(ctx context.Context, api API) (err error) {
			page, err = api.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: atespace, Options: &ateapi.ListOptions{PageToken: token}})
			return err
		})
		if err != nil {
			return uids, fmt.Errorf("sweep actors: list the actors of atespace %s: %w", atespace, err)
		}
		for _, a := range page.GetActors() {
			name := a.GetMetadata().GetName()
			young := now.Sub(a.GetMetadata().GetCreateTime().AsTime()) < sweepAfter
			if strings.HasPrefix(name, actorPrefix) && !young {
				uids[name] = a.GetMetadata().GetUid()
			}
		}
		next := page.GetNextPageToken()
		if next == "" || next == token {
			return uids, nil
		}
		token = next
	}
}
