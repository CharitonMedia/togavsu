-- +goose Up
-- open-matter-access range 2440-2449. Togavsu has no matter walls (decision of Dec 19,
-- 2026): every signed-in staff, attorney and admin user reaches every matter. Older
-- migrations stay as they were.
DROP TABLE IF EXISTS matter_walls;
-- The practice store kept its own copy of each matter's wall members; drop those rows so
-- the store loads without them.
DELETE FROM practice_records WHERE kind = 'wall';

-- This migration deletes membership data. Rollback restores the pre-update snapshot.
