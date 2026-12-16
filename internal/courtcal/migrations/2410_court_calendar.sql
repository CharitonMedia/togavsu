-- +goose Up
-- Court calendar proposals. A published document version queues one job. Proposals
-- stay until a person accepts, declines, or defers them. The fingerprint keeps one
-- open row per matter and date so a notice and its attachment are not two hearings.
CREATE TABLE court_calendar_jobs (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  file_id TEXT NOT NULL,
  version_id TEXT NOT NULL,
  rendition_id TEXT NOT NULL DEFAULT '',
  matter_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  attempts INTEGER NOT NULL,
  next_at BIGINT NOT NULL,
  lease_until BIGINT NOT NULL DEFAULT 0,
  lease_owner TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  UNIQUE (file_id, version_id)
);
CREATE INDEX court_calendar_jobs_due ON court_calendar_jobs (status, next_at);

CREATE TABLE court_calendar_proposals (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  file_id TEXT NOT NULL,
  version_id TEXT NOT NULL,
  rendition_id TEXT NOT NULL DEFAULT '',
  matter_id TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  date_on TEXT NOT NULL DEFAULT '',
  time_at TEXT NOT NULL DEFAULT '',
  end_time TEXT NOT NULL DEFAULT '',
  due_on TEXT NOT NULL DEFAULT '',
  location TEXT NOT NULL DEFAULT '',
  page_label TEXT NOT NULL DEFAULT '',
  excerpt TEXT NOT NULL DEFAULT '',
  anchor_text TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  resolution TEXT NOT NULL DEFAULT '',
  conflict TEXT NOT NULL DEFAULT '',
  attorney_only INTEGER NOT NULL CHECK (attorney_only IN (0, 1)),
  calculated INTEGER NOT NULL CHECK (calculated IN (0, 1)),
  target_event_id TEXT NOT NULL DEFAULT '',
  result_event_id TEXT NOT NULL DEFAULT '',
  result_deadline_id TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  decided_at BIGINT NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX court_calendar_open_fp ON court_calendar_proposals (fingerprint) WHERE status <> 'merged';
CREATE INDEX court_calendar_proposals_queue ON court_calendar_proposals (status, matter_id);

CREATE TABLE court_calendar_sources (
  proposal_id TEXT NOT NULL REFERENCES court_calendar_proposals (id),
  file_id TEXT NOT NULL,
  version_id TEXT NOT NULL,
  PRIMARY KEY (proposal_id, file_id, version_id)
);

CREATE TABLE court_calendar_decisions (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  proposal_id TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  action TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT ''
);

CREATE TABLE court_calendar_rules (
  id TEXT PRIMARY KEY,
  phrase TEXT NOT NULL,
  anchor TEXT NOT NULL,
  offset_days INTEGER NOT NULL,
  title TEXT NOT NULL,
  active INTEGER NOT NULL CHECK (active IN (0, 1))
);

-- +goose Down
DROP TABLE court_calendar_rules;
DROP TABLE court_calendar_decisions;
DROP TABLE court_calendar_sources;
DROP TABLE court_calendar_proposals;
DROP TABLE court_calendar_jobs;
