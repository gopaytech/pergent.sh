-- Knowledge base lookup: a model picks what a review reads. A row of
-- run_knowledge is now one call of a tool, with its arguments. An older row is
-- one link, and a new one has the link ''. knowledge_lookups keeps the lookup
-- of a run, so that a later push can repeat it, and lookup_usage its tokens,
-- also those of a Test. No text of a doc is stored.
--
-- It only adds, and widens one check. The previous release still runs on this
-- database: its rows get the defaults, and it ignores the new tables.
--
-- The previous release can write while this runs. Its transactions touch runs
-- first and then run_knowledge, so this waits for them on runs, before it holds
-- anything that they need. A weaker lock is not enough: InheritMultiReviewSplit
-- first only reads runs, then reads run_knowledge, then updates runs. A lock that
-- lets the first read pass would stop the update, while this waits for
-- run_knowledge: a deadlock.
LOCK TABLE runs IN ACCESS EXCLUSIVE MODE;

ALTER TABLE run_knowledge
    ALTER COLUMN link SET DEFAULT '',
    ADD COLUMN arguments text NOT NULL DEFAULT '', -- the JSON object the tool got, without known keys
    ADD COLUMN redacted boolean NOT NULL DEFAULT false; -- a key was removed from it
ALTER TABLE run_knowledge DROP CONSTRAINT run_knowledge_result_check;
ALTER TABLE run_knowledge ADD CONSTRAINT run_knowledge_result_check
    CHECK (result IN ('read', 'failed', 'off', 'over_limit', 'ignored', 'dropped', 'searched'));

-- One row for each run that made or repeated a lookup.
CREATE TABLE knowledge_lookups (
    run_id     uuid        PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
    key        text        NOT NULL, -- of what the model got: an equal one gives an equal question
    ended      boolean     NOT NULL, -- false: it failed, so a push asks the model again
    admin_note text        NOT NULL DEFAULT '', -- the exact error, when the run's note hides it
    at         timestamptz NOT NULL
);

-- One row for each lookup or Test that asked a model. The columns that
-- run_usage has too mean the same, but cache_read, cache_write and reasoning
-- are NULL only when missing is true: a count that the provider did not name
-- in the usage it reported is 0.
CREATE TABLE lookup_usage (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id        uuid        REFERENCES runs (id) ON DELETE CASCADE, -- NULL for a Test
    instance      text        NOT NULL, -- with project_path '' and project_id 0 for a Test of a source
    project_id    bigint      NOT NULL,
    project_path  text        NOT NULL,
    mr_iid        bigint      NOT NULL, -- 0 for a Test
    provider      text        NOT NULL,
    model         text        NOT NULL,
    source        text        NOT NULL,
    team_id       bigint,
    entry_id      text        NOT NULL,
    owner_team_id bigint,
    reported_at   timestamptz NOT NULL,
    tokens_in     bigint      NOT NULL CHECK (tokens_in >= 0),
    tokens_out    bigint      NOT NULL CHECK (tokens_out >= 0),
    cache_read    bigint      CHECK (cache_read >= 0),
    cache_write   bigint      CHECK (cache_write >= 0),
    reasoning     bigint      CHECK (reasoning >= 0),
    missing       boolean     NOT NULL -- the provider reported no usage for a request
);
CREATE INDEX lookup_usage_run_idx ON lookup_usage (run_id);
CREATE INDEX lookup_usage_reported_idx ON lookup_usage (reported_at);
CREATE INDEX lookup_usage_project_idx ON lookup_usage (instance, project_id, reported_at);
