-- Security scan model lists for admins and teams: security_scan_chains takes
-- the scopes global (one list for every repository) and team (one list per
-- team), beside repo. It only widens 2 checks, so the previous release
-- (migrations up to 0058) still runs on the migrated database: it reads only
-- the rows with scope = 'repo', and the new rows have another scope.
--
-- Postgres named the 2 checks of 0055 after the table: the scope check
-- security_scan_chains_scope_check and the row check security_scan_chains_check.
ALTER TABLE security_scan_chains DROP CONSTRAINT security_scan_chains_scope_check;
ALTER TABLE security_scan_chains DROP CONSTRAINT security_scan_chains_check;
ALTER TABLE security_scan_chains ADD CONSTRAINT security_scan_chains_scope_check
    CHECK (scope IN ('global', 'team', 'repo'));
-- A global list has no team, instance or project; a team list has a team and
-- no instance or project; a repository list has an instance and a project.
ALTER TABLE security_scan_chains ADD CONSTRAINT security_scan_chains_check CHECK (
    (scope = 'global' AND team_id IS NULL AND instance = '' AND project = '')
    OR (scope = 'team' AND team_id IS NOT NULL AND instance = '' AND project = '')
    OR (scope = 'repo' AND team_id IS NULL AND instance <> '' AND project <> ''));
