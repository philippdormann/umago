-- Per-user first day of the week (0 = Sunday .. 6 = Saturday). NULL means
-- the account inherits the system-wide first_weekday setting (default 0).

ALTER TABLE users ADD COLUMN first_weekday INTEGER;
