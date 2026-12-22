-- How a session's finished work reaches the repository (core.Project.Delivery):
-- 'push' (a fast-forward of the default branch) or 'pull_request'.
--
-- Projects that existed before get 'push' too: the owner asked for direct
-- pushes as the rule, with pull requests as a per-project choice
-- (docs/DECISIONS.md, D8 as reversed on 2026-12-22).

ALTER TABLE projects ADD COLUMN delivery TEXT NOT NULL DEFAULT 'push';
