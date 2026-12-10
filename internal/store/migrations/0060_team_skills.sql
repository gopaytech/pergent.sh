-- Team skills. A team keeps its own skills beside the global library. They
-- are separate tables, not a team_id column on library_skills, because the
-- previous release reads library_skills and library_skill_versions with no
-- filter: a team row there would show up as a global skill after a rollback.
-- The columns and checks are those of library_skills (0014); a team skill's
-- name has no "team:" prefix. Versions are append-only like the global ones,
-- but they go with the team.
CREATE TABLE team_skills (
    team_id         bigint      NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    name            text        NOT NULL CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]*$'),
    version         integer     NOT NULL CHECK (version > 0),
    content         text        NOT NULL,
    updated_at      timestamptz NOT NULL,
    updated_by      text        NOT NULL DEFAULT '',
    source_kind     text        CHECK (source_kind IN ('instance', 'url')),
    source_instance text        NOT NULL DEFAULT '',
    source_repo     text        NOT NULL DEFAULT '',
    source_url      text        NOT NULL DEFAULT '',
    source_ref      text        NOT NULL DEFAULT '',
    source_path     text        NOT NULL DEFAULT '',
    source_commit   text        NOT NULL DEFAULT '',
    PRIMARY KEY (team_id, name)
);

CREATE TABLE team_skill_versions (
    team_id       bigint      NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    name          text        NOT NULL,
    version       integer     NOT NULL CHECK (version > 0),
    content       text        NOT NULL,
    sha256        bytea       NOT NULL,
    source_commit text        NOT NULL DEFAULT '',
    at            timestamptz NOT NULL,
    actor         text        NOT NULL DEFAULT '',
    PRIMARY KEY (team_id, name, version)
);

-- The team a source read was made for (NULL: the global library).
ALTER TABLE skill_fetches ADD COLUMN team_id bigint REFERENCES teams(id) ON DELETE CASCADE;
