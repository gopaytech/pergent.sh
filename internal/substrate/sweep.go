package substrate

import (
	"context"
	"errors"
	"fmt"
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
	// sweepBudget bounds one sweep: it runs in the loop that watches every run.
	sweepBudget = 30 * time.Second
	// actorPrefix starts the name of every actor of pergent.sh.
	actorPrefix = "pergent-"
)

// Sweep deletes what no delete reached:
//   - each actor run that was opened more than 15 minutes ago and whose run does
//     not run, with its actor and its objects, once its log had time to be kept.
//     No object exists without an open actor run, so this finds them all, also
//     when pergent.sh stopped during a launch;
//   - each actor of the current atespace with a name of pergent.sh and no open
//     actor run. An atespace must belong to one pergent.sh only.
//
// An actor that this process launches or starts now is left alone. One item that
// fails does not stop the others. What is left when the sweep's time is up is
// for the next one.
func (r *Runner) Sweep(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, sweepBudget)
	defer cancel()
	var errs []error
	for _, step := range []func(context.Context, time.Time) error{r.sweepRuns, r.sweepActors} {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: stopped before the end: %w", err))
			break
		}
		errs = append(errs, step(ctx, now))
	}
	return errors.Join(errs...)
}

// sweepRuns deletes the open actors whose run no longer runs.
func (r *Runner) sweepRuns(ctx context.Context, now time.Time) error {
	names, err := r.Store.OpenActorsOlderThan(ctx, now.Add(-sweepAfter))
	if err != nil {
		return fmt.Errorf("sweep actors: list the open ones: %w", err)
	}
	var errs []error
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		owner, err := r.Store.ActorOwner(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: find the run of actor %s: %w", name, err))
			continue
		}
		if owner.Running || r.busy(name) {
			continue
		}
		statuses, err := r.statuses(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: %w", err))
			continue
		}
		if exit, ok := statuses[stepExit]; ok && now.Sub(exit.UpdatedAt) <= sweepLogTime {
			continue
		}
		if err := r.Delete(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("sweep actors: %w", err))
		}
	}
	return errors.Join(errs...)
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
	names, err := r.listActors(ctx, set.Address, set.Atespace, now)
	if err != nil {
		errs = append(errs, err)
	}
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		if open, err := r.open(ctx, name); err != nil {
			errs = append(errs, err)
		} else if !open {
			if err := r.deleteActor(ctx, name, set.Address, set.Atespace); err != nil {
				errs = append(errs, fmt.Errorf("sweep actors: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// listActors lists the actors with a name of pergent.sh that are not young. With
// an error it returns those of the pages before it.
func (r *Runner) listActors(ctx context.Context, address, atespace string, now time.Time) ([]string, error) {
	var names []string
	for token := ""; ; {
		var page *ateapi.ListActorsResponse
		err := r.call(ctx, address, callTimeout, func(ctx context.Context, api API) (err error) {
			page, err = api.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: atespace, Options: &ateapi.ListOptions{PageToken: token}})
			return err
		})
		if err != nil {
			return names, fmt.Errorf("sweep actors: list the actors of atespace %s: %w", atespace, err)
		}
		for _, a := range page.GetActors() {
			name := a.GetMetadata().GetName()
			young := now.Sub(a.GetMetadata().GetCreateTime().AsTime()) < sweepAfter
			if strings.HasPrefix(name, actorPrefix) && !young {
				names = append(names, name)
			}
		}
		next := page.GetNextPageToken()
		if next == "" || next == token {
			return names, nil
		}
		token = next
	}
}

// open says whether the actor name has an open actor run. A launch opens it
// before the actor exists, and it stays open until the delete.
func (r *Runner) open(ctx context.Context, name string) (bool, error) {
	run, found, err := r.Store.ActorRun(ctx, name)
	if err != nil {
		return false, fmt.Errorf("sweep actors: read actor run %s: %w", name, err)
	}
	return found && !run.Closed, nil
}
