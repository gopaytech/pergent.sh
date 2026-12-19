package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// fakeLauncher is a Launcher on a fake clientset that gives each created Job a
// UID and checks the UID that a delete names, as the API server does.
func fakeLauncher() (*Launcher, *fake.Clientset) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		j := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		j.UID = types.UID("job-uid-123")
		return false, nil, nil
	})
	cs.PrependReactor("delete", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		d := a.(k8stesting.DeleteActionImpl)
		if d.DeleteOptions.Preconditions == nil {
			return false, nil, nil
		}
		job, err := cs.Tracker().Get(a.GetResource(), a.GetNamespace(), d.GetName())
		if err != nil {
			return true, nil, err
		}
		if uid := d.DeleteOptions.Preconditions.UID; uid != nil && *uid != job.(*batchv1.Job).UID {
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), d.GetName(), errors.New("the UID does not match"))
		}
		return false, nil, nil
	})
	return &Launcher{Client: cs, Namespace: "reviews"}, cs
}

// jobLaunches are the two ways a Job starts: with the inputs of a review, and
// with one Secret as a scan.
func jobLaunches() map[string]func(l *Launcher) (name string, err error) {
	return map[string]func(l *Launcher) (string, error){
		"review": func(l *Launcher) (string, error) {
			p := testParams()
			return p.Name, l.Launch(context.Background(), p, Secrets{GitToken: "g", LLMKey: "l", ResultToken: "r"})
		},
		"scan": func(l *Launcher) (string, error) {
			p := testSecurityParams()
			return p.Name, l.LaunchSecurity(context.Background(), p, "l", "r")
		},
	}
}

// deletesOf are the deletes of Jobs that cs got.
func deletesOf(cs *fake.Clientset) (out []k8stesting.DeleteActionImpl) {
	for _, a := range cs.Actions() {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok && a.GetResource().Resource == "jobs" {
			out = append(out, d)
		}
	}
	return out
}

func TestAFailedLaunchDeletesItsOwnJob(t *testing.T) {
	for name, launch := range jobLaunches() {
		t.Run(name, func(t *testing.T) {
			l, cs := fakeLauncher()
			boom := errors.New("secret create denied")
			cs.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, boom
			})
			job, err := launch(l)
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v, want the original error", err)
			}
			deletes := deletesOf(cs)
			if len(deletes) != 1 || deletes[0].GetName() != job {
				t.Fatalf("deletes = %+v, want one of %s", deletes, job)
			}
			o := deletes[0].DeleteOptions
			if o.Preconditions == nil || o.Preconditions.UID == nil || *o.Preconditions.UID != "job-uid-123" {
				t.Errorf("preconditions = %+v, want the UID of the created Job", o.Preconditions)
			}
			if o.PropagationPolicy == nil || *o.PropagationPolicy != metav1.DeletePropagationBackground {
				t.Errorf("propagation = %v", o.PropagationPolicy)
			}
			if _, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), job, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("the Job must be gone, get err = %v", err)
			}
		})
	}
}

func TestTheUnsuspendNamesTheUID(t *testing.T) {
	for name, launch := range jobLaunches() {
		t.Run(name, func(t *testing.T) {
			l, cs := fakeLauncher()
			if _, err := launch(l); err != nil {
				t.Fatal(err)
			}
			var patches []string
			for _, a := range cs.Actions() {
				if p, ok := a.(k8stesting.PatchAction); ok {
					patches = append(patches, string(p.GetPatch()))
				}
			}
			if want := `{"metadata":{"uid":"job-uid-123"},"spec":{"suspend":false}}`; len(patches) != 1 || patches[0] != want {
				t.Errorf("patches = %v, want %s", patches, want)
			}
		})
	}
}

func TestAConflictOnCleanupIsNotAnError(t *testing.T) {
	jobs := batchv1.Resource("jobs")
	for name, c := range map[string]struct {
		answer error
		failed bool
	}{
		"another UID": {apierrors.NewConflict(jobs, "j", errors.New("the UID does not match")), false},
		"gone":        {apierrors.NewNotFound(jobs, "j"), false},
		"denied":      {apierrors.NewForbidden(jobs, "j", errors.New("no")), true},
	} {
		t.Run(name, func(t *testing.T) {
			l, cs := fakeLauncher()
			cs.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, c.answer
			})
			cs.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("boom")
			})
			for kind, launch := range jobLaunches() {
				job, err := launch(l)
				if want := "create secret for job " + job + ": boom"; err == nil || err.Error() != want {
					t.Errorf("%s: err = %v, want only %q", kind, err, want)
				}
			}
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j", UID: "job-uid-123"}}
			if err := l.deleteCreated(context.Background(), job); (err != nil) != c.failed {
				t.Errorf("deleteCreated = %v, want an error: %v", err, c.failed)
			}
		})
	}
}

// The pod froze before the unsuspend, and the next leader put its own Job under
// the name. Whatever the API server answers then, that Job stays as it is.
func TestAFailedLaunchLeavesTheJobOfAnother(t *testing.T) {
	for kind, refusal := range map[string]func(name string) error{
		"conflict": func(name string) error {
			return apierrors.NewConflict(batchv1.Resource("jobs"), name, errors.New("uid mismatch"))
		},
		"invalid": func(name string) error {
			return apierrors.NewInvalid(batchv1.SchemeGroupVersion.WithKind("Job").GroupKind(), name, field.ErrorList{
				field.Invalid(field.NewPath("metadata", "uid"), "job-uid-123", "field is immutable")})
		},
	} {
		for name, launch := range jobLaunches() {
			t.Run(kind+" "+name, func(t *testing.T) {
				l, cs := fakeLauncher()
				var refused error
				cs.PrependReactor("patch", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
					job := a.(k8stesting.PatchAction).GetName()
					other := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: job, Namespace: "reviews", UID: "job-uid-other"}}
					if err := cs.Tracker().Update(a.GetResource(), other, "reviews"); err != nil {
						t.Error(err)
					}
					refused = refusal(job)
					return true, nil, refused
				})
				job, err := launch(l)
				if refused == nil || err == nil || err.Error() != "unsuspend job "+job+": "+refused.Error() {
					t.Errorf("err = %v, want only %v", err, refused)
				}
				got, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), job, metav1.GetOptions{})
				if err != nil || got.UID != "job-uid-other" {
					t.Errorf("the other Job = %+v, %v; want it untouched", got, err)
				}
				if n := len(deletesOf(cs)); n != 1 {
					t.Errorf("%d deletes, want the one that names the UID", n)
				}
			})
		}
	}
}

// With no UID nothing can be checked. So the Job is neither started nor deleted:
// it stays suspended, and the next launch finds it as a leftover.
func TestALaunchWithNoUIDSendsNoUncheckedRequest(t *testing.T) {
	for name, launch := range jobLaunches() {
		t.Run(name, func(t *testing.T) {
			cs := fake.NewSimpleClientset() // gives no UID
			job, err := launch(&Launcher{Client: cs, Namespace: "reviews"})
			if err == nil || !strings.Contains(err.Error(), "no UID") {
				t.Errorf("err = %v, want one about the missing UID", err)
			}
			for _, a := range cs.Actions() {
				if a.GetVerb() != "create" {
					t.Errorf("sent %s %s", a.GetVerb(), a.GetResource().Resource)
				}
			}
			got, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), job, metav1.GetOptions{})
			if err != nil || got.Spec.Suspend == nil || !*got.Spec.Suspend {
				t.Errorf("job = %+v, %v; want it there and suspended", got, err)
			}
		})
	}
}

func TestLaunchOrder(t *testing.T) {
	l, cs := fakeLauncher()
	p := testParams()
	s := Secrets{GitToken: "g", LLMKey: "l", ResultToken: "r"}

	if err := l.Launch(context.Background(), p, s); err != nil {
		t.Fatal(err)
	}

	// Action order: job created suspended, then secret + configmap, then the patch.
	var order []string
	for _, a := range cs.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "patch" {
			order = append(order, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	want := []string{"create jobs", "create secrets", "create configmaps", "patch jobs"}
	if len(order) != len(want) {
		t.Fatalf("order = %v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
	for _, a := range cs.Actions() {
		if c, ok := a.(k8stesting.CreateAction); ok && a.GetResource().Resource == "jobs" {
			j := c.GetObject().(*batchv1.Job)
			if j.Spec.Suspend == nil || !*j.Spec.Suspend {
				t.Errorf("job must be created suspended")
			}
		}
		if pa, ok := a.(k8stesting.PatchAction); ok {
			if string(pa.GetPatch()) != `{"metadata":{"uid":"job-uid-123"},"spec":{"suspend":false}}` || pa.GetPatchType() != types.MergePatchType {
				t.Errorf("patch = %s (%s)", pa.GetPatch(), pa.GetPatchType())
			}
		}
	}

	ctx := context.Background()
	job, err := cs.BatchV1().Jobs("reviews").Get(ctx, p.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if job.Spec.Suspend == nil || *job.Spec.Suspend {
		t.Errorf("job must be unsuspended after Launch, suspend=%v", job.Spec.Suspend)
	}
	sec, err := cs.CoreV1().Secrets("reviews").Get(ctx, p.Name+"-secrets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm, err := cs.CoreV1().ConfigMaps("reviews").Get(ctx, p.Name+"-inputs", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for kind, refs := range map[string][]metav1.OwnerReference{"secret": sec.OwnerReferences, "configmap": cm.OwnerReferences} {
		if len(refs) != 1 || refs[0].UID != "job-uid-123" || refs[0].Kind != "Job" || refs[0].Name != p.Name || refs[0].APIVersion != "batch/v1" {
			t.Errorf("%s ownerRefs = %+v", kind, refs)
		}
	}
}

func TestLaunchCleansUpOnSecretError(t *testing.T) {
	l, cs := fakeLauncher()
	boom := errors.New("secret create denied")
	cs.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, boom
	})
	p := testParams()

	err := l.Launch(context.Background(), p, Secrets{GitToken: "g", LLMKey: "l", ResultToken: "r"})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the original error", err)
	}
	if _, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), p.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("job must be deleted after failure, get err = %v", err)
	}
	var deleted bool
	for _, a := range cs.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && d.GetResource().Resource == "jobs" {
			deleted = true
			if o := d.GetDeleteOptions().PropagationPolicy; o == nil || *o != metav1.DeletePropagationBackground {
				t.Errorf("propagation = %v", o)
			}
		}
	}
	if !deleted {
		t.Errorf("no delete issued")
	}
}

func TestLaunchCleansUpOnPatchError(t *testing.T) {
	l, cs := fakeLauncher()
	boom := errors.New("patch denied")
	cs.PrependReactor("patch", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, boom
	})
	p := testParams()
	if err := l.Launch(context.Background(), p, Secrets{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), p.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("job must be deleted, err = %v", err)
	}
}

func TestLaunchJobCreateError(t *testing.T) {
	l, cs := fakeLauncher()
	boom := errors.New("quota")
	cs.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, boom
	})
	if err := l.Launch(context.Background(), testParams(), Secrets{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() == "delete" {
			t.Errorf("nothing to delete when the Job was never created")
		}
	}
}

func TestDeleteNotFoundIsNil(t *testing.T) {
	l, _ := fakeLauncher()
	if err := l.Delete(context.Background(), "nope"); err != nil {
		t.Errorf("Delete of a missing job = %v", err)
	}
}

func TestDeleteUsesBackgroundPropagation(t *testing.T) {
	l, cs := fakeLauncher()
	p := testParams()
	if err := l.Launch(context.Background(), p, Secrets{}); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(context.Background(), p.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.BatchV1().Jobs("reviews").Get(context.Background(), p.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("job still there: %v", err)
	}
	_ = corev1.Pod{}
}

// logPod stores a pod of job name created at created.
func logPod(t *testing.T, cs *fake.Clientset, job, pod string, created time.Time) {
	t.Helper()
	_, err := cs.CoreV1().Pods("reviews").Create(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: pod, Namespace: "reviews", Labels: map[string]string{"job-name": job}, CreationTimestamp: metav1.NewTime(created),
	}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLaunchLogsTail(t *testing.T) {
	l, cs := fakeLauncher()
	now := time.Now()
	logPod(t, cs, "job-1", "job-1-old", now.Add(-time.Hour))
	logPod(t, cs, "job-1", "job-1-new", now)

	// 300 000 bytes, each one telling where it is.
	var big strings.Builder
	for i := 0; big.Len() < 300000; i++ {
		fmt.Fprintf(&big, "line %06d\n", i)
	}
	full := big.String()[:300000]

	var gotPod, gotContainer string
	var gotTail int64
	l.LogStream = func(_ context.Context, pod, container string, tail int64) (io.ReadCloser, error) {
		gotPod, gotContainer, gotTail = pod, container, tail
		return io.NopCloser(strings.NewReader(full)), nil
	}
	got, err := l.Logs(context.Background(), "job-1", 204800)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 204800 || got != full[len(full)-204800:] {
		t.Errorf("Logs returned %d bytes; want the last 204800 of the log", len(got))
	}
	if gotPod != "job-1-new" || gotContainer != "pergent" || gotTail != 20000 {
		t.Errorf("read pod %q container %q tail %d; want the newest pod's pergent container, 20000 lines", gotPod, gotContainer, gotTail)
	}

	// A small log comes back whole.
	l.LogStream = func(context.Context, string, string, int64) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("short\n")), nil
	}
	if got, err := l.Logs(context.Background(), "job-1", 204800); err != nil || got != "short\n" {
		t.Errorf("Logs = %q, %v; want the whole log", got, err)
	}
}

func TestLaunchLogsCutOnRuneBoundary(t *testing.T) {
	l, cs := fakeLauncher()
	logPod(t, cs, "job-1", "job-1-a", time.Now())
	// "é" is two bytes: a cut after 5 bytes lands inside the second one.
	l.LogStream = func(context.Context, string, string, int64) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("aéééé")), nil // 9 bytes
	}
	got, err := l.Logs(context.Background(), "job-1", 5)
	if err != nil {
		t.Fatal(err)
	}
	if got != "éé" || !utf8.ValidString(got) {
		t.Errorf("Logs = %q; want %q, cut on a character boundary", got, "éé")
	}
}

func TestLaunchLogsErrors(t *testing.T) {
	l, cs := fakeLauncher()
	if _, err := l.Logs(context.Background(), "job-1", 100); err == nil {
		t.Errorf("Logs of a Job without a pod succeeded")
	}
	logPod(t, cs, "job-1", "job-1-a", time.Now())
	l.LogStream = func(context.Context, string, string, int64) (io.ReadCloser, error) {
		return nil, errors.New("container is waiting to start")
	}
	if _, err := l.Logs(context.Background(), "job-1", 100); err == nil {
		t.Errorf("Logs succeeded though the stream failed")
	}
}

// Without an injected stream, the log is read through the pods/log API.
func TestLaunchLogsViaClient(t *testing.T) {
	l, cs := fakeLauncher()
	logPod(t, cs, "job-1", "job-1-a", time.Now())
	got, err := l.Logs(context.Background(), "job-1", 204800)
	if err != nil || got != "fake logs" {
		t.Errorf("Logs = %q, %v; want the fake clientset's log", got, err)
	}
}

func TestLaunchJobSecrets(t *testing.T) {
	l, _ := fakeLauncher()
	p := testParams()
	if err := l.Launch(context.Background(), p, Secrets{GitToken: "g1", LLMKey: "l1", ResultToken: "r1"}); err != nil {
		t.Fatal(err)
	}
	got, err := l.JobSecrets(context.Background(), p.Name)
	if err != nil || got != (Secrets{GitToken: "g1", LLMKey: "l1", ResultToken: "r1"}) {
		t.Errorf("JobSecrets = %+v, %v", got, err)
	}
	if _, err := l.JobSecrets(context.Background(), "nope"); err == nil {
		t.Errorf("JobSecrets of a missing Job succeeded")
	}
}

// A legacy panel merge Job's Secret (a main build made it) gives model B's
// key back too, so its logs hide it. No Job stores the key now.
func TestJobSecretsLegacyKeyB(t *testing.T) {
	l, cs := fakeLauncher()
	p := testParams()
	p.Namespace = l.Namespace
	sec := BuildSecret(p, nil, Secrets{GitToken: "g1", LLMKey: "l1", ResultToken: "r1"})
	sec.Data[keyLegacyKeyB] = []byte("lb")
	if _, err := cs.CoreV1().Secrets(l.Namespace).Create(context.Background(), sec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	want := Secrets{GitToken: "g1", LLMKey: "l1", LegacyKeyB: "lb", ResultToken: "r1"}
	if got, err := l.JobSecrets(context.Background(), p.Name); err != nil || got != want {
		t.Errorf("JobSecrets = %+v, %v; want %+v", got, err, want)
	}
}

// No Job's Secret holds llm-api-key-b, even when a caller passes the key.
func TestBuildSecretNeverStoresLegacyKeyB(t *testing.T) {
	for name, p := range map[string]JobParams{"review": testParams(), "judge": judgeParams()} {
		sec := BuildSecret(p, nil, Secrets{GitToken: "g", LLMKey: "l", LegacyKeyB: "stray", ResultToken: "r"})
		if _, ok := sec.Data[keyLegacyKeyB]; ok {
			t.Errorf("%s: the Secret holds %s", name, keyLegacyKeyB)
		}
	}
}
