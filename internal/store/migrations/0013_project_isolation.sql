-- The accounts an isolated project may be worked on with, as a JSON array.
ALTER TABLE projects ADD COLUMN isolated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE projects ADD COLUMN accounts TEXT NOT NULL DEFAULT '[]';
