-- core.Session.Own and core.Idea.Reason: what Galactus thought of itself, and
-- why ("Go on your own").

ALTER TABLE sessions ADD COLUMN own TEXT NOT NULL DEFAULT '';
ALTER TABLE ideas ADD COLUMN reason TEXT NOT NULL DEFAULT '';
