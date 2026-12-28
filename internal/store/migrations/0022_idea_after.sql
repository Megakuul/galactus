-- core.Idea.After: the IDs of the ideas that have to be done first, as a JSON
-- list; empty when there are none.

ALTER TABLE ideas ADD COLUMN waits_for TEXT NOT NULL DEFAULT '';
