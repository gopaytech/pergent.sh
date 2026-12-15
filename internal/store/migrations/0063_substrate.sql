-- Agent Substrate as a run backend. It only adds tables and columns the
-- previous release never reads, so that release still runs on the migrated
-- database.
--
-- actor_runs is one row for each actor pergent.sh creates. The actor name is
-- the Job name the engine picks. token_hash is the hash of the actor's result
-- token; the token itself is never stored. closed_at is set when the actor is
-- deleted or ends, and after that no status is accepted for it.
-- actor_status is the first status of each step an actor reports.
CREATE TABLE actor_runs (
    name       text        PRIMARY KEY,
    kind       text        NOT NULL CHECK (kind IN ('review', 'security')),
    token_hash bytea       NOT NULL,
    address    text        NOT NULL,
    atespace   text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    closed_at  timestamptz
);
CREATE TABLE actor_status (
    name       text        NOT NULL REFERENCES actor_runs (name) ON DELETE CASCADE,
    step       text        NOT NULL CHECK (step IN ('bundle', 'checkout', 'exit')),
    exit_code  integer     NOT NULL,
    log_tail   text        NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (name, step)
);

-- The Substrate card of Global settings. NULL is the zero value: the switch
-- is off and every other field is empty.
ALTER TABLE repo_defaults
    ADD COLUMN substrate_enabled       boolean,
    ADD COLUMN substrate_address       text,
    ADD COLUMN substrate_atespace      text,
    ADD COLUMN substrate_callback_url  text,
    ADD COLUMN substrate_worker_labels jsonb;

-- Where a repository's reviews and an API client's reviews run. NULL is the
-- default, Kubernetes Jobs.
ALTER TABLE dashboard_repos ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));
ALTER TABLE api_clients ADD COLUMN run_backend text CHECK (run_backend IN ('kubernetes', 'substrate'));

-- ActorOwner finds a run, a member or a scan by its Job name. job_name is
-- NOT NULL with '' for no Job, so these indexes hold only rows with a Job.
CREATE INDEX runs_job_name_idx ON runs (job_name) WHERE job_name <> '';
CREATE INDEX review_members_job_name_idx ON review_members (job_name) WHERE job_name <> '';
CREATE INDEX security_scans_job_name_idx ON security_scans (job_name) WHERE job_name <> '';
