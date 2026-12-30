package substrate

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/inputs"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const (
	runImage      = "ghcr.io/example/pergent:v0.16.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	runID         = "7f3a9c12-0b4d-4e5f-8a6b-1c2d3e4f5a6b"
	configBase    = "https://pergent.example.com/base"
	substrateBase = "http://pergent-sh.pergent.svc:8080"
	jobsNamespace = "reviews"
)

var (
	runTime    = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	runSecrets = kube.Secrets{GitToken: "git-token-value", LLMKey: "llm-key-value", ResultToken: "result-token-value"}
)

// launchEnv is a Runner on fakes. Every write of every fake goes to log, in
// order, as "<what> <name>".
type launchEnv struct {
	*Runner
	API      // the calls a launch does not make: a nil pointer panic if it does
	kube     *fake.Clientset
	settings store.SubstrateSettings
	rows     map[string]store.ActorRun

	mu  sync.Mutex
	log []string
	// fail is the error of a step, by the first words of its log entry.
	fail map[string]error
	// noDeadline are the API calls that came with no deadline.
	noDeadline []string
	addresses  []string
	ctxErr     error // the context's state at the first delete

	// resume and remove, when set, answer ResumeActor and DeleteActor.
	resume, remove func(ctx context.Context) error
	statuses       []actorStatus

	// What the watch side and the sweep read. actors is what Substrate holds,
	// in the order it lists them, pageSize of them a page (0 is all).
	actors   []*ateapi.Actor
	pageSize int
	noPolicy bool          // the actors have no egress policy
	noUIDs   bool          // nothing that is created gets a UID
	asked    func()        // called by GetActor, when set
	getLimit time.Duration // the time that the last GetActor had
	owners   map[string]store.ActorOwner
	owner    func()               // called by ActorOwner, when set
	opened   map[string]time.Time // when an actor run was opened, if not at runTime

	template *ateapi.ActorTemplate
	actor    *ateapi.Actor
	policy   *ateapi.CreateActorEgressPolicyRequest
	deleted  []*ateapi.ObjectRef
	uids     []string // the UID each DeleteActor asked for
	hang     []string // DeleteActor of these names gets no answer
}

// actorStatus is one PutActorStatus call.
type actorStatus struct {
	name      string
	tokenHash []byte
	store.ActorStatus
}

// ctxKube is a clientset whose deletes fail when their context or its term ended,
// as the real one's. The fake clientset ignores the context.
type ctxKube struct{ kubernetes.Interface }

type ctxCore struct{ typedcorev1.CoreV1Interface }

type ctxSecrets struct{ typedcorev1.SecretInterface }

type ctxConfigMaps struct{ typedcorev1.ConfigMapInterface }

func (k ctxKube) CoreV1() typedcorev1.CoreV1Interface { return ctxCore{k.Interface.CoreV1()} }

func (c ctxCore) Secrets(ns string) typedcorev1.SecretInterface {
	return ctxSecrets{c.CoreV1Interface.Secrets(ns)}
}

func (c ctxCore) ConfigMaps(ns string) typedcorev1.ConfigMapInterface {
	return ctxConfigMaps{c.CoreV1Interface.ConfigMaps(ns)}
}

func (s ctxSecrets) Delete(ctx context.Context, name string, o metav1.DeleteOptions) error {
	if err := errors.Join(ctx.Err(), lease.Check(ctx)); err != nil {
		return err
	}
	return s.SecretInterface.Delete(ctx, name, o)
}

func (c ctxConfigMaps) Delete(ctx context.Context, name string, o metav1.DeleteOptions) error {
	if err := errors.Join(ctx.Err(), lease.Check(ctx)); err != nil {
		return err
	}
	return c.ConfigMapInterface.Delete(ctx, name, o)
}

func newLaunchEnv(t *testing.T, objects ...runtime.Object) *launchEnv {
	t.Helper()
	e := &launchEnv{
		kube: fake.NewClientset(objects...),
		settings: store.SubstrateSettings{Atespace: "pergent", CallbackURL: substrateBase + "/",
			WorkerLabels: map[string]string{"pool": "reviews"}},
		rows: map[string]store.ActorRun{},
		fail: map[string]error{},
	}
	e.kube.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		name := ""
		switch a := a.(type) {
		case k8stesting.CreateAction:
			name = a.GetObject().(metav1.Object).GetName()
		case k8stesting.DeleteAction:
			name = a.GetName()
		}
		err := e.step(a.GetVerb() + " " + a.GetResource().Resource + " " + name)
		if err == nil {
			err = e.checkUID(a)
		}
		return err != nil, nil, err
	})
	e.Runner = &Runner{
		Clients: func(_ context.Context, address string) (API, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.addresses = append(e.addresses, address)
			return e, e.fail["connect"]
		},
		Kube: ctxKube{e.kube}, Namespace: jobsNamespace, CallbackURL: configBase, Store: e,
		ClusterDomain: "k8s.example.org",
		Now:           func() time.Time { return runTime },
	}
	return e
}

// uidOf is the UID that the fakes give what a launch creates under name.
func uidOf(name string) string { return "uid-" + name }

// checkUID does what the API server does with UIDs: it gives one to each object
// it creates, and refuses a delete that names another one than the object has.
func (e *launchEnv) checkUID(a k8stesting.Action) error {
	switch a := a.(type) {
	case k8stesting.CreateActionImpl:
		if o := a.GetObject().(metav1.Object); !e.noUIDs {
			o.SetUID(types.UID(uidOf(o.GetName())))
		}
	case k8stesting.DeleteActionImpl:
		if a.DeleteOptions.Preconditions == nil {
			return nil
		}
		o, err := e.kube.Tracker().Get(a.GetResource(), a.GetNamespace(), a.GetName())
		if err != nil {
			return err
		}
		if uid := a.DeleteOptions.Preconditions.UID; uid != nil && *uid != o.(metav1.Object).GetUID() {
			return apierrors.NewConflict(a.GetResource().GroupResource(), a.GetName(), errors.New("the UID does not match"))
		}
	}
	return nil
}

// objectDeletes maps the name of each object that a delete asked for to the UID
// the delete named, "" for none.
func (e *launchEnv) objectDeletes() map[string]string {
	out := map[string]string{}
	for _, a := range e.kube.Actions() {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok {
			out[d.GetName()] = ""
			if p := d.DeleteOptions.Preconditions; p != nil && p.UID != nil {
				out[d.GetName()] = string(*p.UID)
			}
		}
	}
	return out
}

// step logs what and returns the error set for it, by its first words.
func (e *launchEnv) step(what string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log = append(e.log, what)
	for step, err := range e.fail {
		if strings.HasPrefix(what+" ", step+" ") {
			return err
		}
	}
	return nil
}

func (e *launchEnv) call(ctx context.Context, what string) error {
	if _, ok := ctx.Deadline(); !ok {
		e.mu.Lock()
		e.noDeadline = append(e.noDeadline, what)
		e.mu.Unlock()
	}
	return e.step(what)
}

func (e *launchEnv) CreateActorTemplate(ctx context.Context, in *ateapi.CreateActorTemplateRequest, _ ...grpc.CallOption) (*ateapi.ActorTemplate, error) {
	e.template = in.ActorTemplate
	return in.ActorTemplate, e.call(ctx, "CreateActorTemplate")
}

func (e *launchEnv) CreateActor(ctx context.Context, in *ateapi.CreateActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	e.actor = in.Actor
	made := proto.Clone(in.Actor).(*ateapi.Actor)
	if !e.noUIDs {
		made.Metadata.Uid = uidOf(made.Metadata.Name)
	}
	return made, e.call(ctx, "CreateActor")
}

func (e *launchEnv) CreateActorEgressPolicy(ctx context.Context, in *ateapi.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	e.policy = in
	return in.EgressPolicy, e.call(ctx, "CreateActorEgressPolicy")
}

func (e *launchEnv) ResumeActor(ctx context.Context, _ *ateapi.ResumeActorRequest, _ ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	err := e.call(ctx, "ResumeActor")
	if e.resume != nil {
		err = e.resume(ctx)
	}
	return &ateapi.ResumeActorResponse{}, err
}

func (e *launchEnv) DeleteActor(ctx context.Context, in *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err // as the guard of the real client: nothing is sent
	}
	e.deleted = append(e.deleted, in.Actor)
	e.uids = append(e.uids, in.Options.GetUid())
	if slices.Contains(e.hang, in.Actor.Name) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	e.ctxErr = ctx.Err()
	err := e.call(ctx, "DeleteActor")
	if e.remove != nil {
		err = e.remove(ctx)
	}
	if err == nil {
		e.actors = slices.DeleteFunc(slices.Clone(e.actors), func(a *ateapi.Actor) bool {
			return a.Metadata.Name == in.Actor.Name && a.Metadata.Atespace == in.Actor.Atespace
		})
	}
	return &ateapi.Actor{}, err
}

func (e *launchEnv) SubstrateSettings(context.Context) (store.SubstrateSettings, error) {
	return e.settings, e.fail["settings"]
}

func (e *launchEnv) OpenActor(_ context.Context, a store.ActorRun, now time.Time) error {
	if !now.Equal(runTime) {
		return errors.New("wrong time")
	}
	// As the SQL: an open row is left as it is, a closed one is replaced and
	// its statuses go.
	if err := e.step("OpenActor " + a.Name); err != nil {
		return err
	}
	if old, ok := e.rows[a.Name]; ok && !old.Closed {
		return store.ErrActorOpen
	}
	e.rows[a.Name] = a
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statuses = slices.DeleteFunc(e.statuses, func(st actorStatus) bool { return st.name == a.Name })
	return nil
}

func (e *launchEnv) PutActorStatus(ctx context.Context, name string, tokenHash []byte, st store.ActorStatus) (store.ActorStatus, error) {
	if err := ctx.Err(); err != nil {
		return store.ActorStatus{}, err
	}
	if err := e.step("PutActorStatus"); err != nil {
		return store.ActorStatus{}, err
	}
	// As the SQL: the first status of a step stays.
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, have := range e.statuses {
		if have.name == name && have.Step == st.Step {
			return have.ActorStatus, nil
		}
	}
	e.statuses = append(e.statuses, actorStatus{name, tokenHash, st})
	return st, nil
}

func (e *launchEnv) CloseActor(ctx context.Context, name string, _ time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a, ok := e.rows[name]; ok {
		a.Closed = true
		e.rows[name] = a
	}
	return e.step("CloseActor " + name)
}

func (e *launchEnv) ActorRun(_ context.Context, name string) (store.ActorRun, bool, error) {
	a, ok := e.rows[name]
	return a, ok, e.fail["ActorRun"]
}

// objects lists the names left in the Jobs namespace, and fails for any in
// another one.
func (e *launchEnv) objects(t *testing.T) []string {
	t.Helper()
	var names []string
	secrets, err := e.kube.CoreV1().Secrets("").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	maps, err := e.kube.CoreV1().ConfigMaps("").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	add := func(ns, name string) {
		if ns != jobsNamespace {
			t.Errorf("%s is in the namespace %q", name, ns)
		}
		names = append(names, name)
	}
	for _, s := range secrets.Items {
		add(s.Namespace, s.Name)
	}
	for _, m := range maps.Items {
		add(m.Namespace, m.Name)
	}
	slices.Sort(names)
	return names
}

func (e *launchEnv) secret(t *testing.T, name string) *corev1.Secret {
	t.Helper()
	s, err := e.kube.CoreV1().Secrets(jobsNamespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *launchEnv) inputs(t *testing.T, name string) map[string]string {
	t.Helper()
	m, err := e.kube.CoreV1().ConfigMaps(jobsNamespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return m.Data
}

// writes is the log without the reads the helpers above made.
func (e *launchEnv) writes() []string {
	return slices.DeleteFunc(slices.Clone(e.log), func(s string) bool {
		return strings.HasPrefix(s, "list ") || strings.HasPrefix(s, "get ")
	})
}

func reviewParams() kube.JobParams {
	return kube.JobParams{
		Name: kube.JobName(runID), RunID: runID, Image: runImage,
		Timeout: 10 * time.Minute, CloneAllowance: 2 * time.Minute, Concurrency: 4, MaxTurns: 40,
		RepoURL: "https://gitlab.example.com/acme/widgets.git", ChangeRef: "refs/merge-requests/42/head",
		TargetBranch: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		GitUsername: "deploy", ResultURL: configBase + "/runs/" + runID + "/result",
		LLM:          config.LLM{Provider: "anthropic", Model: "claude-sonnet-4"},
		Inputs:       &inputs.Inputs{Skills: map[string][]byte{"security": []byte("# security\n")}},
		LinkedClones: []kube.LinkedClone{{Dir: "linked-1", CloneURL: "https://git.example.org/acme/api.git"}},
		GraphURL:     configBase + "/runs/" + runID + "/graph", GraphImage: "ghcr.io/example/pergent.sh:v1.0.0",
	}
}

func apiReviewParams() kube.JobParams {
	p := reviewParams()
	p.RepoURL, p.ChangeRef, p.TargetBranch, p.GitUsername = "", "", "", ""
	p.LinkedClones, p.GraphURL, p.GraphImage = nil, "", ""
	p.Import, p.APIClient = []byte("blob\nmark :1\ndata 2\nhi\n"), "ci"
	return p
}

func judgeParams() kube.JobParams {
	p := reviewParams()
	p.Reviewer = kube.ReviewerJudge
	p.Judge = &kube.JudgeParams{BaseURL: configBase + "/runs/" + runID + "/reviewers", Reviewers: []int{1, 2}}
	return p
}

func scanParams() kube.SecurityJobParams {
	const id = "9b1e7c20-4d3a-4f8b-a5c6-0e2d1f3a4b5c"
	return kube.SecurityJobParams{
		Name: kube.SecurityJobName(id), ScanID: id, Image: runImage, Commit: strings.Repeat("c", 40),
		SourceURL: configBase + "/security-scans/" + id + "/source",
		ResultURL: configBase + "/security-scans/" + id + "/result",
		UpdateURL: configBase + "/security-scans/" + id + "/update",
		LLM:       config.LLM{Provider: "openai", Model: "gpt-5", BaseURL: "https://llm.example.com/v1"},
		Timeout:   90 * time.Minute, Deadline: 100 * time.Minute,
		Proxy: "http://user:proxy-password@proxy.example.com:3128", Prior: []byte(`{"version":1}`),
	}
}

// headerKeys maps "<host> <header>" of each rule to the Secret key it reads.
// It fails for a rule that names a key the Secret has not.
func headerKeys(t *testing.T, rules []*ateapi.EgressRule, sec *corev1.Secret) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range flatten(t, rules) {
		for _, h := range f.Headers {
			key, ok := strings.CutPrefix(h.URI, "ate-secret://k8s.io/default/"+jobsNamespace+"/"+sec.Name+"/")
			if _, has := sec.Data[key]; !ok || !has {
				t.Errorf("the rule of %s reads %s, which the run's Secret has not", f.Host, h.URI)
			}
			out[f.Host+" "+h.Header] = key
		}
	}
	return out
}

func TestLaunchOrder(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"OpenActor " + p.Name, "create secrets " + p.Name + "-secrets", "create configmaps " + p.Name + "-inputs",
		"CreateActorTemplate", "CreateActor", "CreateActorEgressPolicy", "ResumeActor",
	}
	if !slices.Equal(e.writes(), want) {
		t.Errorf("steps = %v\nwant %v", e.writes(), want)
	}
	if len(e.noDeadline) != 0 {
		t.Errorf("calls with no deadline: %v", e.noDeadline)
	}
	if slices.ContainsFunc(e.addresses, func(a string) bool { return a != store.DefaultSubstrateAddress }) || len(e.addresses) != 4 {
		t.Errorf("addresses = %v, want the default one, asked again for each call", e.addresses)
	}

	hash := sha256.Sum256([]byte(runSecrets.ResultToken))
	if got, want := e.rows[p.Name], (store.ActorRun{Name: p.Name, Kind: "review", Address: store.DefaultSubstrateAddress,
		Atespace: "pergent", TokenHash: hash[:]}); !reflect.DeepEqual(got, want) {
		t.Errorf("actor run = %+v, want %+v", got, want)
	}

	sec := e.secret(t, p.Name+"-secrets")
	if got, want := string(sec.Data["git-basic"]), base64.StdEncoding.EncodeToString([]byte("deploy:git-token-value")); got != want {
		t.Errorf("git-basic = %q, want %q", got, want)
	}
	// 10 minutes, 2 to deliver and 2 to clone.
	if got := sec.Annotations["pergent.sh/deadline"]; got != "2026-12-13T10:18:00Z" {
		t.Errorf("deadline = %q", got)
	}
	if len(sec.OwnerReferences) != 0 || sec.Labels["pergent.sh/run"] != runID {
		t.Errorf("secret metadata = %+v", sec.ObjectMeta)
	}

	if e.template.Metadata.Atespace != "pergent" || !strings.HasPrefix(e.template.Metadata.Name, "pergent-review-") {
		t.Errorf("template metadata = %v", e.template.Metadata)
	}
	if cmd := e.template.Containers[0].Command; cmd[2] != "--base-url="+substrateBase {
		t.Errorf("template command = %v", cmd)
	}
	a := e.actor
	if a.Metadata.Atespace != "pergent" || a.Metadata.Name != p.Name || a.ActorTemplate.Atespace != "pergent" ||
		a.ActorTemplate.Name != e.template.Metadata.Name || !maps.Equal(a.WorkerSelector.GetMatchLabels(), e.settings.WorkerLabels) {
		t.Errorf("actor = %v", a)
	}
	pol := e.policy
	if pol.Actor.Name != p.Name || pol.Actor.Atespace != "pergent" || pol.EgressPolicy.Metadata.Name != "default" ||
		pol.EgressPolicy.Metadata.Atespace != "pergent" {
		t.Errorf("policy = %v", pol)
	}
	checkRulesLikeSubstrate(t, pol.EgressPolicy.Rules)
	if got, want := headerKeys(t, pol.EgressPolicy.Rules, sec), map[string]string{
		"pergent-sh.pergent.svc,pergent-sh.pergent.svc.k8s.example.org Authorization": "result-token", "api.anthropic.com x-api-key": "llm-api-key",
		"gitlab.example.com Authorization": "git-basic", "git.example.org Authorization": "git-basic",
	}; !maps.Equal(got, want) {
		t.Errorf("rules = %v\nwant %v", got, want)
	}
}

// Each kind of run stores the spec its actor is built from: every file it
// names is in the object it names, every URL of pergent.sh is the one actors
// use, and nothing in it is a secret.
func TestLaunchBundle(t *testing.T) {
	t.Parallel()
	noJudge := judgeParams()
	noJudge.Judge.NoJudge = true
	review := func(p kube.JobParams, s kube.Secrets) func(*launchEnv) (string, error) {
		return func(e *launchEnv) (string, error) { return p.Name, e.Launch(t.Context(), p, s) }
	}
	// A model entry that needs no key has a base URL and runs with an empty
	// key: its host is allowed, and no rule reads the model key.
	const keylessURL = "https://llm.example.com/v1"
	keylessReview, keylessJudge, keylessScan := reviewParams(), judgeParams(), scanParams()
	keylessReview.LLM.BaseURL, keylessJudge.LLM.BaseURL, keylessScan.LLM.BaseURL = keylessURL, keylessURL, keylessURL
	keyless := kube.Secrets{GitToken: runSecrets.GitToken, ResultToken: runSecrets.ResultToken}
	noUpdate := scanParams()
	noUpdate.UpdateURL = ""
	for name, c := range map[string]struct {
		launch   func(*launchEnv) (string, error)
		files    int // mounts read from the files Secret
		deadline string
		keys     []string // what the egress rules inject
		bare     string   // the host allowed with no credential
	}{
		"review":     {review(reviewParams(), runSecrets), 0, "2026-12-13T10:18:00Z", []string{"git-basic", "git-basic", "llm-api-key", "result-token"}, ""},
		"api review": {review(apiReviewParams(), kube.Secrets{LLMKey: "llm-key-value", ResultToken: "result-token-value"}), 1, "2026-12-13T10:18:00Z", []string{"llm-api-key", "result-token"}, ""},
		// 10 minutes, 2 for the results, 6 to deliver and 2 to clone.
		"judge":    {review(judgeParams(), runSecrets), 0, "2026-12-13T10:20:00Z", []string{"git-basic", "llm-api-key", "result-token"}, ""},
		"no judge": {review(noJudge, runSecrets), 0, "2026-12-13T10:20:00Z", []string{"git-basic", "result-token"}, ""},
		"scan": {func(e *launchEnv) (string, error) {
			return scanParams().Name, e.LaunchSecurity(t.Context(), scanParams(), "llm-key-value", "result-token-value")
		}, 1, "2026-12-13T11:40:00Z", []string{"llm-api-key", "result-token"}, ""},
		"keyless review": {review(keylessReview, keyless), 0, "2026-12-13T10:18:00Z", []string{"git-basic", "git-basic", "result-token"}, "llm.example.com"},
		"keyless judge":  {review(keylessJudge, keyless), 0, "2026-12-13T10:20:00Z", []string{"git-basic", "result-token"}, "llm.example.com"},
		"keyless scan": {func(e *launchEnv) (string, error) {
			return keylessScan.Name, e.LaunchSecurity(t.Context(), keylessScan, "", "result-token-value")
		}, 1, "2026-12-13T11:40:00Z", []string{"result-token"}, "llm.example.com"},
		"scan with no update URL": {func(e *launchEnv) (string, error) {
			return noUpdate.Name, e.LaunchSecurity(t.Context(), noUpdate, "llm-key-value", "result-token-value")
		}, 1, "2026-12-13T11:40:00Z", []string{"llm-api-key", "result-token"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			run, err := c.launch(e)
			if err != nil {
				t.Fatal(err)
			}
			data, sec := e.inputs(t, run+"-inputs"), e.secret(t, run+"-secrets")
			raw := data["actor-bundle.json"]
			secrets := []string{"proxy-password", "-token-value", "llm-key-value"}
			for k, v := range sec.Data {
				if k != "prior" && len(v) > 0 {
					secrets = append(secrets, string(v))
				}
			}
			for _, s := range secrets {
				if strings.Contains(raw, s) {
					t.Errorf("the bundle has the secret %q", s)
				}
			}
			if strings.Contains(raw, configBase) {
				t.Errorf("the bundle has a URL of the config's callback URL:\n%s", raw)
			}
			var spec kube.ActorSpec
			if err := json.Unmarshal([]byte(raw), &spec); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(spec.Args, func(a string) bool { return strings.HasPrefix(a, "--result-url="+substrateBase+"/") }) {
				t.Errorf("args = %v", spec.Args)
			}
			if spec.Args[0] == "scan" {
				want := substrateBase + "/security-scans/" + scanParams().ScanID + "/update"
				got, ok := spec.Env["PERGENT_SCAN_UPDATE_URL"]
				if name == "scan with no update URL" {
					if ok {
						t.Errorf("PERGENT_SCAN_UPDATE_URL = %q; want none", got)
					}
				} else if got != want {
					t.Errorf("PERGENT_SCAN_UPDATE_URL = %q, want %q", got, want)
				}
			}
			for _, d := range spec.Downloads {
				if !strings.HasPrefix(d.URL, substrateBase+"/runs/") {
					t.Errorf("download = %+v", d)
				}
			}
			files := 0
			for _, m := range spec.Mounts {
				ok := false
				switch m.Object {
				case kube.MountConfigMap:
					_, ok = data[m.Key]
				case kube.MountFiles:
					files++
					ok = len(e.secret(t, run+"-files").Data[m.Key]) > 0
				}
				if !ok {
					t.Errorf("the mount %+v has no content", m)
				}
			}
			if files != c.files {
				t.Errorf("%d mounts from the files Secret, want %d", files, c.files)
			}
			if _, ok := sec.Data["prior"]; ok {
				t.Error("the credential Secret holds the prior file")
			}
			if got := sec.Annotations["pergent.sh/deadline"]; got != c.deadline {
				t.Errorf("deadline = %q, want %q", got, c.deadline)
			}
			keys := slices.Sorted(maps.Values(headerKeys(t, e.policy.EgressPolicy.Rules, sec)))
			if !slices.Equal(keys, c.keys) {
				t.Errorf("injected keys = %v, want %v", keys, c.keys)
			}
			if got := flatten(t, e.policy.EgressPolicy.Rules)[0].Host; got != "pergent-sh.pergent.svc,pergent-sh.pergent.svc.k8s.example.org" {
				t.Errorf("callback rule names %q; want the full name of the Service too", got)
			}
			if _, ok := sec.Data[KeyGitBasic]; ok != slices.Contains(c.keys, KeyGitBasic) {
				t.Errorf("git-basic in the Secret: %v", ok)
			}
			checkRulesLikeSubstrate(t, e.policy.EgressPolicy.Rules)
			var bare []string
			for _, f := range flatten(t, e.policy.EgressPolicy.Rules) {
				if f.NoEffects {
					bare = append(bare, f.Host)
				}
			}
			if c.bare != "" && !slices.Equal(bare, []string{c.bare}) || c.bare == "" && len(bare) != 0 {
				t.Errorf("hosts with no credential = %v, want %q", bare, c.bare)
			}
		})
	}
}

// Any failure after the actor run is open removes what the launch made, and the
// launch error is the one returned, also when the caller's context is gone. After a
// create with no clear answer the cleanup looks, and here nothing was made.
func TestLaunchCleansUp(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	denied := status.Error(codes.PermissionDenied, "no role on this atespace")
	secrets, configMaps := corev1.Resource("secrets"), corev1.Resource("configmaps")
	for _, c := range []struct {
		name, step string
		err        error
		deletes    int // only an actor that this launch made is deleted
	}{
		{"secret", "create secrets", apierrors.NewForbidden(secrets, "x", boom), 0},
		{"secret, no clear answer", "create secrets", boom, 0},
		{"inputs", "create configmaps", apierrors.NewConflict(configMaps, "x", boom), 0},
		{"inputs, no clear answer", "create configmaps", apierrors.NewTimeoutError("try later", 1), 0},
		{"files", "create secrets pergent-review-7f3a9c120b4d-files", apierrors.NewTooManyRequests("slow down", 1), 0},
		{"files, no clear answer", "create secrets pergent-review-7f3a9c120b4d-files", apierrors.NewInternalError(boom), 0},
		{"connect", "connect", boom, 0},
		{"template", "CreateActorTemplate", boom, 0},
		{"template refused", "CreateActorTemplate", denied, 0},
		{"actor refused", "CreateActor", denied, 0},
		{"actor", "CreateActor", boom, 0},
		{"actor, no clear answer", "CreateActor", status.Error(codes.Unavailable, "connection lost"), 0},
		{"policy", "CreateActorEgressPolicy", boom, 1},
		{"start", "ResumeActor", boom, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), apiReviewParams()
			e.fail[c.step] = c.err
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.step != "ResumeActor" {
				cancel() // a launch that waits for the start would end with it
			}
			err := e.Launch(ctx, p, runSecrets)
			if !errors.Is(err, c.err) || errors.Is(err, kube.ErrNoCapacity) || errors.Is(err, kube.ErrAlreadyExists) {
				t.Errorf("err = %v", err)
			}
			if got := e.objects(t); len(got) != 0 {
				t.Errorf("left behind: %v", got)
			}
			for name, uid := range e.objectDeletes() {
				if uid != uidOf(name) {
					t.Errorf("%s was deleted with the UID %q", name, uid)
				}
			}
			if len(e.deleted) != c.deletes || e.ctxErr != nil || slices.ContainsFunc(e.uids, func(uid string) bool { return uid != uidOf(p.Name) }) {
				t.Errorf("DeleteActor calls: %d, want %d, UIDs %v, context: %v", len(e.deleted), c.deletes, e.uids, e.ctxErr)
			}
			if !e.rows[p.Name].Closed {
				t.Errorf("the actor run was not closed: %v", e.log)
			}
		})
	}
}

// Something has the name of an object already, although nobody held the name of
// the run. The launch removes what it made and leaves the other one, and the actor
// run stays open for the engine's Delete.
func TestAFailedActorLaunchKeepsALeftover(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"-secrets", "-inputs", "-files"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			p := apiReviewParams()
			meta := metav1.ObjectMeta{Name: p.Name + kind, Namespace: jobsNamespace, UID: "uid-old"}
			var old runtime.Object = &corev1.Secret{ObjectMeta: meta}
			if kind == "-inputs" {
				old = &corev1.ConfigMap{ObjectMeta: meta}
			}
			e := newLaunchEnv(t, old)
			if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) || !apierrors.IsAlreadyExists(err) {
				t.Errorf("err = %v, want the leftover named", err)
			}
			if got := e.objects(t); !slices.Equal(got, []string{p.Name + kind}) {
				t.Errorf("left = %v, want only the leftover", got)
			}
			if _, asked := e.objectDeletes()[p.Name+kind]; asked {
				t.Errorf("deletes = %v, want none of the leftover", e.objectDeletes())
			}
			if len(e.deleted) != 0 || e.rows[p.Name].Closed {
				t.Errorf("%d DeleteActor calls, closed = %v", len(e.deleted), e.rows[p.Name].Closed)
			}

			// What the engine does next.
			if err := e.Delete(t.Context(), p.Name); err != nil || len(e.objects(t)) != 0 || !e.rows[p.Name].Closed {
				t.Fatalf("Delete: %v, left %v, closed = %v", err, e.objects(t), e.rows[p.Name].Closed)
			}
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Errorf("launch again: %v", err)
			}
		})
	}
}

func TestAFailedActorLaunchDeletesWhatItMade(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	refused := apierrors.NewForbidden(corev1.Resource("configmaps"), p.Name+"-inputs", errors.New("quota"))
	e.fail["create configmaps"] = refused
	err := e.Launch(t.Context(), p, runSecrets)
	if want := "create the inputs of actor " + p.Name + ": " + refused.Error(); err == nil || err.Error() != want {
		t.Errorf("err = %v, want only %q", err, want)
	}
	secret := p.Name + "-secrets"
	if got, want := e.objectDeletes(), map[string]string{secret: uidOf(secret)}; !maps.Equal(got, want) {
		t.Errorf("deletes = %v, want %v", got, want)
	}
	if got := e.objects(t); len(got) != 0 || !e.rows[p.Name].Closed {
		t.Errorf("left %v, closed = %v", got, e.rows[p.Name].Closed)
	}
	delete(e.fail, "create configmaps")
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch again: %v", err)
	}
}

// The pod froze during the start, and the next leader put its own objects and
// its own actor under the names. The late cleanup touches none of them.
func TestAFailedActorLaunchLeavesWhatAnotherMade(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), apiReviewParams()
	other := actorIn(p.Name, stateRunning, 2)
	other.Metadata.Uid = "uid-other"
	full := status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	e.resume = func(context.Context) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.actors = []*ateapi.Actor{other}
		meta := func(kind string) metav1.ObjectMeta {
			return metav1.ObjectMeta{Name: p.Name + kind, Namespace: jobsNamespace, UID: "uid-other"}
		}
		for resource, o := range map[string][]runtime.Object{
			"secrets":    {&corev1.Secret{ObjectMeta: meta("-secrets")}, &corev1.Secret{ObjectMeta: meta("-files")}},
			"configmaps": {&corev1.ConfigMap{ObjectMeta: meta("-inputs")}},
		} {
			for _, o := range o {
				if err := e.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource(resource), o, jobsNamespace); err != nil {
					t.Error(err)
				}
			}
		}
		return full
	}
	e.remove = func(context.Context) error { return status.Error(codes.Aborted, "the uid does not match") }
	err := e.Launch(t.Context(), p, runSecrets)
	if !errors.Is(err, kube.ErrNoCapacity) || strings.Contains(err.Error(), "cleanup") {
		t.Errorf("err = %v, want only the one of the start", err)
	}
	if got, want := e.objects(t), []string{p.Name + "-files", p.Name + "-inputs", p.Name + "-secrets"}; !slices.Equal(got, want) {
		t.Errorf("left = %v, want %v", got, want)
	}
	if !slices.Equal(e.uids, []string{uidOf(p.Name)}) {
		t.Errorf("DeleteActor asked for %v, want one try with the UID of the own actor", e.uids)
	}
	if e.rows[p.Name].Closed {
		t.Error("the actor run was closed, so the sweep would not find what is there")
	}
}

// Substrate still works on an actor whose start just failed, and says ABORTED.
// The cleanup tries again, so a launch with no capacity leaves no actor behind.
func TestAFailedActorLaunchTriesTheDeleteAgain(t *testing.T) {
	t.Parallel()
	for name, look := range map[string]error{"the actor is there": nil, "the look fails": status.Error(codes.Unavailable, "try later")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			e.deleteRetry = time.Nanosecond
			e.fail["ResumeActor"] = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
			e.fail["GetActor"] = look
			own := actorIn(p.Name, stateSuspended, 1)
			own.Metadata.Uid = uidOf(p.Name)
			e.actors = []*ateapi.Actor{own}
			e.remove = func(context.Context) error {
				if len(e.uids) < 3 {
					return status.Error(codes.Aborted, "another operation is in progress for this actor")
				}
				return nil
			}
			if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrNoCapacity) || strings.Contains(err.Error(), "cleanup") {
				t.Errorf("err = %v", err)
			}
			if uid := uidOf(p.Name); !slices.Equal(e.uids, []string{uid, uid, uid}) {
				t.Errorf("DeleteActor asked for %v, want 3 tries with the UID", e.uids)
			}
			if len(e.actors) != 0 || len(e.objects(t)) != 0 || !e.rows[p.Name].Closed {
				t.Errorf("left %v and %v, closed = %v", e.actors, e.objects(t), e.rows[p.Name].Closed)
			}
		})
	}
}

// loseAnswer makes the create of the object name with that suffix, or of the actor
// for "", work and its answer get lost. What it made has the UID "uid-lost".
func (e *launchEnv) loseAnswer(t *testing.T, name, suffix string) (lost error) {
	if suffix == "" {
		lost = status.Error(codes.Unavailable, "connection lost")
		e.fail["CreateActor"] = lost
		made := actorIn(name, stateSuspended, 1)
		made.Metadata.Uid = "uid-lost"
		e.actors = []*ateapi.Actor{made}
		return lost
	}
	lost = apierrors.NewTimeoutError("the request did not complete in time", 1)
	e.kube.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		o := a.(k8stesting.CreateAction).GetObject()
		if m := o.(metav1.Object); m.GetName() != name+suffix {
			return false, nil, nil
		} else {
			m.SetUID("uid-lost")
		}
		if err := e.kube.Tracker().Create(a.GetResource(), o, a.GetNamespace()); err != nil {
			t.Error(err)
		}
		return true, nil, lost
	})
	return lost
}

// The answer to a create was lost, and the create was done. The cleanup looks for
// what it made and deletes exactly that, so the name is free again and the engine
// reads the launch as one that left nothing (actorLeft).
func TestAFailedActorLaunchFindsWhatALostCreateMade(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"", "-secrets", "-inputs", "-files"} {
		t.Run("create"+suffix, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), apiReviewParams()
			lost := e.loseAnswer(t, p.Name, suffix)
			err := e.Launch(t.Context(), p, runSecrets)
			if !errors.Is(err, lost) || errors.Is(err, kube.ErrAlreadyExists) || strings.Contains(err.Error(), "cleanup") {
				t.Errorf("err = %v, want only the one of the create", err)
			}
			if len(e.objects(t)) != 0 || len(e.actors) != 0 || !e.rows[p.Name].Closed {
				t.Errorf("left %v and %v, closed = %v", e.objects(t), e.actors, e.rows[p.Name].Closed)
			}
			var actors []string
			if suffix == "" {
				actors = []string{"uid-lost"}
			}
			if !slices.Equal(e.uids, actors) {
				t.Errorf("DeleteActor asked for %v, want %v", e.uids, actors)
			}
			for name, uid := range e.objectDeletes() {
				want := uidOf(name)
				if suffix != "" && name == p.Name+suffix {
					want = "uid-lost"
				}
				if uid != want {
					t.Errorf("%s was deleted with the UID %q, want %q", name, uid, want)
				}
			}
		})
	}
}

// The look fails too. What the lost create made stays, with the open actor run. A
// new launch is refused, and the Delete by name of the engine, or the sweep,
// removes it.
func TestAFailedActorLaunchWithALostAnswer(t *testing.T) {
	t.Parallel()
	for suffix, look := range map[string]string{"": "GetActor", "-secrets": "get secrets"} {
		for _, by := range []string{"engine", "sweep"} {
			t.Run(look+", "+by, func(t *testing.T) {
				t.Parallel()
				e, p := newLaunchEnv(t), reviewParams()
				lost := e.loseAnswer(t, p.Name, suffix)
				e.fail[look] = status.Error(codes.Unavailable, "connection lost")
				var left []string
				actors := len(e.actors)
				if suffix != "" {
					left = []string{p.Name + suffix}
				}
				if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, lost) || strings.Contains(err.Error(), "cleanup") {
					t.Errorf("err = %v", err)
				}
				if got := e.objects(t); !slices.Equal(got, left) || len(e.actors) != actors || len(e.deleted) != 0 || e.rows[p.Name].Closed {
					t.Errorf("left %v, want %v; %d DeleteActor calls, closed = %v", got, left, len(e.deleted), e.rows[p.Name].Closed)
				}
				if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) {
					t.Errorf("launch again: %v, want it refused", err)
				}
				delete(e.fail, look)
				if by == "engine" {
					if err := e.Delete(t.Context(), p.Name); err != nil {
						t.Error(err)
					}
				} else {
					// No run has the name recorded, so it waits only for its age.
					if err := e.Sweep(t.Context(), runTime.Add(sweepAfter)); err != nil || e.rows[p.Name].Closed {
						t.Errorf("sweep at 15 minutes: %v, closed = %v", err, e.rows[p.Name].Closed)
					}
					if err := e.Sweep(t.Context(), runTime.Add(sweepAfter+time.Second)); err != nil {
						t.Error(err)
					}
				}
				if len(e.objects(t)) != 0 || len(e.actors) != 0 || !e.rows[p.Name].Closed {
					t.Errorf("then left %v and %v, closed = %v", e.objects(t), e.actors, e.rows[p.Name].Closed)
				}
			})
		}
	}
}

// The look went out late and found what the next leader made. The term is over by
// then, so the delete that follows is not sent.
func TestAFailedActorLaunchDeletesNothingAfterItsTerm(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"", "-secrets"} {
		t.Run("create"+suffix, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			lost := e.loseAnswer(t, p.Name, suffix)
			term := lease.NewTerm("a", 1, time.Now(), time.Hour)
			looked := false
			end := func() { looked = true; term.End() }
			e.asked = end
			e.kube.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				end()
				return false, nil, nil
			})
			if err := e.Launch(lease.With(t.Context(), term), p, runSecrets); !errors.Is(err, lost) {
				t.Errorf("err = %v, want the one of the create", err)
			}
			if !looked {
				t.Error("the cleanup did not look")
			}
			if len(e.deleted) != 0 || len(e.objectDeletes()) != 0 || e.rows[p.Name].Closed {
				t.Errorf("%d DeleteActor calls, deletes %v, closed = %v; want none", len(e.deleted), e.objectDeletes(), e.rows[p.Name].Closed)
			}
		})
	}
}

// With no UID there is nothing to check a delete with. The launch sends none,
// and leaves everything to a delete by name.
func TestAFailedActorLaunchWithNoUIDs(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), apiReviewParams()
	e.noUIDs = true
	e.fail["ResumeActor"] = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrNoCapacity) {
		t.Errorf("err = %v", err)
	}
	if len(e.objectDeletes()) != 0 || len(e.deleted) != 0 || e.rows[p.Name].Closed {
		t.Errorf("deletes = %v, %d DeleteActor calls, closed = %v", e.objectDeletes(), len(e.deleted), e.rows[p.Name].Closed)
	}
	if err := e.Delete(t.Context(), p.Name); err != nil || len(e.objects(t)) != 0 || !e.rows[p.Name].Closed {
		t.Errorf("Delete: %v, left %v, closed = %v", err, e.objects(t), e.rows[p.Name].Closed)
	}
}

// An admin corrects the address: the runs that failed with the old one must not
// be stuck on it.
func TestLaunchAfterWrongAddress(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.settings.Address = "wrong.svc:443"
	e.Clients = func(_ context.Context, address string) (API, error) {
		if address == "wrong.svc:443" {
			return nil, errors.New("no such host")
		}
		return e, nil
	}
	if err := e.Launch(t.Context(), p, runSecrets); err == nil || errors.Is(err, kube.ErrAlreadyExists) {
		t.Fatalf("err = %v", err)
	}
	e.settings.Address = ""
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch with the right address: %v", err)
	}
}

// hookStore calls opened after each OpenActor that took the name.
type hookStore struct {
	ActorStore
	opened func()
}

func (s hookStore) OpenActor(ctx context.Context, a store.ActorRun, now time.Time) error {
	err := s.ActorStore.OpenActor(ctx, a, now)
	if err == nil {
		s.opened()
	}
	return err
}

// The launch goes on and makes its objects after the delete looked for them.
// The open actor run is how the sweep finds them.
func TestDeleteDuringLaunch(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.Store = hookStore{e, func() {
		if err := e.Delete(t.Context(), p.Name); err != nil {
			t.Error(err)
		}
	}}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	if len(e.objects(t)) == 0 || e.rows[p.Name].Closed {
		t.Errorf("objects %v, closed = %v", e.objects(t), e.rows[p.Name].Closed)
	}
	if err := e.Delete(t.Context(), p.Name); err != nil || len(e.objects(t)) != 0 || !e.rows[p.Name].Closed {
		t.Errorf("then err = %v, objects %v, closed = %v", err, e.objects(t), e.rows[p.Name].Closed)
	}
}

// The engine may use the params again, for a Job, so a launch must not change
// the judge they point to.
func TestLaunchKeepsParams(t *testing.T) {
	t.Parallel()
	p := judgeParams()
	if err := newLaunchEnv(t).Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	if want := judgeParams(); !reflect.DeepEqual(p, want) {
		t.Errorf("the params are now %+v, judge %+v", p, p.Judge)
	}
}

func TestLaunchCleanupFails(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.fail["ResumeActor"] = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	e.fail["DeleteActor"] = status.Error(codes.Unavailable, "try later")
	err := e.Launch(t.Context(), p, runSecrets)
	if !errors.Is(err, kube.ErrNoCapacity) {
		t.Errorf("err = %v, want the launch error", err)
	}
	if got := e.objects(t); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
	if e.rows[p.Name].Closed {
		t.Error("the actor run was closed, so the sweep would not delete the actor")
	}
}

func TestLaunchNoCapacity(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.fail["ResumeActor"] = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrNoCapacity) {
		t.Errorf("err = %v", err)
	}
	if len(e.deleted) != 1 || e.deleted[0].Name != p.Name || e.deleted[0].Atespace != "pergent" {
		t.Errorf("deleted actors = %v", e.deleted)
	}
	if got := e.objects(t); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
	if !e.rows[p.Name].Closed {
		t.Error("the actor run is open")
	}
}

// Only a resume means "no room": the same code elsewhere is an error.
func TestLaunchExhaustedElsewhere(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.fail["CreateActorTemplate"] = status.Error(codes.ResourceExhausted, "too many requests")
	if err := e.Launch(t.Context(), reviewParams(), runSecrets); err == nil || errors.Is(err, kube.ErrNoCapacity) {
		t.Errorf("err = %v", err)
	}
}

// Only a start that says Unavailable is about the worker. The same answer to any
// other call, and a start that timed out, are about Substrate itself.
func TestLaunchWorkerDown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		step string
		code codes.Code
		want bool
	}{
		"start":            {"ResumeActor", codes.Unavailable, true},
		"start, timed out": {"ResumeActor", codes.DeadlineExceeded, false},
		"start, refused":   {"ResumeActor", codes.PermissionDenied, false},
		"template":         {"CreateActorTemplate", codes.Unavailable, false},
		"actor":            {"CreateActor", codes.Unavailable, false},
		"policy":           {"CreateActorEgressPolicy", codes.Unavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			e.fail[c.step] = status.Error(c.code, "connection refused")
			err := e.Launch(t.Context(), p, runSecrets)
			if errors.Is(err, kube.ErrWorkerDown) != c.want || status.Code(err) != c.code || errors.Is(err, kube.ErrNoCapacity) {
				t.Errorf("err = %v; want ErrWorkerDown %v, with the code %s", err, c.want, c.code)
			}
			if !e.rows[p.Name].Closed {
				t.Error("the actor run is open")
			}
		})
	}
}

// The actor run is the lock: when it can't be taken, nothing else is touched.
func TestLaunchNotOpened(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fail error
		want error
	}{"open already": {nil, kube.ErrAlreadyExists}, "not stored": {context.DeadlineExceeded, context.DeadlineExceeded}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), reviewParams()
			live := store.ActorRun{Name: p.Name, Kind: "review", Address: "a.svc:443", Atespace: "pergent", TokenHash: []byte("live")}
			e.rows[p.Name] = live
			e.fail["OpenActor"] = c.fail
			err := e.Launch(t.Context(), p, runSecrets)
			if !errors.Is(err, c.want) || errors.Is(err, kube.ErrAlreadyExists) != (c.fail == nil) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if want := []string{"OpenActor " + p.Name}; !slices.Equal(e.writes(), want) {
				t.Errorf("steps = %v, want only %v", e.writes(), want)
			}
			if !reflect.DeepEqual(e.rows[p.Name], live) {
				t.Errorf("the live actor run is now %+v", e.rows[p.Name])
			}
		})
	}
}

// The settings changed after a launch. The next launch of that run is refused,
// and the engine's Delete then finds the old actor where it is.
func TestLaunchMovedActor(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.rows[p.Name] = store.ActorRun{Name: p.Name, Kind: "review", Address: "old.svc:443", Atespace: "old", TokenHash: []byte("old")}
	if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) {
		t.Fatalf("err = %v", err)
	}
	if err := e.Delete(t.Context(), p.Name); err != nil {
		t.Fatal(err)
	}
	if len(e.deleted) != 1 || e.deleted[0].Atespace != "old" || !slices.Equal(e.addresses, []string{"old.svc:443"}) {
		t.Errorf("deleted %v at %v", e.deleted, e.addresses)
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil || e.rows[p.Name].Atespace != "pergent" {
		t.Errorf("launch again: %v, actor run %+v", err, e.rows[p.Name])
	}
}

// A delete may still remove things by name after another one closed the actor
// run, so a launch waits for all of them.
func TestLaunchDuringDelete(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	e.rows[p.Name] = store.ActorRun{Name: p.Name, Atespace: "pergent", TokenHash: []byte("old")}
	e.remove = func(context.Context) error {
		_ = e.CloseActor(context.Background(), p.Name, runTime) // the other delete
		if err := e.Launch(context.Background(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) {
			t.Errorf("err = %v", err)
		}
		return nil
	}
	if err := e.Delete(t.Context(), p.Name); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.log, "OpenActor "+p.Name) {
		t.Errorf("steps = %v", e.log)
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch after the delete: %v", err)
	}
}

// pergent.sh stopped right after it opened the actor run.
func TestDeleteOnlyRow(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.rows["pergent-x"] = store.ActorRun{Name: "pergent-x", Address: "a.svc:443", Atespace: "pergent", TokenHash: []byte("x")}
	e.fail["DeleteActor"] = status.Error(codes.NotFound, "no such actor")
	if err := e.Delete(t.Context(), "pergent-x"); err != nil || !e.rows["pergent-x"].Closed {
		t.Errorf("err = %v, closed = %v", err, e.rows["pergent-x"].Closed)
	}
}

// An actor that is there already is a leftover. The launch removes its own
// objects and leaves the actor, with the actor run open, for the engine's Delete.
func TestLaunchAlreadyExists(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.fail["CreateActor"] = status.Error(codes.AlreadyExists, "actor exists")
	p := reviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); !errors.Is(err, kube.ErrAlreadyExists) {
		t.Errorf("err = %v", err)
	}
	if got := e.objects(t); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
	if len(e.deleted) != 0 || e.rows[p.Name].Closed {
		t.Errorf("deleted actors = %v, closed = %v", e.deleted, e.rows[p.Name].Closed)
	}
	// The leftover goes, so the next try can create it.
	delete(e.fail, "CreateActor")
	if err := e.Delete(t.Context(), p.Name); err != nil {
		t.Fatal(err)
	}
	if len(e.deleted) != 1 || e.deleted[0].Name != p.Name || e.deleted[0].Atespace != "pergent" || !e.rows[p.Name].Closed {
		t.Errorf("then deleted actors = %v, closed = %v", e.deleted, e.rows[p.Name].Closed)
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch again: %v", err)
	}
}

func TestLaunchTemplateReused(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.fail["CreateActorTemplate"] = status.Error(codes.AlreadyExists, "template exists")
	if err := e.Launch(t.Context(), reviewParams(), runSecrets); err != nil {
		t.Fatal(err)
	}
	if e.log[len(e.log)-1] != "ResumeActor" {
		t.Errorf("steps = %v", e.log)
	}
}

func TestLaunchTemplateRefused(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.fail["CreateActorTemplate"] = status.Error(codes.FailedPrecondition, "no snapshot location")
	err := e.Launch(t.Context(), reviewParams(), runSecrets)
	if err == nil || !strings.Contains(err.Error(), "--snapshot-location") || !strings.Contains(err.Error(), "atespace") {
		t.Errorf("err = %v, want what to fix", err)
	}
}

// What can be refused is refused before anything is created.
func TestLaunchRefused(t *testing.T) {
	t.Parallel()
	review := func(change func(*launchEnv, *kube.JobParams)) func(*launchEnv) error {
		return func(e *launchEnv) error {
			p := reviewParams()
			change(e, &p)
			return e.Launch(context.Background(), p, runSecrets)
		}
	}
	scan := func(change func(*launchEnv, *kube.SecurityJobParams)) func(*launchEnv) error {
		return func(e *launchEnv) error {
			p := scanParams()
			change(e, &p)
			return e.LaunchSecurity(context.Background(), p, "llm-key-value", "result-token-value")
		}
	}
	for name, c := range map[string]struct {
		launch func(*launchEnv) error
		want   string
	}{
		"no atespace":       {review(func(e *launchEnv, _ *kube.JobParams) { e.settings = store.SubstrateSettings{} }), "The atespace is empty"},
		"settings not read": {review(func(e *launchEnv, _ *kube.JobParams) { e.fail["settings"] = errors.New("db is down") }), "db is down"},
		"no result token": {func(e *launchEnv) error {
			return e.Launch(context.Background(), reviewParams(), kube.Secrets{LLMKey: "k"})
		}, "result token"},
		"linked clone":       {review(func(_ *launchEnv, p *kube.JobParams) { p.LinkedClones[0].CloneURL = "https://u:p@git.example.org/a" }), "plain https URL"},
		"model with no URL":  {review(func(_ *launchEnv, p *kube.JobParams) { p.LLM.Provider = "other" }), "this model has no base URL; set one to run it on Substrate"},
		"git host is an IP":  {review(func(_ *launchEnv, p *kube.JobParams) { p.RepoURL = "https://198.51.100.7/a.git" }), "must be a DNS name"},
		"other result host":  {review(func(_ *launchEnv, p *kube.JobParams) { p.ResultURL = "https://pergent.example.com.evil/base/x" }), "result URL"},
		"other path":         {review(func(_ *launchEnv, p *kube.JobParams) { p.GraphURL = configBase + "ment/runs/1/graph" }), "graph URL"},
		"other judge host":   {review(func(_ *launchEnv, p *kube.JobParams) { *p = judgeParams(); p.Judge.BaseURL = "https://a.example/r" }), "reviewers URL"},
		"scan, not pinned":   {scan(func(_ *launchEnv, p *kube.SecurityJobParams) { p.Image = "ghcr.io/example/pergent-security:v0.16.0" }), "jobs.security_image needs a sha256 digest"},
		"scan, short commit": {scan(func(_ *launchEnv, p *kube.SecurityJobParams) { p.Commit = "abc" }), "full commit SHA"},
		"scan, other source": {scan(func(_ *launchEnv, p *kube.SecurityJobParams) { p.SourceURL = "https://a.example/source" }), "source URL"},
		"scan, other update": {scan(func(_ *launchEnv, p *kube.SecurityJobParams) { p.UpdateURL = "https://a.example/update" }), "update URL"},
		"own namespace":      {review(func(e *launchEnv, _ *kube.JobParams) { e.OwnNamespace = jobsNamespace }), SameNamespace(jobsNamespace, jobsNamespace)},
		"scan, own namespace": {scan(func(e *launchEnv, _ *kube.SecurityJobParams) { e.OwnNamespace = jobsNamespace }),
			"jobs.namespace is the namespace pergent.sh runs in. Run Jobs in their own namespace."},
		"scan, no atespace": {scan(func(e *launchEnv, _ *kube.SecurityJobParams) { e.settings.Atespace = " " }), "The atespace is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			err := c.launch(e)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			// Only pergent.sh's own words may go on the merge request.
			if own := name != "settings not read"; kube.IsRefused(err) != own {
				t.Errorf("refused = %v for %v, want %v", !own, err, own)
			}
			if len(e.log) != 0 {
				t.Errorf("steps = %v, want none", e.log)
			}
		})
	}
}

// What Substrate, Kubernetes or the store answered is never pergent.sh's own
// words: it can name things of the cluster.
func TestLaunchErrorIsNotRefused(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"OpenActor", "create secrets", "create configmaps", "connect", "CreateActorTemplate",
		"CreateActor", "CreateActorEgressPolicy", "ResumeActor"} {
		for _, code := range []codes.Code{codes.FailedPrecondition, codes.PermissionDenied, codes.Internal, codes.ResourceExhausted, codes.AlreadyExists} {
			t.Run(step+" "+code.String(), func(t *testing.T) {
				t.Parallel()
				e := newLaunchEnv(t)
				e.fail[step] = status.Error(code, "dial 10.0.0.9:443")
				review := e.Launch(t.Context(), reviewParams(), runSecrets)
				scan := e.LaunchSecurity(t.Context(), scanParams(), "llm-key-value", "result-token-value")
				if step == "CreateActorTemplate" && code == codes.AlreadyExists {
					return // it is there already: no error
				}
				if review == nil || kube.IsRefused(review) || scan == nil || kube.IsRefused(scan) {
					t.Errorf("review: %v, scan: %v; want errors that are no refusal", review, scan)
				}
			})
		}
	}
}

func TestLaunchImageNotPinned(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	p.Image = "ghcr.io/example/pergent:v0.16.0"
	err := e.Launch(t.Context(), p, runSecrets)
	if want := config.SubstrateImage("jobs.image", p.Image); !kube.IsRefused(err) || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
	if len(e.log) != 0 {
		t.Errorf("steps = %v, want none", e.log)
	}
}

// The actor-bundle.json names content and never holds it, so it takes little
// of the room the inputs leave in a ConfigMap (1 MiB).
func TestLaunchBundleIsSmall(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	p.Inputs.Instructions = []byte(strings.Repeat("x", 500<<10))
	for i := range 200 {
		p.Inputs.Skills[strings.Repeat("s", 60)+string(rune('a'+i%26))+string(rune('a'+i/26))] = []byte("# skill\n")
	}
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	if n, room := len(e.inputs(t, p.Name+"-inputs")["actor-bundle.json"]), 1<<20-inputs.ConfigMapLimit; n > room/2 {
		t.Errorf("the bundle is %d bytes; the inputs leave %d", n, room)
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	name := reviewParams().Name
	boom := errors.New("boom")
	for title, c := range map[string]struct {
		change           func(*launchEnv)
		atespace         string // of the DeleteActor call; "" is no call
		address          string
		want             error
		left             []string
		closed, stayOpen bool
	}{
		"the row's address and atespace": {change: func(e *launchEnv) {
			e.settings.Address, e.settings.Atespace = "other.svc:443", "other"
		}, atespace: "pergent", address: store.DefaultSubstrateAddress, closed: true},
		"no row": {change: func(e *launchEnv) {
			clear(e.rows)
			e.settings.Address, e.settings.Atespace = "other.svc:443", "other"
		}, atespace: "other", address: "other.svc:443"},
		"no row and no atespace": {change: func(e *launchEnv) {
			clear(e.rows)
			e.settings = store.SubstrateSettings{}
		}},
		"actor gone": {change: func(e *launchEnv) { e.fail["DeleteActor"] = status.Error(codes.NotFound, "no such actor") },
			atespace: "pergent", address: store.DefaultSubstrateAddress, closed: true},
		"actor not deleted": {change: func(e *launchEnv) { e.fail["DeleteActor"] = boom },
			atespace: "pergent", address: store.DefaultSubstrateAddress, want: boom, stayOpen: true},
		"secret not deleted": {change: func(e *launchEnv) { e.fail["delete secrets "+name+"-secrets"] = boom },
			atespace: "pergent", address: store.DefaultSubstrateAddress, want: boom, left: []string{name + "-secrets"}, stayOpen: true},
		"row not read": {change: func(e *launchEnv) { e.fail["ActorRun"] = boom }, want: boom, stayOpen: true},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			e := newLaunchEnv(t)
			if err := e.Launch(t.Context(), apiReviewParams(), runSecrets); err != nil {
				t.Fatal(err)
			}
			e.addresses = nil
			c.change(e)
			if err := e.Delete(t.Context(), name); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if got := e.objects(t); !slices.Equal(got, c.left) {
				t.Errorf("left = %v, want %v", got, c.left)
			}
			switch {
			case c.atespace == "" && len(e.deleted) != 0:
				t.Errorf("deleted %v, want no call", e.deleted)
			case c.atespace != "" && (len(e.deleted) != 1 || e.deleted[0].Atespace != c.atespace || e.deleted[0].Name != name):
				t.Errorf("deleted %v, want %s in %s", e.deleted, name, c.atespace)
			case c.atespace != "" && !slices.Equal(e.addresses, []string{c.address}):
				t.Errorf("addresses = %v, want %s", e.addresses, c.address)
			}
			if row := e.rows[name]; c.closed && !row.Closed || c.stayOpen && row.Closed {
				t.Errorf("the actor run is closed: %v", row.Closed)
			}
		})
	}
}

// A Substrate that doesn't answer uses up the caller's time. The credentials
// go all the same.
func TestDeleteSlowSubstrate(t *testing.T) {
	t.Parallel()
	gone := status.Error(codes.NotFound, "no such actor")
	for name, c := range map[string]struct {
		answer error // of DeleteActor, after the caller's context ended; nil is that context's error
		closed bool
	}{"no answer": {nil, false}, "late answer": {gone, true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), apiReviewParams()
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			e.remove = func(ctx context.Context) error {
				cancel()
				<-ctx.Done()
				if c.answer != nil {
					return c.answer
				}
				return ctx.Err()
			}
			if err := e.Delete(ctx, p.Name); (err == nil) != c.closed {
				t.Errorf("err = %v", err)
			}
			if got := e.objects(t); len(got) != 0 {
				t.Errorf("left behind: %v", got)
			}
			if got := e.rows[p.Name].Closed; got != c.closed {
				t.Errorf("closed = %v, want %v", got, c.closed)
			}
		})
	}
	t.Run("row not read in time", func(t *testing.T) {
		t.Parallel()
		e, p := newLaunchEnv(t), apiReviewParams()
		if err := e.Launch(t.Context(), p, runSecrets); err != nil {
			t.Fatal(err)
		}
		e.fail["ActorRun"] = context.Canceled
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := e.Delete(ctx, p.Name); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
		if got := e.objects(t); len(got) != 0 {
			t.Errorf("left behind: %v", got)
		}
	})
}

func TestDeleteTwice(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), reviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.Delete(t.Context(), p.Name); err != nil {
			t.Fatal(err)
		}
	}
	// A run can be launched again under its name after that.
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Errorf("launch again: %v", err)
	}
	if e.rows[p.Name].Closed {
		t.Error("the actor run is closed after the second launch")
	}
}
