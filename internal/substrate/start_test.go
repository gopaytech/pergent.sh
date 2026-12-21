package substrate

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// slowStart makes ResumeActor answer only when the returned function is called,
// and a launch wait no time for it.
func (e *launchEnv) slowStart() (answer func(error)) {
	ch := make(chan error, 1)
	e.startWait = time.Nanosecond
	e.resume = func(ctx context.Context) error {
		select {
		case err := <-ch:
			return err
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		}
	}
	return func(err error) { ch <- err }
}

// A launch doesn't wait for a slow start, and the caller may leave.
func TestLaunchSlowStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer error
		want   string // the log tail stored; "" stores nothing
	}{
		"starts":       {nil, ""},
		"fails":        {status.Error(codes.FailedPrecondition, "the actor crashed"), "start actor NAME: rpc error: code = FailedPrecondition desc = the actor crashed"},
		"no room late": {status.Error(codes.ResourceExhausted, "no room"), "start actor NAME: no free worker: rpc error: code = ResourceExhausted desc = no room"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			var logs bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&logs, nil))
			answer := e.slowStart()
			ctx, cancel := context.WithCancel(t.Context())
			if err := e.Launch(ctx, p, runSecrets); err != nil {
				t.Fatal(err)
			}
			cancel()
			if !e.busy(p.Name) || e.busy("other") {
				t.Error("the start is not in flight")
			}
			answer(c.answer)
			e.work.Wait()
			if e.busy(p.Name) {
				t.Error("the start is still in flight")
			}
			if len(e.deleted) != 0 || len(e.objects(t)) == 0 || e.rows[p.Name].Closed {
				t.Error("the run was cleaned up; the engine does that")
			}
			if c.want == "" {
				if len(e.statuses) != 0 {
					t.Errorf("statuses = %+v, want none", e.statuses)
				}
				return
			}
			if len(e.statuses) != 1 {
				t.Fatalf("statuses = %+v, want one", e.statuses)
			}
			st := e.statuses[0]
			if st.name != p.Name || !bytes.Equal(st.tokenHash, e.rows[p.Name].TokenHash) || st.ActorStatus != (store.ActorStatus{
				Step: "bundle", ExitCode: exitNotStarted, LogTail: strings.ReplaceAll(c.want, "NAME", p.Name), UpdatedAt: runTime}) {
				t.Errorf("status = %+v", st)
			}
			// A scan shows no detail, so the log has the text too.
			if !strings.Contains(logs.String(), "did not start") || !strings.Contains(logs.String(), status.Convert(c.answer).Message()) {
				t.Errorf("log = %q", logs.String())
			}
		})
	}
}

// An answer that doesn't say whether the actor started is not a failure: the
// actor may run. It is logged, and Inspect reads the actor's own state. Nothing
// hangs on it: each state ends the run, starts the actor again or runs until
// the deadline.
func TestLaunchUnclearStart(t *testing.T) {
	t.Parallel()
	const late = 18*time.Minute + time.Second // just past the deadline
	// The end of the term has no gRPC status when it stops a call before it is
	// sent.
	answers := map[string]error{"the term ended": lease.ErrNotLeader}
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.Aborted, codes.Unknown, codes.Canceled, codes.Internal} {
		answers[code.String()] = status.Error(code, "connection lost")
	}
	for name, unclear := range answers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			var logs bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&logs, nil))
			answer := e.slowStart()
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Fatal(err)
			}
			answer(unclear)
			e.work.Wait()
			if len(e.statuses) != 0 || e.busy(p.Name) {
				t.Errorf("statuses = %+v, in flight = %v; want neither", e.statuses, e.busy(p.Name))
			}
			if !strings.Contains(logs.String(), "it is not clear whether an actor started") || !strings.Contains(logs.String(), status.Convert(unclear).Message()) {
				t.Errorf("log = %q", logs.String())
			}

			e.resume = func(context.Context) error { return unclear }
			for state, again := range map[ateapi.ActorState]int{stateRunning: 0, stateResuming: 1, stateSuspended: 1} {
				e.log, e.actors = nil, []*ateapi.Actor{actorIn(p.Name, state, 1)}
				obs, err := e.Inspect(t.Context(), p.Name, runTime)
				e.work.Wait()
				if err != nil || !obs.Exists || obs.Finished || e.calls("ResumeActor") != again {
					t.Errorf("%v: got %+v, %v after %d starts; want it to go on after %d", state, obs, err, e.calls("ResumeActor"), again)
				}
				obs, err = e.Inspect(t.Context(), p.Name, runTime.Add(late))
				e.work.Wait()
				if err != nil || !obs.Finished || !obs.Failure.Deadline {
					t.Errorf("%v past the deadline: got %+v, %v", state, obs, err)
				}
			}
		})
	}
}

// What can't be stored is logged, unless the run is gone.
func TestLaunchSlowStartNotStored(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err    error
		logged bool
	}{"closed": {store.ErrActorClosed, false}, "db down": {errors.New("db is down"), true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			var logs bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&logs, nil))
			e.fail["PutActorStatus"] = c.err
			answer := e.slowStart()
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Fatal(err)
			}
			answer(errors.New("boom"))
			e.work.Wait()
			if got := strings.Contains(logs.String(), "db is down") && strings.Contains(logs.String(), "boom"); got != c.logged {
				t.Errorf("log = %q", logs.String())
			}
			if e.busy(p.Name) {
				t.Error("the start is still in flight")
			}
		})
	}
}

// When the caller's context ends during the wait, the start is stopped and the
// launch cleaned up.
func TestLaunchContextEnds(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	ctx, cancel := context.WithCancel(t.Context())
	e.startWait = time.Hour
	e.resume = func(sctx context.Context) error {
		cancel()
		<-sctx.Done() // only the cleanup ends it
		return sctx.Err()
	}
	if err := e.Launch(ctx, p, runSecrets); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	e.work.Wait()
	if got := e.objects(t); len(got) != 0 || len(e.deleted) != 1 || !e.rows[p.Name].Closed {
		t.Errorf("left behind: %v, deleted actors %v", got, e.deleted)
	}
	if len(e.statuses) != 0 || e.busy(p.Name) {
		t.Errorf("statuses = %+v, in flight = %v", e.statuses, e.busy(p.Name))
	}
}

// Substrate refuses to delete an actor it is starting. Delete stops the start
// and tries until Substrate let go of the actor.
func TestDeleteWhileStarting(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.slowStart()
	e.deleteRetry = time.Nanosecond
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	tries := 0
	e.remove = func(context.Context) error {
		if tries++; tries < 3 {
			return status.Error(codes.Aborted, "another operation is in progress for this actor")
		}
		return nil
	}
	if err := e.Delete(t.Context(), p.Name); err != nil {
		t.Fatal(err)
	}
	e.work.Wait() // the start ended: nothing else answers it
	if tries != 3 || !e.rows[p.Name].Closed || len(e.objects(t)) != 0 {
		t.Errorf("%d tries, closed = %v, left %v", tries, e.rows[p.Name].Closed, e.objects(t))
	}
	if len(e.statuses) != 0 {
		t.Errorf("a stopped start stored %+v", e.statuses)
	}
}

// A panic in the goroutine becomes an ordinary failure.
func TestLaunchStartPanics(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"in time": false, "late": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			var logs bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&logs, nil))
			release := make(chan struct{})
			e.resume = func(context.Context) error { <-release; panic("boom") }
			if late {
				e.startWait = time.Nanosecond
			} else {
				close(release)
			}
			err := e.Launch(t.Context(), p, runSecrets)
			if late {
				close(release)
			}
			e.work.Wait()
			if (err == nil) != late || errors.Is(err, kube.ErrNoCapacity) {
				t.Errorf("err = %v", err)
			}
			if got := len(e.statuses); (got == 1) != late {
				t.Errorf("%d statuses", got)
			}
			if !strings.Contains(logs.String(), "boom") {
				t.Errorf("log = %q", logs.String())
			}
		})
	}
}

// waitFor waits until ch is closed, or fails the test.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("no %s in 30 seconds", what)
	}
}

// stopStarts calls StopStarts and returns a channel that closes when it came
// back.
func (e *launchEnv) stopStarts() <-chan struct{} {
	back := make(chan struct{})
	go func() {
		defer close(back)
		e.StopStarts()
	}()
	return back
}

// At the end of a term a start under way is stopped, and StopStarts comes back
// only after its goroutine. Nothing says that the review failed: the actor run
// is open and has no status, as after a restart, so the next leader starts the
// actor again. The same Runner can do that.
func TestStopStartsWaits(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.startWait = time.Nanosecond
	began, stopped, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ended := false // written by the start and read after StopStarts: -race checks the wait
	e.resume = func(ctx context.Context) error {
		close(began)
		<-ctx.Done()
		close(stopped)
		<-release // Substrate takes its time to answer
		ended = true
		return status.FromContextError(ctx.Err()).Err()
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	waitFor(t, began, "start")

	back := e.stopStarts()
	waitFor(t, stopped, "stop of the start")
	select {
	case <-back:
		t.Error("StopStarts came back before the start ended")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, back, "return of StopStarts")

	if !ended || e.busy(p.Name) {
		t.Errorf("ended = %v, in flight = %v; want the start gone", ended, e.busy(p.Name))
	}
	if len(e.statuses) != 0 || e.rows[p.Name].Closed || len(e.deleted) != 0 || len(e.objects(t)) == 0 {
		t.Errorf("statuses %+v, closed %v, deleted %v, objects %v; want the run as a restart leaves it",
			e.statuses, e.rows[p.Name].Closed, e.deleted, e.objects(t))
	}

	e.StopStarts() // nothing is on its way

	e.resume = nil
	e.actors = []*ateapi.Actor{actorIn(p.Name, stateResuming, 2)}
	if obs, err := e.Inspect(t.Context(), p.Name, runTime); err != nil || obs != (kube.Observation{Exists: true}) {
		t.Errorf("the next term sees %+v, %v; want a run that goes on", obs, err)
	}
	e.work.Wait()
	if got := e.calls("ResumeActor"); got != 2 {
		t.Errorf("%d starts, want a second one in the next term", got)
	}
}

// A start that a delete stopped a moment ago is not in the list of starts any
// more, but its goroutine may still run.
func TestStopStartsWaitsForAStoppedStart(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.startWait = time.Nanosecond
	began, release := make(chan struct{}), make(chan struct{})
	ended := false
	e.resume = func(context.Context) error {
		close(began)
		<-release
		ended = true
		return status.Error(codes.Canceled, "stopped")
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	waitFor(t, began, "start")
	if err := e.Delete(t.Context(), p.Name); err != nil {
		t.Fatal(err)
	}
	if e.busy(p.Name) {
		t.Fatal("the start is still in the list, so the test proves nothing")
	}

	back := e.stopStarts()
	select {
	case <-back:
		t.Error("StopStarts came back before the start ended")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, back, "return of StopStarts")
	if !ended {
		t.Error("the start still runs")
	}
}

// A start that failed by itself is stored before StopStarts comes back: that
// failure is real, and the next leader must see it.
func TestStopStartsLetsAFailureBeStored(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	storing, release := make(chan struct{}), make(chan struct{})
	e.Store = &slowStatus{launchEnv: e, storing: storing, release: release}
	answer := e.slowStart()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	answer(status.Error(codes.FailedPrecondition, "the actor crashed"))
	waitFor(t, storing, "write of the failure")

	back := e.stopStarts()
	select {
	case <-back:
		t.Error("StopStarts came back before the failure was stored")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, back, "return of StopStarts")
	if len(e.statuses) != 1 || e.statuses[0].ExitCode != exitNotStarted {
		t.Errorf("statuses = %+v, want the failure", e.statuses)
	}
}

// slowStatus is a store whose PutActorStatus waits for release.
type slowStatus struct {
	*launchEnv
	storing, release chan struct{}
}

func (s *slowStatus) PutActorStatus(ctx context.Context, name string, tokenHash []byte, st store.ActorStatus) (store.ActorStatus, error) {
	close(s.storing)
	<-s.release
	return s.launchEnv.PutActorStatus(ctx, name, tokenHash, st)
}

// A start may begin while StopStarts waits for others. Such a pair is not a
// data race and no panic, which a WaitGroup would not promise.
func TestStopStartsDuringOtherStarts(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			e.startAgain(t.Context(), store.ActorRun{Name: "x", Atespace: "pergent"})
		}
	}()
	for range 200 {
		e.StopStarts()
	}
	waitFor(t, done, "end of the other starts")
	e.StopStarts()
	e.Runner.mu.Lock()
	defer e.Runner.mu.Unlock()
	if len(e.starts) != 0 || len(e.running) != 0 {
		t.Errorf("left: %d starts, %d goroutines", len(e.starts), len(e.running))
	}
}
