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
	PutActorStatus(ctx context.Context, name string, tokenHash []byte, st store.ActorStatus) error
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
	// CallbackURL is callback_url of the config. The engine builds each URL of
	// a run from it, and it is the default of the Substrate callback URL.
	CallbackURL string
	Store       ActorStore
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Log gets what no caller is left to hear. Nil means slog.Default.
	Log *slog.Logger

	// Zero means defaultStartWait and defaultDeleteRetry. Tests set them.
	startWait, deleteRetry time.Duration

	mu       sync.Mutex
	launches map[string]int    // how many launches of a name are under way
	starts   map[string]*start // the starts on their way, by actor name
	work     sync.WaitGroup    // their goroutines, so a test can wait for them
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

// launchSettings is settings, refused when a field is empty or not valid: they
// may have changed since the run was sent here.
func (r *Runner) launchSettings(ctx context.Context) (store.SubstrateSettings, error) {
	set, err := r.settings(ctx)
	if err != nil {
		return store.SubstrateSettings{}, err
	}
	if reasons := set.Check(); len(reasons) > 0 {
		return store.SubstrateSettings{}, fmt.Errorf("the Substrate settings are not complete: %s", strings.Join(reasons, " "))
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
// and kube.ErrNoCapacity when no worker has room. What this launch made is
// removed when it fails. No error means the actor started or is still starting:
// a start that fails later is stored as the actor's status.
func (r *Runner) Launch(ctx context.Context, p kube.JobParams, s kube.Secrets) error {
	if reason := config.SubstrateImage("jobs.image", p.Image); reason != "" {
		return errors.New(reason)
	}
	if err := kube.CheckReview(p); err != nil {
		return err
	}
	set, err := r.launchSettings(ctx)
	if err != nil {
		return err
	}
	p.Namespace = r.Namespace
	if p, err = r.swapReviewURLs(p, set.CallbackURL); err != nil {
		return err
	}
	rules, err := EgressRules(EgressInput{
		CallbackURL: set.CallbackURL, Namespace: r.Namespace, SecretName: kube.SecretName(p.Name),
		Provider: p.LLM.Provider, BaseURL: p.LLM.BaseURL,
		// --no-judge runs no model, and its Secret has no key.
		HasModelKey: p.Judge == nil || !p.Judge.NoJudge,
		GitURLs:     kube.CloneURLs(p),
	})
	if err != nil {
		return err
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
		return errors.New(reason)
	}
	if err := kube.CheckSecurity(p); err != nil {
		return err
	}
	set, err := r.launchSettings(ctx)
	if err != nil {
		return err
	}
	p.Namespace = r.Namespace
	if p.SourceURL, err = swapBase("source URL", p.SourceURL, r.CallbackURL, set.CallbackURL); err != nil {
		return err
	}
	if p.ResultURL, err = swapBase("result URL", p.ResultURL, r.CallbackURL, set.CallbackURL); err != nil {
		return err
	}
	rules, err := EgressRules(EgressInput{
		CallbackURL: set.CallbackURL, Namespace: r.Namespace, SecretName: kube.SecretName(p.Name),
		Provider: p.LLM.Provider, BaseURL: p.LLM.BaseURL, HasModelKey: true,
	})
	if err != nil {
		return err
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

// start creates everything of the run, the credential Secret first. Once that
// exists, a failure removes all of it and the first error is returned.
func (r *Runner) start(ctx context.Context, l launch) error {
	if l.resultToken == "" {
		return errors.New("an actor needs a result token")
	}
	defer r.launching(l.name)()
	if err := r.lock(ctx, l.name, l.objects); err != nil {
		return err
	}
	// Both cleanups run on a context of their own: the caller's may be what
	// failed.
	if err := r.deleteMovedActor(ctx, l); err != nil {
		// The actor run stays as it is: it is the only trace of that actor.
		return withCleanup(err, r.removeObjects(ctx, l.name))
	}
	if err := r.startLocked(ctx, l); err != nil {
		return withCleanup(err, r.remove(context.WithoutCancel(ctx), l.name, l.settings.Address, l.settings.Atespace))
	}
	return nil
}

// withCleanup is err, with the text of a cleanup that failed too.
func withCleanup(err, cleanup error) error {
	if cleanup != nil {
		return fmt.Errorf("%w (the cleanup failed too: %v)", err, cleanup)
	}
	return err
}

// deleteMovedActor deletes the actor of an earlier launch of this name that is
// still open at another address or atespace, because the settings changed. This
// launch takes over its actor run, so nothing would find that actor again.
func (r *Runner) deleteMovedActor(ctx context.Context, l launch) error {
	old, found, err := r.Store.ActorRun(ctx, l.name)
	if err != nil {
		return fmt.Errorf("read actor run %s: %w", l.name, err)
	}
	if !found || old.Closed || old.Address == l.settings.Address && old.Atespace == l.settings.Atespace {
		return nil
	}
	if err := r.deleteActor(ctx, l.name, old.Address, old.Atespace); err != nil {
		return fmt.Errorf("an earlier actor of this run is at another address or atespace: %w", err)
	}
	return nil
}

func (r *Runner) startLocked(ctx context.Context, l launch) error {
	if err := r.createInputs(ctx, l.name, l.objects); err != nil {
		return err
	}
	address, atespace := l.settings.Address, l.settings.Atespace
	// Before the actor exists, so the sweep can always find it.
	hash := sha256.Sum256([]byte(l.resultToken))
	run := store.ActorRun{Name: l.name, Kind: string(l.kind), Address: address, Atespace: atespace, TokenHash: hash[:]}
	if err := r.Store.OpenActor(ctx, run, r.now()); err != nil {
		return fmt.Errorf("record actor %s: %w", l.name, err)
	}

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
	actor := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: atespace, Name: l.name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: atespace, Name: tpl.Metadata.Name},
	}
	if len(l.settings.WorkerLabels) > 0 {
		actor.WorkerSelector = &ateapi.Selector{MatchLabels: l.settings.WorkerLabels}
	}
	err = r.call(ctx, address, callTimeout, func(ctx context.Context, api API) error {
		_, err := api.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: actor})
		return err
	})
	switch status.Code(err) {
	case codes.OK:
	case codes.AlreadyExists:
		return fmt.Errorf("create actor %s: %w: %w", l.name, kube.ErrAlreadyExists, err)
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
// is returned.
func (r *Runner) Delete(ctx context.Context, name string) error {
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
	return r.remove(ctx, name, run.Address, run.Atespace)
}

// remove deletes the actor and the objects of the run name, then closes its
// actor run. The actor run stays open when a delete failed: the sweep looks
// only at open ones, so that is how it tries again.
func (r *Runner) remove(ctx context.Context, name, address, atespace string) error {
	err := r.deleteActor(ctx, name, address, atespace)
	if oerr := r.removeObjects(ctx, name); err == nil {
		err = oerr
	}
	if err != nil {
		return err
	}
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

// deleteActor deletes the actor, and its egress policy with it. With no
// atespace there is no actor: a launch needs one before it creates anything.
// Substrate answers ABORTED while it still works on the actor, such as a start
// that was stopped a moment ago, so that is tried again for a short time.
func (r *Runner) deleteActor(ctx context.Context, name, address, atespace string) error {
	if atespace == "" {
		return nil
	}
	r.stopStart(name)
	wait := r.deleteRetry
	if wait <= 0 {
		wait = defaultDeleteRetry
	}
	err := r.call(ctx, address, deleteTimeout, func(ctx context.Context, api API) error {
		for {
			_, err := api.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: atespace, Name: name}})
			if status.Code(err) != codes.Aborted {
				return err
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
