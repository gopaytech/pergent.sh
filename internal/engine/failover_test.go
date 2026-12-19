package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	typedbatchv1 "k8s.io/client-go/kubernetes/typed/batch/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// These tests put the lease, the store and the engine together, and end a term in
// the middle of a step. Where two engines share one database, one GitLab and one
// cluster, no context is cancelled, so only the term stops the old leader. The
// test of an outage has one engine and the real elector, which cancels the
// context too.

const (
	// podTerm is the life of a term that a pod wins, and of its lease. It never
	// ends by itself. The real elector has its own times.
	podTerm = time.Hour
	// failoverPatience is how long a test waits for something that must happen.
	failoverPatience = time.Minute
	// madeBy is the annotation that says which pod made a Job.
	madeBy = "example.com/made-by"
)

// pod is one of two pergent.sh pods. ctx carries its term.
type pod struct {
	name string
	eng  *Engine
	kube *podKube
	term *lease.Term
	ctx  context.Context
}

// twoPods makes the engine of env pod a, and a second engine pod b. Nobody
// leads yet.
func twoPods(env *testEnv) (a, b *pod) {
	// A cluster deletes what a Job owns with it. The fake one does not, and the
	// next Job of that name could then not make its Secret.
	env.Kube.PrependReactor("delete", "jobs", func(act k8stesting.Action) (bool, runtime.Object, error) {
		name := act.(k8stesting.DeleteAction).GetName()
		core := corev1.SchemeGroupVersion
		_ = env.Kube.Tracker().Delete(core.WithResource("secrets"), testNamespace, kube.SecretName(name))
		_ = env.Kube.Tracker().Delete(core.WithResource("configmaps"), testNamespace, kube.InputsName(name))
		return false, nil, nil
	})
	newPod := func(name string) *pod {
		return &pod{name: name, kube: &podKube{Interface: env.Kube, pod: name}}
	}
	a, b = newPod("a"), newPod("b")
	a.eng = env.Engine
	a.eng.Launcher = &kube.Launcher{Client: a.kube, Namespace: testNamespace}
	b.eng = env.newEngine(env.Engine.Config, &kube.Launcher{Client: b.kube, Namespace: testNamespace})
	return a, b
}

// lead wins the lease for p. It returns the error, because the fake GitLab calls
// it too, and only the goroutine of a test may stop the test.
func (p *pod) lead(env *testEnv) error {
	sent := time.Now()
	generation, ok, err := env.Store.AcquireLease(env.ctx, p.name, podTerm)
	if err != nil || !ok {
		return fmt.Errorf("%s: AcquireLease = %v, %v", p.name, ok, err)
	}
	p.term = lease.NewTerm(p.name, generation, sent, podTerm)
	p.ctx = lease.With(env.ctx, p.term)
	return nil
}

func (p *pod) mustLead(t *testing.T, env *testEnv) {
	t.Helper()
	if err := p.lead(env); err != nil {
		t.Fatal(err)
	}
}

// missDeadline ends the term of p as production does when no renew comes
// through: its last good renew is too long ago.
func (p *pod) missDeadline() {
	p.term.Renewed(time.Now().Add(-2 * podTerm))
	_ = p.term.Err() // the timer would end it too, a moment later
}

// handOver gives the lease of a to b, as if its time was over in Postgres.
func handOver(env *testEnv, a, b *pod) error {
	if err := env.Store.ReleaseLease(env.ctx, a.name, a.term.Generation()); err != nil {
		return err
	}
	return b.lead(env)
}

// handovers are the two ways the lease goes from a to b in the middle of a step
// of a.
var handovers = map[string]func(env *testEnv, a, b *pod) error{
	// Only the check in Postgres can tell a.
	"a does not know": handOver,
	// a stops by its own clock, before b can start.
	"a missed its deadline": func(env *testEnv, a, b *pod) error {
		a.missDeadline()
		return handOver(env, a, b)
	},
}

// podKube is the client of one pod on the shared fake cluster. The fake has no
// transport, so the check of lease.Transport is made here, on each call that
// changes a Job and on the create of a Secret and a ConfigMap. The other calls of
// those two are not checked.
type podKube struct {
	kubernetes.Interface
	pod string
	// created runs once, when the cluster has made a Job and the pod does not
	// know it yet.
	created func()
}

type podBatch struct {
	typedbatchv1.BatchV1Interface
	k *podKube
}

type podJobs struct {
	typedbatchv1.JobInterface
	k *podKube
}

type podCore struct{ typedcorev1.CoreV1Interface }

type podSecrets struct{ typedcorev1.SecretInterface }

type podConfigMaps struct{ typedcorev1.ConfigMapInterface }

func (k *podKube) BatchV1() typedbatchv1.BatchV1Interface { return podBatch{k.Interface.BatchV1(), k} }

func (k *podKube) CoreV1() typedcorev1.CoreV1Interface { return podCore{k.Interface.CoreV1()} }

func (b podBatch) Jobs(ns string) typedbatchv1.JobInterface {
	return podJobs{b.BatchV1Interface.Jobs(ns), b.k}
}

func (c podCore) Secrets(ns string) typedcorev1.SecretInterface {
	return podSecrets{c.CoreV1Interface.Secrets(ns)}
}

func (c podCore) ConfigMaps(ns string) typedcorev1.ConfigMapInterface {
	return podConfigMaps{c.CoreV1Interface.ConfigMaps(ns)}
}

func (j podJobs) Create(ctx context.Context, job *batchv1.Job, o metav1.CreateOptions) (*batchv1.Job, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err
	}
	job = job.DeepCopy()
	metav1.SetMetaDataAnnotation(&job.ObjectMeta, madeBy, j.k.pod)
	made, err := j.JobInterface.Create(ctx, job, o)
	if created := j.k.created; err == nil && created != nil {
		j.k.created = nil
		created()
	}
	return made, err
}

func (j podJobs) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (*batchv1.Job, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err
	}
	return j.JobInterface.Patch(ctx, name, pt, data, o, sub...)
}

func (j podJobs) Delete(ctx context.Context, name string, o metav1.DeleteOptions) error {
	if err := lease.Check(ctx); err != nil {
		return err
	}
	return j.JobInterface.Delete(ctx, name, o)
}

func (s podSecrets) Create(ctx context.Context, sec *corev1.Secret, o metav1.CreateOptions) (*corev1.Secret, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err
	}
	return s.SecretInterface.Create(ctx, sec, o)
}

func (c podConfigMaps) Create(ctx context.Context, cm *corev1.ConfigMap, o metav1.CreateOptions) (*corev1.ConfigMap, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err
	}
	return c.ConfigMapInterface.Create(ctx, cm, o)
}

// fakeNotes are the plain comments of one merge request. GitLab keeps every
// comment it is asked to create, so a second one shows up here.
type fakeNotes struct {
	gl  *fakeGitLab
	iid int64

	mu     sync.Mutex
	bodies []string // the ID of comment i is createdNote + i
	// created runs once, when GitLab has made a comment and has not answered yet.
	created func(r *http.Request)
}

// ServeNotes serves the comments of merge request iid, all of them the review
// bot's. There is none yet.
func (f *fakeGitLab) ServeNotes(iid int64) *fakeNotes {
	n := &fakeNotes{gl: f, iid: iid}
	f.Handle(http.MethodGet, notesPath(iid), func(w http.ResponseWriter, _ *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		list := []map[string]any{}
		for i := range n.bodies {
			list = append(list, n.note(i))
		}
		writeNotes(w, http.StatusOK, list)
	})
	f.Handle(http.MethodPost, notesPath(iid), n.create)
	return n
}

// note is comment i as GitLab shows it. The caller holds n.mu.
func (n *fakeNotes) note(i int) map[string]any {
	return map[string]any{"id": createdNote + int64(i), "body": n.bodies[i], "author": map[string]any{"id": testBotID}}
}

func (n *fakeNotes) create(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	i := len(n.bodies)
	n.bodies = append(n.bodies, noteBody(r))
	made, created := n.note(i), n.created
	n.created = nil
	n.mu.Unlock()
	n.gl.Handle(http.MethodGet, notePath(n.iid, createdNote+int64(i)), func(w http.ResponseWriter, _ *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		writeNotes(w, http.StatusOK, n.note(i))
	})
	n.gl.Handle(http.MethodPut, notePath(n.iid, createdNote+int64(i)), func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.bodies[i] = noteBody(r)
		writeNotes(w, http.StatusOK, n.note(i))
	})
	if created != nil {
		created(r)
	}
	writeNotes(w, http.StatusCreated, made)
}

func noteBody(r *http.Request) string {
	var req struct {
		Body string `json:"body"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	return req.Body
}

func writeNotes(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// wantOne fails unless there is one comment, of a clean review, and GitLab was
// asked once to create one.
func (n *fakeNotes) wantOne(t *testing.T) {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.bodies) != 1 || !strings.Contains(n.bodies[0], "No blocking issues") {
		t.Errorf("comments = %q; want one, of a clean review", n.bodies)
	}
	if got := len(n.gl.Requests(http.MethodPost, notesPath(n.iid))); got != 1 {
		t.Errorf("GitLab was asked %d times to create a comment, want once", got)
	}
}

// cutOff waits until the client of r is gone. It is the guard of the GitLab
// client that cancels a request under way when the term ends.
func cutOff(t *testing.T, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(failoverPatience):
		t.Error("the request of the old leader is still under way after its term")
	}
}

// wantStatuses fails unless these are the states set on head, in order.
func wantStatuses(t *testing.T, env *testEnv, head string, want ...gitlab.StatusState) {
	t.Helper()
	var got []gitlab.StatusState
	for _, r := range env.GitLab.Requests(http.MethodPost, statusPath(head)) {
		state, _ := r.JSON(t)["state"].(string)
		got = append(got, gitlab.StatusState(state))
	}
	if !slices.Equal(got, want) {
		t.Errorf("commit statuses = %q, want %q", got, want)
	}
}

// muchLater moves the clock of both engines by an hour. A run is due at the time
// of the database, or after a backoff.
func muchLater(env *testEnv) { env.SetNow(env.Now().Add(time.Hour)) }

// allRows is the content of every table of the store, by table.
func allRows(t *testing.T, env *testEnv) map[string]string {
	t.Helper()
	conn, err := pgx.Connect(env.ctx, env.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(env.ctx)
	rows, err := conn.Query(env.ctx, `SELECT tablename::text FROM pg_tables WHERE schemaname = $1`, env.schema)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, table := range tables {
		var text string
		if err := conn.QueryRow(env.ctx, `SELECT coalesce(string_agg(whole_row::text, E'\n' ORDER BY whole_row::text), '')
			FROM `+pgx.Identifier{env.schema, table}.Sanitize()+` AS whole_row`).Scan(&text); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		out[table] = text
	}
	if out["runs"] == "" {
		t.Fatal("no row in runs, so a comparison proves nothing")
	}
	return out
}

// changedTables are the tables whose content is not the same in both.
func changedTables(before, after map[string]string) []string {
	var out []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] {
			out = append(out, table)
		}
	}
	return out
}

// The lease goes to another pod after the Job of a review was created and before
// the old leader stored it. The new leader removes that Job, and the review ends
// with one Job and one comment, both its own.
func TestFailoverInTheMiddleOfADispatch(t *testing.T) {
	t.Parallel()
	for name, end := range handovers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newE2E(t)
			env := e.env
			a, b := twoPods(env)
			head := sha('a')
			clean := resultFor(t, head, reviewed("no_blocking_issues", "a.go"))
			servePublish(env, 1, head)
			id := env.Enqueue(1, head)
			muchLater(env)
			a.mustLead(t, env)

			var asked, acted int
			var knows bool
			a.kube.created = func() {
				if err := end(env, a, b); err != nil {
					t.Errorf("the handover: %v", err)
				}
				knows = a.term.Err() != nil
				asked, acted = len(env.GitLab.Requests("", "")), len(env.Kube.Actions())
			}
			a.eng.StartTerm(a.ctx)
			if err := a.eng.DispatchOnce(a.ctx); !errors.Is(err, lease.ErrNotLeader) {
				t.Fatalf("DispatchOnce of a = %v; want ErrNotLeader\n%s", err, env.Logs())
			}
			if b.term == nil {
				t.Fatal("a created no Job or b does not lead, so the test proves nothing")
			}

			// a stored nothing, told GitLab nothing, and left its Job alone: by
			// now a Job of that name could be the one of b.
			if r := env.Run(id); r.State != store.Running || r.JobName != "" || r.Attempts != 0 {
				t.Errorf("after a: run = %s, Job %q, %d attempts; want it claimed only", r.State, r.JobName, r.Attempts)
			}
			if n := len(env.GitLab.Requests("", "")); n != asked {
				t.Errorf("a sent %d requests to GitLab after b began to lead", n-asked)
			}
			if j := env.Job(id); j == nil || j.Annotations[madeBy] != "a" {
				t.Fatalf("after a: Job = %v; want the one a made, so that b finds it", j)
			}
			if n := len(env.Kube.Actions()); knows && n != acted+1 { // +1: env.Job
				t.Errorf("a did %d things in the cluster after its term", n-acted-1)
			}
			var oldToken string
			if !knows {
				// The Job of a runs, so it can send a result.
				oldToken = string(env.Secret(id).Data["result-token"])
			}

			b.eng.StartTerm(b.ctx)
			// The start of the term removed the Job of a. The first pass starts the
			// review, and the next one must not start it again.
			for range 2 {
				if err := b.eng.DispatchOnce(b.ctx); err != nil {
					t.Fatalf("DispatchOnce of b: %v", err)
				}
				muchLater(env)
			}
			jobs := env.Jobs()
			if len(jobs) != 1 || jobs[0].Name != kube.JobName(id) || jobs[0].Annotations[madeBy] != "b" {
				t.Fatalf("%d Jobs; want one, made by b\n%s", len(jobs), env.Logs())
			}
			if r := env.Run(id); r.State != store.Running || r.JobName != jobs[0].Name {
				t.Fatalf("after b: run = %s, Job %q; want it running", r.State, r.JobName)
			}
			// The token of the Job is valid for minutes only.
			env.SetNow(env.Run(id).DispatchedAt)
			if !knows {
				if code := e.postResult(t, id, oldToken, clean); code != http.StatusUnauthorized {
					t.Errorf("the result of the Job of a: status %d, want 401", code)
				}
			}
			if code := e.postResult(t, id, string(env.Secret(id).Data["result-token"]), clean); code != http.StatusOK {
				t.Fatalf("the result of the Job of b: status %d, want 200", code)
			}
			if err := b.eng.PublishOnce(b.ctx); err != nil {
				t.Fatalf("PublishOnce of b: %v", err)
			}
			createdComment(t, env, 1)
			wantStatuses(t, env, head, gitlab.StatusRunning, gitlab.StatusSuccess)
			wantPublished(t, env, id)
		})
	}
}

// The lease goes to another pod after GitLab made the comment and before the old
// leader stored its ID. The new leader finds the comment and makes no second one,
// and the status and the approval are its own.
func TestFailoverInTheMiddleOfAPublish(t *testing.T) {
	t.Parallel()
	for name, end := range handovers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			a, b := twoPods(env)
			head := sha('a')
			id := env.Report(1, head, resultFor(t, head, reviewed("no_blocking_issues", "a.go")))
			servePublish(env, 1, head)
			notes := env.GitLab.ServeNotes(1)
			a.mustLead(t, env)

			handed := make(chan struct{})
			notes.created = func(r *http.Request) {
				defer close(handed)
				if err := end(env, a, b); err != nil {
					t.Errorf("the handover: %v", err)
				}
				if a.term.Err() != nil {
					cutOff(t, r)
				}
			}
			a.eng.StartTerm(a.ctx)
			if err := a.eng.PublishOnce(a.ctx); err != nil {
				t.Fatalf("PublishOnce of a: %v", err)
			}
			// a can be back before the handler is: its request was cancelled.
			select {
			case <-handed:
			case <-time.After(2 * failoverPatience):
				t.Fatalf("a created no comment\n%s", env.Logs())
			}
			if b.term == nil {
				t.Fatal("b does not lead")
			}

			reqs := env.GitLab.Requests("", "")
			if last := reqs[len(reqs)-1]; last.Method != http.MethodPost || last.Path != notesPath(1) {
				t.Errorf("the last request of a is %s %s; want the create of the comment", last.Method, last.Path)
			}
			if r := env.Run(id); r.State != store.Reported || r.Attempts != 0 || r.PublishError != "" {
				t.Errorf("after a: run = %s, %d attempts, error %q; want it as it was", r.State, r.Attempts, r.PublishError)
			}
			wantNoteID(t, env, 1, 0)

			b.eng.StartTerm(b.ctx)
			if err := b.eng.PublishOnce(b.ctx); err != nil {
				t.Fatalf("PublishOnce of b: %v", err)
			}
			notes.wantOne(t)
			wantNoteID(t, env, 1, createdNote)
			wantStatuses(t, env, head, gitlab.StatusSuccess)
			if n := len(env.GitLab.Requests(http.MethodPost, approvePath(1))); n != 1 {
				t.Errorf("approved %d times, want once", n)
			}
			wantPublished(t, env, id)
		})
	}
}

// loseLaunch lets a dispatch until its term ends right after the create of a Job.
// Then a has the lease again, as the same process does after an outage of the
// database. Its new term has not started yet (StartTerm).
func loseLaunch(t *testing.T, env *testEnv, a *pod) {
	t.Helper()
	a.mustLead(t, env)
	a.kube.created = func() { a.term.End() }
	a.eng.StartTerm(a.ctx)
	_ = a.eng.DispatchOnce(a.ctx) // the end of the term is checked below
	jobs := env.Jobs()
	if a.term.Err() == nil || len(jobs) != 1 || !*jobs[0].Spec.Suspend {
		t.Fatalf("the launch left %d Jobs; want a suspended one\n%s", len(jobs), env.Logs())
	}
	if err := env.Store.ReleaseLease(env.ctx, a.name, a.term.Generation()); err != nil {
		t.Fatal(err)
	}
	a.mustLead(t, env)
}

// The next term deletes the Job of a lost launch when it puts the run back. The
// next attempt may never come to a launch, and then nothing else would delete it.
func TestStartTermDeletesTheJobOfALostLaunch(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, _ := twoPods(env)
	servePublish(env, 1, sha('a'))
	id := env.Enqueue(1, sha('a'))
	muchLater(env)
	loseLaunch(t, env, a)

	a.eng.StartTerm(a.ctx)

	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d Jobs left, want none\n%s", n, env.Logs())
	}
	if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
		t.Errorf("run = %s with %d attempts; want queued with 0", r.State, r.Attempts)
	}
}

// The same for the reviewers of a multi review.
func TestStartTermDeletesTheJobOfALostReviewer(t *testing.T) {
	env := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-b"}).env
	a, _ := twoPods(env)
	id := splitReview(t, env, 1, sha('a'))
	loseLaunch(t, env, a)

	a.eng.StartTerm(a.ctx)

	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d Jobs left, want none\n%s", n, env.Logs())
	}
	for _, n := range []int{1, 2} {
		if m := memberOf(t, env, id, n); m.State != store.MemberQueued || m.Attempts != 0 {
			t.Errorf("reviewer %d = %s with %d attempts; want queued with 0", n, m.State, m.Attempts)
		}
	}
}

// A run whose Job can't be deleted stays claimed, so that the watcher tries the
// delete again 5 minutes after the claim. Then the run goes on either way.
func TestALostJobThatStaysIsDeletedLater(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		recovers bool
		left     int
	}{
		"the cluster answers again": {true, 0},
		"it still refuses":          {false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			a, _ := twoPods(env)
			servePublish(env, 1, sha('a'))
			id := env.Enqueue(1, sha('a'))
			muchLater(env)
			loseLaunch(t, env, a)
			refuses := true
			env.Kube.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				return refuses, nil, errors.New("no answer")
			})

			a.eng.StartTerm(a.ctx)
			wantRunning(t, env, id)
			if err := a.eng.WatchOnce(a.ctx); err != nil {
				t.Fatal(err)
			}
			wantRunning(t, env, id)

			refuses = !tc.recovers
			env.SetNow(env.Now().Add(unlaunchedAfter + time.Second))
			if err := a.eng.WatchOnce(a.ctx); err != nil {
				t.Fatal(err)
			}
			if r := env.Run(id); r.State != store.Queued || r.Attempts != 0 {
				t.Errorf("run = %s with %d attempts; want queued with 0\n%s", r.State, r.Attempts, env.Logs())
			}
			if n := len(env.Jobs()); n != tc.left {
				t.Errorf("%d Jobs left, want %d", n, tc.left)
			}
		})
	}
}

// deleteLostJobs goes on after a failure and returns what it couldn't delete.
// [no database]
func TestDeleteLostJobs(t *testing.T) {
	t.Parallel()
	cs, launcher := newFakeKube()
	e := &Engine{Launcher: launcher, Config: &config.Config{}}
	ctx := context.Background()
	jobs := cs.BatchV1().Jobs(testNamespace)
	const stays, goes, gone = "0b8f5a52-5d0c-4c8e-9a51-0d3f6f1c2a77", "1b8f5a52-5d0c-4c8e-9a51-0d3f6f1c2a77", "2b8f5a52-5d0c-4c8e-9a51-0d3f6f1c2a77"
	for _, id := range []string{stays, goes} {
		if _, err := jobs.Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: kube.JobName(id)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	cs.PrependReactor("delete", "jobs", func(act k8stesting.Action) (bool, runtime.Object, error) {
		return act.(k8stesting.DeleteAction).GetName() == kube.JobName(stays), nil, errors.New("no answer")
	})

	failed := e.deleteLostJobs(ctx, []string{stays, goes, gone})

	if !slices.Equal(failed, []string{stays}) {
		t.Errorf("failed = %q, want only %q", failed, stays)
	}
	list, err := jobs.List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 1 || list.Items[0].Name != kube.JobName(stays) {
		t.Errorf("%d Jobs left, %v; want the one that could not be deleted", len(list.Items), err)
	}
}

// The term ends between the create of a Job and its record, and a push
// supersedes the run before the next term starts. The cleanup deletes the Job, which
// is suspended and would stay for good. A run that was never claimed has none.
func TestCleanupDeletesTheJobOfALostLaunch(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, _ := twoPods(env)
	servePublish(env, 1, sha('a'))
	id := env.Enqueue(1, sha('a'))
	muchLater(env)
	loseLaunch(t, env, a)
	env.Enqueue(1, sha('c')) // supersedes the run
	never := env.Enqueue(2, sha('d'))
	if err := env.Store.Supersede(env.ctx, never); err != nil {
		t.Fatal(err)
	}
	a.eng.StartTerm(a.ctx)

	if err := a.eng.CleanupOnce(a.ctx); err != nil {
		t.Fatalf("CleanupOnce: %v", err)
	}

	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d Jobs left, want none\n%s", n, env.Logs())
	}
	for _, run := range []string{id, never} {
		if r := env.Run(run); r.State != store.Superseded || !r.CleanedUp {
			t.Errorf("run = %s, cleaned up %v; want superseded and cleaned up", r.State, r.CleanedUp)
		}
	}
	var deleted []string
	for _, act := range env.Kube.Actions() {
		if act.Matches("delete", "jobs") {
			deleted = append(deleted, act.(k8stesting.DeleteAction).GetName())
		}
	}
	if want := []string{kube.JobName(id)}; !slices.Equal(deleted, want) {
		t.Errorf("deletes = %q, want %q: nothing was launched for the run that was never claimed", deleted, want)
	}
}

// The same for a reviewer of a multi review.
func TestCleanupDeletesTheJobOfALostReviewer(t *testing.T) {
	env := newMultiReviewE2E(t, []string{"team-a"}, [][]string{{"team-b"}}, []string{"team-b"}).env
	a, _ := twoPods(env)
	splitReview(t, env, 1, sha('a'))
	loseLaunch(t, env, a)
	if _, err := env.Store.SupersedeMR(env.ctx, env.MRKey(1)); err != nil {
		t.Fatal(err)
	}
	// The reviewers too, or StartTerm would delete the Job and not the cleanup.
	if n, err := env.Store.SupersedeOrphanReviewMembers(env.ctx); err != nil || n != 2 {
		t.Fatalf("SupersedeOrphanReviewMembers = %d, %v; want 2", n, err)
	}
	a.eng.StartTerm(a.ctx)
	if n := len(env.Jobs()); n != 1 {
		t.Fatalf("%d Jobs before the cleanup, want 1", n)
	}

	if err := a.eng.CleanupOnce(a.ctx); err != nil {
		t.Fatalf("CleanupOnce: %v", err)
	}

	if n := len(env.Jobs()); n != 0 {
		t.Errorf("%d Jobs left, want none\n%s", n, env.Logs())
	}
	if left, err := env.Store.ReviewMembersToCleanUp(env.ctx); err != nil || len(left) != 0 {
		t.Errorf("reviewers to clean up = %d, %v; want none", len(left), err)
	}
}

// deleteUnrecorded asks the cluster only for what may have been launched, and a
// Job that is not there is fine. [no database]
func TestDeleteUnrecorded(t *testing.T) {
	t.Parallel()
	const id = "0b8f5a52-5d0c-4c8e-9a51-0d3f6f1c2a77"
	cs, launcher := newFakeKube()
	e := &Engine{Launcher: launcher}
	ctx := context.Background()
	jobs := cs.BatchV1().Jobs(testNamespace)
	if _, err := jobs.Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: kube.JobName(id)}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cs.ClearActions()
	if err := e.deleteUnrecorded(ctx, id, false); err != nil || len(cs.Actions()) != 0 {
		t.Errorf("never claimed: %v and %d requests, want none", err, len(cs.Actions()))
	}
	for _, when := range []string{"a Job is there", "it is gone"} {
		if err := e.deleteUnrecorded(ctx, id, true); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		if list, err := jobs.List(ctx, metav1.ListOptions{}); err != nil || len(list.Items) != 0 {
			t.Errorf("%s: %d Jobs, %v; want none", when, len(list.Items), err)
		}
	}
	cs.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no answer")
	})
	if err := e.deleteUnrecorded(ctx, id, true); err == nil {
		t.Error("a failed delete gives no error, so the cleanup would not try again")
	}
	if err := (&Engine{}).deleteUnrecorded(ctx, id, true); err != nil {
		t.Errorf("with no cluster: %v", err)
	}
}

// Each pass of a pod that lost the lease is refused, with work waiting for it.
func TestAnOldLeaderSendsNothing(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, b := twoPods(env)

	// Dispatched claims what is queued, so the queued run comes last.
	env.Dispatched(1, sha('a')) // its Job is gone: for the watcher
	old := env.Dispatched(2, sha('c'))
	putJob(t, env, old, env.Now(), nil, nil)
	if err := env.Store.Supersede(env.ctx, old); err != nil { // for the cleanup
		t.Fatal(err)
	}
	servePublish(env, 2, sha('c'))
	env.Report(3, sha('d'), resultFor(t, sha('d'), reviewed("no_blocking_issues", "a.go")))
	servePublish(env, 3, sha('d'))
	if _, err := env.Store.InsertCommand(env.ctx, store.Command{
		MR: env.MRKey(4), ProjectPath: testProjectPath, Platform: "gitlab", Kind: "help", CommentID: 1001, Author: "mo", AuthorID: 50,
	}); err != nil {
		t.Fatal(err)
	}
	env.Enqueue(5, sha('e'))
	servePublish(env, 5, sha('e'))
	muchLater(env)

	passes := []struct {
		name string
		once func(*Engine, context.Context) error
	}{
		{"dispatch", (*Engine).DispatchOnce},
		{"publish", (*Engine).PublishOnce},
		{"cleanup", (*Engine).CleanupOnce},
		{"watch", (*Engine).WatchOnce},
		{"commands", (*Engine).CommandsOnce},
	}
	a.mustLead(t, env)
	generation := a.term.Generation()
	refused := func(how string, prepare func()) {
		t.Helper()
		for _, p := range passes {
			// A term of its own for each pass: the first refusal ends a term, and
			// the next pass would not come to the check under test.
			a.term = lease.NewTerm(a.name, generation, time.Now(), podTerm)
			a.ctx = lease.With(env.ctx, a.term)
			prepare()
			rows, asked, acted := allRows(t, env), len(env.GitLab.Requests("", "")), len(env.Kube.Actions())
			if err := p.once(a.eng, a.ctx); !errors.Is(err, lease.ErrNotLeader) {
				t.Errorf("%s, %s: %v; want ErrNotLeader", how, p.name, err)
			}
			if n := len(env.GitLab.Requests("", "")) - asked; n != 0 {
				t.Errorf("%s, %s: %d requests to GitLab, want none", how, p.name, n)
			}
			if n := len(env.Kube.Actions()) - acted; n != 0 {
				t.Errorf("%s, %s: %d actions in the cluster, want none", how, p.name, n)
			}
			if got := changedTables(rows, allRows(t, env)); len(got) != 0 {
				t.Errorf("%s, %s: changed %q, want nothing", how, p.name, got)
			}
		}
	}
	// The lease is still a's in the database, so only its own clock stops it.
	refused("a missed its deadline", func() { a.missDeadline() })
	if err := handOver(env, a, b); err != nil {
		t.Fatal(err)
	}
	refused("a does not know", func() {})

	// The same passes have something to do for the leader.
	for _, p := range passes {
		rows := allRows(t, env)
		if err := p.once(b.eng, b.ctx); err != nil {
			t.Errorf("%s of b: %v", p.name, err)
		}
		if len(changedTables(rows, allRows(t, env))) == 0 {
			t.Errorf("%s: no work was waiting, so the test proves nothing about it", p.name)
		}
	}
}

// A Job can send its result while no pod leads. The next leader publishes it.
func TestAResultIsStoredWithNoLeader(t *testing.T) {
	t.Parallel()
	e := newE2E(t)
	env := e.env
	head := sha('a')
	id := env.Dispatched(1, head)
	servePublish(env, 1, head)

	if code := e.postResult(t, id, "seed-token", resultFor(t, head, reviewed("no_blocking_issues", "a.go"))); code != http.StatusOK {
		t.Fatalf("the result: status %d, want 200", code)
	}
	if r := env.Run(id); r.State != store.Reported || r.Result == nil {
		t.Fatalf("run = %s, with a result %v; want it reported with one", r.State, r.Result != nil)
	}
	if n := len(env.GitLab.Requests("", "")); n != 0 {
		t.Errorf("%d requests to GitLab with no leader, want none", n)
	}

	ctx, term := env.lead(t)
	if term.Generation() != 1 {
		t.Fatalf("generation = %d; want 1: somebody led before", term.Generation())
	}
	env.Engine.StartTerm(ctx)
	if err := env.Engine.PublishOnce(ctx); err != nil {
		t.Fatalf("PublishOnce: %v", err)
	}
	createdComment(t, env, 1)
	wantStatus(t, env, head, gitlab.StatusSuccess, "No blocking issues")
	wantPublished(t, env, id)
}

// leaseOutage is the lease row in a database that can be down for it.
type leaseOutage struct {
	*store.Store
	down atomic.Bool
}

func (o *leaseOutage) err() error {
	if o.down.Load() {
		return errors.New("the database is down")
	}
	return nil
}

func (o *leaseOutage) AcquireLease(ctx context.Context, holder string, ttl time.Duration) (int64, bool, error) {
	if err := o.err(); err != nil {
		return 0, false, err
	}
	return o.Store.AcquireLease(ctx, holder, ttl)
}

func (o *leaseOutage) RenewLease(ctx context.Context, holder string, generation int64, ttl time.Duration) (bool, error) {
	if err := o.err(); err != nil {
		return false, err
	}
	return o.Store.RenewLease(ctx, holder, generation, ttl)
}

func (o *leaseOutage) ReleaseLease(ctx context.Context, holder string, generation int64) error {
	if err := o.err(); err != nil {
		return err
	}
	return o.Store.ReleaseLease(ctx, holder, generation)
}

// No renew comes through while GitLab makes the comment, so the term runs out
// before its ID is stored. The same process leads again, with the same engine,
// and finds the comment. The real elector runs here with its real times, so this
// takes over 10 seconds. It may lose more terms on a slow machine. One that ends
// after the final status was set and before that is stored sets it again, so the
// test takes that status more than once.
func TestADatabaseOutageDoesNotPublishTwice(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	head := sha('a')
	servePublish(env, 1, head)
	notes := env.GitLab.ServeNotes(1)
	id := env.Enqueue(1, head)
	muchLater(env)
	dispatch(t, env)
	token := string(env.Secret(id).Data["result-token"])
	if out, err := env.Store.StoreResult(env.ctx, id, token, resultFor(t, head, reviewed("no_blocking_issues", "a.go")), env.Now()); err != nil || out != store.ResultStored {
		t.Fatalf("StoreResult = %v, %v", out, err)
	}

	db := &leaseOutage{Store: env.Store}
	notes.created = func(r *http.Request) {
		db.down.Store(true)
		cutOff(t, r)
		db.down.Store(false)
	}
	var terms atomic.Int32
	var once sync.Once
	published, stopped := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(env.ctx)
	go func() {
		defer close(stopped)
		elector := &lease.Elector{Store: db, Holder: "a", Log: env.Engine.Log}
		elector.Run(ctx, func(ctx context.Context) {
			terms.Add(1)
			env.Engine.StartTerm(ctx)
			defer env.Engine.EndTerm()
			for ctx.Err() == nil {
				env.Engine.pass(ctx)
				if r, ok, err := env.Store.Run(env.ctx, id); err == nil && ok && r.State == store.Published {
					once.Do(func() { close(published) })
				}
				select {
				case <-ctx.Done():
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
	}()
	stop := func() { cancel(); <-stopped }
	defer stop()
	select {
	case <-published:
	case <-time.After(3 * failoverPatience):
		t.Fatalf("the review is not published after %d terms\n%s", terms.Load(), env.Logs())
	}
	stop()

	if n := terms.Load(); n < 2 {
		t.Errorf("%d term; want a second one, or the test proves nothing", n)
	}
	notes.wantOne(t)
	wantNoteID(t, env, 1, createdNote)
	states := statusesOf(t, env, head)
	if len(states) < 2 || !strings.HasPrefix(states[0], "running: ") ||
		slices.ContainsFunc(states[1:], func(s string) bool { return !strings.HasPrefix(s, "success: ") }) {
		t.Errorf("commit statuses = %q, want running and then only success", states)
	}
	created := 0
	for _, act := range env.Kube.Actions() {
		if act.Matches("create", "jobs") {
			created++
		}
	}
	if len(env.Jobs()) != 1 || created != 1 {
		t.Errorf("%d Jobs, %d created; want one", len(env.Jobs()), created)
	}
}
