-- +goose Up
-- billing-time-rows range 2560-2569.
-- One-time marker for copying time entries from billing_records into time_entries.
-- Separate from billing_core_rows_backfill, so an install that already ran that backfill
-- runs this one.
CREATE TABLE billing_time_rows_backfill (
	done_at BIGINT NOT NULL
);

-- +goose Down
DROP TABLE billing_time_rows_backfill;
