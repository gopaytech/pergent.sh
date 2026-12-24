-- Knowledge base: the sources a review reads linked docs from, the teams a
-- global source is assigned to, what a repository switched off, what each
-- review read and why a review read nothing. No text of a doc is stored, and
-- a header value only sealed.
--
-- It only adds. The previous release reads none of it: it ignores the new
-- tables, and the new column of runs has a default.
--
-- The column of runs comes first: after the foreign key to runs, adding it
-- would raise a lock on runs, which can deadlock during a rollout.
ALTER TABLE runs ADD COLUMN knowledge_note text NOT NULL DEFAULT '';

CREATE TABLE knowledge_sources (
    id             text        PRIMARY KEY DEFAULT gen_random_uuid()::text,
    team_id        bigint      REFERENCES teams (id) ON DELETE CASCADE, -- NULL: a global source
    name           text        NOT NULL,
    description    text        NOT NULL DEFAULT '',
    url            text        NOT NULL,
    header_name    text        NOT NULL,
    header_sealed  bytea       NOT NULL,
    server_name    text        NOT NULL DEFAULT '',
    server_version text        NOT NULL DEFAULT '',
    tools          jsonb       NOT NULL,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL
);
CREATE UNIQUE INDEX knowledge_sources_name_idx ON knowledge_sources (COALESCE(team_id, 0), lower(name));

CREATE TABLE knowledge_source_teams (
    source_id text   NOT NULL REFERENCES knowledge_sources (id) ON DELETE CASCADE,
    team_id   bigint NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
    PRIMARY KEY (source_id, team_id)
);

CREATE TABLE knowledge_repo_off (
    instance  text NOT NULL,
    project   text NOT NULL,
    source_id text NOT NULL REFERENCES knowledge_sources (id) ON DELETE CASCADE,
    tool      text NOT NULL DEFAULT '' -- '': the whole source
);
CREATE UNIQUE INDEX knowledge_repo_off_key ON knowledge_repo_off (instance, lower(project), source_id, tool);

CREATE TABLE run_knowledge (
    run_id    uuid    NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    position  integer NOT NULL,
    link      text    NOT NULL,
    source_id text    REFERENCES knowledge_sources (id) ON DELETE SET NULL,
    source    text    NOT NULL DEFAULT '', -- the source's name, kept after it is removed
    tool      text    NOT NULL DEFAULT '',
    name      text    NOT NULL DEFAULT '',
    result    text    NOT NULL CHECK (result IN ('read', 'failed', 'off', 'over_limit', 'ignored', 'dropped')),
    chars     integer NOT NULL DEFAULT 0,
    reason    text    NOT NULL DEFAULT '',
    read_at   timestamptz,
    PRIMARY KEY (run_id, position)
);
CREATE INDEX run_knowledge_source_idx ON run_knowledge (source_id, read_at);
