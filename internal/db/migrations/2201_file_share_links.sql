-- +goose Up
-- core update 3 range 2200-2219 (CORE-44).
-- File share links: a short-lived address that serves one file's current version once.
-- Only the SHA-256 of the address's secret part is kept; the address itself is shown
-- once, to the caller that made it, and stored nowhere.
CREATE TABLE core_file_share_links (
  id TEXT PRIMARY KEY,
  token_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
  file_id TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  expires_at BIGINT NOT NULL,
  used_at BIGINT NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL,
  module_id TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL,
  CHECK (expires_at > created_at)
);

-- +goose Down
DROP TABLE core_file_share_links;
