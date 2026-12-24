package modelcheck

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsPublic(t *testing.T) {
	refused := []string{
		"127.0.0.1", "127.255.255.254", "::1", // loopback
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "fc00::1", "fd12:3456::1", // private
		"169.254.169.254", "fe80::1", // link-local
		"0.0.0.0", "::", // unspecified
		"224.0.0.1", "239.255.255.250", "ff02::1", "ff05::2", "ff0e::1", "ff01::1", // multicast, all scopes
		"255.255.255.255",               // broadcast
		"0.1.2.3",                       // 0.0.0.0/8
		"100.64.0.1", "100.127.255.255", // 100.64.0.0/10
		"192.0.0.1", "192.0.0.170", // 192.0.0.0/24
		"198.18.0.1", "198.19.255.255", // 198.18.0.0/15
		"240.0.0.1", "250.1.2.3", // 240.0.0.0/4
		"64:ff9b::7f00:1", "64:ff9b::808:808", "64:ff9b:1::1", // NAT64
		"2002:7f00:1::1", "2002:808:808::1", // 6to4
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", // IPv4-mapped
		"::127.0.0.1",        // IPv4-compatible (::/96)
		"fec0::1", "feff::1", // site-local (fec0::/10)
	}
	for _, s := range refused {
		if IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("IsPublic(%s) = true, want false", s)
		}
	}
	public := []string{"8.8.8.8", "1.1.1.1", "2606:4700::1111", "::ffff:8.8.8.8", "100.128.0.1", "172.32.0.1", "198.20.0.1", "192.0.1.1"}
	for _, s := range public {
		if !IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("IsPublic(%s) = false, want true", s)
		}
	}
	if IsPublic(netip.Addr{}) {
		t.Error("the zero Addr is public")
	}
}

func TestCheckPort(t *testing.T) {
	for raw, want := range map[string]error{
		"http://llm.example.com/v1":        nil,
		"https://llm.example.com/v1":       nil,
		"http://llm.example.com:80/v1":     nil,
		"https://llm.example.com:443/v1":   nil,
		"https://llm.example.com:80/v1":    nil,
		"http://llm.example.com:443/v1":    nil,
		"http://[2606:4700::1111]/v1":      nil,
		"https://[2606:4700::1111]:443/v1": nil,
		"http://llm.example.com:8080/v1":   ErrPort,
		"https://llm.example.com:22/v1":    ErrPort,
		"https://llm.example.com:8443/v1":  ErrPort,
		"http://[2606:4700::1111]:8080/v1": ErrPort,
		"ftp://llm.example.com/v1":         ErrPort,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := CheckPort(&http.Request{URL: u}); got != want {
			t.Errorf("CheckPort(%s) = %v, want %v", raw, got, want)
		}
	}
	if ErrPort.Error() != "a team maintainer can test only ports 80 and 443" {
		t.Fatal(ErrPort.Error())
	}
}

// A test server listens on 127.0.0.1: the public-only client refuses it before
// it connects, by IP or by name, and says no more than the reason. The open
// client reaches it.
func TestPublicOnlyRefusesLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	byTLS := strings.Replace(srv.URL, "http:", "https:", 1)
	for _, target := range []string{srv.URL, byName, byTLS} {
		req, err := NewRequest(context.Background(), "custom", "m", target, "sk-public-key")
		if err != nil {
			t.Fatal(err)
		}
		r := Run(context.Background(), PublicOnly(http.DefaultClient), req, "sk-public-key")
		if r.OK || r.Status != 0 || r.Reason != "not a public address" || r.Body != "" {
			t.Errorf("%s: %+v, want status 0, reason %q and no body", target, r, "not a public address")
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("the server got %d requests", got)
	}
	if r := do(t, srv.URL, "k", context.Background()); r.Status != http.StatusOK {
		t.Fatalf("open client: %+v", r)
	}
}

// The dial check runs on each address the dialer tries.
func TestPublicOnlyControl(t *testing.T) {
	for addr, want := range map[string]error{
		"8.8.8.8:443":           nil,
		"[2606:4700::1111]:443": nil,
		"127.0.0.1:443":         errNotPublic,
		"[::1]:80":              errNotPublic,
		"[::ffff:127.0.0.1]:80": errNotPublic,
		"[fe80::1%eth0]:80":     errNotPublic,
		"169.254.169.254:80":    errNotPublic,
		"not-an-address":        errNotPublic,
		"llm.example.com:443":   errNotPublic,
		"8.8.8.8:80":            nil,
		"8.8.8.8:8080":          errNotPort,
		"[2606:4700::1111]:22":  errNotPort,
		"127.0.0.1:8080":        errNotPublic,
	} {
		if got := publicControl("tcp", addr, nil); !errors.Is(got, want) || (want == nil && got != nil) {
			t.Errorf("publicControl(%s) = %v, want %v", addr, got, want)
		}
	}
}

// The public-only client never asks a proxy, keeps the time limit and the
// no-redirect rule, and changes nothing in base.
func TestPublicOnlyNoProxy(t *testing.T) {
	var asked atomic.Int32
	proxyURL, _ := url.Parse("http://127.0.0.1:3128")
	baseTransport := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) {
		asked.Add(1)
		return proxyURL, nil
	}}
	base := &http.Client{Transport: baseTransport}
	c := PublicOnly(base)
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr == baseTransport || tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("transport = %#v", c.Transport)
	}
	if c.Timeout != 30*time.Second || c.CheckRedirect == nil || base.Timeout != 0 || base.CheckRedirect != nil || baseTransport.Proxy == nil {
		t.Fatalf("client %+v, base %+v", c, base)
	}
	req, err := NewRequest(context.Background(), "custom", "m", "http://127.0.0.1:9", "k")
	if err != nil {
		t.Fatal(err)
	}
	if r := Run(context.Background(), c, req, "k"); r.Reason != "not a public address" {
		t.Errorf("%+v", r)
	}
	if got := asked.Load(); got != 0 {
		t.Errorf("the proxy was asked %d times", got)
	}

	// A base with a RoundTripper of its own gets a copy of the default transport.
	other := PublicOnly(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("not used")
	})})
	if tr, ok := other.Transport.(*http.Transport); !ok || tr == http.DefaultTransport || tr.Proxy != nil {
		t.Fatalf("transport = %#v", other.Transport)
	}
}

// The dial check also refuses a port other than 80 or 443, behind CheckPort.
// It runs before the socket connects, so nothing is sent to the address.
func TestPublicOnlyRefusesPort(t *testing.T) {
	req, err := NewRequest(context.Background(), "custom", "m", "http://192.0.2.1:8080", "k")
	if err != nil {
		t.Fatal(err)
	}
	r := Run(context.Background(), PublicOnly(http.DefaultClient), req, "k")
	if r.OK || r.Status != 0 || r.Reason != "not port 80 or 443" || r.Body != "" {
		t.Fatalf("%+v, want status 0, reason %q and no body", r, "not port 80 or 443")
	}
}

// The limited client never shares the HTTP/2 connections of a base transport
// that x/net/http2 set up: its TLSNextProto is not the base's.
func TestPublicOnlyOwnHTTP2(t *testing.T) {
	base := &http.Transport{TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{
		"h2": func(string, *tls.Conn) http.RoundTripper { return nil },
	}}
	tr := PublicOnly(&http.Client{Transport: base}).Transport.(*http.Transport)
	if tr.TLSNextProto != nil {
		t.Fatalf("TLSNextProto = %v, want nil", tr.TLSNextProto)
	}
	if len(base.TLSNextProto) != 1 {
		t.Fatal("base changed")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
