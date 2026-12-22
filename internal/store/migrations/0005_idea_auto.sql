-- Ideas that start by themselves (core.AutoIdeas): who wrote the idea down
-- (whose accounts its session may use; '' = the installation), whether it is
-- kept for later, and whether its session was started without the user.

ALTER TABLE ideas ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
ALTER TABLE ideas ADD COLUMN hold INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ideas ADD COLUMN auto INTEGER NOT NULL DEFAULT 0;
