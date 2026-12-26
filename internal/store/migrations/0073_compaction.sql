-- Compaction: a model entry may let pergent summarize a full context and
-- continue, instead of failing. A security scan records what it did.
--
-- It only adds. The previous release does not read the columns, so it runs on
-- the migrated database: its inserts get the defaults.
ALTER TABLE llm_models ADD COLUMN compaction boolean NOT NULL DEFAULT false;
ALTER TABLE team_models ADD COLUMN compaction boolean NOT NULL DEFAULT false;
-- NULL: the scan did not report it (compaction off, or an older pergent).
ALTER TABLE security_scans ADD COLUMN compactions integer CHECK (compactions >= 0);
ALTER TABLE security_scans ADD COLUMN compaction_unread boolean NOT NULL DEFAULT false;
