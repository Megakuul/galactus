-- Starting each 5-hour window right after the last one was asked for, but had
-- been left off. Whoever does not want it turns it off on the account's card.

UPDATE accounts SET keep_window = 1 WHERE provider = 'claude';
