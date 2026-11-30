-- Scan categories and Continue. A scan may cover some of the categories
-- (categories, empty is a full scan) and may continue from an earlier scan
-- that keeps its state (mode, continued_from, continue_note). A finding gets
-- the category of its rule. It only adds, so the previous release (migrations
-- up to 0056) still runs on the migrated database:
--
-- security_scans: the previous release reads the scan columns by name, so it
-- never sees the 4 new ones. Its inserts leave them at their defaults: a
-- full (categories {}), fresh scan that continues from none, with no note.
-- continued_from goes to NULL when its scan is removed with its run.
--
-- security_findings: the previous release never reads category. Its new
-- findings get 'other' and its updates keep the category a finding has; the
-- next scan of this release that reports the finding sets it again.
--
-- security_category is unknown to the previous release, which calls it
-- never. The 2 indexes only make reads faster.
ALTER TABLE security_scans ADD COLUMN categories text[] NOT NULL DEFAULT '{}';
ALTER TABLE security_scans ADD COLUMN mode text NOT NULL DEFAULT 'fresh' CHECK (mode IN ('fresh', 'continue'));
ALTER TABLE security_scans ADD COLUMN continued_from uuid REFERENCES security_scans (id) ON DELETE SET NULL;
ALTER TABLE security_scans ADD COLUMN continue_note text NOT NULL DEFAULT '';
-- The list of every repository's scans, newest first.
CREATE INDEX security_scans_queued_idx ON security_scans (queued_at DESC, id DESC);

ALTER TABLE security_findings ADD COLUMN category text NOT NULL DEFAULT 'other';
-- The open findings a scan found last, which a scoped scan reads to fix.
CREATE INDEX security_findings_last_scan_idx ON security_findings (last_scan_id) WHERE state = 'open';

-- security_category is the category of a rule: the Go map of package
-- internal/security/category, in SQL. It trims ASCII spaces at both ends and
-- lowers ASCII letters only (not lower(), which also lowers other letters).
-- The 8 core keys match the whole rule; the 10 domain keys match the part
-- before the first '#' (the whole rule when it has none). Anything else is
-- 'other'.
CREATE FUNCTION security_category(rule text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE r
        WHEN 'attack-classes.md#injection' THEN 'injection'
        WHEN 'attack-classes.md#access control' THEN 'access-control'
        WHEN 'attack-classes.md#resource and file handling' THEN 'resource-file'
        WHEN 'attack-classes.md#cryptography and secrets' THEN 'crypto-secrets'
        WHEN 'attack-classes.md#business logic' THEN 'business-logic'
        WHEN 'attack-classes.md#feature abuse and data leakage' THEN 'feature-abuse'
        WHEN 'attack-classes.md#chained vulnerabilities and trust boundaries' THEN 'chained'
        WHEN 'attack-classes.md#obvious things' THEN 'obvious'
        ELSE CASE split_part(r, '#', 1)
            WHEN 'web-protocol-and-auth.md' THEN 'web-auth'
            WHEN 'client-side.md' THEN 'client-side'
            WHEN 'cloud-and-deployment.md' THEN 'cloud-deployment'
            WHEN 'supply-chain-and-release.md' THEN 'supply-chain'
            WHEN 'ai-and-llm.md' THEN 'ai-llm'
            WHEN 'data-isolation-and-lifecycle.md' THEN 'data-isolation'
            WHEN 'protocols-rpc-and-messaging.md' THEN 'protocols-rpc'
            WHEN 'resource-exhaustion-and-availability.md' THEN 'resource-exhaustion'
            WHEN 'memory-safety-and-binary.md' THEN 'memory-safety'
            WHEN 'desktop-mobile-and-local-ipc.md' THEN 'desktop-mobile'
            ELSE 'other'
        END
    END
    FROM (SELECT translate(btrim(rule, E' \t\n\r\x0B\f'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ',
        'abcdefghijklmnopqrstuvwxyz') AS r) AS x
$$;

UPDATE security_findings SET category = security_category(rule_id);
