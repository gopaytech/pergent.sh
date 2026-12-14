package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const goodDigest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var bundleGVRs = map[schema.GroupVersionResource]string{
	{Group: "certificates.k8s.io", Version: "v1", Resource: "clustertrustbundles"}:      "ClusterTrustBundleList",
	{Group: "certificates.k8s.io", Version: "v1beta1", Resource: "clustertrustbundles"}: "ClusterTrustBundleList",
}

// liveBundle is a ClusterTrustBundle the Substrate CA read accepts.
func liveBundle() *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "certificates.k8s.io/v1", "kind": "ClusterTrustBundle",
		"metadata": map[string]any{"name": "ate", "labels": map[string]any{"podcert.ate.dev/canarying": "live"}},
		"spec":     map[string]any{"signerName": "servicedns.podcert.ate.dev/identity", "trustBundle": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"},
	}}
	return u
}

// checkerOn is a checker whose every place is good: a token file, an image
// with a digest, a CA, and a pod namespace that is not the Jobs one. A test
// breaks one thing.
func checkerOn(t *testing.T, objs ...runtime.Object) (substrateChecker, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	ns := filepath.Join(dir, "namespace")
	if err := os.WriteFile(token, []byte("tkn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ns, []byte("pergent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), bundleGVRs, objs...)
	c := newSubstrateChecker(&config.Config{Jobs: config.Jobs{
		Image: "ghcr.io/x/pergent:v0.16.0" + goodDigest, SecurityImage: "ghcr.io/x/pergent-security:v0.16.0" + goodDigest, Namespace: "pergent-jobs"}}, dyn, nil)
	c.tokenFile, c.podNamespaceFile = token, ns
	return c, dyn
}

func goodSettings() store.SubstrateSettings {
	return store.SubstrateSettings{Enabled: true, Atespace: "team-a", Address: "api.ate-system.svc:443", CallbackURL: "https://pergent.example.com"}
}

func TestSubstrateProblemsNone(t *testing.T) {
	t.Parallel()
	c, _ := checkerOn(t, liveBundle())
	if got := c.problems(context.Background(), goodSettings()); len(got) != 0 {
		t.Errorf("problems = %q, want none", got)
	}
}

// Each reason alone, and all of them together in one answer.
func TestSubstrateProblemsEachReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		break_ func(c *substrateChecker, dyn *dynamicfake.FakeDynamicClient, v *store.SubstrateSettings)
		with   []runtime.Object
		want   string // a part of the one reason
	}{
		"no atespace": {func(_ *substrateChecker, _ *dynamicfake.FakeDynamicClient, v *store.SubstrateSettings) {
			v.Atespace = ""
		}, []runtime.Object{liveBundle()}, "atespace is empty"},
		"image has no digest": {func(c *substrateChecker, _ *dynamicfake.FakeDynamicClient, _ *store.SubstrateSettings) {
			c.jobsImage = "ghcr.io/x/pergent:v0.16.0"
		}, []runtime.Object{liveBundle()}, "jobs.image needs a sha256 digest"},
		"security image old": {func(c *substrateChecker, _ *dynamicfake.FakeDynamicClient, _ *store.SubstrateSettings) {
			c.securityImage = "ghcr.io/x/pergent-security:v0.15.0" + goodDigest
		}, []runtime.Object{liveBundle()}, "jobs.security_image has the tag"},
		"no token file": {func(c *substrateChecker, _ *dynamicfake.FakeDynamicClient, _ *store.SubstrateSettings) {
			c.tokenFile += "-gone"
		}, []runtime.Object{liveBundle()}, "token file is missing"},
		"empty token file": {func(c *substrateChecker, _ *dynamicfake.FakeDynamicClient, _ *store.SubstrateSettings) {
			if err := os.WriteFile(c.tokenFile, []byte("\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []runtime.Object{liveBundle()}, "token file is missing"},
		"no CA": {nil, nil, "no Substrate CA"},
		"own namespace": {func(c *substrateChecker, _ *dynamicfake.FakeDynamicClient, _ *store.SubstrateSettings) {
			c.jobsNamespace = "pergent"
		}, []runtime.Object{liveBundle()}, "namespace pergent.sh runs in"},
	} {
		c, dyn := checkerOn(t, tc.with...)
		v := goodSettings()
		if tc.break_ != nil {
			tc.break_(&c, dyn, &v)
		}
		got := c.problems(ctx, v)
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: problems = %q, want one with %q", name, got, tc.want)
		}
	}

	// Everything wrong at once: every reason is there.
	c, _ := checkerOn(t)
	c.jobsImage, c.securityImage, c.tokenFile, c.jobsNamespace = "x:latest", "y:latest", c.tokenFile+"-gone", "pergent"
	got := c.problems(ctx, store.SubstrateSettings{Address: "api.ate-system.svc:443", CallbackURL: "https://pergent.example.com"})
	if len(got) != 6 {
		t.Errorf("all wrong: %d problems %q, want 6 (atespace, 2 images, token, CA, namespace)", len(got), got)
	}
}

// With no pod namespace file (outside a cluster) there is nothing to compare.
func TestSubstrateProblemsNoNamespaceFile(t *testing.T) {
	t.Parallel()
	c, _ := checkerOn(t, liveBundle())
	c.podNamespaceFile += "-gone"
	c.jobsNamespace = "pergent"
	if got := c.problems(context.Background(), goodSettings()); len(got) != 0 {
		t.Errorf("problems = %q, want none", got)
	}
}

// A read that is forbidden, fails or is slow says so, and is not "not
// installed". The reason never holds the error text, which is logged.
func TestSubstrateCAProblemKinds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		slow   bool
		want   string
		wantNo string
	}{
		"forbidden":    {err: apierrors.NewForbidden(schema.GroupResource{Resource: "clustertrustbundles"}, "", errors.New("secret detail")), want: "not allowed to read the Substrate CA", wantNo: "no Substrate CA"},
		"unauthorized": {err: apierrors.NewUnauthorized("secret detail"), want: "not allowed to read the Substrate CA", wantNo: "no Substrate CA"},
		"server error": {err: errors.New("dial tcp 10.1.2.3:443: secret detail"), want: "could not read the Substrate CA", wantNo: "no Substrate CA"},
		"slow":         {slow: true, want: "took more than", wantNo: "no Substrate CA"},
	} {
		c, _ := checkerOn(t)
		c.caTimeout = 20 * time.Millisecond
		c.readCA = func(ctx context.Context) ([]byte, error) {
			if tc.slow {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, tc.err
		}
		got := c.caProblem(context.Background())
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.wantNo) || strings.Contains(got, "secret detail") || strings.Contains(got, "10.1.2.3") {
			t.Errorf("%s: reason = %q", name, got)
		}
	}
}

// The real CA read through a fake cluster: forbidden by the API server.
func TestSubstrateCAForbiddenThroughTheClusterRead(t *testing.T) {
	t.Parallel()
	c, dyn := checkerOn(t)
	dyn.PrependReactor("list", "clustertrustbundles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "clustertrustbundles"}, "", errors.New("no"))
	})
	got := c.caProblem(context.Background())
	if !strings.Contains(got, "not allowed to read the Substrate CA") {
		t.Errorf("reason = %q", got)
	}
}

// The runner and the checker look at the same places, and building them asks
// nothing of the cluster or of Substrate.
func TestNewSubstrate(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), bundleGVRs, liveBundle())
	client := kubefake.NewSimpleClientset()
	cfg := &config.Config{CallbackURL: "https://pergent.example.com", Jobs: config.Jobs{
		Image: "ghcr.io/x/pergent:v0.16.0" + goodDigest, SecurityImage: "ghcr.io/x/pergent-security:v0.16.0" + goodDigest, Namespace: "pergent-jobs"}}
	r, c := newSubstrate(cfg, client, dyn, nil, nil)
	if n := len(dyn.Actions()) + len(client.Actions()); n != 0 {
		t.Errorf("%d calls to the cluster while building; want none", n)
	}
	if r.Namespace != c.jobsNamespace || r.Namespace != "pergent-jobs" || r.CallbackURL != cfg.CallbackURL || r.Kube == nil || r.Clients == nil {
		t.Errorf("runner = namespace %q, callback %q; want the config's, as the checker", r.Namespace, r.CallbackURL)
	}
	if r.ClusterDomain == "" || r.OwnNamespace != c.ownNamespace() {
		t.Errorf("cluster domain %q, own namespace %q; want both set at the start", r.ClusterDomain, r.OwnNamespace)
	}
	// Both read the CA from the cluster.
	_, _ = r.Clients(context.Background(), "api.example.com:443")
	byRunner := len(dyn.Actions())
	_ = c.caProblem(context.Background())
	if byRunner == 0 || len(dyn.Actions()) == byRunner {
		t.Errorf("%d reads by the runner, %d in all; want each to read the CA", byRunner, len(dyn.Actions()))
	}
}
