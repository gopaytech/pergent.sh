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

	// limitSlots attempts are counted at once on a pod. Anyone can send
	// attempts, and the engine and the webhooks use the same database pool.
	limitSlots = 2
	// limitTimeout is the longest one count may take.
	limitTimeout = 5 * time.Second
)

// allowAttempt records a password attempt of the request's client and reports
// whether the request may go on. If not, it has answered: 429 over the limit
// (the attempt is not counted), 503 with no slot free in time, and 500 with
// failure as the text when the attempt can't be counted. what names the request
// in the log.
func (a *Auth) allowAttempt(w http.ResponseWriter, r *http.Request, what, failure string) bool {
	allowed, counted, err := a.countAttempt(r)
	if !counted {
		writeError(w, http.StatusServiceUnavailable, tooManyAttempts)
		return false
	}
	if err != nil {
		a.log.Error(what+": counting the attempt failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, failure)
		return false
	}
	if !allowed {
		writeError(w, http.StatusTooManyRequests, tooManyAttempts)
		return false
	}
	return true
}

// countAttempt counts a password attempt of the request's client. counted is
// false when no slot was free in time. The slot is free again when it returns, so
// neither the answer nor the password check holds one, and also after a panic,
// which the HTTP server outlives.
func (a *Auth) countAttempt(r *http.Request) (allowed, counted bool, err error) {
	release, ok := a.takeSlot(r.Context(), a.attemptSlots)
	if !ok {
		return false, false, nil
	}
	defer release()
	// Not the request's context: a query that is cancelled closes its
	// connection, and a client that goes away must not cause that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), limitTimeout)
	defer cancel()
	allowed, err = a.attempt(ctx, limitKey(clientIP(r)), limitAttempts, LoginWindow)
	return allowed, true, err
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
