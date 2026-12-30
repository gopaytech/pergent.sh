package substrate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const (
	// callTimeout bounds one call to the Substrate API, with the read of its CA.
	// The engine waits for it in the loop that also watches every run. Only
	// ResumeActor takes longer (startActor).
	callTimeout = 10 * time.Second
	// watchTimeout bounds a call that only looks at an actor. The engine makes
	// one for each run, one after the other.
	watchTimeout = 5 * time.Second
	// silentFor is how long an address that did not answer such a call in time
	// is not asked again.
	silentFor = 15 * time.Second
	// deleteTimeout bounds the delete of an actor, every try of it.
	deleteTimeout = 5 * time.Second
	// defaultDeleteRetry is the wait before another try, when Substrate is
	// still busy with the actor.
	defaultDeleteRetry = 250 * time.Millisecond
	// removeTimeout bounds what follows the delete of an actor: its objects and
	// its actor run. It does not depend on the caller, so a Substrate that
	// doesn't answer can't keep a credential Secret alive.
	removeTimeout = 10 * time.Second

	// policyName is the only name an actor's egress policy can have.
	policyName = "default"
)

// ActorStore is the part of the store the Runner needs.
type ActorStore interface {
	SubstrateSettings(ctx context.Context) (store.SubstrateSettings, error)
	OpenActor(ctx context.Context, a store.ActorRun, now time.Time) error
	CloseActor(ctx context.Context, name string, now time.Time) error
	ActorRun(ctx context.Context, name string) (a store.ActorRun, found bool, err error)
	PutActorStatus(ctx context.Context, name string, tokenHash []byte, st store.ActorStatus) (store.ActorStatus, error)
	ActorStatuses(ctx context.Context, name string) (map[string]store.ActorStatus, error)
	OpenActorsOlderThan(ctx context.Context, before time.Time) ([]string, error)
	ActorOwner(ctx context.Context, name string) (store.ActorOwner, error)
}

var _ ActorStore = (*store.Store)(nil)

// Runner runs reviews and security scans as Substrate actors. It does for an
// actor what kube.Launcher does for a Job. Make one and share it.
type Runner struct {
	// Clients returns the client of a Substrate address (Clients.For). It is
	// asked again for each call.
	Clients func(ctx context.Context, address string) (API, error)
	Kube    kubernetes.Interface
	// Namespace is the Jobs namespace, where the objects of a run are.
	Namespace string
	// OwnNamespace is the namespace pergent.sh runs in. No run starts when it is
	// Namespace too (SameNamespace). Empty when it is not known.
	OwnNamespace string
	// ClusterDomain is the DNS domain of the cluster. Empty means cluster.local.
	ClusterDomain string
	// CallbackURL is callback_url of the config. The engine builds each URL of
	// a run from it, and it is the default of the Substrate callback URL.
	CallbackURL string
	Store       ActorStore
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Log gets what no caller is left to hear. Nil means slog.Default.
	Log *slog.Logger

	// Zero means defaultStartWait, defaultDeleteRetry, sweepBudget,
	// removeGitTimeout and removeGitRetry. Tests set them.
	startWait, deleteRetry, sweepTime, gitTime, gitRetry time.Duration

	mu       sync.Mutex
	launches map[string]int     // how many launches of a name are under way
	deletes  map[string]int     // how many deletes of a name are under way
	starts   map[string]*start  // the starts on their way, by actor name
	running  map[*start]bool    // the starts whose goroutine runs, also a stopped one
	work     sync.WaitGroup     // those goroutines, so a test can wait for them
	silent   map[string]silence // the addresses that did not answer, see watch

	sweepMu sync.Mutex // held during a sweep; guards what follows
	// What the sweep remembers about names, for its next one: when a delete
	// failed, and when a run was first seen to be over.
	failedRuns, failedActors, over map[string]time.Time
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// settings reads the Substrate card, with its defaults.
func (r *Runner) settings(ctx context.Context) (store.SubstrateSettings, error) {
	set, err := r.Store.SubstrateSettings(ctx)
	if err != nil {
		return store.SubstrateSettings{}, fmt.Errorf("read the Substrate settings: %w", err)
	}
	set = set.WithDefaults(r.CallbackURL)
	set.CallbackURL = strings.TrimRight(set.CallbackURL, "/")
	return set, nil
}

// SameNamespace says why no run may start on Substrate when jobs, the Jobs
// namespace, is own, the one pergent.sh runs in. It is "" when they differ or own
// is not known. The check of the Substrate switch and a launch both use it.
func SameNamespace(own, jobs string) string {
	if own == "" || own != jobs {
		return ""
	}
	return "jobs.namespace is the namespace pergent.sh runs in. Run Jobs in their own namespace."
}

// launchSettings is settings, refused when a field is empty or not valid, or when
// the Jobs namespace is not one for runs: they may have changed since the switch
// was turned on.
func (r *Runner) launchSettings(ctx context.Context) (store.SubstrateSettings, error) {
	if reason := SameNamespace(r.OwnNamespace, r.Namespace); reason != "" {
		return store.SubstrateSettings{}, kube.Refused(errors.New(reason))
	}
	set, err := r.settings(ctx)
	if err != nil {
		return store.SubstrateSettings{}, err
	}
	if reasons := set.Check(); len(reasons) > 0 {
		return store.SubstrateSettings{}, kube.Refused(fmt.Errorf("the Substrate settings are not complete: %s", strings.Join(reasons, " ")))
	}
	return set, nil
}

// call runs f with the client of address and a time limit.
func (r *Runner) call(ctx context.Context, address string, limit time.Duration, f func(context.Context, API) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	api, err := r.Clients(ctx, address)
	if err != nil {
		return err
	}
	return f(ctx, api)
}

// silence is an address that did not answer in time.
type silence struct {
	until time.Time
	err   error
}

// watch is call for what only looks at an actor. An address that did not answer
// in time gives that error again, without a call, until silentFor passed: else
// each run in turn would hold the engine's loop. A launch and a delete use
// call, so they always try.
func (r *Runner) watch(ctx context.Context, address string, f func(context.Context, API) error) error {
	r.mu.Lock()
	s, ok := r.silent[address]
	r.mu.Unlock()
	if ok && r.now().Before(s.until) {
		return fmt.Errorf("not asked again yet: %w", s.err)
	}
	err := r.call(ctx, address, watchTimeout, f)
	timedOut := status.Code(err) == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded)
	if timedOut && ctx.Err() == nil { // not the caller's own time
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.silent == nil {
			r.silent = map[string]silence{}
		}
		r.silent[address] = silence{until: r.now().Add(silentFor), err: err}
	}
	return err
}

// swapBase moves raw, a URL of pergent.sh that starts with from, to the base
// URL to. Any other URL is an error: the actor could not reach it. what names
// the URL.
func swapBase(what, raw, from, to string) (string, error) {
	from = strings.TrimRight(from, "/")
	path, ok := strings.CutPrefix(raw, from)
	if from == "" || !ok || !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("the %s does not start with the callback URL of the config, so an actor can't use it", what)
	}
	return strings.TrimRight(to, "/") + path, nil
}

// launch is one run, ready to start. Building it creates nothing.
type launch struct {
	kind        Kind
	name, image string
	resources   corev1.ResourceRequirements
	resultToken string
	settings    store.SubstrateSettings
	objects     runObjects
	rules       []*ateapi.EgressRule
}

// Launch starts a review, a reviewer, a judge or an API review as an actor. An
// error wraps kube.ErrAlreadyExists when a run of that name is there already,
// kube.ErrNoCapacity when no worker has room, and kube.ErrWorkerDown when the
// worker that Substrate picked does not answer. What this launch made is
// removed when it fails, and nothing else (removeCreated). A launch that
// pergent.sh refuses itself, before it creates anything, is kube.Refused. No error
// means the actor started or is still starting: a start that fails later is stored
// as the actor's status.
func (r *Runner) Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error {
	if reason := config.SubstrateImage("jobs.image", p.Image); reason != "" {
		return kube.Refused(errors.New(reason))
	}
	if err := kube.CheckReview(p); err != nil {
		return kube.Refused(err)
	}
	set, err := r.launchSettings(ctx)
	if err != nil {
		return err
	}
	p.Namespace = r.Namespace
	if p, err = r.swapReviewURLs(p, set.CallbackURL); err != nil {
		return kube.Refused(err)
	}
	rules, err := EgressRules(EgressInput{
		CallbackURL: set.CallbackURL, ClusterDomain: r.ClusterDomain, Namespace: r.Namespace, SecretName: kube.SecretName(p.Name),
		Provider: p.LLM.Provider, BaseURL: p.LLM.BaseURL,
		// --no-judge runs no model, and its Secret has no key.
		RunsModel: p.Judge == nil || !p.Judge.NoJudge,
		// An entry that needs no key runs with an empty one: the gateway
		// must put no credential on its requests.
		NoModelKey: s.LLMKey == "",
		GitURLs:    kube.CloneURLs(p),
	})
	if err != nil {
		return kube.Refused(err)
	}
	objects, err := reviewObjects(p, s, r.now().Add(kube.JobDeadline(p)))
	if err != nil {
		return err
	}
	return r.start(ctx, launch{
		kind: KindReview, name: p.Name, image: p.Image, resources: p.Resources, resultToken: s.ResultToken,
		settings: set, objects: objects, rules: rules,
	})
}

// LaunchSecurity starts a security scan as an actor, with the errors of Launch.
// The proxy of p is not used: the egress gateway is the only way out.
func (r *Runner) LaunchSecurity(ctx context.Context, p kube.SecurityJobParams, llmKey, resultToken string) error {
	if reason := config.SubstrateImage("jobs.security_image", p.Image); reason != "" {
		return kube.Refused(errors.New(reason))
	}
	if err := kube.CheckSecurity(p); err != nil {
		return kube.Refused(err)
	}
	set, err := r.launchSettings(ctx)
	if err != nil {
		return err
	}
	p.Namespace = r.Namespace
	if p.SourceURL, err = swapBase("source URL", p.SourceURL, r.CallbackURL, set.CallbackURL); err != nil {
		return kube.Refused(err)
	}
	if p.ResultURL, err = swapBase("result URL", p.ResultURL, r.CallbackURL, set.CallbackURL); err != nil {
		return kube.Refused(err)
	}
	if p.UpdateURL != "" {
		if p.UpdateURL, err = swapBase("update URL", p.UpdateURL, r.CallbackURL, set.CallbackURL); err != nil {
			return kube.Refused(err)
		}
	}
	rules, err := EgressRules(EgressInput{
		CallbackURL: set.CallbackURL, ClusterDomain: r.ClusterDomain, Namespace: r.Namespace, SecretName: kube.SecretName(p.Name),
		Provider: p.LLM.Provider, BaseURL: p.LLM.BaseURL, RunsModel: true, NoModelKey: llmKey == "",
	})
	if err != nil {
		return kube.Refused(err)
	}
	objects, err := securityObjects(p, llmKey, resultToken, r.now().Add(p.Deadline))
	if err != nil {
		return err
	}
	return r.start(ctx, launch{
		kind: KindSecurity, name: p.Name, image: p.Image, resources: p.Resources, resultToken: resultToken,
		settings: set, objects: objects, rules: rules,
	})
}

// swapReviewURLs is p with each URL of pergent.sh on the base URL to. What p
// points to is not changed.
func (r *Runner) swapReviewURLs(p kube.JobParams, to string) (kube.JobParams, error) {
	var err error
	if p.ResultURL, err = swapBase("result URL", p.ResultURL, r.CallbackURL, to); err != nil {
		return p, err
	}
	if p.GraphURL != "" {
		if p.GraphURL, err = swapBase("graph URL", p.GraphURL, r.CallbackURL, to); err != nil {
			return p, err
		}
	}
	if p.Judge != nil {
		judge := *p.Judge
		if judge.BaseURL, err = swapBase("reviewers URL", judge.BaseURL, r.CallbackURL, to); err != nil {
			return p, err
		}
		p.Judge = &judge
	}
	return p, nil
}

// start creates everything of the run. The actor run is opened first. It is the
// lock: a launch of a name that is open, or that a Delete still works on, is
// refused and touches nothing. Once it is open, a failure removes what this launch
// made and the first error is returned.
func (r *Runner) start(ctx context.Context, l launch) error {
	if l.resultToken == "" {
		return kube.Refused(errors.New("an actor needs a result token"))
	}
	done, ok := r.launching(l.name)
	if !ok {
		return fmt.Errorf("launch actor %s: its delete is not done: %w", l.name, kube.ErrAlreadyExists)
	}
	defer done()
	hash := sha256.Sum256([]byte(l.resultToken))
	run := store.ActorRun{Name: l.name, Kind: string(l.kind), Address: l.settings.Address, Atespace: l.settings.Atespace, TokenHash: hash[:]}
	err := r.Store.OpenActor(ctx, run, r.now())
	if errors.Is(err, store.ErrActorOpen) {
		return fmt.Errorf("record actor %s: %w: %w", l.name, kube.ErrAlreadyExists, err)
	}
	if err != nil {
		// Whose actor run is there now isn't known. The sweep closes it if it
		// is this one.
		return fmt.Errorf("record actor %s: %w", l.name, err)
	}
	var made created
	err = r.startOpen(ctx, l, run, &made)
	if err == nil {
		return nil
	}
	// Not the caller's context: it may be what failed.
	if cerr := r.removeCreated(context.WithoutCancel(ctx), run, &made); cerr != nil {
		return fmt.Errorf("%w (the cleanup failed too: %v)", err, cerr)
	}
	return err
}

// removeCreated is the cleanup of a launch of run that failed: it deletes what is
// in made, then closes the actor run. That stays open when something may be left.
// When no create of an actor was sent Substrate is not asked: what failed, such as a
// wrong address, would fail again and keep the name taken.
func (r *Runner) removeCreated(ctx context.Context, run store.ActorRun, made *created) error {
	var first error
	if made.actorLost {
		r.lookForActor(ctx, run, made)
	}
	if made.actor != "" {
		first = r.deleteCreatedActor(ctx, run, made.actor)
		if errors.Is(first, errOtherActor) {
			first, made.unknown = nil, true
		}
	}
	octx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	if err := r.deleteCreatedObjects(octx, run.Name, made); first == nil {
		first = err
	}
	if first != nil || made.unknown {
		return first
	}
	return r.closeRun(ctx, run.Name)
}

// lookForActor notes in made the UID of the actor of run, whose create had no clear
// answer. It sets made.unknown when it can't tell.
func (r *Runner) lookForActor(ctx context.Context, run store.ActorRun, made *created) {
	err := r.call(ctx, run.Address, watchTimeout, func(ctx context.Context, api API) error {
		actor, err := api.GetActor(ctx, &ateapi.GetActorRequest{Actor: &ateapi.ObjectRef{Atespace: run.Atespace, Name: run.Name}})
		if err == nil {
			made.actor = actor.GetMetadata().GetUid()
		}
		return err
	})
	if status.Code(err) != codes.NotFound && made.actor == "" {
		made.unknown = true
	}
}

// startOpen creates the objects and the actor of run, which is open, and starts
// the actor. It notes in made what it created.
func (r *Runner) startOpen(ctx context.Context, l launch, run store.ActorRun, made *created) error {
	if err := r.createObjects(ctx, l.name, l.objects, made); err != nil {
		return err
	}
	address, atespace := run.Address, run.Atespace
	tpl := Template(l.kind, l.image, l.resources, l.settings.CallbackURL)
	tpl.Metadata.Atespace = atespace
	err := r.call(ctx, address, callTimeout, func(ctx context.Context, api API) error {
		_, err := api.CreateActorTemplate(ctx, &ateapi.CreateActorTemplateRequest{ActorTemplate: tpl})
		return err
	})
	switch status.Code(err) {
	case codes.OK, codes.AlreadyExists:
		// The name is a hash of the content, so one that exists is the same.
	case codes.FailedPrecondition:
		return fmt.Errorf("create the actor template: Substrate is not ready for it. Check that the atespace %q exists and that the Substrate API server has --snapshot-location set: %w", atespace, err)
	default:
		return fmt.Errorf("create the actor template: %w", err)
	}

	ref := &ateapi.ObjectRef{Atespace: atespace, Name: l.name}
	spec := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: atespace, Name: l.name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: atespace, Name: tpl.Metadata.Name},
	}
	if len(l.settings.WorkerLabels) > 0 {
		spec.WorkerSelector = &ateapi.Selector{MatchLabels: l.settings.WorkerLabels}
	}
	err = r.call(ctx, address, callTimeout, func(ctx context.Context, api API) error {
		made.actorLost = true // until the answer is clear
		actor, err := api.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: spec})
		if err == nil {
			made.actor = actor.GetMetadata().GetUid()
		}
		return err
	})
	switch status.Code(err) {
	case codes.OK:
		made.actorLost, made.unknown = false, made.unknown || made.actor == ""
	case codes.AlreadyExists:
		made.actorLost, made.unknown = false, true
		return fmt.Errorf("create actor %s: %w: %w", l.name, kube.ErrAlreadyExists, err)
	case codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument, codes.NotFound, codes.FailedPrecondition:
		made.actorLost = false // refused: nothing was created
		return fmt.Errorf("create actor %s: %w", l.name, err)
	default:
		return fmt.Errorf("create actor %s: %w", l.name, err)
	}

	// Before the actor starts: with no policy it can reach nothing.
	err = r.call(ctx, address, callTimeout, func(ctx context.Context, api API) error {
		_, err := api.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{
			Actor: ref,
			EgressPolicy: &ateapi.EgressPolicy{
				Metadata: &ateapi.ResourceMetadata{Atespace: atespace, Name: policyName},
				Rules:    l.rules,
			},
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("create the egress policy of actor %s: %w", l.name, err)
	}

	return r.startActor(ctx, run)
}

// Delete removes the actor name and every object of its run, and closes its
// actor run. What is gone already is not an error. It uses the address and the
// atespace the actor was launched with, or those of the settings when there is
// no actor run. A step that fails does not stop the others, and the first error
// is returned. While a launch of that name is under way the actor run stays
// open: the launch may still create things, and the sweep finds them by it.
func (r *Runner) Delete(ctx context.Context, name string) error {
	launching, done := r.deleting(name)
	defer done()
	return r.delete(ctx, name, !launching)
}

// delete is Delete for a caller that marked the delete. closeRun says whether
// the actor run is closed at the end.
func (r *Runner) delete(ctx context.Context, name string, closeRun bool) error {
	// First: it must end too when the actor run can't be read.
	r.stopStart(name)
	run, found, err := r.Store.ActorRun(ctx, name)
	if err != nil {
		err = fmt.Errorf("read actor run %s: %w", name, err)
	} else if !found {
		var set store.SubstrateSettings
		if set, err = r.settings(ctx); err == nil {
			run.Address, run.Atespace = set.Address, set.Atespace
		}
	}
	if err != nil {
		// Where the actor is isn't known. Its credentials can go all the same.
		_ = r.removeObjects(ctx, name)
		return err
	}
	return r.remove(ctx, name, run.Address, run.Atespace, closeRun)
}

// remove deletes the actor and the objects of the run name, then closes its
// actor run if closeRun is set. The actor run stays open when a delete failed:
// no object is left without an open one, and the sweep looks only at open ones
// to try again.
func (r *Runner) remove(ctx context.Context, name, address, atespace string, closeRun bool) error {
	err := r.deleteActor(ctx, name, address, atespace, "")
	if rerr := r.removeRest(ctx, name, closeRun && err == nil); err == nil {
		err = rerr
	}
	return err
}

// removeRest is remove without the actor.
func (r *Runner) removeRest(ctx context.Context, name string, closeRun bool) error {
	if err := r.removeObjects(ctx, name); err != nil || !closeRun {
		return err
	}
	return r.closeRun(ctx, name)
}

// closeRun closes the actor run name, on a context of its own as removeObjects.
func (r *Runner) closeRun(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if err := r.Store.CloseActor(ctx, name, r.now()); err != nil {
		return fmt.Errorf("close actor run %s: %w", name, err)
	}
	return nil
}

// removeObjects is deleteObjects on a context of its own: the caller's may have
// been used up by a Substrate that didn't answer.
func (r *Runner) removeObjects(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	return r.deleteObjects(ctx, name)
}

// errOtherActor is the error of deleteCreatedActor when another actor has the name.
var errOtherActor = errors.New("another actor has the name now")

// deleteActor deletes the actor, and its egress policy with it. With a uid only
// the actor that has it is deleted, not a later one of the same name. Substrate
// answers ABORTED for a later one, so there is one try then: the next sweep lists
// again.
func (r *Runner) deleteActor(ctx context.Context, name, address, atespace, uid string) error {
	return r.tryDeleteActor(ctx, name, address, atespace, uid, uid == "")
}

// deleteCreatedActor deletes the actor that a launch of run created with uid. Its
// start may have failed a moment ago, so this tries again as a delete by name. The
// error is errOtherActor when a later actor has the name.
func (r *Runner) deleteCreatedActor(ctx context.Context, run store.ActorRun, uid string) error {
	return r.tryDeleteActor(ctx, run.Name, run.Address, run.Atespace, uid, true)
}

// tryDeleteActor is deleteActor and deleteCreatedActor. With no atespace there is
// no actor: a launch needs one before it creates anything. Substrate answers
// ABORTED while it still works on the actor, such as a start that was stopped a
// moment ago, so with again set that is tried again for a short time. With a uid
// ABORTED can also mean that another actor has the name. That does not pass, so it
// looks which one is there before it tries again.
func (r *Runner) tryDeleteActor(ctx context.Context, name, address, atespace, uid string, again bool) error {
	if atespace == "" {
		return nil
	}
	r.stopStart(name)
	wait := r.deleteRetry
	if wait <= 0 {
		wait = defaultDeleteRetry
	}
	req := &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: atespace, Name: name}}
	if uid != "" {
		req.Options = &ateapi.DeleteOptions{Uid: uid}
	}
	err := r.call(ctx, address, deleteTimeout, func(ctx context.Context, api API) error {
		for {
			_, err := api.DeleteActor(ctx, req)
			if status.Code(err) != codes.Aborted || !again {
				return err
			}
			if uid != "" {
				// A look that fails says nothing, so the delete is tried again.
				have, gerr := api.GetActor(ctx, &ateapi.GetActorRequest{Actor: req.Actor})
				if gerr == nil && have.GetMetadata().GetUid() != uid {
					return errOtherActor
				}
			}
			select {
			case <-ctx.Done():
				return err
			case <-time.After(wait):
			}
		}
	})
	if err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("delete actor %s: %w", name, err)
	}
	return nil
}
