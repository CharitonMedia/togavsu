-- +goose Up
-- remove-matter-walls range 2440-2449. Togavsu has no matter walls (decision of Dec 19,
-- 2026): every signed-in staff, attorney and admin user reaches every matter. Older
-- migrations stay as they were.
DROP TABLE IF EXISTS matter_walls;
