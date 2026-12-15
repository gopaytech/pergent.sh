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
	const late = 14*time.Minute + time.Second // just past the deadline
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.Aborted, codes.Unknown, codes.Canceled, codes.Internal} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			var logs bytes.Buffer
			e.Log = slog.New(slog.NewTextHandler(&logs, nil))
			answer := e.slowStart()
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Fatal(err)
			}
			answer(status.Error(code, "connection lost"))
			e.work.Wait()
			if len(e.statuses) != 0 || e.busy(p.Name) {
				t.Errorf("statuses = %+v, in flight = %v; want neither", e.statuses, e.busy(p.Name))
			}
			if !strings.Contains(logs.String(), "connection lost") {
				t.Errorf("log = %q", logs.String())
			}

			e.resume = func(context.Context) error { return status.Error(code, "connection lost") }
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
