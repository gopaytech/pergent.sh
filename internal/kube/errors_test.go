package kube

import (
	"context"
	"errors"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

// A Job of the same name is a leftover of an earlier attempt: Launch says so
// with ErrAlreadyExists, and the Kubernetes error stays in the chain.
func TestLaunchAlreadyExistsSentinel(t *testing.T) {
	l, cs := fakeLauncher()
	p := testParams()
	old := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: l.Namespace}}
	if _, err := cs.BatchV1().Jobs(l.Namespace).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	err := l.Launch(context.Background(), p, Secrets{GitToken: "g", LLMKey: "l", ResultToken: "r"})
	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Launch = %v; want errors.Is ErrAlreadyExists", err)
	}
	if !apierrors.IsAlreadyExists(err) {
		t.Errorf("Launch = %v; want the Kubernetes AlreadyExists error kept in the chain", err)
	}
}

// Any other create error is not the sentinel.
func TestLaunchOtherErrorIsNotAlreadyExists(t *testing.T) {
	l, cs := fakeLauncher()
	cs.PrependReactor("create", "jobs", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	if err := l.Launch(context.Background(), testParams(), Secrets{}); errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Launch = %v; want no ErrAlreadyExists", err)
	}
}
