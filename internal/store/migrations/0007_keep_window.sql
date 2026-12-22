-- core.Account.KeepWindow: start the next usage window when the last one ended.

ALTER TABLE accounts ADD COLUMN keep_window INTEGER NOT NULL DEFAULT 0;
