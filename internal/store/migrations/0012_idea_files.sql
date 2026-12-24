-- core.Idea.Files: what is attached to the idea, as JSON; '' for nothing.

ALTER TABLE ideas ADD COLUMN files TEXT NOT NULL DEFAULT '';
