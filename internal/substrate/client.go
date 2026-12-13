// Package substrate talks to Agent Substrate, the other run backend. It is the
// only package that does. The rest of pergent.sh sees the API interface below
// and the types in the ateapi package.
package substrate

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// TokenFile is where the cluster mounts the token that Substrate accepts.
// It rotates, so it is read on every call.
const TokenFile = "/var/run/secrets/substrate/token"

const (
	// caSigner and caLabel pick the CA out of the cluster: the trust bundle of
	// the signer that issues the Substrate serving certificate, in its live
	// version.
	caSigner = "servicedns.podcert.ate.dev/identity"
	caLabel  = "podcert.ate.dev/canarying"
	caLive   = "live"

	// caMaxAge is how long a copy of the CA is used before it is read again.
	caMaxAge = time.Hour

	// retireAfter is how long a connection stays open after a new CA replaced
	// it. A call that began on it has this long to finish.
	retireAfter = 10 * time.Minute
)

// errNoCA is the answer when the cluster has no Substrate CA.
var errNoCA = errors.New("Substrate is not installed in this cluster: its CA was not found")

// API is the part of the Substrate Control service that pergent.sh calls.
// ateapi.ControlClient satisfies it. Keeping it to these 10 calls keeps fakes
// small and stops other calls from creeping in.
type API interface {
	CreateActorTemplate(ctx context.Context, in *ateapi.CreateActorTemplateRequest, opts ...grpc.CallOption) (*ateapi.ActorTemplate, error)
	GetActorTemplate(ctx context.Context, in *ateapi.GetActorTemplateRequest, opts ...grpc.CallOption) (*ateapi.ActorTemplate, error)
	CreateActor(ctx context.Context, in *ateapi.CreateActorRequest, opts ...grpc.CallOption) (*ateapi.Actor, error)
	GetActor(ctx context.Context, in *ateapi.GetActorRequest, opts ...grpc.CallOption) (*ateapi.Actor, error)
	ListActors(ctx context.Context, in *ateapi.ListActorsRequest, opts ...grpc.CallOption) (*ateapi.ListActorsResponse, error)
	ResumeActor(ctx context.Context, in *ateapi.ResumeActorRequest, opts ...grpc.CallOption) (*ateapi.ResumeActorResponse, error)
	DeleteActor(ctx context.Context, in *ateapi.DeleteActorRequest, opts ...grpc.CallOption) (*ateapi.Actor, error)
	CreateActorEgressPolicy(ctx context.Context, in *ateapi.CreateActorEgressPolicyRequest, opts ...grpc.CallOption) (*ateapi.EgressPolicy, error)
	GetActorEgressPolicy(ctx context.Context, in *ateapi.GetActorEgressPolicyRequest, opts ...grpc.CallOption) (*ateapi.EgressPolicy, error)
	UpdateActorEgressPolicy(ctx context.Context, in *ateapi.UpdateActorEgressPolicyRequest, opts ...grpc.CallOption) (*ateapi.EgressPolicy, error)
}

// Clients keeps one connection per Substrate address for the life of the
// process. It is safe for many goroutines. Make one and share it.
type Clients struct {
	// TokenFile is read on every call. Empty means the TokenFile constant.
	TokenFile string
	// CA returns the PEM of the Substrate CA. Use ClusterCA.
	CA func(ctx context.Context) ([]byte, error)
	// Now is the clock. Nil means time.Now.
	Now func() time.Time

	// Test hooks. Nil in production.
	dialer func(ctx context.Context, address string) (net.Conn, error)
	retire func(io.Closer)

	mu    sync.Mutex // guards slots only
	slots map[string]*slot
}

// slot is one address. Its mutex is held while the CA is read, so only one
// goroutine does that per address. Calls on a good connection never wait for
// it.
type slot struct {
	mu  sync.Mutex
	cur atomic.Pointer[entry]
}

// entry is one connection and the CA it was built with.
type entry struct {
	api  API
	conn *grpc.ClientConn
	ca   []byte

	readAt atomic.Int64 // unix nanoseconds of the last CA read
	bad    atomic.Bool  // a call failed to verify the server certificate
}

// For returns the client for an address. The connection opens on the first
// call and is kept. The CA is read again when the copy is 1 hour old, or when
// a call on the connection failed to verify the server certificate. A changed
// CA opens a new connection, so the next call after a TLS error works.
//
// The old connection is not closed at once: calls that began on it can still
// finish. It closes after retireAfter.
func (c *Clients) For(ctx context.Context, address string) (API, error) {
	s := c.slotFor(address)
	if e := s.cur.Load(); e != nil && c.fresh(e) {
		return e.api, nil
	}

	e := s.cur.Load()
	if e != nil && !s.mu.TryLock() {
		// Another goroutine is reading the CA. A copy that is only old still
		// works, so use it. One that failed verification waits for the new one.
		if !e.bad.Load() {
			return e.api, nil
		}
		s.mu.Lock()
	} else if e == nil {
		s.mu.Lock()
	}
	defer s.mu.Unlock()

	// Another goroutine may have renewed it while this one waited.
	e = s.cur.Load()
	if e != nil && c.fresh(e) {
		return e.api, nil
	}

	ca, err := c.readCA(ctx)
	if err != nil {
		if e != nil && !e.bad.Load() {
			// Reading the CA failed, but the copy only got old. Keep going.
			return e.api, nil
		}
		return nil, err
	}
	if e != nil && bytes.Equal(ca, e.ca) {
		// Same CA. A TLS error with the same CA is a real failure, so the
		// connection stays.
		e.readAt.Store(c.now().UnixNano())
		e.bad.Store(false)
		return e.api, nil
	}

	ne, err := c.open(address, ca)
	if err != nil {
		return nil, err
	}
	s.cur.Store(ne)
	if e != nil {
		c.retireConn(e.conn)
	}
	return ne.api, nil
}

func (c *Clients) slotFor(address string) *slot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slots == nil {
		c.slots = map[string]*slot{}
	}
	s := c.slots[address]
	if s == nil {
		s = &slot{}
		c.slots[address] = s
	}
	return s
}

func (c *Clients) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Clients) fresh(e *entry) bool {
	if e.bad.Load() {
		return false
	}
	return c.now().Sub(time.Unix(0, e.readAt.Load())) < caMaxAge
}

func (c *Clients) readCA(ctx context.Context) ([]byte, error) {
	if c.CA == nil {
		return nil, errors.New("no way to read the Substrate CA is set")
	}
	ca, err := c.CA(ctx)
	if err != nil {
		return nil, err
	}
	if len(ca) == 0 {
		return nil, errNoCA
	}
	return ca, nil
}

// open builds a connection. It does not use the network: gRPC connects on the
// first call.
func (c *Clients) open(address string, ca []byte) (*entry, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the Substrate CA is not valid PEM")
	}
	host := address
	if h, _, err := net.SplitHostPort(address); err == nil {
		host = h
	}
	tokenFile := c.TokenFile
	if tokenFile == "" {
		tokenFile = TokenFile
	}

	e := &entry{ca: ca}
	e.readAt.Store(c.now().UnixNano())

	target := "dns:///" + address
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    pool,
			ServerName: host,
		})),
		grpc.WithPerRPCCredentials(tokenCreds{file: tokenFile}),
		// The Substrate Service is headless: one address per replica.
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			err := invoker(ctx, method, req, reply, cc, opts...)
			if isTLSVerifyError(err) {
				e.bad.Store(true)
			}
			return err
		}),
	}
	if c.dialer != nil {
		target = "passthrough:///" + address
		opts = append(opts, grpc.WithContextDialer(c.dialer))
	}
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("open the Substrate connection: %w", err)
	}
	e.conn = conn
	e.api = ateapi.NewControlClient(conn)
	return e, nil
}

func (c *Clients) retireConn(conn io.Closer) {
	if c.retire != nil {
		c.retire(conn)
		return
	}
	time.AfterFunc(retireAfter, func() { _ = conn.Close() })
}

// closeAll closes every connection. Tests use it.
func (c *Clients) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.slots {
		if e := s.cur.Load(); e != nil {
			_ = e.conn.Close()
		}
	}
}

// isTLSVerifyError says a call failed because the server certificate did not
// verify, which is what a renewed CA looks like.
func isTLSVerifyError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "x509:") || strings.Contains(msg, "failed to verify certificate")
}

// tokenCreds sends the token in the file as a bearer token. The file is read
// on every call, because the cluster rotates it.
type tokenCreds struct{ file string }

func (t tokenCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	b, err := os.ReadFile(t.file)
	if err != nil {
		return nil, fmt.Errorf("read the Substrate token file: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return nil, errors.New("the Substrate token file is empty")
	}
	return map[string]string{"authorization": "Bearer " + tok}, nil
}

// RequireTransportSecurity is true: the token never goes over a plain
// connection.
func (tokenCreds) RequireTransportSecurity() bool { return true }

// ClusterCA returns a reader for the Substrate CA. It lists the
// ClusterTrustBundles of the signer that issues the Substrate serving
// certificate, keeps the live ones, and joins their PEM. It tries
// certificates.k8s.io v1, then v1beta1 when v1 is not served.
func ClusterCA(dyn dynamic.Interface) func(ctx context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		var lastErr error
		for _, version := range []string{"v1", "v1beta1"} {
			gvr := schema.GroupVersionResource{Group: "certificates.k8s.io", Version: version, Resource: "clustertrustbundles"}
			list, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{LabelSelector: caLabel + "=" + caLive})
			if err != nil {
				if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
					continue // this version is not served
				}
				lastErr = fmt.Errorf("read the Substrate CA: %w", err)
				break
			}
			var out []byte
			for i := range list.Items {
				pem, ok := liveBundle(&list.Items[i])
				if !ok {
					continue
				}
				out = append(out, pem...)
				if !bytes.HasSuffix(out, []byte("\n")) {
					out = append(out, '\n')
				}
			}
			if len(out) > 0 {
				return out, nil
			}
			// A served version with no bundle: v1beta1 would say the same.
			return nil, errNoCA
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errNoCA
	}
}

// liveBundle returns the PEM of a bundle that has the right signer and the
// live label. Both are checked here, so a selector that is ignored cannot let
// a wrong bundle in.
func liveBundle(u *unstructured.Unstructured) (string, bool) {
	if u.GetLabels()[caLabel] != caLive {
		return "", false
	}
	signer, _, _ := unstructured.NestedString(u.Object, "spec", "signerName")
	if signer != caSigner {
		return "", false
	}
	pem, _, _ := unstructured.NestedString(u.Object, "spec", "trustBundle")
	return pem, pem != ""
}
