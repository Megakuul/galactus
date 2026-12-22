-- core.Idea.Priority: 'high', '' (normal) or 'low'.

ALTER TABLE ideas ADD COLUMN priority TEXT NOT NULL DEFAULT '';
