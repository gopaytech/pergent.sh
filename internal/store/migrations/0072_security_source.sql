-- The source download of a security scan: how many started, who runs the one
-- that runs now, and until when that one counts as running if its pod dies.
-- Each pod counted them for itself before.
--
-- It only adds. The previous release does not read the columns.
ALTER TABLE security_scans ADD COLUMN source_tries int NOT NULL DEFAULT 0;
ALTER TABLE security_scans ADD COLUMN source_holder text NOT NULL DEFAULT '';
ALTER TABLE security_scans ADD COLUMN source_until timestamptz;
