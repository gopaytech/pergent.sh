package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/gopaytech/pergent.sh/internal/lease"
)

// Both Kubernetes clients of the server work with no term and under a live one,
// and send nothing once the term has ended.
func TestAnEndedTermSendsNothingToKubernetes(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"j"}}`)
	}))
	defer srv.Close()
	clientset, dyn, err := kubeClients(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	calls := map[string]func(ctx context.Context) error{
		"clientset": func(ctx context.Context) error {
			_, err := clientset.BatchV1().Jobs("ns").Get(ctx, "j", metav1.GetOptions{})
			return err
		},
		"dynamic": func(ctx context.Context) error {
			_, err := dyn.Resource(gvr).Namespace("ns").Get(ctx, "j", metav1.GetOptions{})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			count.Store(0)
			term := lease.NewTerm("a", 1, time.Now(), time.Hour)
			led := lease.With(context.Background(), term)
			if err := call(context.Background()); err != nil {
				t.Errorf("with no term: %v", err)
			}
			if err := call(led); err != nil {
				t.Errorf("under a live term: %v", err)
			}
			term.End()
			if err := call(led); !errors.Is(err, lease.ErrNotLeader) {
				t.Errorf("after the term: %v; want ErrNotLeader", err)
			}
			if n := count.Load(); n != 2 {
				t.Errorf("%d requests; want the 2 before the end", n)
			}
		})
	}
}
