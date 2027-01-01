-- +goose Up
-- calendar-event-delete range 2650-2659.
-- A module's table can point at a calendar event, such as Intake's bookings, and the
-- module contract makes that link ON DELETE RESTRICT. Deleting such an event can't remove
-- its row, so the row stays for the module and deleted_at hides it from the calendar.
-- 0 is an event that isn't deleted.
ALTER TABLE calendar_events ADD COLUMN deleted_at BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE calendar_events DROP COLUMN deleted_at;
