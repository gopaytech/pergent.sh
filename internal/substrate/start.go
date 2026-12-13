package substrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// ResumeActor answers only after the actor started, and a worker may pull the
// image first, which can take minutes. The engine starts, watches and publishes
// in one loop, so a launch must not wait that long. The caller can't just leave
// either: Substrate stops a resume when its client goes away. So the call runs
// in a goroutine of the Runner, and a launch waits only a short time for it.

const (
	// defaultStartWait is how long a launch waits for the actor to start.
	defaultStartWait = 10 * time.Second
	// startTimeout bounds the whole start, image pull included.
	startTimeout = 5 * time.Minute

	// stepBundle and exitSetup are what an actor reports when it can't set
	// itself up. A start that fails after its launch returned is reported the
	// same way, because the actor can't report it.
	stepBundle = "bundle"
	exitSetup  = 70
)

// start is one actor on its way up.
type start struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when the call ended; err can be read then

	// Guarded by Runner.mu. err is written before done closes.
	err      error
	finished bool
	late     bool // the launch returned before the answer
	stopped  bool // the actor is being deleted: its error means nothing
}

// startActor starts the actor of run and waits a short time for the answer. No
// answer in that time is no error: the actor is starting, and a failure after
// that is stored as its status. When ctx ends first the start is stopped and
// the error of ctx returned.
func (r *Runner) startActor(ctx context.Context, run store.ActorRun) error {
	s := r.beginStart(ctx, run)
	wait := r.startWait
	if wait <= 0 {
		wait = defaultStartWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-s.done:
		return s.err
	case <-ctx.Done():
		r.stopStart(run.Name)
		return fmt.Errorf("start actor %s: %w", run.Name, ctx.Err())
	case <-timer.C:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.finished {
		return s.err // it came with the timer
	}
	s.late = true
	return nil
}

// beginStart starts the actor of run in the background. A start of that name
// that is still on its way is stopped: it is of an actor that is gone.
func (r *Runner) beginStart(ctx context.Context, run store.ActorRun) *start {
	r.stopStart(run.Name)
	// Not the caller's context: the start goes on after the caller left.
	base := context.WithoutCancel(ctx)
	sctx, cancel := context.WithTimeout(base, startTimeout)
	s := &start{cancel: cancel, done: make(chan struct{})}
	r.mu.Lock()
	if r.starts == nil {
		r.starts = map[string]*start{}
	}
	r.starts[run.Name] = s
	r.mu.Unlock()

	r.work.Add(1)
	go func() {
		defer r.work.Done()
		defer cancel()
		err := r.resume(sctx, run)
		r.mu.Lock()
		s.err, s.finished = err, true
		report := err != nil && s.late && !s.stopped
		if !report {
			r.forget(run.Name, s)
		}
		r.mu.Unlock()
		close(s.done)
		if report {
			// In flight until the failure is stored, so nobody sees an actor
			// that is neither starting nor failed.
			r.storeStartFailure(base, run, err)
			r.mu.Lock()
			r.forget(run.Name, s)
			r.mu.Unlock()
		}
	}()
	return s
}

// resume calls ResumeActor. A panic becomes an error: it runs in a goroutine,
// where a panic would stop the process.
func (r *Runner) resume(ctx context.Context, run store.ActorRun) (err error) {
	defer func() {
		if p := recover(); p != nil {
			r.log().Error("substrate: starting an actor panicked", "actor", run.Name, "panic", fmt.Sprint(p))
			err = fmt.Errorf("start actor %s: pergent.sh failed while it started the actor", run.Name)
		}
	}()
	err = r.call(ctx, run.Address, startTimeout, func(ctx context.Context, api API) error {
		_, err := api.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: &ateapi.ObjectRef{Atespace: run.Atespace, Name: run.Name}})
		return err
	})
	switch status.Code(err) {
	case codes.OK:
		return nil
	case codes.ResourceExhausted:
		return fmt.Errorf("start actor %s: %w: %w", run.Name, kube.ErrNoCapacity, err)
	}
	return fmt.Errorf("start actor %s: %w", run.Name, err)
}

// storeStartFailure stores why the actor of run did not start, as its status.
// An actor run that is closed or opened again needs no status. When it can't be
// stored, the run's deadline ends it.
func (r *Runner) storeStartFailure(ctx context.Context, run store.ActorRun, failure error) {
	defer func() {
		if p := recover(); p != nil {
			r.log().Error("substrate: storing a failed start panicked", "actor", run.Name, "panic", fmt.Sprint(p))
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err := r.Store.PutActorStatus(ctx, run.Name, run.TokenHash, store.ActorStatus{
		Step: stepBundle, ExitCode: exitSetup, LogTail: failure.Error(), UpdatedAt: r.now(),
	})
	if err != nil && !errors.Is(err, store.ErrActorClosed) {
		r.log().Error("substrate: an actor did not start, and that couldn't be stored; its deadline ends the run",
			"actor", run.Name, "start_error", failure.Error(), "error", err.Error())
	}
}

// stopStart stops the start of name, if there is one on its way. Substrate
// refuses to delete an actor while it is starting it.
func (r *Runner) stopStart(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.starts[name]; s != nil {
		s.stopped = true
		s.cancel()
		delete(r.starts, name)
	}
}

// forget takes s out of the starts on their way, unless another one took its
// place. The caller holds r.mu.
func (r *Runner) forget(name string, s *start) {
	if r.starts[name] == s {
		delete(r.starts, name)
	}
}

// startInFlight says whether this process is starting the actor name now. An
// actor that is not running and not in flight lost its start, as after a
// restart of pergent.sh.
func (r *Runner) startInFlight(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts[name] != nil
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
