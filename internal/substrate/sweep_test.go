package substrate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

func (e *launchEnv) ListActors(ctx context.Context, in *ateapi.ListActorsRequest, _ ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	if in.Atespace == "" {
		return nil, errors.New("this lists every atespace")
	}
	if err := e.call(ctx, "ListActors"+in.Options.GetPageToken()); err != nil {
		return nil, err
	}
	rest, page := e.actors, &ateapi.ListActorsResponse{}
	if token := in.Options.GetPageToken(); token != "" {
		i := slices.IndexFunc(rest, func(a *ateapi.Actor) bool { return " from "+a.Metadata.Name == token })
		rest = rest[i:]
	}
	if e.pageSize > 0 && len(rest) > e.pageSize {
		page.NextPageToken = " from " + rest[e.pageSize].Metadata.Name
		rest = rest[:e.pageSize]
	}
	page.Actors = rest
	return page, nil
}

func (e *launchEnv) ActorOwner(_ context.Context, name string) (store.ActorOwner, error) {
	if e.owner != nil {
		e.owner()
	}
	return e.owners[name], e.step("ActorOwner " + name)
}

func (e *launchEnv) OpenActorsOlderThan(_ context.Context, before time.Time) ([]string, error) {
	var names []string
	for n, a := range e.rows {
		at, ok := e.opened[n]
		if !ok {
			at = runTime
		}
		if !a.Closed && at.Before(before) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names, e.step("OpenActorsOlderThan")
}

func (e *launchEnv) deletedNames() []string {
	var names []string
	for _, a := range e.deleted {
		names = append(names, a.Name)
	}
	slices.Sort(names)
	return names
}

// launchAll launches n reviews and returns their names.
func launchAll(t *testing.T, e *launchEnv, n int) []string {
	t.Helper()
	var names []string
	for i := range n {
		p := reviewParams()
		p.Name = "pergent-review-" + string(rune('a'+i))
		if err := e.Launch(t.Context(), p, runSecrets); err != nil {
			t.Fatal(err)
		}
		names = append(names, p.Name)
	}
	e.log = nil
	return names
}

func TestSweepDeletesOrphans(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	n := launchAll(t, e, 4)
	now := runTime.Add(17 * time.Minute) // before the limit of deadline and 5 minutes
	finished, live, young, closed := n[0], n[1], n[2], n[3]
	e.owners = map[string]store.ActorOwner{
		finished: {Recorded: true}, live: {Recorded: true, Running: true},
	}
	e.opened = map[string]time.Time{young: now.Add(-13 * time.Minute)}
	if err := e.Delete(t.Context(), closed); err != nil {
		t.Fatal(err)
	}
	e.deleted, e.uids, e.log = nil, nil, nil
	for _, name := range append(slices.Clone(n), "pergent-x", "other-x", "pergent") {
		e.actors = append(e.actors, actorIn(name, stateRunning, 3))
	}
	fresh := actorIn("pergent-fresh", stateSuspended, 1)
	fresh.Metadata.CreateTime.Seconds = now.Unix()
	e.actors = append(e.actors, fresh)

	for i, a := range e.actors {
		a.Metadata.Uid = "uid-" + a.Metadata.Name
		e.actors[i] = a
	}

	if err := e.Sweep(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	// Only the listed actors are deleted by UID, so never a newer one.
	if got, want := e.uids, []string{"uid-" + closed, "uid-pergent-x"}; !slices.Equal(got, want) {
		t.Errorf("deleted the UIDs %q, want %q", got, want)
	}
	// The run ended and no exit is stored: the next sweep takes it.
	if err := e.Sweep(t.Context(), now.Add(time.Minute-1)); err != nil || slices.Contains(e.deletedNames(), finished) {
		t.Errorf("deleted %v too early, %v", e.deletedNames(), err)
	}
	if err := e.Sweep(t.Context(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, want := e.deletedNames(), []string{finished, closed, "pergent-x"}; !slices.Equal(got, want) {
		t.Errorf("deleted %v, want %v", got, want)
	}
	if got, want := e.objects(t), []string{live + "-inputs", live + "-secrets", young + "-inputs", young + "-secrets"}; !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
	if !e.rows[finished].Closed || e.rows[live].Closed || e.rows[young].Closed {
		t.Errorf("actor runs = %+v", e.rows)
	}
	if len(e.noDeadline) != 0 {
		t.Errorf("calls with no deadline: %v", e.noDeadline)
	}
}

func TestSweepPages(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	names := []string{"pergent-a", "pergent-b", "pergent-c", "pergent-d", "pergent-e"}
	for _, n := range names {
		e.actors = append(e.actors, actorIn(n, stateRunning, 3))
	}
	e.pageSize = 2
	all := e.actors
	now := runTime.Add(time.Hour)
	if err := e.Sweep(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if got := e.deletedNames(); !slices.Equal(got, names) {
		t.Errorf("deleted %v, want all", got)
	}
	// A page that can't be read: what was read before it is still swept.
	e.deleted, e.actors = nil, all
	e.fail["ListActors from pergent-c"] = errors.New("boom")
	if err := e.Sweep(t.Context(), now); err == nil {
		t.Error("no error")
	}
	if got := e.deletedNames(); !slices.Equal(got, names[:2]) {
		t.Errorf("deleted %v, want %v", got, names[:2])
	}
}

// One item that fails does not stop the others.
func TestSweepGoesOn(t *testing.T) {
	t.Parallel()
	now := runTime.Add(17 * time.Minute) // before the limit of deadline and 5 minutes
	for _, step := range []string{"ActorOwner pergent-review-a", "delete secrets pergent-review-a-secrets",
		"OpenActorsOlderThan", "ListActors", "settings"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e, boom := newLaunchEnv(t), errors.New("boom")
			n := launchAll(t, e, 2)
			e.actors = []*ateapi.Actor{actorIn("pergent-x", stateRunning, 3)}
			e.fail[step] = boom
			if err := e.Sweep(t.Context(), now); !errors.Is(err, boom) {
				t.Errorf("err = %v", err)
			}
			got := e.deletedNames()
			if step != "ListActors" && step != "settings" && !slices.Contains(got, "pergent-x") {
				t.Errorf("deleted %v, not the stray actor", got)
			}
			if step != "OpenActorsOlderThan" && (!slices.Contains(got, n[1]) || !e.rows[n[1]].Closed) {
				t.Errorf("deleted %v, not %s", got, n[1])
			}
		})
	}
}

// A launch under way is left alone, whatever the store says about its run.
func TestSweepDuringStart(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	answer := e.slowStart()
	now := runTime.Add(20 * time.Minute)
	e.actors = []*ateapi.Actor{actorIn(p.Name, stateResuming, 2)}
	swept := false
	e.Clients = func(context.Context, string) (API, error) {
		if !swept && e.calls("CreateActor") == 1 { // the actor is there, its start not yet
			swept = true
			if err := e.Sweep(context.Background(), now); err != nil {
				t.Error(err)
			}
		}
		return e, nil
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	if err := e.Sweep(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if !swept || len(e.deleted) != 0 || len(e.objects(t)) == 0 {
		t.Errorf("swept = %v, deleted %v", swept, e.deleted)
	}
	answer(nil)
	e.work.Wait()
	if err := e.Sweep(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if len(e.deleted) != 1 {
		t.Errorf("deleted %v after the start, want the actor", e.deleted)
	}
}

// pergent.sh stopped between the actor run and the rest, so no run has the
// name. The row is old enough only after 15 minutes.
func TestSweepRowWithNoRun(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.rows["pergent-x"] = store.ActorRun{Name: "pergent-x", Address: "a.svc:443", Atespace: "pergent", TokenHash: []byte("x")}
	e.fail["DeleteActor"] = status.Error(codes.NotFound, "no such actor")
	for _, c := range []struct {
		after  time.Duration
		closed bool
	}{{15 * time.Minute, false}, {15*time.Minute + time.Second, true}} {
		if err := e.Sweep(t.Context(), runTime.Add(c.after)); err != nil {
			t.Fatal(err)
		}
		if got := e.rows["pergent-x"].Closed; got != c.closed {
			t.Errorf("after %s: closed = %v, want %v", c.after, got, c.closed)
		}
	}
}

// Rows whose delete gets no answer use up the time of their step. They must not
// keep the sweep from the others for ever.
func TestSweepHangingRows(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	n := launchAll(t, e, 4)
	e.hang = n[:3] // one is enough to use up the time
	e.actors = []*ateapi.Actor{actorIn("pergent-x", stateRunning, 3)}
	e.sweepTime = 300 * time.Millisecond
	for i := range 4 {
		_ = e.Sweep(t.Context(), runTime.Add(time.Hour+time.Duration(i)*time.Minute))
		if i == 0 && !slices.Contains(e.deletedNames(), "pergent-x") {
			t.Errorf("the first sweep did not reach the stray actor: %v", e.deletedNames())
		}
	}
	if !e.rows[n[3]].Closed {
		t.Errorf("the last row was never reached: %v", e.deletedNames())
	}
	for _, name := range n[:3] {
		if !slices.Contains(e.deletedNames(), name) {
			t.Errorf("%s was never tried: %v", name, e.deletedNames())
		}
	}
}

// ABORTED for an actor asked for by its UID can mean that a newer one has the
// name, and that does not pass. The next sweep lists the actors again.
func TestSweepNewerActor(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	a := actorIn("pergent-x", stateRunning, 3)
	a.Metadata.Uid = "uid-old"
	e.actors = []*ateapi.Actor{a}
	e.fail["DeleteActor"] = status.Error(codes.Aborted, "the uid does not match")
	if err := e.Sweep(t.Context(), runTime.Add(time.Hour)); err == nil {
		t.Error("the sweep did not report it")
	}
	if got := e.calls("DeleteActor"); got != 1 {
		t.Errorf("%d DeleteActor calls, want 1", got)
	}
}

// What the sweep decided on must still be true when it deletes: no launch of
// the name can begin in between.
func TestSweepHoldsTheName(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.rows[p.Name] = store.ActorRun{Name: p.Name, Atespace: "pergent", TokenHash: []byte("old")}
	asked := false
	e.owner = func() {
		asked = true
		_ = e.CloseActor(context.Background(), p.Name, runTime)
		if err := e.Launch(context.Background(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) {
			t.Errorf("err = %v", err)
		}
	}
	if err := e.Sweep(t.Context(), runTime.Add(time.Hour)); err != nil || !asked {
		t.Errorf("err = %v, asked = %v", err, asked)
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch after the sweep: %v", err)
	}
}

// An install that never used Substrate must not call it.
func TestSweepNotUsed(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.settings = store.SubstrateSettings{Atespace: " "}
	e.actors = []*ateapi.Actor{actorIn("pergent-x", stateRunning, 3)}
	if err := e.Sweep(t.Context(), runTime); err != nil {
		t.Fatal(err)
	}
	if len(e.addresses) != 0 {
		t.Errorf("Substrate was called at %v", e.addresses)
	}
}

// A sweep runs in the loop that also watches every run: it ends in time, and
// what is left is for the next one.
func TestSweepStops(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	launchAll(t, e, 3)
	ctx, cancel := context.WithCancel(t.Context())
	e.remove = func(context.Context) error { cancel(); return status.Error(codes.Unavailable, "down") }
	if err := e.Sweep(ctx, runTime.Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if len(e.deleted) != 1 || e.calls("ListActors") != 0 {
		t.Errorf("deleted %v after the end", e.deleted)
	}
}

// The engine keeps the log of a run a little after its end, and needs the run's
// credentials to hide them in it.
func TestSweepLeavesTimeForTheLog(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	n := launchAll(t, e, 1)[0]
	e.report(n, "exit", 0, "done") // at runTime + 1 minute
	e.opened = map[string]time.Time{n: runTime.Add(-time.Hour)}
	if err := e.Sweep(t.Context(), runTime.Add(6*time.Minute)); err != nil || len(e.deleted) != 0 {
		t.Errorf("deleted %v, %v; want nothing yet", e.deleted, err)
	}
	if err := e.Sweep(t.Context(), runTime.Add(6*time.Minute+time.Second)); err != nil || len(e.deleted) != 1 {
		t.Errorf("deleted %v, %v; want the actor", e.deleted, err)
	}
}

// An agent with a shell can report any step again and again. That must not keep
// its actor, its worker and its credentials.
func TestSweepRepeatedStatus(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		owner store.ActorOwner
		gone  time.Duration // when the sweep takes it, after runTime
	}{
		// 5 minutes after the first exit, at the first sweep that looks at it.
		"its run is over": {store.ActorOwner{Recorded: true}, 16 * time.Minute},
		// 5 minutes after the deadline of 100 minutes.
		"its run still counts as running": {store.ActorOwner{Recorded: true, Running: true}, 106 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), scanParams()
			if err := e.LaunchSecurity(t.Context(), p, "llm-key-value", "result-token-value"); err != nil {
				t.Fatal(err)
			}
			e.owners = map[string]store.ActorOwner{p.Name: c.owner}
			e.actors = []*ateapi.Actor{actorIn(p.Name, stateRunning, 3)}
			for after := time.Minute; after <= 3*time.Hour; after += time.Minute {
				now := runTime.Add(after)
				if _, err := e.PutActorStatus(t.Context(), p.Name, e.rows[p.Name].TokenHash, store.ActorStatus{Step: "exit", UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if err := e.Sweep(t.Context(), now); err != nil {
					t.Fatal(err)
				}
				if len(e.deleted) == 0 {
					continue
				}
				if after != c.gone || !e.rows[p.Name].Closed || len(e.objects(t)) != 0 {
					t.Errorf("deleted after %s, want %s; left %v", after, c.gone, e.objects(t))
				}
				return
			}
			t.Error("the actor was never deleted")
		})
	}
}

// Past its deadline an actor goes whatever its statuses say, also with none.
func TestSweepPastDeadline(t *testing.T) {
	t.Parallel()
	// A deadline that is missing or can't be read has passed, also for a run
	// that still runs.
	for name, change := range map[string]func(map[string]string){
		"no deadline":  func(a map[string]string) { delete(a, annotationDeadline) },
		"bad deadline": func(a map[string]string) { a[annotationDeadline] = "tomorrow" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			n := launchAll(t, e, 1)[0]
			e.owners = map[string]store.ActorOwner{n: {Recorded: true, Running: true}}
			sec := e.secret(t, kube.SecretName(n))
			change(sec.Annotations)
			if _, err := e.kube.CoreV1().Secrets(jobsNamespace).Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := e.Sweep(t.Context(), runTime.Add(sweepAfter-time.Second)); err != nil || len(e.deleted) != 0 {
				t.Errorf("deleted %v, %v; want nothing yet", e.deleted, err)
			}
			if err := e.Sweep(t.Context(), runTime.Add(sweepAfter+time.Second)); err != nil || len(e.deleted) != 1 || !e.rows[n].Closed {
				t.Errorf("deleted %v, %v; want the actor", e.deleted, err)
			}
		})
	}
	for _, step := range []string{"", "bundle", "checkout", "exit"} {
		t.Run("status "+step, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			n := launchAll(t, e, 1)[0]
			e.owners = map[string]store.ActorOwner{n: {Recorded: true, Running: true}}
			limit := runTime.Add(23 * time.Minute) // the 18-minute deadline and 5
			if step != "" {
				if _, err := e.PutActorStatus(t.Context(), n, nil, store.ActorStatus{Step: step, UpdatedAt: limit}); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Sweep(t.Context(), limit); err != nil || len(e.deleted) != 0 {
				t.Errorf("deleted %v, %v; want nothing yet", e.deleted, err)
			}
			if err := e.Sweep(t.Context(), limit.Add(time.Second)); err != nil || len(e.deleted) != 1 || !e.rows[n].Closed {
				t.Errorf("deleted %v, %v; want the actor", e.deleted, err)
			}
		})
	}
}

// Another leader may have run an actor of the same name since this process
// led. What it remembers from then must not take away the time the actor has to
// exit, or the time an address has to answer.
func TestForgetLastTerm(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	n := launchAll(t, e, 1)[0]
	e.owners = map[string]store.ActorOwner{n: {Recorded: true}}
	e.opened = map[string]time.Time{n: runTime.Add(-time.Hour)}
	if err := e.Sweep(t.Context(), runTime); err != nil || len(e.deleted) != 0 {
		t.Fatalf("the first sweep deleted %v, %v; want it to wait", e.deleted, err)
	}
	e.silent = map[string]silence{store.DefaultSubstrateAddress: {until: runTime.Add(silentFor), err: context.DeadlineExceeded}}

	e.ForgetLastTerm()

	later := runTime.Add(2 * sweepExitTime)
	if err := e.Sweep(t.Context(), later); err != nil || len(e.deleted) != 0 {
		t.Errorf("the first sweep of the next term deleted %v, %v; want it to wait again", e.deleted, err)
	}
	if err := e.Sweep(t.Context(), later.Add(sweepExitTime)); err != nil || len(e.deleted) != 1 {
		t.Errorf("then deleted %v, %v; want the actor", e.deleted, err)
	}
	e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
	if _, err := e.Runner.actor(t.Context(), store.ActorRun{Name: n, Address: store.DefaultSubstrateAddress, Atespace: "pergent"}); err != nil {
		t.Errorf("the address is still not asked: %v", err)
	}
}
