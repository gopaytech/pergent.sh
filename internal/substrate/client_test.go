package substrate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const testAddress = "api.test.svc:443"

// The generated client must satisfy API. This fails to compile if it does not.
var _ API = ateapi.ControlClient(nil)

// testPKI is a CA and a server certificate for the host of testAddress.
type testPKI struct {
	caPEM []byte
	cert  tls.Certificate
}

func newPKI(t *testing.T, host string) testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return testPKI{
		caPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		cert:  tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
	}
}

// fakeControl answers GetActor and remembers the authorization header of
// every call.
type fakeControl struct {
	ateapi.UnimplementedControlServer
	mu   sync.Mutex
	auth []string
}

func (f *fakeControl) GetActor(ctx context.Context, req *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.auth = append(f.auth, strings.Join(md.Get("authorization"), ","))
	f.mu.Unlock()
	return &ateapi.Actor{}, nil
}

func (f *fakeControl) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...)
}

// testEnv is a TLS gRPC server on a bufconn listener, a token file, and a
// Clients wired to both. The CA the Clients reads is caPEM, which a test can
// change.
type testEnv struct {
	clients *Clients
	server  *fakeControl
	token   string

	mu      sync.Mutex
	pki     testPKI
	caPEM   []byte
	caReads atomic.Int32
	now     time.Time
	retired []io.Closer
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	e := &testEnv{server: &fakeControl{}, now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	e.pki = newPKI(t, "api.test.svc")
	e.caPEM = e.pki.caPEM

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return &e.pki.cert, nil
		},
	})))
	ateapi.RegisterControlServer(srv, e.server)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	e.token = filepath.Join(t.TempDir(), "token")
	e.writeToken(t, "a")

	e.clients = &Clients{
		TokenFile: e.token,
		CA: func(context.Context) ([]byte, error) {
			e.caReads.Add(1)
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.caPEM, nil
		},
		Now: func() time.Time {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.now
		},
		dialer: func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) },
		retire: func(c io.Closer) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.retired = append(e.retired, c)
		},
	}
	t.Cleanup(e.clients.closeAll)
	return e
}

func (e *testEnv) writeToken(t *testing.T, v string) {
	t.Helper()
	if err := os.WriteFile(e.token, []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newServerCA moves the server certificate to a new CA. The CA the Clients
// reads does not change until the test says so.
func (e *testEnv) newServerCA(t *testing.T) []byte {
	t.Helper()
	p := newPKI(t, "api.test.svc")
	e.mu.Lock()
	e.pki = p
	e.mu.Unlock()
	return p.caPEM
}

func (e *testEnv) setCA(ca []byte) {
	e.mu.Lock()
	e.caPEM = ca
	e.mu.Unlock()
}

func (e *testEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *testEnv) retiredCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.retired)
}

func call(t *testing.T, c *Clients) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	api, err := c.For(ctx, testAddress)
	if err != nil {
		return err
	}
	_, err = api.GetActor(ctx, &ateapi.GetActorRequest{})
	return err
}

func TestTokenReadEachCall(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	if err := call(t, e.clients); err != nil {
		t.Fatal(err)
	}
	e.writeToken(t, "b")
	if err := call(t, e.clients); err != nil {
		t.Fatal(err)
	}
	got := e.server.seen()
	if len(got) != 2 || got[0] != "Bearer a" || got[1] != "Bearer b" {
		t.Fatalf("authorization headers = %q, want [Bearer a Bearer b]", got)
	}
}

func TestTokenCreds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(good, []byte("  s3cret-value \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !(tokenCreds{file: good}).RequireTransportSecurity() {
		t.Fatal("the token must only go over TLS")
	}
	md, err := tokenCreds{file: good}.GetRequestMetadata(context.Background())
	if err != nil || md["authorization"] != "Bearer s3cret-value" {
		t.Fatalf("metadata = %v, err = %v", md, err)
	}
	for name, file := range map[string]string{"missing": filepath.Join(dir, "none"), "empty": empty} {
		_, err := tokenCreds{file: file}.GetRequestMetadata(context.Background())
		if err == nil {
			t.Fatalf("%s token file: want an error", name)
		}
		if strings.Contains(err.Error(), "s3cret-value") {
			t.Fatalf("%s: the error must not carry a token: %v", name, err)
		}
	}
}

func ctb(name, signer, live, pemText string) *unstructured.Unstructured {
	labels := map[string]any{}
	if live != "" {
		labels["podcert.ate.dev/canarying"] = live
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "certificates.k8s.io/v1",
		"kind":       "ClusterTrustBundle",
		"metadata":   map[string]any{"name": name, "labels": labels},
		"spec":       map[string]any{"signerName": signer, "trustBundle": pemText},
	}}
}

// betaOnly moves a bundle to v1beta1, the only version some clusters serve.
func betaOnly(u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetAPIVersion("certificates.k8s.io/v1beta1")
	return u
}

var ctbGVRs = map[schema.GroupVersionResource]string{
	{Group: "certificates.k8s.io", Version: "v1", Resource: "clustertrustbundles"}:      "ClusterTrustBundleList",
	{Group: "certificates.k8s.io", Version: "v1beta1", Resource: "clustertrustbundles"}: "ClusterTrustBundleList",
}

func TestClusterCA(t *testing.T) {
	t.Parallel()
	const signer = "servicedns.podcert.ate.dev/identity"
	const missing = "Substrate is not installed in this cluster: its CA was not found"

	// notServed makes a version answer like an API server that does not serve it.
	notServed := func(version string) func(*dynamicfake.FakeDynamicClient) {
		return func(f *dynamicfake.FakeDynamicClient) {
			f.PrependReactor("list", "clustertrustbundles", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetResource().Version != version {
					return false, nil, nil
				}
				return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), "")
			})
		}
	}

	tests := []struct {
		name    string
		objects []runtime.Object
		setup   func(*dynamicfake.FakeDynamicClient)
		want    string
		wantErr string
	}{
		{
			name: "the live bundle of the right signer is picked out of 3",
			objects: []runtime.Object{
				ctb("other-signer", "example.com/other", "live", "WRONG-SIGNER"),
				ctb("old", signer, "canary", "NOT-LIVE"),
				ctb("current", signer, "live", "THE-CA"),
			},
			want: "THE-CA",
		},
		{
			name:    "none found",
			objects: []runtime.Object{ctb("old", signer, "canary", "NOT-LIVE")},
			wantErr: missing,
		},
		{
			name:    "no bundle at all",
			wantErr: missing,
		},
		{
			name:    "only v1beta1 is served",
			objects: []runtime.Object{betaOnly(ctb("current", signer, "live", "THE-CA"))},
			setup:   notServed("v1"),
			want:    "THE-CA",
		},
		{
			name:    "neither version is served",
			setup:   func(f *dynamicfake.FakeDynamicClient) { notServed("v1")(f); notServed("v1beta1")(f) },
			wantErr: missing,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), ctbGVRs, tt.objects...)
			if tt.setup != nil {
				tt.setup(dyn)
			}
			got, err := ClusterCA(dyn)(context.Background())
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(got)) != tt.want {
				t.Fatalf("got %q, err %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestClusterCAOtherError(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), ctbGVRs)
	dyn.PrependReactor("list", "clustertrustbundles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "clustertrustbundles"}, "", errors.New("no"))
	})
	_, err := ClusterCA(dyn)(context.Background())
	if err == nil || strings.Contains(err.Error(), "not installed") {
		t.Fatalf("a forbidden read must not look like a missing install: %v", err)
	}
}

func TestClientsReuse(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	ctx := context.Background()
	a, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("the same address must give the same client")
	}
	if err := call(t, e.clients); err != nil {
		t.Fatal(err)
	}
	if n := e.caReads.Load(); n != 1 {
		t.Fatalf("the CA was read %d times, want 1", n)
	}
}

func TestClientsRenewedCA(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	ctx := context.Background()
	api, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}

	// The server moves to a new CA. The old CA no longer verifies it.
	newCA := e.newServerCA(t)
	_, err = api.GetActor(ctx, &ateapi.GetActorRequest{})
	if err == nil || status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("want a TLS verification error, got %v", err)
	}

	// The cluster has the new CA now. The next call reads it and works.
	e.setCA(newCA)
	if err := call(t, e.clients); err != nil {
		t.Fatalf("the call after the TLS error must work: %v", err)
	}
	if n := e.caReads.Load(); n != 2 {
		t.Fatalf("the CA was read %d times, want 2", n)
	}
	// The old connection is retired, not closed on the spot.
	if n := e.retiredCount(); n != 1 {
		t.Fatalf("%d connections retired, want 1", n)
	}
}

// A TLS error with an unchanged CA is a real failure: the connection stays.
func TestClientsTLSErrorSameCA(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	first, err := e.clients.For(context.Background(), testAddress)
	if err != nil {
		t.Fatal(err)
	}
	e.newServerCA(t)
	if err := call(t, e.clients); err == nil {
		t.Fatal("want a TLS error")
	}
	second, err := e.clients.For(context.Background(), testAddress)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || e.retiredCount() != 0 {
		t.Fatal("an unchanged CA must keep the connection")
	}
	if n := e.caReads.Load(); n != 2 {
		t.Fatalf("the CA was read %d times, want 2", n)
	}
}

func TestClientsStaleCA(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	ctx := context.Background()
	first, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}

	e.advance(59 * time.Minute)
	if _, err := e.clients.For(ctx, testAddress); err != nil {
		t.Fatal(err)
	}
	if n := e.caReads.Load(); n != 1 {
		t.Fatalf("read the CA after 59 minutes: %d reads, want 1", n)
	}

	// After 1 hour the CA is read again. The same CA keeps the connection.
	e.advance(2 * time.Minute)
	same, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	if n := e.caReads.Load(); n != 2 || same != first {
		t.Fatalf("reads = %d, same client = %v, want 2 and true", n, same == first)
	}

	// A changed CA opens a new connection.
	e.setCA(e.newServerCA(t))
	e.advance(time.Hour)
	changed, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	if changed == first {
		t.Fatal("a changed CA must open a new connection")
	}
	if _, err := changed.GetActor(ctx, &ateapi.GetActorRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestClientsCAErrors(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	e.setCA([]byte("not pem"))
	if _, err := e.clients.For(context.Background(), testAddress); err == nil {
		t.Fatal("a CA that is not PEM must fail")
	}
	e.clients.CA = func(context.Context) ([]byte, error) { return nil, io.ErrUnexpectedEOF }
	if _, err := e.clients.For(context.Background(), testAddress); err == nil {
		t.Fatal("a CA read error must reach the caller")
	}
}

func TestClientsConcurrent(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			api, err := e.clients.For(ctx, testAddress)
			if err != nil {
				errs <- err
				return
			}
			_, err = api.GetActor(ctx, &ateapi.GetActorRequest{})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := e.caReads.Load(); n != 1 {
		t.Fatalf("the CA was read %d times, want 1", n)
	}
}
