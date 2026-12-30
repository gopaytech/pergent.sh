-- How many security scans may run at the same time, set by an admin. NULL
-- (and no repo_defaults row) follows security.max_running of the config file.
-- It only adds a column the previous release never reads, so that release
-- still runs on the migrated database.
ALTER TABLE repo_defaults
    ADD COLUMN security_max_running integer CHECK (security_max_running BETWEEN 1 AND 20);
