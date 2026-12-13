-- +goose Up
-- doctender.max_attempts used to count every try before an exception (default 6), and
-- doctender.retry_schedule held the waits between those six tries. Now max_attempts counts
-- the tries on the main model before one last try on the fallback model (default 3), and
-- the schedule holds four waits. Values saved for the old meaning are set aside under keys
-- no setting reads, so the install uses the new defaults until an admin sets them again,
-- and Down puts the saved values back.
UPDATE settings SET key = 'doctender.max_attempts.before_2002' WHERE key = 'doctender.max_attempts';
UPDATE settings SET key = 'doctender.retry_schedule.before_2002' WHERE key = 'doctender.retry_schedule';

-- +goose Down
DELETE FROM settings WHERE key = 'doctender.max_attempts'
  AND EXISTS (SELECT 1 FROM settings WHERE key = 'doctender.max_attempts.before_2002');
UPDATE settings SET key = 'doctender.max_attempts' WHERE key = 'doctender.max_attempts.before_2002';
DELETE FROM settings WHERE key = 'doctender.retry_schedule'
  AND EXISTS (SELECT 1 FROM settings WHERE key = 'doctender.retry_schedule.before_2002');
UPDATE settings SET key = 'doctender.retry_schedule' WHERE key = 'doctender.retry_schedule.before_2002';
