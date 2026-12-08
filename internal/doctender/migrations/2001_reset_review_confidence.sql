-- +goose Up
-- doctender.review_confidence used to be the label review threshold (default 0.90). It is
-- now the category model's threshold (default 0.955), so a value saved for the old meaning
-- is cleared and the install uses the new default until an admin sets it again.
DELETE FROM settings WHERE key = 'doctender.review_confidence';

-- +goose Down
SELECT 1;
