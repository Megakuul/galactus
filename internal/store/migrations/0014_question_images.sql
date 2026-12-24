-- core.Question.Images: the pictures of a question, as JSON; '' for none.

ALTER TABLE questions ADD COLUMN images TEXT NOT NULL DEFAULT '';
