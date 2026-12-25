-- core.Idea.Done. Ideas whose sessions had all ended before stopped ideas were
-- listed count as past: nobody wants years of them back on the first day. An
-- idea goes with every session that continues its work after a handoff.

ALTER TABLE ideas ADD COLUMN done TEXT NOT NULL DEFAULT '';

WITH RECURSIVE line(idea, id) AS (
    SELECT id, session_id FROM ideas WHERE session_id <> ''
    UNION
    SELECT line.idea, sessions.id FROM sessions JOIN line ON sessions.handoff_from = line.id
)
UPDATE ideas SET done = 'past'
WHERE session_id <> ''
  AND id NOT IN (SELECT line.idea FROM line JOIN sessions ON sessions.id = line.id WHERE sessions.state <> 'closed');

-- An idea started without a project belongs to that of its session.
UPDATE ideas SET project_id = COALESCE((SELECT project_id FROM sessions WHERE sessions.id = ideas.session_id), '')
WHERE project_id = '' AND session_id <> '';
