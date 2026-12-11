-- Several JWT sign-in providers. The list lives in its own table. The old
-- flat columns of sign_in_settings stay and hold provider 1, so the previous
-- release still reads a working sign-in after a rollback.
-- providers_saved_at is a stamp: this release sets it equal to updated_at on
-- every save. The previous release does not know it and moves updated_at, so
-- a stamp that differs from updated_at tells that the table is stale.
CREATE TABLE sign_in_jwt_providers (
    position    integer PRIMARY KEY CHECK (position BETWEEN 1 AND 10),
    label       text NOT NULL,
    header      text NOT NULL,
    issuer      text NOT NULL UNIQUE,
    audience    text NOT NULL,
    jwks_url    text NOT NULL,
    email_claim text NOT NULL DEFAULT 'email'
);
ALTER TABLE sign_in_settings ADD COLUMN providers_saved_at timestamptz;
INSERT INTO sign_in_jwt_providers (position, label, header, issuer, audience, jwks_url, email_claim)
    SELECT 1, CASE WHEN label = '' THEN 'JWT 1' ELSE label END, header, issuer, audience, jwks_url,
           CASE WHEN email_claim = '' THEN 'email' ELSE email_claim END
    FROM sign_in_settings WHERE id = 1 AND mode = 'jwt' AND header <> '';
UPDATE sign_in_settings SET providers_saved_at = updated_at WHERE id = 1;
