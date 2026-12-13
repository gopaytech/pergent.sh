package substrate

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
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
		"fails":        {status.Error(codes.Internal, "image pull failed"), "start actor NAME: rpc error: code = Internal desc = image pull failed"},
		"no room late": {status.Error(codes.ResourceExhausted, "no room"), "start actor NAME: no free worker: rpc error: code = ResourceExhausted desc = no room"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			answer := e.slowStart()
			ctx, cancel := context.WithCancel(t.Context())
			if err := e.Launch(ctx, p, runSecrets); err != nil {
				t.Fatal(err)
			}
			cancel()
			if !e.startInFlight(p.Name) || e.startInFlight("other") {
				t.Error("the start is not in flight")
			}
			answer(c.answer)
			e.work.Wait()
			if e.startInFlight(p.Name) {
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
				Step: "bundle", ExitCode: 70, LogTail: strings.ReplaceAll(c.want, "NAME", p.Name), UpdatedAt: runTime}) {
				t.Errorf("status = %+v", st)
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
			if e.startInFlight(p.Name) {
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
	if len(e.statuses) != 0 || e.startInFlight(p.Name) {
		t.Errorf("statuses = %+v, in flight = %v", e.statuses, e.startInFlight(p.Name))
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

// The settings changed after a launch whose actor could not be deleted. The
// next launch of the run deletes that actor where it is, before it takes over
// the actor run.
func TestLaunchMovedActor(t *testing.T) {
	t.Parallel()
	p := reviewParams()
	old := store.ActorRun{Name: p.Name, Kind: "review", Address: "old.svc:443", Atespace: "old", TokenHash: []byte("old")}
	with := func(change func(*store.ActorRun)) store.ActorRun { a := old; change(&a); return a }
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		row       store.ActorRun
		deleteErr error
		deleted   bool
	}{
		"moved":            {old, nil, true},
		"atespace only":    {with(func(a *store.ActorRun) { a.Address = store.DefaultSubstrateAddress }), nil, true},
		"can't be deleted": {old, boom, true},
		"closed":           {with(func(a *store.ActorRun) { a.Closed = true }), nil, false},
		"same place": {with(func(a *store.ActorRun) { a.Address, a.Atespace = store.DefaultSubstrateAddress, "pergent" }),
			nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			e.rows[p.Name] = c.row
			e.fail["DeleteActor"] = c.deleteErr
			err := e.Launch(t.Context(), p, runSecrets)
			if !errors.Is(err, c.deleteErr) {
				t.Errorf("err = %v, want %v", err, c.deleteErr)
			}
			if (len(e.deleted) == 1) != c.deleted || c.deleted && (e.deleted[0].Atespace != "old" || e.addresses[0] != c.row.Address) {
				t.Errorf("deleted = %v at %v", e.deleted, e.addresses)
			}
			if c.deleteErr == nil {
				if e.rows[p.Name].Atespace != "pergent" {
					t.Errorf("actor run = %+v", e.rows[p.Name])
				}
				if i, j := slices.Index(e.log, "DeleteActor"), slices.Index(e.log, "OpenActor "+p.Name); i > j {
					t.Errorf("steps = %v", e.log)
				}
				return
			}
			if got := e.rows[p.Name]; got.Closed || got.Atespace != "old" {
				t.Errorf("the trace of the old actor is gone: %+v", got)
			}
			if got := e.objects(t); len(got) != 0 {
				t.Errorf("left behind: %v", got)
			}
		})
	}
}
