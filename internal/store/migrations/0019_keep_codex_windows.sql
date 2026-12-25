-- Galactus can start Codex's 5-hour windows as well now. The switch was not
-- offered for these accounts before, so nobody has turned it off.

UPDATE accounts SET keep_window = 1 WHERE provider = 'codex';
