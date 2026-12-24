-- core.Account.NeedsLogin: the account is given no work until it is logged in.

ALTER TABLE accounts ADD COLUMN needs_login INTEGER NOT NULL DEFAULT 0;
