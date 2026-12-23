-- +goose Up
-- PASU-08 objective-driven assistant plans and bounded specialist stage runs.
-- Stage rows reference versioned runtime records only; file bytes and provider
-- material never land here. One run per plan keeps duplicate effects impossible.
CREATE TABLE pasu_assistant_plans (
  id TEXT PRIMARY KEY,
  matter_id TEXT REFERENCES matters (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
  title TEXT NOT NULL CHECK (length(trim(title)) > 0),
  objective TEXT NOT NULL CHECK (length(trim(objective)) > 0),
  state TEXT NOT NULL DEFAULT 'proposed' CHECK (state IN ('proposed', 'accepted', 'rejected')),
  decided_by TEXT REFERENCES users (id),
  decided_at BIGINT,
  CHECK ((decided_by IS NULL) = (decided_at IS NULL))
);
CREATE INDEX pasu_assistant_plans_creator ON pasu_assistant_plans (created_by, id);
CREATE INDEX pasu_assistant_plans_matter ON pasu_assistant_plans (matter_id, id);

CREATE TABLE pasu_assistant_plan_stages (
  id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL REFERENCES pasu_assistant_plans (id),
  position INT NOT NULL CHECK (position > 0),
  kind TEXT NOT NULL CHECK (kind IN ('document_summary', 'scheduling_proposal', 'draft')),
  title TEXT NOT NULL CHECK (length(trim(title)) > 0),
  instructions TEXT NOT NULL DEFAULT '',
  output_name TEXT NOT NULL CHECK (length(trim(output_name)) > 0),
  input_file_id TEXT,
  input_version_id TEXT,
  review_required INTEGER NOT NULL DEFAULT 0 CHECK (review_required IN (0, 1)),
  requires_assignment INTEGER NOT NULL DEFAULT 1 CHECK (requires_assignment IN (0, 1)),
  task_id TEXT REFERENCES pasu_tasks (id),
  UNIQUE (plan_id, position),
  CHECK ((input_file_id IS NULL) = (input_version_id IS NULL))
);
CREATE INDEX pasu_assistant_stages_plan ON pasu_assistant_plan_stages (plan_id, position);

CREATE TABLE pasu_assistant_stage_deps (
  stage_id TEXT NOT NULL REFERENCES pasu_assistant_plan_stages (id),
  depends_on TEXT NOT NULL REFERENCES pasu_assistant_plan_stages (id),
  PRIMARY KEY (stage_id, depends_on),
  CHECK (stage_id <> depends_on)
);

CREATE TABLE pasu_assistant_runs (
  id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL UNIQUE REFERENCES pasu_assistant_plans (id),
  started_by TEXT NOT NULL REFERENCES users (id),
  started_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
  state TEXT NOT NULL DEFAULT 'in_progress' CHECK (state IN ('in_progress', 'paused', 'completed', 'cancelled')),
  finished_at BIGINT,
  pause_reason TEXT NOT NULL DEFAULT '',
  CHECK ((state = 'completed') = (finished_at IS NOT NULL))
);

-- Current state of one stage inside the plan's single run. The lease fences a
-- stale worker: only an expired lease or a non-running state accepts a new attempt.
CREATE TABLE pasu_assistant_stage_states (
  stage_id TEXT PRIMARY KEY REFERENCES pasu_assistant_plan_stages (id),
  run_id TEXT NOT NULL REFERENCES pasu_assistant_runs (id),
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'review', 'completed', 'failed')),
  attempt INT NOT NULL DEFAULT 0 CHECK (attempt >= 0),
  lease_owner TEXT REFERENCES users (id),
  lease_revision BIGINT NOT NULL DEFAULT 0 CHECK (lease_revision >= 0),
  last_actor TEXT REFERENCES users (id),
  artifact_file_id TEXT,
  artifact_version_id TEXT,
  checkpoint_id TEXT,
  updated_at BIGINT NOT NULL,
  CHECK ((artifact_file_id IS NULL) = (artifact_version_id IS NULL))
);

-- One immutable checkpoint per stage attempt: orientation for the next worker,
-- the sanitized attempt outcome and the deterministic check results.
CREATE TABLE pasu_assistant_checkpoints (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES pasu_assistant_runs (id),
  stage_id TEXT NOT NULL REFERENCES pasu_assistant_plan_stages (id),
  attempt INT NOT NULL CHECK (attempt > 0),
  actor TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  finished_at BIGINT,
  outcome TEXT NOT NULL DEFAULT 'started' CHECK (outcome IN ('started', 'succeeded', 'review', 'failed')),
  connection_id TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  checks TEXT NOT NULL DEFAULT '',
  artifact_file_id TEXT,
  artifact_version_id TEXT,
  UNIQUE (stage_id, attempt),
  CHECK ((artifact_file_id IS NULL) = (artifact_version_id IS NULL))
);
CREATE INDEX pasu_assistant_checkpoints_run ON pasu_assistant_checkpoints (run_id, stage_id, attempt);

-- +goose Down
-- Empty schema rollback is safe during a failed install. A running firm must
-- preserve existing plan data and use the separately verified snapshot procedure.
LOCK TABLE pasu_assistant_checkpoints, pasu_assistant_stage_states, pasu_assistant_runs,
  pasu_assistant_stage_deps, pasu_assistant_plan_stages, pasu_assistant_plans IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pasu_assistant_checkpoints) OR EXISTS (SELECT 1 FROM pasu_assistant_stage_states)
    OR EXISTS (SELECT 1 FROM pasu_assistant_runs) OR EXISTS (SELECT 1 FROM pasu_assistant_stage_deps)
    OR EXISTS (SELECT 1 FROM pasu_assistant_plan_stages) OR EXISTS (SELECT 1 FROM pasu_assistant_plans) THEN
    RAISE EXCEPTION 'cannot roll back Pasu assistant plans with existing records';
  END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE pasu_assistant_checkpoints;
DROP TABLE pasu_assistant_stage_states;
DROP TABLE pasu_assistant_runs;
DROP TABLE pasu_assistant_stage_deps;
DROP TABLE pasu_assistant_plan_stages;
DROP TABLE pasu_assistant_plans;
