package callback

import (
	"context"
	"log/slog"
	"net/http"
)

// oneShotOutcome is what became of a result posted with a one-time token.
type oneShotOutcome int

const (
	oneShotStored oneShotOutcome = iota + 1
	oneShotConflict
	oneShotUnauthorized
	// oneShotInvalid: the body can't be used, and the Job goes on. Only a
	// security scan's update gives it.
	oneShotInvalid
)

// oneShot is a result callback of a Job that posts once with a one-time bearer
// token (a skill fetch, a readiness scan, a security scan, a graph build), or
// the update of a security scan, which does not spend the token: the handlers
// differ only in what they record, so the method check, the bearer, the token
// check before the body, the body limit and the mapping of the outcome to a
// status live here.
type oneShot struct {
	// noun and idKey only name the Job in the log ("skill fetch", "fetch").
	noun, idKey string
	// limit is the largest body taken; a bigger one is 413.
	limit int64
	// authorize is the cheap read-only check that token is the live token
	// of the running Job id, before a byte of the body is read. complete
	// and tooLarge check it again.
	authorize func(ctx context.Context, id, token string) (bool, error)
	// complete records the body when token is the Job's.
	complete func(ctx context.Context, id, token string, body []byte) (oneShotOutcome, error)
	// tooLarge ends the Job at once, when token is the Job's. For an update
	// it does nothing.
	tooLarge func(ctx context.Context, id, token string) error
	log      *slog.Logger
}

// serve answers 405 for a method but POST, 401 for a missing bearer or one
// authorize refuses (before a byte of the body is read, so a refusal never
// tells whether the Job ended), 413 for a body over the limit (after
// tooLarge), 500 (with no error text) for an error, then 204, 409, 422 or 401
// by the outcome. Neither the token nor the body is ever logged.
func (o oneShot) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.PathValue("id")
	token, ok := Bearer(r.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	live, err := o.authorize(ctx, id, token)
	switch {
	case err != nil:
		o.log.Error(o.noun+": checking a Job's token failed", o.idKey, id, "error", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	case !live:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, ok := readBodyOr(w, r, o.limit, func() {
		// The Job fails at once (with the right token only), rather than
		// when the sweep gives up on it.
		if err := o.tooLarge(ctx, id, token); err != nil {
			o.log.Error(o.noun+": recording a result that is too large failed", o.idKey, id, "error", err.Error())
		}
	})
	if !ok {
		return
	}

	outcome, err := o.complete(ctx, id, token, body)
	if err != nil {
		o.log.Error(o.noun+": recording a Job's result failed", o.idKey, id, "error", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	switch outcome {
	case oneShotStored:
		w.WriteHeader(http.StatusNoContent)
	case oneShotConflict:
		http.Error(w, "result already received", http.StatusConflict)
	case oneShotInvalid:
		http.Error(w, "the update can't be used", http.StatusUnprocessableEntity)
	default:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
}
