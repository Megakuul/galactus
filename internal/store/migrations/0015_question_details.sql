-- core.Question.OptionNotes (JSON, '' for none), Recommended and Details.

ALTER TABLE questions ADD COLUMN option_notes TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN recommended TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN details TEXT NOT NULL DEFAULT '';
