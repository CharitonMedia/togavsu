-- +goose Up
-- doctender.review_confidence used to be the label review threshold (default 0.90). It is
-- now the category model's threshold (default 0.955). A value saved for the old meaning is
-- set aside under a key no setting reads, so the install uses the new default until an
-- admin sets it again, and Down puts the saved value back.
UPDATE settings SET key = 'doctender.review_confidence.before_2001' WHERE key = 'doctender.review_confidence';

-- +goose Down
DELETE FROM settings WHERE key = 'doctender.review_confidence'
  AND EXISTS (SELECT 1 FROM settings WHERE key = 'doctender.review_confidence.before_2001');
UPDATE settings SET key = 'doctender.review_confidence' WHERE key = 'doctender.review_confidence.before_2001';
