package substrate

import (
	"bytes"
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
	"log/slog"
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

	"github.com/gopaytech/pergent.sh/internal/lease"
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
	gate    chan struct{} // when set, a CA read waits until it is closed
	started chan struct{} // when set, a CA read says it began
	caErr   error         // when set, a CA read fails with it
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
			gate, started := e.gate, e.started
			e.mu.Unlock()
			if started != nil {
				started <- struct{}{}
			}
			if gate != nil {
				<-gate
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.caErr != nil {
				return nil, e.caErr
			}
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
	t.Cleanup(func() { closeAll(e.clients) })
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

// closeAll closes every connection of c.
func closeAll(c *Clients) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.slots {
		s.mu.Lock()
		if s.cur != nil {
			_ = s.cur.conn.Close()
		}
		s.mu.Unlock()
	}
}

// settle waits for the CA read in progress at an address, if there is one.
func settle(c *Clients, address string) {
	s := c.slotFor(address)
	s.mu.Lock()
	f := s.flight
	s.mu.Unlock()
	if f != nil {
		<-f.done
	}
}

// block makes the next CA reads wait until release is called. Each read that
// begins sends on the returned channel.
func (e *testEnv) block(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	gate, st := make(chan struct{}), make(chan struct{}, 64)
	e.mu.Lock()
	e.gate, e.started = gate, st
	e.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return st, release
}

func (e *testEnv) failCA(err error) {
	e.mu.Lock()
	e.caErr = err
	e.mu.Unlock()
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
	settle(e.clients, testAddress)
	if n := e.caReads.Load(); n != 1 {
		t.Fatalf("read the CA after 59 minutes: %d reads, want 1", n)
	}

	// After 1 hour the CA is read again. The same CA keeps the connection.
	e.advance(2 * time.Minute)
	same, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	settle(e.clients, testAddress)
	if n := e.caReads.Load(); n != 2 || same != first {
		t.Fatalf("reads = %d, same client = %v, want 2 and true", n, same == first)
	}

	// A changed CA opens a new connection.
	e.setCA(e.newServerCA(t))
	e.advance(time.Hour)
	if _, err := e.clients.For(ctx, testAddress); err != nil {
		t.Fatal(err)
	}
	settle(e.clients, testAddress)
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

// A panic in the read of the CA would stop the process: the read has its own
// goroutine. Each waiting caller gets an error, and the next read works.
func TestClientsCAPanic(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	var logs bytes.Buffer
	e.clients.Log = slog.New(slog.NewTextHandler(&logs, nil))
	read := e.clients.CA
	e.clients.CA = func(context.Context) ([]byte, error) { panic("boom") }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if api, err := e.clients.For(ctx, testAddress); err == nil || api != nil || ctx.Err() != nil || strings.Contains(err.Error(), "boom") {
		t.Fatalf("For = %v, %v; want an error without the panic's text", api, err)
	}
	settle(e.clients, testAddress)
	if !strings.Contains(logs.String(), "boom") {
		t.Errorf("log = %q", logs.String())
	}
	e.clients.CA = read
	if err := call(t, e.clients); err != nil {
		t.Errorf("the next read: %v", err)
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

// For must not block a caller past its own context, must not let a slow read
// hurt a good connection, and must not read the CA more often than it needs.
func TestClientsRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	boom := errors.New("API server is down")

	t.Run("an old copy with a failing read keeps the connection and waits 1 minute", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		first, err := e.clients.For(ctx, testAddress)
		if err != nil {
			t.Fatal(err)
		}
		e.failCA(boom)
		e.advance(61 * time.Minute)
		got, err := e.clients.For(ctx, testAddress)
		if err != nil || got != first {
			t.Fatalf("an old copy must give the old client at once: %v", err)
		}
		settle(e.clients, testAddress)
		if err := call(t, e.clients); err != nil {
			t.Fatalf("the old connection must still work: %v", err)
		}
		if n := e.caReads.Load(); n != 2 {
			t.Fatalf("reads = %d, want 2", n)
		}
		e.advance(59 * time.Second)
		_, _ = e.clients.For(ctx, testAddress)
		settle(e.clients, testAddress)
		if n := e.caReads.Load(); n != 2 {
			t.Fatalf("read again before 1 minute: reads = %d, want 2", n)
		}
		e.advance(2 * time.Second)
		_, _ = e.clients.For(ctx, testAddress)
		settle(e.clients, testAddress)
		if n := e.caReads.Load(); n != 3 {
			t.Fatalf("reads = %d, want 3 after 1 minute", n)
		}
	})

	t.Run("other callers use the old connection while one refreshes", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		first, err := e.clients.For(ctx, testAddress)
		if err != nil {
			t.Fatal(err)
		}
		started, release := e.block(t)
		e.advance(61 * time.Minute)
		for range 10 {
			got, err := e.clients.For(ctx, testAddress)
			if err != nil || got != first {
				t.Fatalf("want the old client at once, got err %v", err)
			}
		}
		<-started
		if n := e.caReads.Load(); n != 2 {
			t.Fatalf("reads = %d, want 1 refresh in flight (2 in all)", n)
		}
		release()
		settle(e.clients, testAddress)
		if n := e.caReads.Load(); n != 2 {
			t.Fatalf("reads = %d, want 2", n)
		}
	})

	t.Run("a bad connection with a failing read gives the error", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		e.newServerCA(t)
		if err := call(t, e.clients); err == nil {
			t.Fatal("want a TLS error")
		}
		e.failCA(boom)
		for range 2 {
			if _, err := e.clients.For(ctx, testAddress); !errors.Is(err, boom) {
				t.Fatalf("err = %v, want the read error", err)
			}
		}
		if n := e.caReads.Load(); n != 3 {
			t.Fatalf("reads = %d, want 3: a bad connection is not held back", n)
		}
	})

	t.Run("many callers renew after a TLS error with one read and one retired connection", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		if _, err := e.clients.For(ctx, testAddress); err != nil {
			t.Fatal(err)
		}
		e.setCA(e.newServerCA(t))
		if err := call(t, e.clients); err == nil {
			t.Fatal("want a TLS error")
		}
		started, release := e.block(t)
		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- call(t, e.clients)
			}()
		}
		<-started
		release()
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := e.caReads.Load(); n != 2 {
			t.Fatalf("reads = %d, want 2", n)
		}
		if n := e.retiredCount(); n != 1 {
			t.Fatalf("%d connections retired, want 1", n)
		}
	})

	t.Run("a waiter whose context ends returns at once", func(t *testing.T) {
		t.Parallel()
		e := newTestEnv(t)
		started, release := e.block(t)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := e.clients.For(ended, testAddress); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		<-started
		// The read goes on without that caller and serves the next one.
		release()
		settle(e.clients, testAddress)
		if err := call(t, e.clients); err != nil {
			t.Fatal(err)
		}
		if n := e.caReads.Load(); n != 1 {
			t.Fatalf("reads = %d, want 1", n)
		}
	})
}

// An application error that only mentions x509 must not mark a good
// connection as bad.
func TestIsTLSVerifyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"none", nil, false},
		{"handshake", status.Error(codes.Unavailable, `connection error: desc = "transport: authentication handshake failed: tls: failed to verify certificate: x509: certificate signed by unknown authority"`), true},
		{"deadline", status.Error(codes.DeadlineExceeded, "x509: certificate has expired"), true},
		{"application error", status.Error(codes.InvalidArgument, "bad name, x509: not a cert"), false},
		{"plain error", errors.New("x509: broken"), false},
	}
	for _, tt := range tests {
		if got := isTLSVerifyError(tt.err); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestAnEndedTermSendsNothing(t *testing.T) {
	e := newTestEnv(t)
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	ctx, cancel := context.WithTimeout(lease.With(context.Background(), term), time.Minute)
	defer cancel()
	// The client is taken while the term lives, so that the connection itself
	// has to refuse the call.
	api, err := e.clients.For(ctx, testAddress)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.GetActor(ctx, &ateapi.GetActorRequest{}); err != nil {
		t.Fatalf("a live term must send: %v", err)
	}
	term.End()
	if _, err := api.GetActor(ctx, &ateapi.GetActorRequest{}); !errors.Is(err, lease.ErrNotLeader) {
		t.Errorf("GetActor = %v; want ErrNotLeader", err)
	}
	if n := len(e.server.seen()); n != 1 {
		t.Errorf("Substrate got %d calls; want only the one before the end", n)
	}
	// The connection is shared: a caller with no term still uses it.
	if err := call(t, e.clients); err != nil {
		t.Errorf("with no term: %v", err)
	}
}

// Opening a connection reads the CA from the cluster, which is a request too.
func TestAnEndedTermOpensNoConnection(t *testing.T) {
	e := newTestEnv(t)
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	term.End()
	if _, err := e.clients.For(lease.With(context.Background(), term), testAddress); !errors.Is(err, lease.ErrNotLeader) {
		t.Errorf("For = %v; want ErrNotLeader", err)
	}
	settle(e.clients, testAddress)
	if n := e.caReads.Load(); n != 0 {
		t.Errorf("the CA was read %d times", n)
	}
}
