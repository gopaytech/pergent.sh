package store

import "testing"

// 0061 copies a JWT row of the flat columns into provider 1, and stamps the
// row so the new list is the one in force.
func TestMigration0061CopiesJWTRow(t *testing.T) {
	t.Parallel()
	s := newStoreAt(t, 60)
	if _, err := s.pool.Exec(ctx, `INSERT INTO sign_in_settings (id, mode, label, issuer, header, audience, jwks_url, email_claim, updated_at)
		VALUES (1, 'jwt', 'Proxy', 'https://a.example.com', 'X-A', 'aud', 'https://a.example.com/jwks', 'mail', now())`); err != nil {
		t.Fatal(err)
	}
	applyUpTo(t, s, 61)
	got, err := s.SignInSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := JWTProvider{Label: "Proxy", Header: "X-A", Issuer: "https://a.example.com", Audience: "aud",
		JWKSURL: "https://a.example.com/jwks", EmailClaim: "mail"}
	if len(got.JWTProviders) != 1 || got.JWTProviders[0] != want {
		t.Fatalf("providers = %+v; want %+v", got.JWTProviders, want)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM sign_in_jwt_providers`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("provider rows = %d, %v; want 1", n, err)
	}
}

// An OIDC row with a leftover JWT header gives no provider.
func TestMigration0061IgnoresOIDCRow(t *testing.T) {
	t.Parallel()
	s := newStoreAt(t, 60)
	if _, err := s.pool.Exec(ctx, `INSERT INTO sign_in_settings (id, mode, label, issuer, client_id, header, updated_at)
		VALUES (1, 'oidc', 'Google', 'https://accounts.google.com', 'id', 'X-Old', now())`); err != nil {
		t.Fatal(err)
	}
	applyUpTo(t, s, 61)
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM sign_in_jwt_providers`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("provider rows = %d, %v; want 0", n, err)
	}
}
