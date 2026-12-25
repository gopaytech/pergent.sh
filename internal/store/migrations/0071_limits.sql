-- Two limits that each pod counted for itself.
-- login_attempts holds the password attempts. One counts for 5 minutes and is
-- deleted within 5 minutes after that, so a row stays for up to 10 minutes.
-- client is the IP address, or a hash when the header held something else.
-- api_rate_limits holds when the allowance of a review API key is full again.
--
-- It only adds. The previous release does not read the tables: next to it,
-- each release counts for itself.
CREATE TABLE login_attempts (
    client text NOT NULL,
    at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX login_attempts_client_at ON login_attempts (client, at);
CREATE INDEX login_attempts_at ON login_attempts (at);
CREATE TABLE api_rate_limits (
    key_id  bigint PRIMARY KEY REFERENCES api_keys (id) ON DELETE CASCADE,
    full_at timestamptz NOT NULL
);
