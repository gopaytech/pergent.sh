-- When the last full reconcile finished, on any pod. A new leader skips its
-- own when that was a moment ago. setup names the config file and the image of
-- the pod that did it: another setup can have other repositories.
--
-- It is not a column of engine_lease, because the pod that leads renews that
-- row all the time, and a migration that waits for the table would stop it.
-- It only adds. The previous release does not read the table.
CREATE TABLE last_reconcile (
    id          int PRIMARY KEY CHECK (id = 1),
    finished_at timestamptz NOT NULL,
    setup       text NOT NULL
);
