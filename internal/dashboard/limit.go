package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const (
	// limitAttempts password attempts (sign-ins and changes) are allowed
	// per client in any LoginWindow, on all pods together.
	limitAttempts = 20
	// LoginWindow is how long a password attempt counts.
	LoginWindow = 5 * time.Minute
)

// allowAttempt records a password attempt of the request's client and reports
// whether it is within the limit. A refused attempt is not counted. The caller
// must refuse the request on an error too.
func (a *Auth) allowAttempt(ctx context.Context, r *http.Request) (bool, error) {
	return a.attempt(ctx, limitKey(clientIP(r)), limitAttempts, LoginWindow)
}

// limitKey is the text the attempts of ip are stored under: the address in its
// one short form, without a zone, and IPv4 when it is an IPv4 address inside
// IPv6. The client may have written ip itself (X-Forwarded-For), so what is not
// an address is stored as a hash: it can be any text, of any length.
func limitKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		sum := sha256.Sum256([]byte(ip))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return addr.Unmap().WithZone("").String()
}

// clientIP is the request's client: the last X-Forwarded-For entry (the one
// the proxy in front of pergent.sh added) when there is one, else the host
// of RemoteAddr.
func clientIP(r *http.Request) string {
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		entries := strings.Split(xff[len(xff)-1], ",")
		if last := strings.TrimSpace(entries[len(entries)-1]); last != "" {
			return last
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
