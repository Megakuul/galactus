-- core.Account.SizeSet: the size of the plan as the user set it, 0 if they did not.
-- core.Session.AccountWhy: why the session got its account.

ALTER TABLE accounts ADD COLUMN size_set REAL NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN account_why TEXT NOT NULL DEFAULT '';
