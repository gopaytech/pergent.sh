package substrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// Substrate says whether an actor has a sandbox, not whether its process still
// runs: there is no exit code, and an actor whose process ended stays RUNNING
// while its sandbox is up. So what the actor reported about itself comes first,
// then Substrate's state, and the deadline ends what neither of them does.

const (
	// The other steps an actor reports (stepBundle is in start.go).
	stepCheckout = "checkout"
	stepExit     = "exit"

	// detailBytes is how much of the end of a log goes in a failure's detail.
	// The log itself is kept too.
	detailBytes = 4096

	// crashOOM is in Substrate's crash message when the actor was killed for
	// its memory limit. It is the only sign of that.
	crashOOM = "killed for exceeding its memory limit"
	// crashResume starts Substrate's crash message when the actor crashed
	// before it ran.
	crashResume = "resume failed: "

	reasonNotStarted = "the review couldn't start on Substrate"
)

// Inspect says how the run name is doing, as kube.Launcher.Inspect does for a
// Job. An error says nothing about the run: the caller looks again later. An
// actor whose start was lost, because pergent.sh stopped during it, is started
// again here.
func (r *Runner) Inspect(ctx context.Context, name string, now time.Time) (kube.Observation, error) {
	obs, _, err := r.inspect(ctx, name, now)
	return obs, err
}

// inspect is Inspect. oom says that the actor ran out of memory.
func (r *Runner) inspect(ctx context.Context, name string, now time.Time) (obs kube.Observation, oom bool, err error) {
	none := kube.Observation{}
	run, found, err := r.Store.ActorRun(ctx, name)
	if err != nil {
		return none, false, fmt.Errorf("read actor run %s: %w", name, err)
	}
	if !found {
		return none, false, nil
	}
	// Before the questions: a start that ends while they are answered is not one
	// that was lost.
	busy := r.busy(name)
	statuses, err := r.statuses(ctx, name)
	if err != nil {
		return none, false, err
	}
	if obs, over := reported(statuses); over {
		return obs, false, nil
	}
	if run.Closed {
		return none, false, nil // deleted
	}
	deadline, found, err := r.deadline(ctx, name)
	if err != nil {
		return none, false, err
	}
	if !found {
		// The launch did not come that far yet, or a delete took them: with no
		// credentials the actor can do nothing.
		return none, false, nil
	}

	obs = kube.Observation{Exists: true}
	obs.Checkout = checkoutState(statuses)
	end := func(at time.Time, f kube.Failure) kube.Observation {
		o := obs
		o.Finished, o.FinishedAt, o.Failure = true, at, f
		return o
	}
	actor, err := r.actor(ctx, run)
	if status.Code(err) == codes.NotFound {
		return none, false, nil
	}
	if err != nil {
		if now.After(deadline) {
			return end(deadline, kube.DeadlineFailure(obs.Checkout)), false, nil
		}
		return none, false, err
	}

	state := actor.GetStatus().GetState()
	switch state {
	case ateapi.ActorState_ACTOR_STATE_CRASHED:
		// An actor that ends normally may crash as its sandbox goes. Its
		// checkout and its exit can have been stored since the first read.
		if statuses, err = r.statuses(ctx, name); err != nil {
			return none, false, err
		}
		if obs, over := reported(statuses); over {
			return obs, false, nil
		}
		obs.Checkout = checkoutState(statuses)
		crash := actor.GetStatus().GetCrash()
		f, oom := crashFailure(crash.GetMessage(), run.Kind == string(KindReview) && obs.Checkout < 2)
		var at time.Time
		if crash.GetCrashTime() != nil {
			at = crash.GetCrashTime().AsTime()
		}
		return end(at, f), oom, nil
	case ateapi.ActorState_ACTOR_STATE_DELETING:
		return none, false, nil // final: Substrate only has to finish it
	case ateapi.ActorState_ACTOR_STATE_RUNNING:
		obs.Checkout = max(obs.Checkout, 1)
	case ateapi.ActorState_ACTOR_STATE_SUSPENDED:
		if len(statuses) > 0 || startedBefore(actor) {
			// Not pergent.sh did that. Starting it again could run the review
			// twice.
			return end(actor.GetMetadata().GetUpdateTime().AsTime(), kube.Failure{Step: kube.StepUnknown,
				Reason: "the actor was suspended before the review ended"}), false, nil
		}
	}
	if now.After(deadline) {
		return end(deadline, kube.DeadlineFailure(obs.Checkout)), false, nil
	}
	waiting := state == ateapi.ActorState_ACTOR_STATE_SUSPENDED || state == ateapi.ActorState_ACTOR_STATE_RESUMING
	if !waiting || busy || len(statuses) > 0 {
		return obs, false, nil
	}
	// The start was lost. Substrate writes RUNNING only after the process runs,
	// so an actor in RESUMING may have begun. A review can begin again: until
	// its checkout is reported it ran no model. A scan has no such step, and
	// would run twice.
	again := run.Kind == string(KindReview) || state == ateapi.ActorState_ACTOR_STATE_SUSPENDED
	if again {
		if again, err = r.hasPolicy(ctx, run); err != nil {
			return none, false, err
		}
	}
	if !again {
		obs.Stuck = kube.Failure{Step: kube.StepStarting,
			Reason: "the review couldn't start: pergent.sh stopped while it launched the actor"}
		return obs, false, nil
	}
	r.startAgain(ctx, run)
	return obs, false, nil
}

// checkoutState is the Checkout of an observation of a run that goes on: 2 when
// the actor reported it, else 0. One that failed is over: see reported.
func checkoutState(statuses map[string]store.ActorStatus) int {
	if _, done := statuses[stepCheckout]; done {
		return 2
	}
	return 0
}

// reported is the observation that the actor's own statuses make, and whether
// they say that the run is over. A bundle counts only with nothing after it: an
// actor that reported more did start, also when the answer of its start was lost
// and stored as a failure.
func reported(statuses map[string]store.ActorStatus) (kube.Observation, bool) {
	obs := kube.Observation{Exists: true, Finished: true}
	checkout, cloned := statuses[stepCheckout]
	if cloned && checkout.ExitCode == 0 {
		obs.Checkout = 2
	}
	if st, ok := statuses[stepExit]; ok {
		obs.FinishedAt, obs.Failure = st.UpdatedAt, kube.ExitFailure(st.ExitCode, detail(st.LogTail))
		return obs, true
	}
	if cloned && checkout.ExitCode == exitGitNotRemoved {
		obs.FinishedAt = checkout.UpdatedAt
		obs.Failure = kube.Failure{Step: kube.StepClone, Reason: reasonGitNotRemoved, Detail: detail(checkout.LogTail)}
		return obs, true
	}
	if cloned && checkout.ExitCode != 0 {
		obs.FinishedAt, obs.Failure = checkout.UpdatedAt, kube.CheckoutFailure(checkout.ExitCode, detail(checkout.LogTail))
		return obs, true
	}
	if st, ok := statuses[stepBundle]; ok && !cloned {
		obs.FinishedAt = st.UpdatedAt
		obs.Failure = kube.Failure{Step: kube.StepStarting, Reason: reasonNotStarted, Detail: detail(st.LogTail)}
		return obs, true
	}
	return kube.Observation{}, false
}

// crashFailure is the failure of an actor that crashed with message, and
// whether that was for its memory. cloning says that its checkout was not done.
// The message goes in the detail: it can name things of the cluster.
func crashFailure(message string, cloning bool) (f kube.Failure, oom bool) {
	f = kube.Failure{Step: kube.StepReview, Reason: "the actor crashed"}
	if cloning {
		f.Step = kube.StepClone
	}
	started := !strings.HasPrefix(message, crashResume)
	if !started {
		f.Step = kube.StepStarting
	}
	oom = strings.Contains(message, crashOOM)
	switch {
	case oom && started:
		f = kube.MemoryFailure(f.Step)
	case oom:
		f.Reason = "the review couldn't start: it ran out of memory (OOMKilled)"
	}
	f.Detail = detail(message)
	return f, oom
}

// startedBefore says whether a suspended actor was ever started. Substrate
// creates an actor SUSPENDED at version 1 and raises the version with each
// change. A start that finds no worker or a held lease changes nothing, and no
// change but a start comes from pergent.sh.
func startedBefore(a *ateapi.Actor) bool { return a.GetMetadata().GetVersion() > 1 }

// statuses reads what the actor name reported, by step.
func (r *Runner) statuses(ctx context.Context, name string) (map[string]store.ActorStatus, error) {
	statuses, err := r.Store.ActorStatuses(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("read the statuses of actor %s: %w", name, err)
	}
	return statuses, nil
}

// deadline is when the run name must be over. found is false when its
// credential Secret is gone. A deadline that can't be read has passed: a run
// must not go on for ever.
func (r *Runner) deadline(ctx context.Context, name string) (at time.Time, found bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	sec, err := r.Kube.CoreV1().Secrets(r.Namespace).Get(ctx, kube.SecretName(name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("get the secret of actor %s: %w", name, err)
	}
	at, _ = time.Parse(time.RFC3339, sec.Annotations[annotationDeadline])
	return at, true, nil
}

// actor asks Substrate for the actor of run, where it was launched.
func (r *Runner) actor(ctx context.Context, run store.ActorRun) (*ateapi.Actor, error) {
	var actor *ateapi.Actor
	err := r.watch(ctx, run.Address, func(ctx context.Context, api API) (err error) {
		actor, err = api.GetActor(ctx, &ateapi.GetActorRequest{Actor: &ateapi.ObjectRef{Atespace: run.Atespace, Name: run.Name}})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get actor %s: %w", run.Name, err)
	}
	return actor, nil
}

// hasPolicy says whether the actor of run got its egress policy, the last step
// of a launch before the start.
func (r *Runner) hasPolicy(ctx context.Context, run store.ActorRun) (bool, error) {
	err := r.watch(ctx, run.Address, func(ctx context.Context, api API) error {
		_, err := api.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{
			Actor: &ateapi.ObjectRef{Atespace: run.Atespace, Name: run.Name}, Name: policyName})
		return err
	})
	if status.Code(err) == codes.NotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get the egress policy of actor %s: %w", run.Name, err)
	}
	return true, nil
}

// SecurityFailure says why the scan name ended without a result, in the words
// of kube.Launcher.SecurityFailure: "" while it runs and after it completed.
func (r *Runner) SecurityFailure(ctx context.Context, name string) (string, error) {
	obs, oom, err := r.inspect(ctx, name, r.now())
	switch {
	case err != nil:
		return "", err
	case !obs.Exists:
		return kube.SecurityReason(false, false), nil
	case oom:
		return kube.SecurityReason(true, false), nil
	case obs.Stuck.Reason != "" || obs.Failure.Step == kube.StepStarting:
		return "the scan couldn't start", nil
	case obs.Failure.Reason == "":
		return "", nil
	}
	return kube.SecurityReason(false, obs.Failure.Deadline), nil
}

// Logs returns the last keepBytes bytes of what the review or scan printed, cut
// on a UTF-8 boundary. For an actor that could not set itself up it is what the
// actor said. The text is raw, as a Job's: the caller hides the secrets in it. It
// fails when there is none, as for an actor that never started. Why that was is
// in the failure's detail: it can name things of the cluster, and everyone who
// sees a review can read its log.
func (r *Runner) Logs(ctx context.Context, name string, keepBytes int) (string, error) {
	statuses, err := r.statuses(ctx, name)
	if err != nil {
		return "", err
	}
	st, ok := statuses[stepExit]
	if _, cloned := statuses[stepCheckout]; !ok && !cloned {
		st, ok = statuses[stepBundle]
		ok = ok && st.ExitCode != exitNotStarted
	}
	if !ok {
		return "", fmt.Errorf("actor %s reported no log", name)
	}
	return lastBytes(st.LogTail, keepBytes), nil
}

// CheckoutLog is Logs for the checkout. The status that pergent.sh stores when it
// can't remove the git credential has no log of the checkout: its text is the
// error of Substrate, which is for admins only (reported gives it to them).
func (r *Runner) CheckoutLog(ctx context.Context, name string, keepBytes int) (string, error) {
	statuses, err := r.statuses(ctx, name)
	if err != nil {
		return "", err
	}
	st, ok := statuses[stepCheckout]
	if !ok || st.ExitCode == exitGitNotRemoved {
		return "", fmt.Errorf("actor %s reported no checkout", name)
	}
	return lastBytes(st.LogTail, keepBytes), nil
}

// lastBytes is the last keep bytes of s, without the partial character a cut
// may leave at the start.
func lastBytes(s string, keep int) string {
	if keep <= 0 {
		return ""
	}
	if len(s) <= keep {
		return s
	}
	s = s[len(s)-keep:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// detail is the end of a log or a message for the detail of a failure. A cut
// starts at a whole line: half a secret is one that nothing can hide.
func detail(log string) string {
	if len(log) <= detailBytes {
		return log
	}
	_, rest, _ := strings.Cut(lastBytes(log, detailBytes), "\n")
	return rest
}

// PodState says which state Substrate has the actor in, for an admin. An actor
// has no pod and no events of its own. It is "" for an actor that is gone.
func (r *Runner) PodState(ctx context.Context, name string) (text string, eventsForbidden bool, err error) {
	run, found, err := r.Store.ActorRun(ctx, name)
	if err != nil {
		return "", false, fmt.Errorf("read actor run %s: %w", name, err)
	}
	if !found || run.Closed {
		return "", false, nil
	}
	actor, err := r.actor(ctx, run)
	if status.Code(err) == codes.NotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	text = "actor " + stateName(actor.GetStatus().GetState())
	if message := strings.Join(strings.Fields(actor.GetStatus().GetCrash().GetMessage()), " "); message != "" {
		text += ": " + message
	}
	return text, false, nil
}

// stateName is a state in words: "running", "crashed".
func stateName(s ateapi.ActorState) string {
	return strings.ToLower(strings.TrimPrefix(s.String(), "ACTOR_STATE_"))
}

// JobSecrets reads the credentials of the run name. They are the values to hide
// from anything its actor printed.
func (r *Runner) JobSecrets(ctx context.Context, name string) (kube.Secrets, error) {
	sec, err := r.Kube.CoreV1().Secrets(r.Namespace).Get(ctx, kube.SecretName(name), metav1.GetOptions{})
	if err != nil {
		return kube.Secrets{}, fmt.Errorf("get the secret of actor %s: %w", name, err)
	}
	return kube.SecretCredentials(sec), nil
}

// LinkedClones are the linked repositories that the actor name clones. A run
// without any has none.
func (r *Runner) LinkedClones(ctx context.Context, name string) ([]kube.LinkedClone, error) {
	value, err := r.checkoutEnv(ctx, name, "LINKED_CLONES")
	if err != nil {
		return nil, err
	}
	return kube.ParseLinkedClones(value), nil
}

// CheckoutRepoURL is the URL of the repository under review.
func (r *Runner) CheckoutRepoURL(ctx context.Context, name string) (string, error) {
	return r.checkoutEnv(ctx, name, "REPO_URL")
}

// checkoutEnv is the value of a variable of the run's checkout, or "".
func (r *Runner) checkoutEnv(ctx context.Context, name, key string) (string, error) {
	inputs, err := r.Kube.CoreV1().ConfigMaps(r.Namespace).Get(ctx, kube.InputsName(name), metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get the inputs of actor %s: %w", name, err)
	}
	var spec kube.ActorSpec
	if err := json.Unmarshal([]byte(inputs.Data[keyBundle]), &spec); err != nil {
		return "", fmt.Errorf("read the spec of actor %s: %w", name, err)
	}
	if spec.Checkout == nil {
		return "", nil
	}
	return spec.Checkout.Env[key], nil
}
