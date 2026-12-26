-- core.Question.AnsweredBy. Empty for the installation, and for what was
-- answered before.

ALTER TABLE questions ADD COLUMN answered_by TEXT NOT NULL DEFAULT '';
