package callback

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gopaytech/pergent.sh/internal/security"
)

// SecurityResults is the part of the engine the security scan result and
// update routes need.
type SecurityResults interface {
	// SecurityTokenOK reports whether token is the running scan's, and
	// spends nothing.
	SecurityTokenOK(ctx context.Context, id, token string) (bool, error)
	CompleteSecurityScan(ctx context.Context, id, token string, body []byte) (security.Outcome, error)
	SecurityTooLarge(ctx context.Context, id, token string) error
	// UpdateSecurityScan stores the findings a running scan has so far. It
	// ends nothing and spends nothing.
	UpdateSecurityScan(ctx context.Context, id, token string, body []byte) (security.Outcome, error)
}

// SecurityHandler serves POST /security-scans/{id}/result: the envelope a
// security scan Job posts when the scan ends, with the scan's one-time
// bearer token. A missing, wrong or spent token is 401 (before the body is
// read), a scan that ended while its post was read 409 and a body over
// security.MaxBodyBytes 413 (the scan fails at once). A
// result pergent.sh can't use is a 204 too, and fails the scan: pergent
// never tries such a result again.
type SecurityHandler struct {
	Scans SecurityResults
	Log   *slog.Logger
}

func (h *SecurityHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	oneShot{
		noun: "security scan", idKey: "scan", limit: security.MaxBodyBytes,
		authorize: func(ctx context.Context, id, token string) (bool, error) {
			return h.Scans.SecurityTokenOK(ctx, id, token)
		},
		complete: func(ctx context.Context, id, token string, body []byte) (oneShotOutcome, error) {
			outcome, err := h.Scans.CompleteSecurityScan(ctx, id, token, body)
			switch {
			case err != nil:
				return 0, err
			case outcome == security.Stored:
				return oneShotStored, nil
			case outcome == security.Conflict:
				return oneShotConflict, nil
			}
			return oneShotUnauthorized, nil
		},
		tooLarge: func(ctx context.Context, id, token string) error {
			return h.Scans.SecurityTooLarge(ctx, id, token)
		},
		log: logOr(h.Log),
	}.serve(w, r)
}

// SecurityUpdateHandler serves POST /security-scans/{id}/update: the findings
// a running security scan has so far, in the envelope of a result with the
// status partial. It takes the scan's bearer token and does not spend it. A
// missing, wrong or spent token is 401 (before the body is read), a scan that
// ended while its update was read or stored 409, an update pergent.sh can't
// use 422 and a body over security.MaxBodyBytes 413. None of them ends the
// scan or drops the last good update.
type SecurityUpdateHandler struct {
	Scans SecurityResults
	Log   *slog.Logger
}

func (h *SecurityUpdateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	oneShot{
		noun: "security scan update", idKey: "scan", limit: security.MaxBodyBytes,
		authorize: func(ctx context.Context, id, token string) (bool, error) {
			return h.Scans.SecurityTokenOK(ctx, id, token)
		},
		complete: func(ctx context.Context, id, token string, body []byte) (oneShotOutcome, error) {
			outcome, err := h.Scans.UpdateSecurityScan(ctx, id, token, body)
			switch {
			case err != nil:
				return 0, err
			case outcome == security.Stored:
				return oneShotStored, nil
			case outcome == security.Conflict:
				return oneShotConflict, nil
			case outcome == security.Invalid:
				return oneShotInvalid, nil
			}
			return oneShotUnauthorized, nil
		},
		tooLarge: func(context.Context, string, string) error { return nil },
		log:      logOr(h.Log),
	}.serve(w, r)
}
