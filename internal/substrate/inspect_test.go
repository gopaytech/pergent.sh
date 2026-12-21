package substrate

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const (
	stateResuming   = ateapi.ActorState_ACTOR_STATE_RESUMING
	stateRunning    = ateapi.ActorState_ACTOR_STATE_RUNNING
	stateSuspending = ateapi.ActorState_ACTOR_STATE_SUSPENDING
	stateSuspended  = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	stateCrashed    = ateapi.ActorState_ACTOR_STATE_CRASHED
	stateDeleting   = ateapi.ActorState_ACTOR_STATE_DELETING
	stateReverting  = ateapi.ActorState_ACTOR_STATE_REVERTING
)

func (e *launchEnv) GetActor(ctx context.Context, in *ateapi.GetActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	if at, ok := ctx.Deadline(); ok {
		e.getLimit = time.Until(at)
	}
	if e.asked != nil {
		e.asked()
	}
	if err := e.call(ctx, "GetActor"); err != nil {
		return nil, err
	}
	for _, a := range e.actors {
		if a.Metadata.Name == in.Actor.Name && a.Metadata.Atespace == in.Actor.Atespace {
			return a, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no such actor")
}

func (e *launchEnv) GetActorEgressPolicy(ctx context.Context, in *ateapi.GetActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	if in.Name != "default" {
		return nil, status.Error(codes.InvalidArgument, "must be default")
	}
	if e.noPolicy {
		return nil, status.Error(codes.NotFound, "no policy")
	}
	return &ateapi.EgressPolicy{}, e.call(ctx, "GetActorEgressPolicy")
}

func (e *launchEnv) ActorStatuses(_ context.Context, name string) (map[string]store.ActorStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]store.ActorStatus{}
	for _, st := range e.statuses {
		if st.name == name {
			out[st.Step] = st.ActorStatus
		}
	}
	return out, e.fail["ActorStatuses"]
}

// report stores a status of the actor name, one minute after the launch.
func (e *launchEnv) report(name, step string, code int, tail string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statuses = append(e.statuses, actorStatus{name: name, ActorStatus: store.ActorStatus{
		Step: step, ExitCode: code, LogTail: tail, UpdatedAt: runTime.Add(time.Minute)}})
}

// actorIn is the actor name in state, changed version-1 times since it was
// created.
func actorIn(name string, state ateapi.ActorState, version int64) *ateapi.Actor {
	return &ateapi.Actor{
		Metadata: &ateapi.ResourceMetadata{Atespace: "pergent", Name: name, Version: version,
			CreateTime: timestamppb.New(runTime), UpdateTime: timestamppb.New(runTime.Add(2 * time.Minute))},
		Status: &ateapi.ActorStatus{State: state},
	}
}

func crashedActor(name, message string) *ateapi.Actor {
	a := actorIn(name, stateCrashed, 4)
	a.Status.Crash = &ateapi.ActorCrash{Message: message, CrashTime: timestamppb.New(runTime.Add(3 * time.Minute))}
	return a
}

// launched is an env with a review that was launched and whose start is over.
func launched(t *testing.T) (*launchEnv, string) {
	t.Helper()
	e, p := newLaunchEnv(t), apiReviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	e.log, e.addresses = nil, nil
	return e, p.Name
}

func (e *launchEnv) calls(what string) (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.log {
		if s == what {
			n++
		}
	}
	return n
}

func TestInspect(t *testing.T) {
	t.Parallel()
	const (
		atStatus = time.Minute      // when a status was stored, after runTime
		atCrash  = 3 * time.Minute  // when the actor crashed
		atLimit  = 18 * time.Minute // the deadline: 10m timeout + 6m to deliver + 2m clone
	)
	type env = *launchEnv
	in := func(state ateapi.ActorState) func(env, string) {
		return func(e env, n string) { e.actors = []*ateapi.Actor{actorIn(n, state, 3)} }
	}
	crash := func(message string, steps ...string) func(env, string) {
		return func(e env, n string) {
			e.actors = []*ateapi.Actor{crashedActor(n, message)}
			for _, s := range steps {
				e.report(n, s, 0, "ok")
			}
		}
	}
	finished := func(after time.Duration, checkout int, f kube.Failure) kube.Observation {
		return kube.Observation{Exists: true, Finished: true, FinishedAt: runTime.Add(after), Checkout: checkout, Failure: f}
	}
	running := func(checkout int) kube.Observation { return kube.Observation{Exists: true, Checkout: checkout} }
	const couldNotStart = "the review couldn't start on Substrate"
	for name, c := range map[string]struct {
		set   func(env, string)
		after time.Duration // now, after runTime
		want  kube.Observation
	}{
		"actor not found": {func(env, string) {}, 0, kube.Observation{}},
		"no actor run":    {func(e env, _ string) { clear(e.rows) }, 0, kube.Observation{}},
		"closed": {func(e env, n string) {
			in(stateRunning)(e, n)
			_ = e.CloseActor(context.Background(), n, runTime)
		}, 0, kube.Observation{}},
		"credentials gone": {func(e env, n string) {
			in(stateRunning)(e, n)
			_ = e.kube.CoreV1().Secrets(jobsNamespace).Delete(context.Background(), n+"-secrets", metav1.DeleteOptions{})
		}, 0, kube.Observation{}},

		"status bundle": {func(e env, n string) { in(stateRunning)(e, n); e.report(n, "bundle", 70, "GET bundle: 500") }, 0,
			finished(atStatus, 0, kube.Failure{Step: kube.StepStarting, Reason: couldNotStart, Detail: "GET bundle: 500"})},
		// The start did work: the checkout says so.
		"bundle does not win over checkout": {func(e env, n string) {
			in(stateRunning)(e, n)
			e.report(n, "bundle", 70, "connection lost")
			e.report(n, "checkout", 0, "ok")
		}, 0, running(2)},
		"status checkout failed": {func(e env, n string) { in(stateRunning)(e, n); e.report(n, "checkout", 128, "fatal: no such ref") }, 0,
			finished(atStatus, 0, kube.Failure{Step: kube.StepClone, Reason: "the clone failed (checkout exited with code 128)", Detail: "fatal: no such ref"})},
		"status exit 0": {func(e env, n string) {
			in(stateRunning)(e, n)
			e.report(n, "checkout", 0, "ok")
			e.report(n, "exit", 0, "done")
		}, 0, finished(atStatus, 2, kube.Failure{})},
		"status exit 4": {func(e env, n string) { e.report(n, "checkout", 0, ""); e.report(n, "exit", 4, "POST result: 500") }, 0,
			finished(atStatus, 2, kube.Failure{Step: kube.StepDelivery, Reason: "the review job couldn't deliver its result (exit code 4)", Detail: "POST result: 500"})},
		// Nothing says that code 137 was for memory.
		"status exit 137": {func(e env, n string) { e.report(n, "checkout", 0, ""); e.report(n, "exit", 137, "") }, 0,
			finished(atStatus, 2, kube.Failure{Step: kube.StepReview, Reason: "the review job failed (exit code 137)"})},
		"the store wins over a crash": {func(e env, n string) { crash("gVisor sandbox exited", "checkout", "exit")(e, n) }, 0,
			finished(atStatus, 2, kube.Failure{})},
		"the store wins over the deadline": {func(e env, n string) { e.report(n, "exit", 0, "") }, time.Hour, finished(atStatus, 0, kube.Failure{})},
		"the store wins over a close": {func(e env, n string) {
			e.report(n, "bundle", 70, "")
			_ = e.CloseActor(context.Background(), n, runTime)
		}, 0, finished(atStatus, 0, kube.Failure{Step: kube.StepStarting, Reason: couldNotStart})},
		// The answer of a late start was lost, but the actor did run.
		"exit wins over bundle": {func(e env, n string) { e.report(n, "bundle", 70, "lost"); e.report(n, "exit", 0, "") }, 0,
			finished(atStatus, 0, kube.Failure{})},

		"crashed in the clone": {crash("worker pod went away while hosting the actor"), 0,
			finished(atCrash, 0, kube.Failure{Step: kube.StepClone, Reason: "the actor crashed", Detail: "worker pod went away while hosting the actor"})},
		"crashed in the review": {crash("gVisor sandbox exited", "checkout"), 0,
			finished(atCrash, 2, kube.Failure{Step: kube.StepReview, Reason: "the actor crashed", Detail: "gVisor sandbox exited"})},
		"crashed with no message": {crash("", "checkout"), 0,
			finished(atCrash, 2, kube.Failure{Step: kube.StepReview, Reason: "the actor crashed"})},
		"crashed at the start": {crash("resume failed: atelet Run: pull of registry.example.com failed"), 0,
			finished(atCrash, 0, kube.Failure{Step: kube.StepStarting, Reason: "the actor crashed",
				Detail: "resume failed: atelet Run: pull of registry.example.com failed"})},
		"out of memory": {crash("killed for exceeding its memory limit", "checkout"), 0,
			finished(atCrash, 2, kube.Failure{Step: kube.StepReview, Reason: "the review job ran out of memory (OOMKilled)", Detail: "killed for exceeding its memory limit"})},
		"out of memory in the clone": {crash("killed for exceeding its memory limit"), 0,
			finished(atCrash, 0, kube.Failure{Step: kube.StepClone, Reason: "the clone ran out of memory (OOMKilled)", Detail: "killed for exceeding its memory limit"})},
		"out of memory at the start": {crash("resume failed: atelet Run: killed for exceeding its memory limit: exit 1"), 0,
			finished(atCrash, 0, kube.Failure{Step: kube.StepStarting, Reason: "the review couldn't start: it ran out of memory (OOMKilled)",
				Detail: "resume failed: atelet Run: killed for exceeding its memory limit: exit 1"})},

		"running":                {in(stateRunning), 0, running(1)},
		"running, checkout done": {func(e env, n string) { in(stateRunning)(e, n); e.report(n, "checkout", 0, "ok") }, 0, running(2)},
		"suspending":             {in(stateSuspending), 0, running(0)},
		"reverting":              {in(stateReverting), 0, running(0)},
		"a state we do not know": {in(99), 0, running(0)},
		"resuming after it ran":  {func(e env, n string) { in(stateResuming)(e, n); e.report(n, "checkout", 0, "ok") }, 0, running(2)},
		"being deleted":          {in(stateDeleting), 0, kube.Observation{}},
		"suspended after it ran": {in(stateSuspended), 0, finished(2*time.Minute, 0, kube.Failure{Step: kube.StepUnknown, Reason: "the actor was suspended before the review ended"})},
		"suspended after checkout": {func(e env, n string) {
			e.actors = []*ateapi.Actor{actorIn(n, stateSuspended, 1)}
			e.report(n, "checkout", 0, "ok")
		}, 0, finished(2*time.Minute, 2, kube.Failure{Step: kube.StepUnknown, Reason: "the actor was suspended before the review ended"})},

		"at the deadline":                 {in(stateRunning), atLimit, running(1)},
		"past the deadline, in the clone": {in(stateRunning), atLimit + time.Second, finished(atLimit, 1, kube.DeadlineFailure(1))},
		"past the deadline, in the review": {func(e env, n string) { in(stateRunning)(e, n); e.report(n, "checkout", 0, "ok") }, atLimit + time.Second,
			finished(atLimit, 2, kube.DeadlineFailure(2))},
		"past the deadline, not started": {func(e env, n string) { e.actors = []*ateapi.Actor{actorIn(n, stateSuspended, 1)} }, atLimit + time.Second,
			finished(atLimit, 0, kube.DeadlineFailure(0))},
		// The deadline needs no answer from Substrate.
		"past the deadline, no answer": {func(e env, _ string) { e.fail["GetActor"] = status.Error(codes.Unavailable, "down") }, atLimit + time.Second,
			finished(atLimit, 0, kube.DeadlineFailure(0))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, n := launched(t)
			c.set(e, n)
			got, err := e.Inspect(t.Context(), n, runTime.Add(c.after))
			if err != nil {
				t.Fatal(err)
			}
			got.FinishedAt, c.want.FinishedAt = got.FinishedAt.UTC(), c.want.FinishedAt.UTC()
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
			e.work.Wait()
			if e.calls("ResumeActor") != 0 {
				t.Error("the actor was started again")
			}
			if len(e.noDeadline) != 0 {
				t.Errorf("calls with no deadline: %v", e.noDeadline)
			}
		})
	}
}

// What can't be read says nothing about the run: the caller looks again later.
func TestInspectErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, step := range []string{"ActorRun", "ActorStatuses", "get secrets", "connect", "GetActor"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e, n := launched(t)
			e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
			e.fail[step] = boom
			obs, err := e.Inspect(t.Context(), n, runTime)
			if !errors.Is(err, boom) || obs != (kube.Observation{}) {
				t.Errorf("got %+v, %v", obs, err)
			}
			if got, err := e.SecurityFailure(t.Context(), n); !errors.Is(err, boom) || got != "" {
				t.Errorf("SecurityFailure = %q, %v", got, err)
			}
		})
	}
}

// The actor reports its exit and ends while Inspect asks for its state.
func TestInspectExitDuringCrash(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.actors = []*ateapi.Actor{crashedActor(n, "gVisor sandbox exited")}
	e.Clients = func(context.Context, string) (API, error) {
		e.report(n, "exit", 0, "done")
		return e, nil
	}
	obs, err := e.Inspect(t.Context(), n, runTime)
	if err != nil || !obs.Finished || obs.Failure != (kube.Failure{}) {
		t.Errorf("got %+v, %v; want the stored exit", obs, err)
	}
}

// The actor reports its checkout and crashes while Inspect asks for its state:
// the crash was in the review, not in the clone.
func TestInspectCheckoutDuringCrash(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.actors = []*ateapi.Actor{crashedActor(n, "gVisor sandbox exited")}
	e.Clients = func(context.Context, string) (API, error) {
		e.report(n, "checkout", 0, "ok")
		return e, nil
	}
	obs, err := e.Inspect(t.Context(), n, runTime)
	if err != nil || !obs.Finished || obs.Checkout != 2 || obs.Failure.Step != kube.StepReview {
		t.Errorf("got %+v, %v; want a crash in the review", obs, err)
	}
}

// pergent.sh stopped while it started the actor: Inspect starts it again.
func TestInspectRestartsStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		actor  func(string) *ateapi.Actor
		answer error
		stored string // the status that the answer leaves
		again  int    // starts after the next Inspect
	}{
		"never started":  {func(n string) *ateapi.Actor { return actorIn(n, stateSuspended, 1) }, nil, "", 2},
		"half started":   {func(n string) *ateapi.Actor { return actorIn(n, stateResuming, 2) }, nil, "", 2},
		"lease held":     {func(n string) *ateapi.Actor { return actorIn(n, stateSuspended, 1) }, status.Error(codes.Aborted, "another operation is in progress"), "", 2},
		"it can't start": {func(n string) *ateapi.Actor { return actorIn(n, stateSuspended, 1) }, status.Error(codes.FailedPrecondition, "boom"), "bundle", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, n := launched(t)
			e.actors = []*ateapi.Actor{c.actor(n)}
			answer := make(chan error)
			e.resume = func(context.Context) error { return <-answer }
			ctx, cancel := context.WithCancel(t.Context())
			for range 2 { // the second one finds the start in flight
				obs, err := e.Inspect(ctx, n, runTime)
				if err != nil || obs != (kube.Observation{Exists: true}) {
					t.Fatalf("got %+v, %v; want running", obs, err)
				}
			}
			cancel() // the start goes on without the caller
			if !e.busy(n) {
				t.Error("no start is in flight")
			}
			answer <- c.answer
			e.work.Wait()
			if got := e.calls("ResumeActor"); got != 1 {
				t.Errorf("%d starts, want 1", got)
			}
			if c.stored == "" && len(e.statuses) != 0 || c.stored != "" && (len(e.statuses) != 1 || e.statuses[0].Step != c.stored) {
				t.Errorf("statuses = %+v, want %q", e.statuses, c.stored)
			}
			// The actor's state did not change: only a stored failure stops it.
			e.resume = nil
			obs, err := e.Inspect(t.Context(), n, runTime)
			e.work.Wait()
			if err != nil || obs.Finished != (c.stored != "") || e.calls("ResumeActor") != c.again {
				t.Errorf("then got %+v, %v after %d starts", obs, err, e.calls("ResumeActor"))
			}
		})
	}
}

// pergent.sh stopped between the actor and its egress policy. The rules are
// gone with the launch, and an actor with no policy can reach nothing.
func TestInspectLaunchLost(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.actors, e.noPolicy = []*ateapi.Actor{actorIn(n, stateSuspended, 1)}, true
	want := kube.Observation{Exists: true, Stuck: kube.Failure{Step: kube.StepStarting,
		Reason: "the review couldn't start: pergent.sh stopped while it launched the actor"}}
	if got, err := e.Inspect(t.Context(), n, runTime); err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	if got, err := e.SecurityFailure(t.Context(), n); err != nil || got != "the scan couldn't start" {
		t.Errorf("SecurityFailure = %q, %v", got, err)
	}
	if e.calls("ResumeActor") != 0 {
		t.Error("the actor was started")
	}
}

// A scan is launched in another goroutine than the one that inspects. An actor
// that the launch did not start yet is the launch's to start.
func TestInspectDuringLaunch(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.actors = []*ateapi.Actor{actorIn(p.Name, stateSuspended, 1)}
	e.noPolicy = true
	inspected := false
	e.Clients = func(ctx context.Context, _ string) (API, error) {
		if e.calls("CreateActor") == 1 && !inspected {
			inspected = true
			if obs, err := e.Inspect(ctx, p.Name, runTime); err != nil || obs != (kube.Observation{Exists: true}) {
				t.Errorf("got %+v, %v; want running", obs, err)
			}
		}
		return e, nil
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	e.work.Wait()
	if !inspected || e.calls("ResumeActor") != 1 {
		t.Errorf("inspected = %v, %d starts", inspected, e.calls("ResumeActor"))
	}
}

// A scan has no checkout that says how far it came. RESUMING can be an actor
// whose process runs already, and a scan must not run twice.
func TestInspectNeverRestartsScan(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		actor  func(string) *ateapi.Actor
		starts int
		want   kube.Observation
	}{
		"half started": {func(n string) *ateapi.Actor { return actorIn(n, stateResuming, 2) }, 0,
			kube.Observation{Exists: true, Stuck: kube.Failure{Step: kube.StepStarting,
				Reason: "the review couldn't start: pergent.sh stopped while it launched the actor"}}},
		"never started": {func(n string) *ateapi.Actor { return actorIn(n, stateSuspended, 1) }, 1, kube.Observation{Exists: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), scanParams()
			if err := e.LaunchSecurity(t.Context(), p, "llm-key-value", "result-token-value"); err != nil {
				t.Fatal(err)
			}
			e.log, e.actors = nil, []*ateapi.Actor{c.actor(p.Name)}
			got, err := e.Inspect(t.Context(), p.Name, runTime)
			e.work.Wait()
			if err != nil || got != c.want || e.calls("ResumeActor") != c.starts {
				t.Errorf("got %+v, %v after %d starts; want %+v after %d", got, err, e.calls("ResumeActor"), c.want, c.starts)
			}
		})
	}
}

// The start of a scan ends while Inspect asks for the actor, so the answer is
// of before that. It is not a start that was lost.
func TestInspectStartEndsMeanwhile(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), scanParams()
	answer := e.slowStart()
	if err := e.LaunchSecurity(t.Context(), p, "llm-key-value", "result-token-value"); err != nil {
		t.Fatal(err)
	}
	e.actors = []*ateapi.Actor{actorIn(p.Name, stateResuming, 2)}
	e.asked = func() { answer(nil); e.work.Wait() }
	if got, err := e.Inspect(t.Context(), p.Name, runTime); err != nil || got != (kube.Observation{Exists: true}) {
		t.Errorf("got %+v, %v; want running", got, err)
	}
}

// Every run is watched in one loop. A Substrate that does not answer must not
// hold it once for each actor.
func TestInspectSilentSubstrate(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	clock := runTime
	e.Now = func() time.Time { return clock }
	e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
	e.fail["GetActor"] = status.Error(codes.DeadlineExceeded, "no answer")
	inspect := func(want codes.Code, calls int) {
		t.Helper()
		_, err := e.Inspect(t.Context(), n, clock)
		if status.Code(err) != want || e.calls("GetActor") != calls {
			t.Errorf("err = %v after %d calls, want %v after %d", err, e.calls("GetActor"), want, calls)
		}
	}
	inspect(codes.DeadlineExceeded, 1)
	if e.getLimit <= 0 || e.getLimit > 5*time.Second {
		t.Errorf("the call had %s", e.getLimit)
	}
	clock = clock.Add(15*time.Second - 1)
	inspect(codes.DeadlineExceeded, 1)
	// Another address is asked, and so is this one for a launch or a delete.
	other := e.rows[n]
	other.Name, other.Address = "pergent-other", "other.svc:443"
	if _, err := e.Runner.actor(t.Context(), other); status.Code(err) != codes.DeadlineExceeded || e.calls("GetActor") != 2 {
		t.Errorf("err = %v after %d calls", err, e.calls("GetActor"))
	}
	if err := e.Delete(t.Context(), n); err != nil || len(e.deleted) != 1 {
		t.Errorf("Delete: %v, %d calls", err, len(e.deleted))
	}
	silent := clock
	clock = runTime
	if err := e.Launch(t.Context(), apiReviewParams(), runSecrets); err != nil || e.calls("CreateActor") != 1 {
		t.Errorf("Launch: %v", err)
	}
	clock = silent.Add(1)
	e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
	delete(e.fail, "GetActor")
	inspect(codes.OK, 3)
}

// Any other error is quick and says nothing about the next actor.
func TestInspectErrorIsNotSilence(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.fail["GetActor"] = status.Error(codes.Unavailable, "connection refused")
	for range 2 {
		if _, err := e.Inspect(t.Context(), n, runTime); status.Code(err) != codes.Unavailable {
			t.Errorf("err = %v", err)
		}
	}
	if got := e.calls("GetActor"); got != 2 {
		t.Errorf("%d calls, want 2", got)
	}
}

func TestLogs(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	if got, err := e.Logs(t.Context(), n, 100); err == nil {
		t.Errorf("Logs = %q with nothing stored, want an error", got)
	}
	if got, err := e.CheckoutLog(t.Context(), n, 100); err == nil {
		t.Errorf("CheckoutLog = %q with nothing stored, want an error", got)
	}
	e.report(n, "bundle", 70, "no bundle")
	if got, err := e.Logs(t.Context(), n, 100); err != nil || got != "no bundle" {
		t.Errorf("Logs = %q, %v; want what the actor said", got, err)
	}
	e.report(n, "checkout", 0, "cloned")
	if got, err := e.Logs(t.Context(), n, 100); err == nil {
		t.Errorf("Logs = %q for an actor that did start, want an error", got)
	}
	e.report(n, "exit", 1, "reviewed")
	if got, err := e.Logs(t.Context(), n, 100); err != nil || got != "reviewed" {
		t.Errorf("Logs = %q, %v", got, err)
	}
	if got, err := e.CheckoutLog(t.Context(), n, 100); err != nil || got != "cloned" {
		t.Errorf("CheckoutLog = %q, %v", got, err)
	}
	e.fail["ActorStatuses"] = errors.New("db is down")
	if _, err := e.Logs(t.Context(), n, 100); err == nil {
		t.Error("no error when the store can't be read")
	}
}

// Everyone who sees a review can read its log. Why a start failed is the text of
// Substrate, so it is only in the detail, which admins see.
func TestLogsHideStartFailure(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	answer := e.slowStart()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	answer(status.Error(codes.FailedPrecondition, "pull registry.example.com/x from 10.0.0.9"))
	e.work.Wait()
	if got, err := e.Logs(t.Context(), p.Name, 1000); err == nil || got != "" || strings.Contains(err.Error(), "10.0.0.9") {
		t.Errorf("Logs = %q, %v; want none", got, err)
	}
	obs, err := e.Inspect(t.Context(), p.Name, runTime)
	if err != nil || !obs.Finished || obs.Failure.Reason != reasonNotStarted || !strings.Contains(obs.Failure.Detail, "10.0.0.9") {
		t.Errorf("Inspect = %+v, %v; want the fixed reason and the text in the detail", obs, err)
	}
}

func TestLogsCut(t *testing.T) {
	t.Parallel()
	for keep, want := range map[int]string{-1: "", 0: "", 1: "c", 3: "\nbc", 4: "\nbc", 5: "é\nbc", 99: "aé\nbc"} {
		e, n := launched(t)
		e.report(n, "exit", 0, "aé\nbc")
		e.report(n, "checkout", 0, "aé\nbc")
		if got, err := e.Logs(t.Context(), n, keep); err != nil || got != want {
			t.Errorf("Logs(%d) = %q, %v; want %q", keep, got, err, want)
		}
		if got, err := e.CheckoutLog(t.Context(), n, keep); err != nil || got != want {
			t.Errorf("CheckoutLog(%d) = %q, %v; want %q", keep, got, err, want)
		}
	}
}

// The detail of a failure is the end of the log, from a whole line on, so it
// can't start in the middle of something that should be hidden.
func TestFailureDetailCut(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.report(n, "exit", 1, strings.Repeat("x", detailBytes)+"\nlast line")
	obs, err := e.Inspect(t.Context(), n, runTime)
	if err != nil || obs.Failure.Detail != "last line" {
		t.Errorf("detail = %q, %v", obs.Failure.Detail, err)
	}
}

func TestPodState(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(*launchEnv, string)
		want string
	}{
		"running": {func(e *launchEnv, n string) { e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)} }, "actor running"},
		"crashed": {func(e *launchEnv, n string) { e.actors = []*ateapi.Actor{crashedActor(n, "sandbox\nexited")} }, "actor crashed: sandbox exited"},
		"gone":    {func(*launchEnv, string) {}, ""},
		"no row":  {func(e *launchEnv, _ string) { clear(e.rows) }, ""},
	} {
		e, n := launched(t)
		c.set(e, n)
		if got, forbidden, err := e.PodState(t.Context(), n); err != nil || forbidden || got != c.want {
			t.Errorf("%s: PodState = %q, %v, %v; want %q", name, got, forbidden, err, c.want)
		}
	}
	e, n := launched(t)
	e.fail["GetActor"] = errors.New("boom")
	if _, _, err := e.PodState(t.Context(), n); err == nil {
		t.Error("no error when Substrate does not answer")
	}
}

// What the engine hides and masks with comes from the run's own objects.
func TestRunObjectsRead(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	if got, err := e.JobSecrets(t.Context(), p.Name); err != nil || got != runSecrets {
		t.Errorf("JobSecrets = %v", err) // never the values
	}
	if got, err := e.LinkedClones(t.Context(), p.Name); err != nil || !slices.Equal(got, p.LinkedClones) {
		t.Errorf("LinkedClones = %v, %v", got, err)
	}
	if got, err := e.CheckoutRepoURL(t.Context(), p.Name); err != nil || got != p.RepoURL {
		t.Errorf("CheckoutRepoURL = %q, %v", got, err)
	}

	scan := scanParams()
	if err := e.LaunchSecurity(t.Context(), scan, "llm-key-value", "result-token-value"); err != nil {
		t.Fatal(err)
	}
	clones, err := e.LinkedClones(t.Context(), scan.Name)
	url, uerr := e.CheckoutRepoURL(t.Context(), scan.Name)
	if err != nil || uerr != nil || clones != nil || url != "" {
		t.Errorf("a scan clones %v and %q (%v, %v)", clones, url, err, uerr)
	}

	// With nothing to read, the engine keeps no log: it must get an error.
	if _, err := e.JobSecrets(t.Context(), "gone"); err == nil {
		t.Error("JobSecrets: no error")
	}
	if _, err := e.LinkedClones(t.Context(), "gone"); err == nil {
		t.Error("LinkedClones: no error")
	}
	if _, err := e.CheckoutRepoURL(t.Context(), "gone"); err == nil {
		t.Error("CheckoutRepoURL: no error")
	}
}

func TestDeleteFiles(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	for range 2 { // gone already is fine
		if err := e.DeleteFiles(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := e.objects(t), []string{n + "-inputs", n + "-secrets"}; !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
	e.fail["delete secrets"] = errors.New("boom")
	if err := e.DeleteFiles(t.Context(), n); err == nil {
		t.Error("no error")
	}
}

func TestSecurityFailure(t *testing.T) {
	t.Parallel()
	const noResult = "the scan Job ended without a result"
	for name, c := range map[string]struct {
		set  func(*launchEnv, string)
		now  time.Duration
		want string
	}{
		"running":     {func(e *launchEnv, n string) { e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)} }, 0, ""},
		"complete":    {func(e *launchEnv, n string) { e.report(n, "exit", 0, "done") }, 0, ""},
		"gone":        {func(*launchEnv, string) {}, 0, noResult},
		"failed":      {func(e *launchEnv, n string) { e.report(n, "exit", 1, "a line of the log") }, 0, noResult},
		"not started": {func(e *launchEnv, n string) { e.report(n, "bundle", 70, "a line of the log") }, 0, "the scan couldn't start"},
		"crashed":     {func(e *launchEnv, n string) { e.actors = []*ateapi.Actor{crashedActor(n, "gVisor sandbox exited")} }, 0, noResult},
		"out of memory": {func(e *launchEnv, n string) {
			e.actors = []*ateapi.Actor{crashedActor(n, "killed for exceeding its memory limit")}
		}, 0, "the scan ran out of memory"},
		"too slow": {func(e *launchEnv, n string) { e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)} }, 101 * time.Minute, "the scan took longer than its timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), scanParams()
			if err := e.LaunchSecurity(t.Context(), p, "llm-key-value", "result-token-value"); err != nil {
				t.Fatal(err)
			}
			c.set(e, p.Name)
			e.Now = func() time.Time { return runTime.Add(c.now) }
			if got, err := e.SecurityFailure(t.Context(), p.Name); err != nil || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// The settings changed after a launch: the run stays where it was launched.
func TestOldAtespace(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
	e.settings.Address, e.settings.Atespace = "other.svc:443", "other"
	if obs, err := e.Inspect(t.Context(), n, runTime); err != nil || !obs.Exists {
		t.Errorf("Inspect = %+v, %v", obs, err)
	}
	if got, _, err := e.PodState(t.Context(), n); err != nil || got != "actor running" {
		t.Errorf("PodState = %q, %v", got, err)
	}
	if err := e.Delete(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if len(e.deleted) != 1 || e.deleted[0].Atespace != "pergent" {
		t.Errorf("deleted = %v", e.deleted)
	}
	for _, a := range e.addresses {
		if a != store.DefaultSubstrateAddress {
			t.Errorf("a call went to %s", a)
		}
	}
}

func TestDeleteNotFoundOK(t *testing.T) {
	t.Parallel()
	e, n := launched(t)
	e.fail["DeleteActor"] = status.Error(codes.NotFound, "no such actor")
	if err := e.Delete(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if !e.rows[n].Closed || len(e.objects(t)) != 0 {
		t.Errorf("closed = %v, left %v", e.rows[n].Closed, e.objects(t))
	}
	if err := e.Delete(t.Context(), "pergent-review-unknown"); err != nil {
		t.Errorf("a run nobody knows: %v", err)
	}
}

// Nothing can be read, but the start must still end: it would go on for
// minutes for a run that nobody wants.
func TestDeleteStopsStartFirst(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.slowStart()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	e.fail["ActorRun"] = errors.New("db is down")
	if err := e.Delete(t.Context(), p.Name); err == nil {
		t.Error("no error")
	}
	e.work.Wait() // hangs when the start was not stopped
	if len(e.statuses) != 0 {
		t.Errorf("a stopped start stored %+v", e.statuses)
	}
}

// Stopping a start that another one replaced leaves the new one alone.
func TestStopStartByIdentity(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.slowStart()
	run := store.ActorRun{Name: "x", Atespace: "pergent"}
	old := e.beginStart(t.Context(), run)
	latest := e.beginStart(t.Context(), run)
	<-old.done
	e.mu.Lock()
	e.stop(old)
	ok := !latest.stopped && e.starts["x"] == latest
	e.mu.Unlock()
	if !ok {
		t.Error("the new start was stopped")
	}
	e.stopStart("x")
	e.work.Wait()
	if e.busy("x") || len(e.statuses) != 0 {
		t.Errorf("in flight = %v, statuses = %+v", e.busy("x"), e.statuses)
	}
}

func TestStateName(t *testing.T) {
	t.Parallel()
	for state, want := range map[ateapi.ActorState]string{stateSuspended: "suspended", 0: "unspecified", 99: "99"} {
		if got := stateName(state); got != want {
			t.Errorf("stateName(%d) = %q, want %q", state, got, want)
		}
	}
	for n := range ateapi.ActorState_name { // a new state needs a place in inspect
		if n > int32(stateReverting) {
			t.Error(fmt.Sprintf("state %s is new", ateapi.ActorState(n)))
		}
	}
}
