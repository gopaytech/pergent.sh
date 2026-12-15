-- Which runner started a run's Job. 'kubernetes' is the Kubernetes Job the
-- service always used, so every existing row and every row the previous
-- release writes is right. It only adds a column the previous release never
-- reads, so that release still runs on the migrated database.
ALTER TABLE runs ADD COLUMN runner text NOT NULL DEFAULT 'kubernetes' CHECK (runner IN ('kubernetes', 'substrate'));
ALTER TABLE review_members ADD COLUMN runner text NOT NULL DEFAULT 'kubernetes' CHECK (runner IN ('kubernetes', 'substrate'));
ALTER TABLE security_scans ADD COLUMN runner text NOT NULL DEFAULT 'kubernetes' CHECK (runner IN ('kubernetes', 'substrate'));
