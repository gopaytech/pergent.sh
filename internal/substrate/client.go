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
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/gopaytech/pergent.sh/internal/lease"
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

	// caReadTimeout limits one CA read. It does not depend on any caller.
	caReadTimeout = 10 * time.Second

	// refreshRetry is the wait after a failed refresh of an old copy.
	refreshRetry = time.Minute

	// retireAfter is how long a connection stays open after a new CA replaced
	// it. A call that began on it has this long to finish.
	retireAfter = 10 * time.Minute
)

// errNoCA is the answer when the cluster has no Substrate CA.
var errNoCA = errors.New("Substrate is not installed in this cluster: its CA was not found")

// IsNoCA reports whether err says the cluster has no Substrate CA, as
// against a read that failed.
func IsNoCA(err error) bool { return errors.Is(err, errNoCA) }

// API is the part of the Substrate Control service that pergent.sh calls.
// ateapi.ControlClient satisfies it. Keeping it to these 9 calls keeps fakes
// small and stops other calls from creeping in.
type API interface {
	CreateActorTemplate(ctx context.Context, in *ateapi.CreateActorTemplateRequest, opts ...grpc.CallOption) (*ateapi.ActorTemplate, error)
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
	// Log gets a panic in a read of the CA. Nil means slog.Default.
	Log *slog.Logger

	// Test hooks. Nil in production.
	dialer func(ctx context.Context, address string) (net.Conn, error)
	retire func(io.Closer)

	mu    sync.Mutex // guards slots only
	slots map[string]*slot
}

// slot is one address. Its mutex guards everything below it and is never held
// during network work.
type slot struct {
	mu      sync.Mutex
	cur     *entry
	flight  *flight   // the CA read in progress, if any
	nextTry time.Time // no background refresh before this
}

// flight is one CA read that many callers share.
type flight struct {
	done chan struct{}
	api  API   // set before done closes, when err is nil
	err  error // set before done closes
}

// entry is one connection and the CA it was built with.
type entry struct {
	api  API
	conn *grpc.ClientConn
	ca   []byte

	readAt time.Time   // when the CA was last read; guarded by the slot mutex
	bad    atomic.Bool // a call failed to verify the server certificate
}

// For returns the client for an address. Call it again for each operation and
// do not keep the result: a kept client can be one that was replaced.
//
// The connection opens on the first call. The CA is read again when the copy
// is 1 hour old, or when a call failed to verify the server certificate. A
// changed CA opens a new connection, so the next call after a TLS error works.
//
//   - First open, or a connection that failed verification: callers wait for
//     one shared CA read and all get its result or its error. A caller whose
//     context ends leaves at once.
//   - A copy that is only old: the old client is returned at once and one
//     background read renews it. If that read fails, the next try is 1 minute
//     later.
//
// A CA read has its own limit of caReadTimeout and does not use the context
// of the caller that started it. A replaced connection is not closed at once,
// because a call that began on it can still finish. It closes after
// retireAfter.
//
// A caller whose term has ended gets lease.ErrNotLeader: the CA read is a
// request too, and it runs on a context that does not carry the term.
func (c *Clients) For(ctx context.Context, address string) (API, error) {
	if err := lease.Check(ctx); err != nil {
		return nil, err
	}
	s := c.slotFor(address)
	s.mu.Lock()
	e := s.cur
	now := c.now()
	if e != nil && !e.bad.Load() {
		if now.Sub(e.readAt) >= caMaxAge && s.flight == nil && !now.Before(s.nextTry) {
			c.startRead(s, address)
		}
		s.mu.Unlock()
		return e.api, nil
	}
	if s.flight == nil {
		c.startRead(s, address)
	}
	f := s.flight
	s.mu.Unlock()

	select {
	case <-f.done:
		return f.api, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// startRead begins a CA read in the background. The caller holds s.mu. A panic
// in it becomes the error of the read: in a goroutine it would stop the process.
func (c *Clients) startRead(s *slot, address string) {
	f := &flight{done: make(chan struct{})}
	s.flight = f
	go func() {
		defer close(f.done)
		defer func() {
			if p := recover(); p != nil {
				c.log().Error("substrate: reading the CA panicked", "panic", fmt.Sprint(p))
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.flight == f {
					s.flight = nil
				}
				s.nextTry = c.now().Add(refreshRetry)
				f.api, f.err = nil, errors.New("pergent.sh failed while it read the Substrate CA")
			}
		}()
		c.read(s, f, address)
	}()
}

// read reads the CA for the flight f of s, and renews the connection of s with
// it.
func (c *Clients) read(s *slot, f *flight, address string) {
	ctx, cancel := context.WithTimeout(context.Background(), caReadTimeout)
	defer cancel()
	ca, err := c.readCA(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.flight = nil
	e := s.cur
	switch {
	case err != nil:
		f.err = err
		s.nextTry = c.now().Add(refreshRetry)
	case e != nil && bytes.Equal(ca, e.ca):
		// Same CA. A TLS error with the same CA is a real failure, so
		// the connection stays.
		if e.bad.Swap(false) {
			e.conn.ResetConnectBackoff()
		}
		e.readAt = c.now()
		f.api = e.api
	default:
		ne, err := c.open(address, ca)
		if err != nil {
			f.err = err
			s.nextTry = c.now().Add(refreshRetry)
			return
		}
		s.cur = ne
		if e != nil {
			c.retireConn(e.conn)
		}
		f.api = ne.api
	}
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

func (c *Clients) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Clients) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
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

	e := &entry{ca: ca, readAt: c.now()}

	target := "dns:///" + address
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    pool,
			ServerName: host,
		})),
		// Substrate is in the same cluster: never go through a proxy.
		grpc.WithNoProxy(),
		grpc.WithPerRPCCredentials(tokenCreds{file: tokenFile}),
		// The Substrate Service is headless: one address per replica.
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		// The guard is first, so nothing else sees a call it refused.
		grpc.WithChainUnaryInterceptor(lease.UnaryInterceptor, func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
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

// isTLSVerifyError says a call failed because the server certificate did not
// verify, which is what a renewed CA looks like.
func isTLSVerifyError(err error) bool {
	// An application error that only mentions x509 is not a TLS failure.
	if code := status.Code(err); code != codes.Unavailable && code != codes.DeadlineExceeded {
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
		for _, version := range []string{"v1", "v1beta1"} {
			gvr := schema.GroupVersionResource{Group: "certificates.k8s.io", Version: version, Resource: "clustertrustbundles"}
			list, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{LabelSelector: caLabel + "=" + caLive})
			if err != nil {
				if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
					continue // this version is not served
				}
				return nil, fmt.Errorf("read the Substrate CA: %w", err)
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
