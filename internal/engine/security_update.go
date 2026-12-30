package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/security"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// While a scan runs, its Job posts the findings it has so far
// (UpdateSecurityScan): the envelope of a result, with the status partial.
// The newest good one is kept beside the scan until the scan ends. When the
// scan sends no result, it ends with that one (endSecurityScan).

// reasonSecurityUpdate is added to why a scan ended, when it ends with its last
// update.
const reasonSecurityUpdate = "the findings are from the last update"

// Why an update is not taken, for the log only. The errors of the readers can
// quote the body, so they are not used here.
const (
	msgUpdateUnreadable = "the body is not an envelope pergent.sh can read"
	msgUpdateStatus     = "the status is not partial"
	msgUpdateCommit     = "the commit is not the scan's"
	msgUpdateSARIFLarge = "the SARIF is over 8 MiB"
	msgUpdateUnusable   = "the envelope is too big, or its findings can't be read or stored"
	msgUpdateCategories = "the categories are not the scan's"
)

// UpdateSecurityScan takes the findings a running scan's Job has so far
// (securityCaller says who may) and replaces the update stored before. It
// ends nothing and does not spend the token. An update pergent.sh can't use
// is security.Invalid, and the last good one stays.
func (e *Engine) UpdateSecurityScan(ctx context.Context, id, token string, body []byte) (security.Outcome, error) {
	sc, outcome, err := e.securityCaller(ctx, id, token)
	if err != nil || outcome != security.Stored {
		return outcome, err
	}
	secrets, err := e.repoSecrets(ctx, sc.Instance, sc.Project)
	if err != nil {
		return 0, err
	}
	stored, withheld, why := securityUpdateOf(sc, body, append(secrets, token))
	if withheld > 0 {
		e.log().Warn("security scan: texts that held a secret were withheld", "scan", sc.ID,
			"instance", sc.Instance, "project", sc.Project, "count", withheld)
	}
	if why != "" {
		e.log().Warn("security scan: the Job sent an update pergent.sh can't use", "scan", sc.ID,
			"instance", sc.Instance, "project", sc.Project, "why", why)
		return security.Invalid, nil
	}
	ok, err := e.Store.PutSecurityUpdate(ctx, id, hashToken(token), stored, e.now())
	if err != nil {
		return 0, err
	}
	if ok {
		return security.Stored, nil
	}
	// Ended, or deleted, since it was read.
	again, err := e.Store.SecurityScan(ctx, id)
	switch {
	case errors.Is(err, store.ErrSecurityScanNotFound):
		return security.Unauthorized, nil
	case err != nil:
		return 0, err
	case again.State != store.SecurityRunning:
		return security.Conflict, nil
	}
	return security.Unauthorized, nil
}

// securityUpdateOf is the envelope to store for the update body of the
// running scan sc, or why it can't be used (one of the msgUpdate texts, never
// text of the body). Every text that holds one of secrets is withheld: what
// reads the stored bytes later does not have the scan's token. withheld is how
// many (withholdSecurity). The bytes are read as a result before they are
// returned, so securityResultOf can read them again when the scan ends.
func securityUpdateOf(sc store.SecurityScan, body []byte, secrets []string) (stored []byte, withheld int, why string) {
	env, err := security.ParseEnvelope(body)
	switch {
	case err != nil, !utf8.Valid(body): // Postgres refuses bytes that are not UTF-8
		return nil, 0, msgUpdateUnreadable
	case env.Status != store.SecurityPartial:
		return nil, 0, msgUpdateStatus
	case env.Commit != sc.Commit:
		return nil, 0, msgUpdateCommit
	case len(env.SARIF) > security.MaxSARIFBytes:
		// withholdSecurity leaves a SARIF this big as it is, and without its
		// spaces it could be under the limit when it is read below.
		return nil, 0, msgUpdateSARIFLarge
	}
	withheld = withholdSecurity(&env, secrets)
	// As a result shows them: a secret can be whole only in the one line.
	env.Reason = securityReason(env.Reason, secrets)
	env.ContinueIgnored = securityReason(env.ContinueIgnored, secrets)

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // each <, > and & would take 6 bytes
	if err := enc.Encode(env); err != nil {
		return nil, withheld, msgUpdateUnreadable
	}
	stored = bytes.TrimRight(out.Bytes(), "\n")
	res, _, in := securityResultOf(sc, stored, secrets)
	switch {
	case in.unusable != "":
		return nil, withheld, msgUpdateUnusable
	case res.Status == store.SecurityFailed:
		// Only this check fails a partial envelope that can be read.
		return nil, withheld, msgUpdateCategories
	}
	return stored, withheld, ""
}

// lastSecurityUpdate is the last update of the running scan sc, read as its
// result, with the usage. ok is false when there is none, or when it can't be
// used, which is logged. Its secrets were withheld when it was taken.
func (e *Engine) lastSecurityUpdate(ctx context.Context, sc store.SecurityScan) (res store.SecurityResult, ok bool, err error) {
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	u, ok, err := e.Store.SecurityUpdate(sctx, sc.ID)
	if err != nil || !ok {
		return store.SecurityResult{}, false, err
	}
	res, usage, in := securityResultOf(sc, u.Envelope, nil)
	if in.unusable != "" || res.Status != store.SecurityPartial {
		// Why is not logged: it can quote the update.
		e.log().Warn("security scan: the last update can't be used", "scan", sc.ID)
		return store.SecurityResult{}, false, nil
	}
	res.Usage = usage
	return res, true, nil
}
