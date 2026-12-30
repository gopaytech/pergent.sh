-- The newest update of a running security scan: what its Job sent of its
-- findings before the result. The row goes when the scan ends or goes back to
-- the queue.
--
-- envelope is json and not jsonb, so the bytes stay as pergent.sh stored them.
-- jsonb writes the text in its own way (it adds spaces), so a big envelope
-- could pass the size check when it is taken and fail it when it is read.
--
-- It only adds. The previous release does not read the table.
CREATE TABLE security_scan_updates (
    scan_id     uuid PRIMARY KEY REFERENCES security_scans (id) ON DELETE CASCADE,
    received_at timestamptz NOT NULL,
    envelope    json NOT NULL
);
