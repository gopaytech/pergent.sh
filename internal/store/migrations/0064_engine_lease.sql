-- The engine lease: one row that says which pergent.sh pod runs the background
-- engine. A pod is the leader while it holds a lease that has not expired.
-- generation grows by 1 with each acquire, so a stale leader can be told from
-- the current one. Only the database clock (now()) decides when a lease ends.
-- The row is inserted here and never deleted. The release before this one
-- never reads it, so it still runs on the migrated database.
CREATE TABLE engine_lease (
    id          int PRIMARY KEY CHECK (id = 1),
    holder      text NOT NULL DEFAULT '',
    generation  bigint NOT NULL DEFAULT 0,
    acquired_at timestamptz,
    expires_at  timestamptz NOT NULL DEFAULT '-infinity'
);
INSERT INTO engine_lease (id) VALUES (1);
