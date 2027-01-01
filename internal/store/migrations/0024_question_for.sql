-- core.Question.For, PassedBy and PassNote. Empty for what was asked before:
-- whom those are for is worked out when they are read.

ALTER TABLE questions ADD COLUMN for_user TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN passed_by TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN pass_note TEXT NOT NULL DEFAULT '';
