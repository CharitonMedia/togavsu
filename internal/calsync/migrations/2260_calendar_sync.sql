-- +goose Up
-- b3-cal-core migration range 2260-2279 (batch 3 PRD 6.6). Two-way calendar sync:
-- connected Google and Microsoft accounts, the outside calendars linked to the firm or
-- a user, and each event's copy in each linked calendar. Expand-only. Credentials stay
-- in the sealed settings store; secret_ref names the setting that holds them.
CREATE TABLE calendar_accounts (
  id TEXT PRIMARY KEY,
  provider TEXT NOT NULL CHECK (provider IN ('google', 'microsoft')),
  label TEXT NOT NULL,
  settings TEXT NOT NULL DEFAULT '{}',
  secret_ref TEXT NOT NULL,
  delegated_admin TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'not_tested' CHECK (status IN ('not_tested', 'ok', 'error')),
  last_error TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX calendar_accounts_provider ON calendar_accounts (provider);

CREATE TABLE calendar_links (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL REFERENCES calendar_accounts (id) ON DELETE CASCADE,
  owner_user_id TEXT REFERENCES users (id) ON DELETE CASCADE,
  external_calendar_id TEXT NOT NULL,
  sync_token TEXT NOT NULL DEFAULT '',
  watch_id TEXT NOT NULL DEFAULT '',
  watch_resource TEXT NOT NULL DEFAULT '',
  watch_expires TIMESTAMPTZ,
  watch_token_hash TEXT NOT NULL DEFAULT '',
  last_sync_at TIMESTAMPTZ,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL
);
-- One firm calendar, and one calendar for each user.
CREATE UNIQUE INDEX calendar_links_firm ON calendar_links ((owner_user_id IS NULL)) WHERE owner_user_id IS NULL;
CREATE UNIQUE INDEX calendar_links_user ON calendar_links (owner_user_id) WHERE owner_user_id IS NOT NULL;

-- event_id has no foreign key: a copy waiting to send a delete outlives its event.
CREATE TABLE calendar_event_copies (
  id TEXT PRIMARY KEY,
  event_id TEXT NOT NULL,
  link_id TEXT NOT NULL REFERENCES calendar_links (id) ON DELETE CASCADE,
  external_event_id TEXT,
  external_etag TEXT NOT NULL DEFAULT '',
  external_updated_at TIMESTAMPTZ,
  last_pushed_at TIMESTAMPTZ,
  state TEXT NOT NULL CHECK (state IN ('sent', 'not_sent', 'failed')),
  last_error TEXT NOT NULL DEFAULT '',
  pending_op TEXT NOT NULL DEFAULT '' CHECK (pending_op IN ('', 'create', 'update', 'delete')),
  pending_seq BIGINT NOT NULL DEFAULT 0,
  busy INTEGER NOT NULL DEFAULT 0 CHECK (busy IN (0, 1)),
  source INTEGER NOT NULL DEFAULT 0 CHECK (source IN (0, 1)),
  UNIQUE (link_id, external_event_id)
);
CREATE INDEX calendar_event_copies_event ON calendar_event_copies (event_id);
CREATE INDEX calendar_event_copies_pending ON calendar_event_copies (pending_seq) WHERE state = 'not_sent';
CREATE SEQUENCE calendar_sync_seq;

-- Events deleted from an outside calendar, kept so they can be restored from history.
CREATE TABLE calendar_sync_deleted (
  event_id TEXT PRIMARY KEY,
  snapshot TEXT NOT NULL,
  summary TEXT NOT NULL,
  deleted_at TIMESTAMPTZ NOT NULL
);

ALTER TABLE calendar_events ADD COLUMN origin TEXT NOT NULL DEFAULT 'togavsu' CHECK (origin IN ('togavsu', 'external'));
ALTER TABLE calendar_events ADD COLUMN external_owner_user_id TEXT REFERENCES users (id) ON DELETE SET NULL;
ALTER TABLE calendar_events ADD COLUMN external_busy_only INTEGER NOT NULL DEFAULT 0 CHECK (external_busy_only IN (0, 1));

-- +goose Down
SELECT 1;
