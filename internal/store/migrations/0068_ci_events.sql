-- CI events that a webhook reported and the engine has not checked yet. They
-- were in memory before, and a restart lost them.
--
-- It only adds. The previous release does not read the table.
CREATE TABLE ci_events (
    instance    text NOT NULL,
    project     text NOT NULL,             -- the path in lower case
    head        text NOT NULL DEFAULT '',  -- '' when mr_iid names the change
    mr_iid      bigint NOT NULL DEFAULT 0,
    seq         bigint NOT NULL DEFAULT 1, -- adds 1 each time the event comes again
    tries       int NOT NULL DEFAULT 0,    -- failed checks since it last came
    next_try    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (instance, project, head, mr_iid)
);
CREATE INDEX ci_events_next_try ON ci_events (next_try);
