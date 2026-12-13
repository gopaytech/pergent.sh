package substrate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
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
	now := runTime.Add(20 * time.Minute)
	finished, live, young, closed := n[0], n[1], n[2], n[3]
	e.owners = map[string]store.ActorOwner{
		finished: {Recorded: true, ScanID: "1"}, live: {Recorded: true, Running: true, RunID: "2"},
	}
	e.opened = map[string]time.Time{young: now.Add(-14 * time.Minute)}
	if err := e.Delete(t.Context(), closed); err != nil {
		t.Fatal(err)
	}
	e.deleted, e.log = nil, nil
	for _, name := range append(slices.Clone(n), "pergent-x", "other-x", "pergent") {
		e.actors = append(e.actors, actorIn(name, stateRunning, 3))
	}
	fresh := actorIn("pergent-fresh", stateSuspended, 1)
	fresh.Metadata.CreateTime.Seconds = now.Unix() - 60
	e.actors = append(e.actors, fresh)

	if err := e.Sweep(t.Context(), now); err != nil {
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
	now := runTime.Add(20 * time.Minute)
	for _, step := range []string{"ActorOwner pergent-review-a", "delete secrets pergent-review-a-secrets", "list secrets",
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

// pergent.sh stopped after it made the credential Secret and before it
// recorded the actor.
func TestSweepSecrets(t *testing.T) {
	t.Parallel()
	e := newLaunchEnv(t)
	e.settings.Atespace = "pergent"
	n := launchAll(t, e, 3)
	noRow, closed, open := n[0], n[1], n[2]
	e.settings = store.SubstrateSettings{}
	delete(e.rows, noRow)
	_ = e.CloseActor(t.Context(), closed, runTime)
	e.owners = map[string]store.ActorOwner{open: {Recorded: true, Running: true}}

	// A Job's objects have the same names and labels, and an owner.
	p := reviewParams()
	p.Name, p.Namespace = "pergent-review-job", jobsNamespace
	job := kube.BuildJob(p)
	job.UID = "1"
	scan := scanParams()
	scan.Namespace = jobsNamespace
	owned := kube.BuildSecret(p, job, runSecrets)
	annotated := owned.DeepCopy() // even with our annotation, an owner means a Job
	annotated.Name, annotated.Annotations = "pergent-review-job2-secrets", map[string]string{annotationDeadline: runTime.Format(time.RFC3339)}
	unreadable := kube.BuildSecret(p, nil, runSecrets)
	unreadable.Name, unreadable.Annotations = "pergent-review-job3-secrets", map[string]string{annotationDeadline: "soon"}
	jobs := e.kube.CoreV1().Secrets(jobsNamespace)
	for _, s := range []*metav1.ObjectMeta{&owned.ObjectMeta, &annotated.ObjectMeta, &unreadable.ObjectMeta} {
		sec := owned.DeepCopy()
		sec.ObjectMeta = *s
		if _, err := jobs.Create(t.Context(), sec, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := jobs.Create(t.Context(), kube.BuildSecuritySecret(scan, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: scan.Name, UID: "2"}}, "k", "t"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	all := e.objects(t)
	e.log = nil

	// At the deadline nothing is over yet.
	if err := e.Sweep(t.Context(), runTime.Add(14*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := e.objects(t); !slices.Equal(got, all) {
		t.Errorf("left %v, want %v", got, all)
	}
	if err := e.Sweep(t.Context(), runTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := slices.DeleteFunc(slices.Clone(all), func(s string) bool { return strings.HasPrefix(s, noRow+"-") || strings.HasPrefix(s, closed+"-") })
	if got := e.objects(t); !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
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
