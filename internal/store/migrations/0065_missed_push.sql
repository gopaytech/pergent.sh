-- The missed-push check. review_from is the time from which the check may
-- start a review for a project; empty means the check is paused for it.
-- pushes_checked_at is how far the check got. found_by_sweep marks a run
-- that the check found, not a webhook.
-- All 3 columns are new and the release before this one never reads them,
-- so it still runs on the migrated database.
ALTER TABLE projects ADD COLUMN review_from timestamptz DEFAULT now();
ALTER TABLE projects ADD COLUMN pushes_checked_at timestamptz;
ALTER TABLE runs ADD COLUMN found_by_sweep boolean NOT NULL DEFAULT false;
