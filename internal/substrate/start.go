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
	"github.com/gopaytech/pergent.sh/internal/lease"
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

	// stepBundle is the step an actor reports when it can't set itself up. A
	// start that fails after its launch returned is reported the same way,
	// because the actor can't report it.
	stepBundle = "bundle"
	// exitNotStarted is the exit code of such a start. No process can end with
	// it and the status endpoint refuses it, so only pergent.sh stores it. The
	// log tail is the text of Substrate then, for admins only (Logs).
	exitNotStarted = 1001
)

// start is one actor on its way up.
type start struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{} // closed when the call ended; err can be read then
	gone   chan struct{} // closed when its goroutine ends

	// Guarded by Runner.mu. err is written before done closes.
	err      error
	finished bool
	late     bool // nobody waits for the answer: a clear failure is stored
	stopped  bool // the actor is being deleted or the term ends: its error means nothing
}

// startActor starts the actor of run and waits a short time for the answer. No
// answer in that time is no error: the actor is starting, and a clear failure
// after that is stored as its status. When ctx ends first the start is stopped and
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
		r.mu.Lock()
		defer r.mu.Unlock()
		r.stop(s)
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

// beginStart starts the actor of run in the background for a caller that waits
// for the answer. A start of that name that is still on its way is stopped: it
// is of an actor that is gone.
func (r *Runner) beginStart(ctx context.Context, run store.ActorRun) *start {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old := r.starts[run.Name]; old != nil {
		r.stop(old)
	}
	return r.begin(ctx, run, false)
}

// startAgain starts the actor of run in the background, and nobody waits for
// the answer: a clear failure is stored. It does nothing while the actor is busy.
func (r *Runner) startAgain(ctx context.Context, run store.ActorRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.busyLocked(run.Name) {
		r.begin(ctx, run, true)
	}
}

// begin runs the start of run in a goroutine. late says that nobody waits for
// it. The caller holds r.mu, and no start of that name is on its way.
func (r *Runner) begin(ctx context.Context, run store.ActorRun, late bool) *start {
	// Not the caller's context: the start goes on after the caller left.
	base := context.WithoutCancel(ctx)
	sctx, cancel := context.WithTimeout(base, startTimeout)
	s := &start{name: run.Name, cancel: cancel, done: make(chan struct{}), gone: make(chan struct{}), late: late}
	if r.starts == nil {
		r.starts = map[string]*start{}
	}
	r.starts[run.Name] = s
	if r.running == nil {
		r.running = map[*start]bool{}
	}
	r.running[s] = true

	r.work.Add(1)
	go func() {
		defer r.work.Done()
		defer func() {
			r.mu.Lock()
			delete(r.running, s)
			r.mu.Unlock()
			close(s.gone)
		}()
		defer cancel()
		err := r.resume(sctx, run)
		r.mu.Lock()
		s.err, s.finished = err, true
		report := err != nil && s.late && !s.stopped
		if report && unclearStart(err) {
			// The actor may run. Inspect reads its real state, and starts it
			// again if it has to.
			r.log().Warn("substrate: it is not clear whether an actor started; its state will tell", "actor", run.Name, "error", err.Error())
			report = false
		}
		if !report {
			r.forget(s)
		}
		r.mu.Unlock()
		close(s.done)
		if report {
			// In flight until the failure is stored, so nobody sees an actor
			// that is neither starting nor failed.
			r.storeStartFailure(base, run, err)
			r.mu.Lock()
			r.forget(s)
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
	case codes.Unavailable:
		// Substrate says this also when only the worker it picked, or the agent
		// on that worker's node, is down. It answered the calls before this one.
		return fmt.Errorf("start actor %s: %w: %w", run.Name, kube.ErrWorkerDown, err)
	}
	return fmt.Errorf("start actor %s: %w", run.Name, err)
}

// unclearStart says whether err, the error of a start, leaves open if the actor
// runs: the answer was lost or came too late, or Substrate still works on the
// actor, such as for a pergent.sh that stopped a moment ago. Internal is what
// Substrate makes of any plain error, also of one after the process started. An
// error with no gRPC status is clear: no request was sent. The end of the term has
// none either, but it says nothing about the actor: the next leader looks at it.
func unclearStart(err error) bool {
	if errors.Is(err, lease.ErrNotLeader) {
		return true
	}
	s, ok := status.FromError(err)
	if !ok {
		return false
	}
	switch s.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Aborted, codes.Unknown, codes.Internal:
		return true
	}
	return false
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
	_, err := r.Store.PutActorStatus(ctx, run.Name, run.TokenHash, store.ActorStatus{
		Step: stepBundle, ExitCode: exitNotStarted, LogTail: failure.Error(), UpdatedAt: r.now(),
	})
	switch {
	case err == nil:
		r.log().Warn("substrate: an actor did not start", "actor", run.Name, "error", failure.Error())
	case !errors.Is(err, store.ErrActorClosed):
		r.log().Error("substrate: an actor did not start, and that couldn't be stored; its deadline ends the run",
			"actor", run.Name, "start_error", failure.Error(), "error", err.Error())
	}
}

// stopStart stops the start of the actor name, if there is one on its way.
// Substrate refuses to delete an actor while it is starting it.
func (r *Runner) stopStart(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.starts[name]; s != nil {
		r.stop(s)
	}
}

// StopStarts stops every start in the background and returns when their
// goroutines ended. The engine calls it at the end of a term, when nothing
// launches any more. Nothing is stored about a start that was stopped here, so
// the next leader finds what a restart leaves: an actor that may not have
// started, which Inspect looks at. A start that failed before this is stored
// first. A start that begins during the call is not waited for, and the Runner
// can start actors again after it.
func (r *Runner) StopStarts() {
	r.mu.Lock()
	var left []*start
	for s := range r.running {
		r.stop(s)
		left = append(left, s)
	}
	r.mu.Unlock()
	// Not work.Wait: a WaitGroup allows no Add from zero during a Wait.
	for _, s := range left {
		<-s.gone
	}
}

// stop stops s, and no other start of its name. The caller holds r.mu.
func (r *Runner) stop(s *start) {
	s.stopped = true
	s.cancel()
	r.forget(s)
}

// forget takes s out of the starts on their way, unless another one took its
// place. The caller holds r.mu.
func (r *Runner) forget(s *start) {
	if r.starts[s.name] == s {
		delete(r.starts, s.name)
	}
}

// busy says whether this process launches, starts or deletes the actor name
// now.
func (r *Runner) busy(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.busyLocked(name)
}

// busyLocked is busy for a caller that holds r.mu.
func (r *Runner) busyLocked(name string) bool {
	return r.launches[name] > 0 || r.deletes[name] > 0 || r.starts[name] != nil
}

// launching marks a launch of name as under way until done is called. A scan is
// launched in another goroutine than the one that watches and sweeps, and those
// must leave a half launched actor alone. ok is false while a Delete of that
// name runs: it would remove what the launch makes.
func (r *Runner) launching(name string) (done func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deletes[name] > 0 {
		return nil, false
	}
	return r.count(&r.launches, name), true
}

// deleting marks a Delete of name as under way until done is called. launching
// says that a launch of that name is under way too. No new one can begin.
func (r *Runner) deleting(name string) (launching bool, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.launches[name] > 0, r.count(&r.deletes, name)
}

// claim marks a Delete of name as under way, unless the name is busy. ok is
// false then.
func (r *Runner) claim(name string) (done func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.busyLocked(name) {
		return nil, false
	}
	return r.count(&r.deletes, name), true
}

// count adds one to name in m until the returned function is called. The caller
// holds r.mu.
func (r *Runner) count(m *map[string]int, name string) func() {
	if *m == nil {
		*m = map[string]int{}
	}
	(*m)[name]++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if (*m)[name]--; (*m)[name] == 0 {
			delete(*m, name)
		}
	}
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
