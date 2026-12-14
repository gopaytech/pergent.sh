package substrate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// policyAPI is the egress policy that Substrate holds for the actor of a
// launchEnv. An update must name the uid and the version it has now.
type policyAPI struct {
	*launchEnv
	have *ateapi.EgressPolicy
	// getErr and updateErr answer before anything else. beforeUpdate runs
	// first in an update.
	getErr       error
	updateErr    func(try int) error
	beforeUpdate func(try int)
	updates      int
}

func (p *policyAPI) GetActorEgressPolicy(ctx context.Context, in *ateapi.GetActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	if err := p.call(ctx, "GetActorEgressPolicy"); err != nil {
		return nil, err
	}
	if p.getErr != nil {
		return nil, p.getErr
	}
	if in.Name != "default" || in.Actor.GetAtespace() != p.policy.Actor.Atespace || in.Actor.GetName() != p.policy.Actor.Name {
		return nil, status.Error(codes.NotFound, "no such policy")
	}
	return proto.Clone(p.have).(*ateapi.EgressPolicy), nil
}

func (p *policyAPI) UpdateActorEgressPolicy(ctx context.Context, in *ateapi.UpdateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	p.updates++
	if p.beforeUpdate != nil {
		p.beforeUpdate(p.updates)
	}
	if err := p.call(ctx, "UpdateActorEgressPolicy"); err != nil {
		return nil, err
	}
	if p.updateErr != nil {
		if err := p.updateErr(p.updates); err != nil {
			return nil, err
		}
	}
	got, want := in.EgressPolicy.GetMetadata(), p.have.Metadata
	if !proto.Equal(in.Actor, p.policy.Actor) || got.GetAtespace() != want.Atespace || got.GetName() != want.Name {
		return nil, status.Error(codes.InvalidArgument, "another policy")
	}
	if got.GetUid() != want.Uid || got.GetVersion() != want.Version {
		return nil, status.Error(codes.Aborted, "EgressPolicy version conflict")
	}
	p.have.Rules = in.EgressPolicy.Rules
	p.have.Metadata.Version++
	return p.have, nil
}

// withPolicy is an env with a review that was launched, and the policy it got.
func withPolicy(t *testing.T, p kube.JobParams) (*policyAPI, string) {
	t.Helper()
	e := newLaunchEnv(t)
	e.deleteRetry, e.gitRetry = time.Nanosecond, time.Nanosecond
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	e.log, e.addresses = nil, nil
	have := proto.Clone(e.policy.EgressPolicy).(*ateapi.EgressPolicy)
	have.Metadata.Uid, have.Metadata.Version = "uid-1", 1
	api := &policyAPI{launchEnv: e, have: have}
	e.Clients = func(_ context.Context, address string) (API, error) {
		e.addresses = append(e.addresses, address)
		return api, e.fail["connect"]
	}
	return api, p.Name
}

func hosts(t *testing.T, p *ateapi.EgressPolicy) []string {
	t.Helper()
	var out []string
	for _, f := range flatten(t, p.Rules) {
		out = append(out, f.Host)
		for _, h := range f.Headers {
			if strings.Contains(h.URI, KeyGitBasic) {
				out = append(out, "git!")
			}
		}
	}
	return out
}

func TestRemoveGit(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, reviewParams())
	if got := hosts(t, a.have); !slices.Contains(got, "git!") {
		t.Fatalf("the launch gave no git rule: %v", got)
	}
	for range 2 { // the actor may post again
		if err := a.RemoveGit(t.Context(), a.rows[name]); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := hosts(t, a.have), []string{"pergent-sh.pergent.svc,pergent-sh.pergent.svc.k8s.example.org", "api.anthropic.com"}; !slices.Equal(got, want) {
		t.Errorf("hosts = %v, want %v", got, want)
	}
	if a.updates != 1 {
		t.Errorf("%d updates, want 1: the second call finds no git rule", a.updates)
	}
	if len(a.noDeadline) != 0 {
		t.Errorf("calls with no deadline: %v", a.noDeadline)
	}
}

// The settings changed after the launch: the actor is still where it was.
func TestRemoveGitOldAddress(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, reviewParams())
	a.settings.Address, a.settings.Atespace = "other.svc:443", "other"
	if err := a.RemoveGit(t.Context(), a.rows[name]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.addresses, []string{store.DefaultSubstrateAddress}) {
		t.Errorf("addresses = %v", a.addresses)
	}
}

// An API review has no git rule. That is the same as one that is gone.
func TestRemoveGitNone(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, apiReviewParams())
	if err := a.RemoveGit(t.Context(), a.rows[name]); err != nil || a.updates != 0 {
		t.Errorf("%v after %d updates, want none", err, a.updates)
	}
}

// Another change came first: the policy is read again.
func TestRemoveGitConflict(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, reviewParams())
	a.beforeUpdate = func(try int) {
		if try < 3 {
			a.have.Metadata.Version++
		}
	}
	if err := a.RemoveGit(t.Context(), a.rows[name]); err != nil {
		t.Fatal(err)
	}
	if a.updates != 3 || slices.Contains(hosts(t, a.have), "git!") {
		t.Errorf("%d updates, hosts %v", a.updates, hosts(t, a.have))
	}
}

// Substrate is away for a moment, such as when it is upgraded.
func TestRemoveGitUnavailable(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, reviewParams())
	down := status.Error(codes.Unavailable, "connection refused")
	a.updateErr = func(try int) error {
		if try <= 10 {
			return down
		}
		return nil
	}
	if err := a.RemoveGit(t.Context(), a.rows[name]); err != nil {
		t.Fatal(err)
	}
	if a.updates != 11 || slices.Contains(hosts(t, a.have), "git!") {
		t.Errorf("%d updates, hosts %v", a.updates, hosts(t, a.have))
	}
	if len(a.addresses) != 11 {
		t.Errorf("%d clients, want one for each try", len(a.addresses))
	}

	// It gives up in time, with the reason and not with "too late".
	a, name = withPolicy(t, reviewParams())
	a.updateErr = func(int) error { return down }
	a.gitTime, a.gitRetry = 20*time.Millisecond, time.Hour
	if err := a.RemoveGit(t.Context(), a.rows[name]); status.Code(err) != codes.Unavailable || a.updates != 1 {
		t.Errorf("%v after %d updates", err, a.updates)
	}
}

// The name is opened again for another actor while the old one's post is
// handled. The new actor keeps its rule.
func TestRemoveGitNewActor(t *testing.T) {
	t.Parallel()
	a, name := withPolicy(t, reviewParams())
	old := a.rows[name]
	a.beforeUpdate = func(int) {
		again := old
		again.TokenHash = []byte("new")
		a.rows[name] = again
		a.have.Metadata.Uid = "uid-2"
	}
	if err := a.RemoveGit(t.Context(), old); !errors.Is(err, store.ErrActorClosed) {
		t.Errorf("err = %v", err)
	}
	if a.updates != 1 || !slices.Contains(hosts(t, a.have), "git!") {
		t.Errorf("%d updates, hosts %v", a.updates, hosts(t, a.have))
	}
}

// Each limit is well inside the 30 seconds the actor waits for an answer, with
// the 3 seconds of the token check.
func TestRemoveGitTimes(t *testing.T) {
	t.Parallel()
	if sum := removeGitTimeout + stopStoreTimeout + deleteTimeout; sum > 22*time.Second {
		t.Errorf("a checkout can take %s", sum)
	}
}

// No error means that the rule is gone. Nothing else may look like that.
func TestRemoveGitFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set     func(*policyAPI)
		updates int
		is      error // what the error is, if the store knows why
	}{
		"always a conflict": {func(a *policyAPI) { a.beforeUpdate = func(int) { a.have.Metadata.Version++ } }, removeGitTries, nil},
		"refused": {func(a *policyAPI) {
			a.updateErr = func(int) error { return status.Error(codes.PermissionDenied, "no") }
		}, 1, nil},
		"always down": {func(a *policyAPI) { a.getErr = status.Error(codes.Unavailable, "down") }, 0, nil},
		"opened again": {func(a *policyAPI) {
			run := a.rows[kube.JobName(runID)]
			run.TokenHash = []byte("new")
			a.rows[run.Name] = run
		}, 0, store.ErrActorClosed},
		"no answer":      {func(a *policyAPI) { a.getErr = status.Error(codes.DeadlineExceeded, "late") }, 0, nil},
		"no policy":      {func(a *policyAPI) { a.getErr = status.Error(codes.NotFound, "gone") }, 0, nil},
		"no connection":  {func(a *policyAPI) { a.fail["connect"] = errors.New("no CA") }, 0, nil},
		"store down":     {func(a *policyAPI) { a.fail["ActorRun"] = errors.New("db is down") }, 0, nil},
		"closed":         {func(a *policyAPI) { _ = a.CloseActor(context.Background(), kube.JobName(runID), runTime) }, 0, store.ErrActorClosed},
		"nobody's actor": {func(a *policyAPI) { clear(a.rows) }, 0, store.ErrActorUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, n := withPolicy(t, reviewParams())
			a.gitTime = 20 * time.Millisecond
			run := a.rows[n]
			c.set(a)
			err := a.RemoveGit(t.Context(), run)
			if err == nil || c.is != nil && !errors.Is(err, c.is) || a.updates != c.updates {
				t.Errorf("%v after %d updates, want an error (%v) after %d", err, a.updates, c.is, c.updates)
			}
		})
	}
}

// The run fails with a fixed reason, and only the actor is deleted: the engine
// reads the status, ends the run and deletes the rest.
func TestStopGitNotRemoved(t *testing.T) {
	t.Parallel()
	for name, deleteErr := range map[string]error{"": nil, "the delete fails": status.Error(codes.Unavailable, "down")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, n := withPolicy(t, reviewParams())
			a.actors = []*ateapi.Actor{actorIn(n, stateRunning, 3)}
			a.remove = func(context.Context) error {
				if !a.busy(n) {
					t.Error("the name is free during the delete")
				}
				return deleteErr
			}
			before := a.objects(t)
			err := a.StopGitNotRemoved(t.Context(), a.rows[n], errors.New("update refused"))
			if !errors.Is(err, deleteErr) {
				t.Errorf("err = %v, want %v", err, deleteErr)
			}
			if got := a.statuses[0].tokenHash; !slices.Equal(got, a.rows[n].TokenHash) {
				t.Error("the status has another token hash")
			}
			if a.rows[n].Closed || !slices.Equal(a.objects(t), before) {
				t.Errorf("closed = %v, objects %v; want only the actor deleted", a.rows[n].Closed, a.objects(t))
			}
			if !slices.Equal(a.deletedNames(), []string{n}) {
				t.Errorf("deleted %v", a.deletedNames())
			}
			obs, err := a.Inspect(t.Context(), n, runTime)
			want := kube.Failure{Step: kube.StepClone, Reason: "couldn't remove the git credential", Detail: "update refused"}
			if err != nil || !obs.Finished || obs.Failure != want {
				t.Errorf("Inspect = %+v, %v; want %+v", obs, err, want)
			}
			// The text is Substrate's own: the admin detail has it, and the
			// checkout log, which every viewer can read, does not.
			if text, err := a.CheckoutLog(t.Context(), n, 1000); err == nil || text != "" || strings.Contains(err.Error(), "refused") {
				t.Errorf("CheckoutLog = %q, %v; want no log and an error without the text", text, err)
			}
			if a.busy(n) {
				t.Error("the name is still taken")
			}
		})
	}
}

// The status says first whose actor it is. A name that was opened again since
// is of another actor, which must live.
func TestStopGitNotRemovedStore(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err     error
		deleted int
	}{"closed": {store.ErrActorClosed, 0}, "unknown": {store.ErrActorUnknown, 0}, "db down": {errors.New("db is down"), 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, n := withPolicy(t, reviewParams())
			a.fail["PutActorStatus"] = c.err
			err := a.StopGitNotRemoved(t.Context(), a.rows[n], errors.New("refused"))
			if !errors.Is(err, c.err) || len(a.deleted) != c.deleted {
				t.Errorf("%v, %d deletes; want %v and %d", err, len(a.deleted), c.err, c.deleted)
			}
		})
	}
}

// bundleOf reads a bundle as untyped JSON, so the names and the types on the
// wire are checked.
func bundleOf(t *testing.T, e *launchEnv, name string) map[string]any {
	t.Helper()
	raw, err := e.Bundle(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBundleFiles(t *testing.T) {
	t.Parallel()
	file := func(path string, mode float64, data string) any {
		return map[string]any{"path": path, "mode": mode, "data": base64.StdEncoding.EncodeToString([]byte(data))}
	}
	e, p := newLaunchEnv(t), apiReviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	b := bundleOf(t, e, p.Name)
	// 0644 from the ConfigMap and 0444 from the Secret, as the Job mounts them.
	if want := []any{file("/in/skills/security.md", 420, "# security\n"), file("/files/import", 292, string(p.Import))}; !reflect.DeepEqual(b["files"], want) {
		t.Errorf("files = %v\nwant %v", b["files"], want)
	}
	if b["version"] != 1.0 || b["checkout"] == nil {
		t.Errorf("version = %v, checkout = %v", b["version"], b["checkout"])
	}

	scan := scanParams()
	if err := e.LaunchSecurity(t.Context(), scan, "llm-key-value", "result-token-value"); err != nil {
		t.Fatal(err)
	}
	b = bundleOf(t, e, scan.Name)
	files, _ := b["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["mode"] != 292.0 || files[0].(map[string]any)["data"] != base64.StdEncoding.EncodeToString(scan.Prior) {
		t.Errorf("files of a scan = %v", files)
	}
	if c, ok := b["checkout"]; !ok || c != nil {
		t.Errorf("checkout of a scan = %v, want null", c)
	}
}

// Only the inputs and the files are read, never the credentials.
func TestBundleReads(t *testing.T) {
	t.Parallel()
	e, p := newLaunchEnv(t), apiReviewParams()
	if err := e.Launch(t.Context(), p, runSecrets); err != nil {
		t.Fatal(err)
	}
	e.kube.ClearActions()
	bundleOf(t, e, p.Name)
	var got []string
	for _, a := range e.kube.Actions() {
		got = append(got, a.GetVerb()+" "+a.GetResource().Resource+" "+a.(interface{ GetName() string }).GetName())
	}
	if want := []string{"get configmaps " + p.Name + "-inputs", "get secrets " + p.Name + "-files"}; !slices.Equal(got, want) {
		t.Errorf("reads = %v, want %v", got, want)
	}
}

// A file that is missing must not be left out: the review would run without it.
func TestBundleErrors(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(t *testing.T, e *launchEnv, name string){
		"no inputs": func(t *testing.T, e *launchEnv, name string) {
			_ = e.kube.CoreV1().ConfigMaps(jobsNamespace).Delete(t.Context(), name+"-inputs", metav1.DeleteOptions{})
		},
		"no files": func(t *testing.T, e *launchEnv, name string) {
			_ = e.DeleteFiles(t.Context(), name)
		},
		"no spec":       editInputs(func(d map[string]string) { delete(d, keyBundle) }),
		"broken spec":   editInputs(func(d map[string]string) { d[keyBundle] = "{" }),
		"a key is gone": editInputs(func(d map[string]string) { delete(d, "skill-0.md") }),
		"another object": editInputs(func(d map[string]string) {
			d[keyBundle] = strings.Replace(d[keyBundle], `"object":"files"`, `"object":"secrets"`, 1)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, p := newLaunchEnv(t), apiReviewParams()
			if err := e.Launch(t.Context(), p, runSecrets); err != nil {
				t.Fatal(err)
			}
			set(t, e, p.Name)
			if b, err := e.Bundle(t.Context(), p.Name); err == nil {
				t.Errorf("no error, %d bytes", len(b))
			}
		})
	}
}

func editInputs(edit func(map[string]string)) func(*testing.T, *launchEnv, string) {
	return func(t *testing.T, e *launchEnv, name string) {
		t.Helper()
		maps := e.kube.CoreV1().ConfigMaps(jobsNamespace)
		m, err := maps.Get(t.Context(), name+"-inputs", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		before := len(m.Data[keyBundle])
		n := len(m.Data)
		was := m.Data[keyBundle]
		edit(m.Data)
		if len(m.Data) == n && len(m.Data[keyBundle]) == before && m.Data[keyBundle] == was {
			t.Fatal("the edit changed nothing")
		}
		if _, err := maps.Update(t.Context(), m, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}
