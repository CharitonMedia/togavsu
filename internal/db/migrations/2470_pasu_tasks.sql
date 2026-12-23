-- +goose Up
CREATE TABLE pasu_tasks (
  id TEXT PRIMARY KEY,
  matter_id TEXT REFERENCES matters (id),
  assignee_id TEXT REFERENCES users (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
  title TEXT NOT NULL CHECK (length(trim(title)) > 0),
  description TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'waived')),
  lane TEXT NOT NULL DEFAULT 'todo',
  priority TEXT NOT NULL DEFAULT 'normal' CHECK (priority IN ('low', 'normal', 'high', 'urgent')),
  due_on DATE,
  source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'stage')),
  -- Detached immutable references do not block a purge in native file storage.
  artifact_file_id TEXT,
  artifact_version_id TEXT,
  run_id TEXT,
  stage_id TEXT,
  checkpoint_id TEXT,
  CHECK ((artifact_file_id IS NULL) = (artifact_version_id IS NULL)),
  CHECK ((run_id IS NULL) = (stage_id IS NULL) AND (run_id IS NULL) = (checkpoint_id IS NULL)),
  CHECK ((source = 'stage') = (run_id IS NOT NULL))
);
CREATE INDEX pasu_tasks_assignee ON pasu_tasks (assignee_id, id);
CREATE INDEX pasu_tasks_matter ON pasu_tasks (matter_id, id);

CREATE TABLE pasu_task_comments (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES pasu_tasks (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  body TEXT NOT NULL CHECK (length(trim(body)) > 0)
);
CREATE INDEX pasu_task_comments_task ON pasu_task_comments (task_id, id);

CREATE TABLE pasu_inbox (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES pasu_tasks (id),
  sender_id TEXT NOT NULL REFERENCES users (id),
  recipient_id TEXT NOT NULL REFERENCES users (id),
  request_key TEXT NOT NULL,
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  accepted_at BIGINT,
  accepted_task_version BIGINT CHECK (accepted_task_version > 0),
  UNIQUE (sender_id, request_key),
  CHECK ((accepted_at IS NULL) = (accepted_task_version IS NULL))
);
CREATE INDEX pasu_inbox_recipient ON pasu_inbox (recipient_id, id);

-- +goose Down
-- Empty schema rollback is safe during a failed install. A running firm must
-- preserve existing task data and use the separately verified snapshot procedure.
LOCK TABLE pasu_tasks, pasu_task_comments, pasu_inbox IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pasu_tasks) OR EXISTS (SELECT 1 FROM pasu_task_comments) OR EXISTS (SELECT 1 FROM pasu_inbox) THEN
    RAISE EXCEPTION 'cannot roll back Pasu tasks with existing records';
  END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE pasu_inbox;
DROP TABLE pasu_task_comments;
DROP TABLE pasu_tasks;
