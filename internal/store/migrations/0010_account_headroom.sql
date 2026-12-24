-- core.Account.Headroom: the percentage of each usage limit left to the owner.

ALTER TABLE accounts ADD COLUMN headroom INTEGER NOT NULL DEFAULT 0;
