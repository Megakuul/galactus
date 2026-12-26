-- core.Project.StandIn. Empty means the default (auto), as for the other
-- project settings.

ALTER TABLE projects ADD COLUMN stand_in TEXT NOT NULL DEFAULT '';
