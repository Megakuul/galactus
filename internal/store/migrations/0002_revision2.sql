-- Revision 2 of the core contracts. Columns are added with defaults equal to
-- the Go zero value, so rows written by the first wave read back unchanged.

ALTER TABLE sessions ADD COLUMN checkout_id     TEXT    NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN limited_until   INTEGER;
ALTER TABLE sessions ADD COLUMN model           TEXT    NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN effort          TEXT    NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN queued_messages INTEGER NOT NULL DEFAULT 0;

ALTER TABLE nodes ADD COLUMN helper_version TEXT NOT NULL DEFAULT '';

ALTER TABLE jobs ADD COLUMN detach INTEGER NOT NULL DEFAULT 0;

-- Retention (PruneEvents) deletes by kind and age; without this index every
-- prune scans the whole event history.
CREATE INDEX events_kind_time ON events (kind, time);
