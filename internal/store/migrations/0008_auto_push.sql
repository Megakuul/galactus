-- core.Project.AutoPush. Empty means the default (on), as for the other
-- project settings.

ALTER TABLE projects ADD COLUMN auto_push TEXT NOT NULL DEFAULT '';
