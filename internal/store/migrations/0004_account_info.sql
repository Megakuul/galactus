-- What an account's agent CLI reported about itself (core.AgentInfo: plan,
-- CLI version, models), as JSON. Empty object until the first check.

ALTER TABLE accounts ADD COLUMN info TEXT NOT NULL DEFAULT '{}';
