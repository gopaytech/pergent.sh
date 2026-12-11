package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The sign-in modes. An empty Mode is neither: only local admins sign in.
const (
	SignInModeOIDC = "oidc"
	SignInModeJWT  = "jwt"
)

// SignInSettings are the sign-in settings set in the browser: one row at
// most. Mode is "", SignInModeOIDC or SignInModeJWT. Label, Issuer,
// ClientID and ClientSecretSealed are OIDC's; Header, Audience, JWKSURL and
// EmailClaim are JWT's; Issuer is also JWT's. AllowedDomains and
// AllowedEmails are the allowlist, as the caller normalised them.
//
// ClientSecretSealed is the OIDC client secret, sealed by the caller with
// PERGENT_SH_SECRET_KEY; the store only keeps the bytes.
//
// JWTProviders is the list of JWT providers, up to 10, in position order. It
// is filled whatever the mode. When the stored list is stale (a release that
// does not know the list saved the settings after it) it is the one provider
// that the flat JWT fields hold, or none when Header is empty.
type SignInSettings struct {
	Mode, Label, Issuer, ClientID string
	Header, Audience, JWKSURL     string
	EmailClaim                    string
	AllowedDomains, AllowedEmails []string
	ClientSecretSealed            []byte
	JWTProviders                  []JWTProvider
	UpdatedAt                     time.Time
}

// JWTProvider is one JWT sign-in provider: the header that carries the token,
// the issuer and audience it must have, the JWKS URL that signs it and the
// claim that holds the email. Label is the name on the sign-in button.
type JWTProvider struct {
	Label, Header, Issuer, Audience, JWKSURL, EmailClaim string
}

// SignInSettings returns the sign-in settings. When none were ever put it
// is the zero value (Mode ""), not an error. A list with no entries is nil.
func (s *Store) SignInSettings(ctx context.Context) (SignInSettings, error) {
	var r SignInSettings
	rows, err := s.pool.Query(ctx, `SELECT mode, label, issuer, client_id, header, audience, jwks_url, email_claim,
			allowed_domains, allowed_emails, client_secret_sealed, updated_at,
			providers_saved_at IS NOT DISTINCT FROM updated_at
		FROM sign_in_settings WHERE id = 1`)
	if err != nil {
		return SignInSettings{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return SignInSettings{}, rows.Err()
	}
	var stamped bool
	if err := rows.Scan(&r.Mode, &r.Label, &r.Issuer, &r.ClientID, &r.Header, &r.Audience, &r.JWKSURL, &r.EmailClaim,
		&r.AllowedDomains, &r.AllowedEmails, &r.ClientSecretSealed, &r.UpdatedAt, &stamped); err != nil {
		return SignInSettings{}, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SignInSettings{}, err
	}
	if len(r.AllowedDomains) == 0 {
		r.AllowedDomains = nil
	}
	if len(r.AllowedEmails) == 0 {
		r.AllowedEmails = nil
	}
	if stamped {
		list, err := s.pool.Query(ctx, `SELECT label, header, issuer, audience, jwks_url, email_claim
			FROM sign_in_jwt_providers ORDER BY position`)
		if err != nil {
			return SignInSettings{}, err
		}
		defer list.Close()
		for list.Next() {
			var p JWTProvider
			if err := list.Scan(&p.Label, &p.Header, &p.Issuer, &p.Audience, &p.JWKSURL, &p.EmailClaim); err != nil {
				return SignInSettings{}, err
			}
			r.JWTProviders = append(r.JWTProviders, p)
		}
		return r, list.Err()
	}
	if r.Mode == SignInModeJWT && r.Header != "" {
		p := JWTProvider{Label: r.Label, Header: r.Header, Issuer: r.Issuer, Audience: r.Audience,
			JWKSURL: r.JWKSURL, EmailClaim: r.EmailClaim}
		if p.Label == "" {
			p.Label = "JWT 1"
		}
		if p.EmailClaim == "" {
			p.EmailClaim = "email"
		}
		r.JWTProviders = []JWTProvider{p}
	}
	return r, nil
}

// PutSignInSettings stores the settings, replacing the earlier ones (UpdatedAt
// is the time of the call when the field is zero). A nil ClientSecretSealed keeps the
// secret already stored, unless the issuer changes: a secret never stays beside
// an issuer other than the one it was entered for, whoever else saved in
// between. An empty, non-nil one removes it. Putting settings does not end any
// session: ChangeSignInSettings can.
func (s *Store) PutSignInSettings(ctx context.Context, in SignInSettings) error {
	return s.ChangeSignInSettings(ctx, in, false)
}

// ChangeSignInSettings is PutSignInSettings that, with endSSOSessions, also
// ends every session that began with OIDC or a JWT, in the same transaction.
// The caller decides whether to: it read the old settings before this call, so
// two saves that cross can skip it, and the start-up sweep ends what is left.
func (s *Store) ChangeSignInSettings(ctx context.Context, in SignInSettings, endSSOSessions bool) error {
	if in.Mode != "" && in.Mode != SignInModeOIDC && in.Mode != SignInModeJWT {
		return fmt.Errorf("store: unknown sign-in mode %q", in.Mode)
	}
	domains, emails := in.AllowedDomains, in.AllowedEmails
	if domains == nil {
		domains = []string{}
	}
	if emails == nil {
		emails = []string{}
	}
	// secretGiven tells "keep" (nil) from "remove" (empty) from "replace".
	secretGiven := in.ClientSecretSealed != nil
	secret := in.ClientSecretSealed
	at := in.UpdatedAt
	if at.IsZero() {
		at = time.Now()
	}
	if len(secret) == 0 {
		secret = nil
	}
	// In jwt mode provider 1 also goes into the flat columns, which the
	// previous release reads after a rollback.
	if in.Mode == SignInModeJWT && len(in.JWTProviders) > 0 {
		p := in.JWTProviders[0]
		in.Label, in.Header, in.Issuer, in.Audience, in.JWKSURL, in.EmailClaim =
			p.Label, p.Header, p.Issuer, p.Audience, p.JWKSURL, p.EmailClaim
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	// A stale table (an older release saved after this one) is not in force.
	// A save that is not jwt mode does not replace it, so it must clear it:
	// the new stamp would bring it back.
	var stale bool
	err = tx.QueryRow(ctx, `SELECT providers_saved_at IS DISTINCT FROM updated_at
		FROM sign_in_settings WHERE id = 1`).Scan(&stale)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if stale && in.Mode != SignInModeJWT {
		if _, err := tx.Exec(ctx, `DELETE FROM sign_in_jwt_providers`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sign_in_settings (id, mode, label, issuer, client_id, client_secret_sealed,
			header, audience, jwks_url, email_claim, allowed_domains, allowed_emails, updated_at, providers_saved_at)
		VALUES (1, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $13, $13)
		ON CONFLICT (id) DO UPDATE SET mode = EXCLUDED.mode, label = EXCLUDED.label, issuer = EXCLUDED.issuer,
			client_id = EXCLUDED.client_id, header = EXCLUDED.header, audience = EXCLUDED.audience,
			jwks_url = EXCLUDED.jwks_url, email_claim = EXCLUDED.email_claim,
			allowed_domains = EXCLUDED.allowed_domains, allowed_emails = EXCLUDED.allowed_emails,
			updated_at = EXCLUDED.updated_at, providers_saved_at = EXCLUDED.providers_saved_at,
			client_secret_sealed = CASE WHEN $12::boolean THEN EXCLUDED.client_secret_sealed
				WHEN sign_in_settings.issuer <> EXCLUDED.issuer THEN NULL
				ELSE sign_in_settings.client_secret_sealed END`,
		in.Mode, in.Label, in.Issuer, in.ClientID, secret, in.Header, in.Audience, in.JWKSURL, in.EmailClaim,
		domains, emails, secretGiven, at); err != nil {
		return err
	}
	if in.Mode == SignInModeJWT {
		if _, err := tx.Exec(ctx, `DELETE FROM sign_in_jwt_providers`); err != nil {
			return err
		}
		for i, p := range in.JWTProviders {
			if _, err := tx.Exec(ctx, `INSERT INTO sign_in_jwt_providers
					(position, label, header, issuer, audience, jwks_url, email_claim)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				i+1, p.Label, p.Header, p.Issuer, p.Audience, p.JWKSURL, p.EmailClaim); err != nil {
				return err
			}
		}
	}
	if endSSOSessions {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE sign_in IN ('oidc', 'jwt')`); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
