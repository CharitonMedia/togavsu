-- +goose Up
-- open-matter-access range 2440-2449. Togavsu has no matter walls (decision of Dec 19,
-- 2026): every signed-in staff, attorney and admin user reaches every matter. Older
-- migrations stay as they were.
DROP TABLE IF EXISTS matter_walls;
-- The practice store kept its own copy of each matter's wall members; drop those rows so
-- the store loads without them.
DELETE FROM practice_records WHERE kind = 'wall';

-- +goose Down
-- Restores the empty table only. Wall members removed by Up are not brought back.
CREATE TABLE IF NOT EXISTS matter_walls (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  matter_id TEXT NOT NULL REFERENCES matters (id) ON DELETE RESTRICT,
  user_id TEXT NOT NULL REFERENCES users (id) ON DELETE RESTRICT
);
CREATE UNIQUE INDEX IF NOT EXISTS matter_walls_pair_uidx ON matter_walls (matter_id, user_id);
