-- The security scan switch. An admin can turn security scans off for every
-- repository. NULL (and no repo_defaults row) is on. It only adds a column
-- the previous release never reads, so that release still runs on the
-- migrated database.
ALTER TABLE repo_defaults ADD COLUMN security_scans_enabled boolean;
