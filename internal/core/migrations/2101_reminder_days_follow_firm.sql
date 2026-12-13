-- +goose Up
-- admin-settings migration range 2100-2149
-- My settings saved both reminder lists with every save, prefilled with the firm's days,
-- but nothing read them until now. Event reminders and new deadlines now use a user's
-- own lists, so the old copies would freeze each user on the firm's days as they stood
-- when the user last saved, and a blank box would turn reminders off. Drop the saved
-- lists so every user follows the firm until they set their own days again.
UPDATE user_preferences
SET prefs = ((prefs::jsonb)
        #- '{settings,event_reminder_offsets_days}'
        #- '{settings,deadline_reminder_offsets_days}')::text
WHERE (prefs::jsonb) -> 'settings' ?| ARRAY['event_reminder_offsets_days', 'deadline_reminder_offsets_days'];

-- +goose Down
-- The dropped lists were only ever copies the code didn't read before this upgrade, so
-- there is nothing to put back.
SELECT 1;
