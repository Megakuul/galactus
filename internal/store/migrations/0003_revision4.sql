-- Revision 4: per-project AI traces and audience profile, and the
-- explanation of a job (core.Job.Detail), which had no column.
--
-- Empty means the default (hidden, balanced), as in core.Project; the
-- project service writes the values out and reads empty as the default.

ALTER TABLE projects ADD COLUMN ai_traces TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN audience  TEXT NOT NULL DEFAULT '';

ALTER TABLE jobs ADD COLUMN detail TEXT NOT NULL DEFAULT '';
