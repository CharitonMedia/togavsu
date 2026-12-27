package pasuassist

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// runs.go holds the run side of the assistant: one run per accepted plan, a
// fresh worker's orientation, one fenced specialist attempt per execute call
// and the review gate. Every attempt effect is one immutable checkpoint and
// one versioned artifact; nothing here files, messages or effects.

const runColumns = `id,plan_id,started_by,started_at,updated_at,version,state,finished_at,pause_reason`

func scanRun(row audit.RowScanner) (RunView, error) {
	var r RunView
	var started, updated int64
	var finished sql.NullInt64
	err := row.Scan(&r.ID, &r.PlanID, &r.StartedBy, &started, &updated, &r.Version, &r.State, &finished, &r.PauseReason)
	if err != nil {
		return RunView{}, err
	}
	r.StartedAt, r.UpdatedAt = formatTime(started), formatTime(updated)
	if finished.Valid {
		r.FinishedAt = formatTime(finished.Int64)
	}
	return r, nil
}

// stageState is the fencing row of one stage inside its run's single attempt
// sequence. Lease freshness is judged from the stage row's updated_at, which
// records when the active lease was acquired.
type stageState struct {
	RunID         domain.ID
	State         string
	Attempt       int
	LeaseRevision int
	ArtifactID    *domain.ID
	UpdatedAt     int64
}

const stageStateColumns = `run_id,state,attempt,lease_revision,artifact_file_id,updated_at`

func scanStageState(row audit.RowScanner) (stageState, error) {
	var ss stageState
	err := row.Scan(&ss.RunID, &ss.State, &ss.Attempt, &ss.LeaseRevision, &ss.ArtifactID, &ss.UpdatedAt)
	return ss, err
}

// StageLeaseFreshMicros reports whether a stage lease updated at updatedAt is
// still owned at now. Resume, retry, and page recovery share this predicate.
func StageLeaseFreshMicros(updatedAt, now int64) bool {
	return now-updatedAt <= int64(domain.PasuAssistantStageLease/time.Microsecond)
}

// StageLeaseFresh is StageLeaseFreshMicros for API timestamps.
func StageLeaseFresh(updatedAt, now time.Time) bool {
	return StageLeaseFreshMicros(updatedAt.UnixMicro(), now.UnixMicro())
}

func (s *Service) stageLeaseFresh(ss stageState) bool {
	return StageLeaseFreshMicros(ss.UpdatedAt, s.Now().UnixMicro())
}

const checkpointColumns = `id,stage_id,attempt,actor,created_at,finished_at,outcome,connection_id,model,detail,checks,artifact_file_id,artifact_version_id`

func decodeChecks(raw string) []CheckResult {
	var out []CheckResult
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			out = nil
		}
	}
	if out == nil {
		out = []CheckResult{}
	}
	return out
}

func scanCheckpoint(row audit.RowScanner) (Checkpoint, error) {
	var cp Checkpoint
	var created int64
	var finished sql.NullInt64
	var checks string
	var fileID, versionID *domain.ID
	err := row.Scan(&cp.ID, &cp.StageID, &cp.Attempt, &cp.Actor, &created, &finished, &cp.Outcome,
		&cp.ConnectionID, &cp.Model, &cp.Detail, &checks, &fileID, &versionID)
	if err != nil {
		return Checkpoint{}, err
	}
	cp.CreatedAt = formatTime(created)
	if finished.Valid {
		cp.FinishedAt = formatTime(finished.Int64)
	}
	cp.Checks = decodeChecks(checks)
	if fileID != nil && versionID != nil {
		cp.Artifact = &Artifact{FileID: *fileID, VersionID: *versionID}
	}
	return cp, nil
}

// stageRunQuery projects one stage's current run state with its latest
// checkpoint, which stage_state.checkpoint_id pins.
const stageRunQuery = `SELECT ss.stage_id,s.position,s.kind,s.title,ss.state,ss.attempt,ss.last_actor,
	ss.artifact_file_id,ss.artifact_version_id,ss.updated_at,
	c.id,c.actor,c.created_at,c.finished_at,c.outcome,c.connection_id,c.model,c.detail,c.checks,
	c.artifact_file_id,c.artifact_version_id
	FROM pasu_assistant_stage_states ss
	JOIN pasu_assistant_plan_stages s ON s.id=ss.stage_id
	LEFT JOIN pasu_assistant_checkpoints c ON c.id=ss.checkpoint_id`

func scanStageRun(row audit.RowScanner) (StageRun, error) {
	var sr StageRun
	var artFile, artVer *domain.ID
	var updated int64
	var cpID, cpActor *domain.ID
	var cpCreated, cpFinished sql.NullInt64
	var outcome, checks sql.NullString
	var cpConn, cpModel, cpDetail sql.NullString
	var cpFile, cpVer *domain.ID
	err := row.Scan(&sr.StageID, &sr.Position, &sr.Kind, &sr.Title, &sr.State, &sr.Attempt, &sr.LastActor,
		&artFile, &artVer, &updated,
		&cpID, &cpActor, &cpCreated, &cpFinished, &outcome, &cpConn, &cpModel, &cpDetail, &checks, &cpFile, &cpVer)
	if err != nil {
		return StageRun{}, err
	}
	if artFile != nil && artVer != nil {
		sr.Artifact = &Artifact{FileID: *artFile, VersionID: *artVer}
	}
	sr.UpdatedAt = formatTime(updated)
	if cpID != nil {
		cp := Checkpoint{ID: *cpID, StageID: sr.StageID, Attempt: sr.Attempt, Outcome: outcome.String,
			ConnectionID: cpConn.String, Model: cpModel.String, Detail: cpDetail.String, Checks: decodeChecks(checks.String)}
		if cpActor != nil {
			cp.Actor = *cpActor
		}
		if cpCreated.Valid {
			cp.CreatedAt = formatTime(cpCreated.Int64)
		}
		if cpFinished.Valid {
			cp.FinishedAt = formatTime(cpFinished.Int64)
		}
		if cpFile != nil && cpVer != nil {
			cp.Artifact = &Artifact{FileID: *cpFile, VersionID: *cpVer}
		}
		sr.Checkpoint = &cp
	}
	return sr, nil
}

func (s *Service) stageRunsOf(ctx context.Context, runID domain.ID) ([]StageRun, error) {
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanStageRun, stageRunQuery+` WHERE ss.run_id=$1 ORDER BY s.position`, runID)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []StageRun{}
	}
	return rows, nil
}

func (s *Service) projectStageRun(ctx context.Context, stageID domain.ID) (StageRun, error) {
	return scanStageRun(s.q(ctx).QueryRowContext(ctx, stageRunQuery+` WHERE ss.stage_id=$1`, stageID))
}

// stageOf reads one stage with its plan id and dependency positions.
func (s *Service) stageOf(ctx context.Context, stageID domain.ID) (PlanStage, domain.ID, error) {
	var st PlanStage
	var planID domain.ID
	var review, requires int
	err := s.q(ctx).QueryRowContext(ctx, `SELECT `+stageColumns+` FROM pasu_assistant_plan_stages WHERE id=$1`, stageID).
		Scan(&st.ID, &planID, &st.Position, &st.Kind, &st.Title, &st.Instructions, &st.OutputName,
			&st.InputFileID, &st.InputVersionID, &review, &requires, &st.TaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanStage{}, "", domain.NotFound("stage")
	}
	if err != nil {
		return PlanStage{}, "", err
	}
	st.ReviewRequired, st.RequiresAssignment = review == domain.PasuTaskInitialVersion, requires == domain.PasuTaskInitialVersion
	st.DependsOn = []int{}
	positions, err := audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (int, error) {
		var n int
		err := r.Scan(&n)
		return n, err
	}, `SELECT s.position FROM pasu_assistant_stage_deps d
		JOIN pasu_assistant_plan_stages s ON s.id=d.depends_on WHERE d.stage_id=$1 ORDER BY s.position`, stageID)
	if err != nil {
		return PlanStage{}, "", err
	}
	if positions != nil {
		st.DependsOn = positions
	}
	return st, planID, nil
}

// runForPlan projects the plan's single run, or nil while none started.
func (s *Service) runForPlan(ctx context.Context, planID domain.ID) (*RunView, error) {
	r, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE plan_id=$1`, planID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stages, err := s.stageRunsOf(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	r.Stages = stages
	return &r, nil
}

// pasuErr maps an inference hook error onto the shared Pasu inference shape.
func pasuErr(err error) error {
	var apiErr *domain.APIError
	if errors.As(err, &apiErr) {
		return err
	}
	switch {
	case errors.Is(err, inference.ErrDenied):
		return domain.Forbidden("this inference connection or route is not available")
	case errors.Is(err, inference.ErrStale):
		return domain.Conflict("inference settings changed; reload before retrying")
	case errors.Is(err, inference.ErrConfig):
		return domain.Invalid("connections", "invalid inference settings; check the approved route")
	default:
		return domain.Conflict("the inference provider did not return a usable answer")
	}
}

func textMediaType(raw string) (string, bool) {
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return "", false
	}
	if strings.HasPrefix(mt, "text/") || mt == "application/json" || mt == "application/xml" {
		return mt, true
	}
	return "", false
}

func (s *Service) requireBots(ctx context.Context) error {
	if s.RequireBots != nil {
		return s.RequireBots(ctx)
	}
	return nil
}

// RevalidateDispatch rechecks the bots switch, caller scopes, matter access,
// and pinned input placement/quarantine at the final provider dispatch boundary.
func (s *Service) RevalidateDispatch(ctx context.Context, p domain.Principal, matterID, fileID, versionID *domain.ID) error {
	if err := s.requireBots(ctx); err != nil {
		return err
	}
	if err := authorize(p, planWrite); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, fileWrite) {
		return domain.Forbidden("missing Pasu assistant scope: " + fileWrite)
	}
	if err := s.allowMatter(ctx, p, matterID); err != nil {
		return err
	}
	if fileID != nil {
		if err := s.checkPin(ctx, p, matterID, fileID, versionID); err != nil {
			return err
		}
	}
	return nil
}

// StartRun opens the plan's single run. One run per plan keeps duplicate
// effects impossible; the plan row lock serializes competing starts.
func (s *Service) StartRun(ctx context.Context, p domain.Principal, rawPlan domain.ID) (RunView, error) {
	if err := authorize(p, planWrite); err != nil {
		return RunView{}, err
	}
	if err := s.requireBots(ctx); err != nil {
		return RunView{}, err
	}
	id, err := idFor("plan_id", rawPlan)
	if err != nil {
		return RunView{}, domain.NotFound("plan")
	}
	var out RunView
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		if err := s.requireBots(ctx); err != nil {
			return err
		}
		plan, err := s.plan(ctx, id, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
			return err
		}
		if plan.State != "accepted" {
			return domain.Conflict("only an accepted plan can start a run")
		}
		var existing domain.ID
		err = s.q(ctx).QueryRowContext(ctx, `SELECT id FROM pasu_assistant_runs WHERE plan_id=$1`, id).Scan(&existing)
		if err == nil {
			return domain.Conflict("this plan already has a run")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		runID, err := domain.NewID()
		if err != nil {
			return err
		}
		now := s.Now().UnixMicro()
		out, err = scanRun(s.q(ctx).QueryRowContext(ctx, `INSERT INTO pasu_assistant_runs
			(id,plan_id,started_by,started_at,updated_at) VALUES ($1,$2,$3,$4,$4) RETURNING `+runColumns,
			runID, id, p.UserID, now))
		if err != nil {
			return err
		}
		stages, err := s.stagesOf(ctx, id)
		if err != nil {
			return err
		}
		for _, st := range stages {
			if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO pasu_assistant_stage_states (stage_id,run_id,state,updated_at)
				VALUES ($1,$2,'pending',$3)`, st.ID, runID, now); err != nil {
				return err
			}
		}
		return s.record(ctx, p, "pasu_assistant_run", runID, "created", "", "true")
	})
	if err != nil {
		return RunView{}, err
	}
	stages, err := s.stageRunsOf(ctx, out.ID)
	if err != nil {
		return RunView{}, err
	}
	out.Stages = stages
	return out, nil
}

// RecoverInterrupted settles assistant stages a previous process left running
// and reopens a completed run that still has a stage awaiting review or any
// other non-terminal stage. The unfinished started checkpoint stays in place
// so resume can continue that attempt; stages that never reached a checkpoint
// stay pending for retry.
func (s *Service) RecoverInterrupted(ctx context.Context) error {
	rows, err := audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		err := r.Scan(&id)
		return id, err
	}, `SELECT stage_id FROM pasu_assistant_stage_states WHERE state='running'`)
	if err != nil {
		return err
	}
	now := s.Now().UnixMicro()
	for _, stageID := range rows {
		if err := audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
			ss, err := scanStageState(s.q(ctx).QueryRowContext(ctx, `SELECT `+stageStateColumns+` FROM pasu_assistant_stage_states WHERE stage_id=$1 FOR UPDATE`, stageID))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if ss.State != "running" {
				return nil
			}
			if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
				SET state='failed',lease_owner=NULL,updated_at=$1 WHERE stage_id=$2 AND state='running'`, now, stageID); err != nil {
				return err
			}
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
				SET state='paused',pause_reason='interrupted',finished_at=NULL,updated_at=$1,version=version+1
				WHERE id=$2 AND state IN ('in_progress','completed')`, now, ss.RunID)
			return err
		}); err != nil {
			return err
		}
	}
	openRuns, err := audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		err := r.Scan(&id)
		return id, err
	}, `SELECT DISTINCT r.id FROM pasu_assistant_runs r
		JOIN pasu_assistant_stage_states s ON s.run_id=r.id
		WHERE r.state='completed' AND s.state <> 'completed'`)
	if err != nil {
		return err
	}
	now = s.Now().UnixMicro()
	for _, runID := range openRuns {
		if err := audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
			run, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE id=$1 FOR UPDATE`, runID))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if run.State != "completed" {
				return nil
			}
			var open bool
			if err := s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pasu_assistant_stage_states WHERE run_id=$1 AND state <> 'completed')`, runID).Scan(&open); err != nil {
				return err
			}
			if !open {
				return nil
			}
			_, err = s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
				SET state='in_progress',finished_at=NULL,pause_reason='',updated_at=$1,version=version+1
				WHERE id=$2 AND state='completed'`, now, runID)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// GetRun reads one run's stage progress. Run access follows its plan's matter.
func (s *Service) GetRun(ctx context.Context, p domain.Principal, rawRun domain.ID) (RunView, error) {
	if err := authorize(p, planRead); err != nil {
		return RunView{}, err
	}
	id, err := idFor("run_id", rawRun)
	if err != nil {
		return RunView{}, domain.NotFound("run")
	}
	r, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return RunView{}, domain.NotFound("run")
	}
	if err != nil {
		return RunView{}, err
	}
	plan, err := s.plan(ctx, r.PlanID, false)
	if err != nil {
		return RunView{}, err
	}
	if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
		return RunView{}, err
	}
	stages, err := s.stageRunsOf(ctx, r.ID)
	if err != nil {
		return RunView{}, err
	}
	r.Stages = stages
	return r, nil
}

// Orientation is what a fresh authorized worker reads before its first
// attempt: the stage contract, dependency states, the attempt history and the
// approved model routes for this plan's data class.
func (s *Service) Orientation(ctx context.Context, p domain.Principal, rawStage domain.ID) (Orientation, error) {
	if err := authorize(p, planRead); err != nil {
		return Orientation{}, err
	}
	stageID, err := idFor("stage_id", rawStage)
	if err != nil {
		return Orientation{}, domain.NotFound("stage")
	}
	st, planID, err := s.stageOf(ctx, stageID)
	if err != nil {
		return Orientation{}, err
	}
	plan, err := s.plan(ctx, planID, false)
	if err != nil {
		return Orientation{}, err
	}
	if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
		return Orientation{}, err
	}
	run, err := s.runForPlan(ctx, planID)
	if err != nil {
		return Orientation{}, err
	}
	if run == nil {
		return Orientation{}, domain.NotFound("run")
	}
	checkpoints, err := audit.QueryRows(ctx, s.q(ctx), scanCheckpoint,
		`SELECT `+checkpointColumns+` FROM pasu_assistant_checkpoints WHERE stage_id=$1 ORDER BY attempt`, stageID)
	if err != nil {
		return Orientation{}, err
	}
	if checkpoints == nil {
		checkpoints = []Checkpoint{}
	}
	depends := []StageRun{}
	for _, sr := range run.Stages {
		if slices.Contains(st.DependsOn, sr.Position) {
			depends = append(depends, sr)
		}
	}
	models, err := s.ApprovedModels(ctx, p, dataClass(plan.MatterID))
	if err != nil {
		return Orientation{}, pasuErr(err)
	}
	if models == nil {
		models = []ModelOption{}
	}
	return Orientation{
		PlanID: plan.ID, MatterID: plan.MatterID, Objective: plan.Objective,
		DataClass: string(dataClass(plan.MatterID)), Stage: st,
		DependsOn: depends, Checkpoints: checkpoints, Models: models,
	}, nil
}

// VerifyStage is the read-only scope check pasutasks applies before a stage
// reference is attached or returned: the runtime records must exist, belong
// together, and sit in the same matter as the task.
func (s *Service) VerifyStage(ctx context.Context, p domain.Principal, matter *domain.ID, ref pasutasks.Stage) error {
	if err := authorize(p, planRead); err != nil {
		return err
	}
	var planID domain.ID
	err := s.q(ctx).QueryRowContext(ctx, `SELECT plan_id FROM pasu_assistant_plan_stages WHERE id=$1`, ref.StageID).Scan(&planID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("stage")
	}
	if err != nil {
		return err
	}
	plan, err := s.plan(ctx, planID, false)
	if err != nil {
		return err
	}
	if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
		return err
	}
	if !sameID(plan.MatterID, matter) {
		return domain.NotFound("stage")
	}
	var linked int
	err = s.q(ctx).QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM pasu_assistant_runs WHERE id=$1 AND plan_id=$2)
		+ (SELECT count(*) FROM pasu_assistant_checkpoints WHERE id=$3 AND stage_id=$4 AND run_id=$1)`,
		ref.RunID, planID, ref.CheckpointID, ref.StageID).Scan(&linked)
	if err != nil {
		return err
	}
	if linked != domain.PasuAssistantStageLinkCount {
		return domain.NotFound("stage")
	}
	return nil
}

// CanReplayRun authorizes a stored write receipt's replay against the run's
// plan's current access using the original write operation's scope.
func (s *Service) CanReplayRun(ctx context.Context, p domain.Principal, raw domain.ID) error {
	if err := authorize(p, planWrite); err != nil {
		return err
	}
	id, err := idFor("run_id", raw)
	if err != nil {
		return domain.NotFound("run")
	}
	var planID domain.ID
	err = s.q(ctx).QueryRowContext(ctx, `SELECT plan_id FROM pasu_assistant_runs WHERE id=$1`, id).Scan(&planID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("run")
	}
	if err != nil {
		return err
	}
	plan, err := s.plan(ctx, planID, false)
	if err != nil {
		return err
	}
	return s.allowMatter(ctx, p, plan.MatterID)
}

// finishCheckpoint finalizes one attempt's checkpoint with its sanitized
// outcome, check results and artifact reference. It never stores prompt text,
// provider material or secrets.
func (s *Service) finishCheckpoint(ctx context.Context, q audit.Querier, stageID domain.ID, attempt int, in ExecuteInput, outcome, detail string, checks []CheckResult, artifact *Artifact, now int64) error {
	raw, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	var fileID, versionID *domain.ID
	if artifact != nil {
		fileID, versionID = &artifact.FileID, &artifact.VersionID
	}
	_, err = q.ExecContext(ctx, `UPDATE pasu_assistant_checkpoints SET outcome=$1,connection_id=$2,model=$3,detail=$4,checks=$5,
		artifact_file_id=$6,artifact_version_id=$7,finished_at=$8 WHERE stage_id=$9 AND attempt=$10`,
		outcome, in.ConnectionID, in.Model, detail, string(raw), fileID, versionID, now, stageID, attempt)
	return err
}

// writeArtifact writes the attempt's answer as one versioned artifact file.
// The first attempt creates the file; every retry appends a version, so
// originals are never overwritten.
func (s *Service) writeArtifact(ctx context.Context, p domain.Principal, plan Plan, st PlanStage, existing *domain.ID, answer string) (Artifact, error) {
	if existing != nil {
		v, err := s.Files.SaveVersion(ctx, p, *existing, strings.NewReader(answer), int64(len(answer)), files.SaveOptions{
			How: "editor_run", MediaType: "text/markdown", Note: "Pasu assistant stage output",
			CheckLocked: func(fv files.FileView) error {
				if fv.TrashedAt != nil || fv.SharedWithClient {
					return domain.Conflict("the existing stage artifact can no longer receive unreviewed output")
				}
				if plan.MatterID != nil {
					if fv.Library || fv.MatterID == nil || *fv.MatterID != *plan.MatterID {
						return domain.Forbidden("the existing stage artifact is outside this plan's matter")
					}
				} else if fv.MatterID != nil {
					return domain.Forbidden("the existing stage artifact is outside this plan's office scope")
				}
				return nil
			},
		})
		if err != nil {
			return Artifact{}, err
		}
		return Artifact{FileID: *existing, VersionID: v.ID}, nil
	}
	name := st.OutputName
	if plan.MatterID != nil {
		unique, err := s.Files.UniqueName(ctx, *plan.MatterID, st.OutputName)
		if err != nil {
			return Artifact{}, err
		}
		name = unique
	}
	nf := files.NewFile{Name: name, MediaType: "text/markdown", Source: "editor", How: "editor_run", Note: "Pasu assistant stage output"}
	if plan.MatterID != nil {
		nf.MatterID = *plan.MatterID
	}
	f, err := s.Files.Create(ctx, p, nf, strings.NewReader(answer), int64(len(answer)))
	if err != nil {
		return Artifact{}, err
	}
	if f.CurrentVersionID == nil {
		return Artifact{}, errors.New("pasu assistant: artifact file has no version")
	}
	return Artifact{FileID: f.ID, VersionID: *f.CurrentVersionID}, nil
}

// completeTask links the artifact and the runtime stage into the stage's
// canonical Kanban task, and completes that task when no review remains.
func (s *Service) completeTask(ctx context.Context, p domain.Principal, runID, stageID, cpID, taskID domain.ID, artifact Artifact, done bool) error {
	t, err := s.Tasks.Get(ctx, p, taskID)
	if err != nil {
		return err
	}
	linked, err := s.Tasks.LinkArtifact(ctx, p, taskID, t.Version, &pasutasks.Artifact{FileID: artifact.FileID, VersionID: artifact.VersionID})
	if err != nil {
		return err
	}
	linked, err = s.Tasks.LinkStage(ctx, p, taskID, linked.Version, pasutasks.Stage{RunID: runID, StageID: stageID, CheckpointID: cpID})
	if err != nil {
		return err
	}
	if done && linked.State != "done" {
		state := "done"
		if _, err := s.Tasks.Update(ctx, p, taskID, pasutasks.Edit{Version: linked.Version, State: &state}); err != nil {
			return err
		}
	}
	return nil
}

// closeOrResumeRun completes the plan's run when every stage reached a
// terminal state, or resumes it after a pause. It never reopens a completed
// run without a new attempt.
func (s *Service) closeOrResumeRun(ctx context.Context, p domain.Principal, runID domain.ID, current string) error {
	var hasOpen, hasFailed bool
	err := s.q(ctx).QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM pasu_assistant_stage_states WHERE run_id=$1 AND state <> 'completed'),
		EXISTS(SELECT 1 FROM pasu_assistant_stage_states WHERE run_id=$1 AND state='failed')`, runID).Scan(&hasOpen, &hasFailed)
	if err != nil {
		return err
	}
	now := s.Now().UnixMicro()
	if !hasOpen {
		if current == "completed" {
			return nil
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
			SET state='completed',finished_at=$1,pause_reason='',updated_at=$2,version=version+1 WHERE id=$3`, now, now, runID); err != nil {
			return err
		}
		return s.record(ctx, p, "pasu_assistant_run", runID, "state", current, "completed")
	}
	if current == "paused" && hasFailed {
		return nil
	}
	if current == "in_progress" {
		return nil
	}
	if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
		SET state='in_progress',finished_at=NULL,pause_reason='',updated_at=$1,version=version+1 WHERE id=$2`, now, runID); err != nil {
		return err
	}
	return s.record(ctx, p, "pasu_assistant_run", runID, "state", current, "in_progress")
}

// ResumeStage continues an interrupted attempt from its unfinished checkpoint.
// It never starts a new attempt and never offers recovery when no checkpoint
// exists.
func (s *Service) ResumeStage(ctx context.Context, p domain.Principal, rawStage domain.ID, in ExecuteInput) (StageRun, error) {
	return s.runStage(ctx, p, rawStage, in, true)
}

// ExecuteStage performs exactly one fenced specialist attempt of one stage.
// The attempt state, the checkpoint and the lease are committed before the
// single approved model call; every outcome finalizes the same attempt.
func (s *Service) ExecuteStage(ctx context.Context, p domain.Principal, rawStage domain.ID, in ExecuteInput) (StageRun, error) {
	return s.runStage(ctx, p, rawStage, in, false)
}

func (s *Service) runStage(ctx context.Context, p domain.Principal, rawStage domain.ID, in ExecuteInput, resume bool) (StageRun, error) {
	if err := authorize(p, planWrite); err != nil {
		return StageRun{}, err
	}
	// Every successful attempt writes one artifact file.
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, fileWrite) {
		return StageRun{}, domain.Forbidden("missing Pasu assistant scope: " + fileWrite)
	}
	stageID, err := idFor("stage_id", rawStage)
	if err != nil {
		return StageRun{}, domain.NotFound("stage")
	}
	st, planID, err := s.stageOf(ctx, stageID)
	if err != nil {
		return StageRun{}, err
	}
	plan, err := s.plan(ctx, planID, false)
	if err != nil {
		return StageRun{}, err
	}
	if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
		return StageRun{}, err
	}
	if st.TaskID != nil {
		// The final transaction links the canonical task; its verifier reads
		// the plan through the same scope.
		if err := authorize(p, planWrite, planRead); err != nil {
			return StageRun{}, err
		}
	}
	if st.InputFileID != nil && p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, fileRead) {
		return StageRun{}, domain.Forbidden("missing Pasu assistant scope: " + fileRead)
	}
	// Tx A: fence the attempt. No provider call ever runs under a lock.
	var (
		attempt  int
		leaseRev int
		cpID     domain.ID
	)
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		run, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE plan_id=$1 FOR UPDATE`, planID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		if run.State != "in_progress" && run.State != "paused" && !(resume && run.State == "completed") {
			return domain.Conflict("this run is " + run.State)
		}
		ss, err := scanStageState(s.q(ctx).QueryRowContext(ctx, `SELECT `+stageStateColumns+` FROM pasu_assistant_stage_states WHERE stage_id=$1 FOR UPDATE`, stageID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		attempt = ss.Attempt
		leaseRev = ss.LeaseRevision
		var checkpointCount int
		if err := s.q(ctx).QueryRowContext(ctx, `SELECT count(*) FROM pasu_assistant_checkpoints WHERE stage_id=$1`, stageID).Scan(&checkpointCount); err != nil {
			return err
		}
		var noCheckpoints int
		if resume {
			if checkpointCount == noCheckpoints {
				return domain.Conflict("resume needs a real checkpoint; retry the stage instead")
			}
			var outcome string
			if err := s.q(ctx).QueryRowContext(ctx, `SELECT outcome FROM pasu_assistant_checkpoints WHERE stage_id=$1 AND attempt=$2`, stageID, ss.Attempt).Scan(&outcome); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return domain.Conflict("resume needs a real checkpoint; retry the stage instead")
				}
				return err
			}
			if outcome != "started" {
				return domain.Conflict("this checkpoint is already finished; retry the stage instead")
			}
			if ss.State == "running" {
				if s.stageLeaseFresh(ss) {
					return domain.Conflict("this stage is already running")
				}
			} else if ss.State != "failed" {
				return domain.Conflict("this stage is " + ss.State)
			}
		} else {
			if checkpointCount > noCheckpoints {
				var outcome string
				err := s.q(ctx).QueryRowContext(ctx, `SELECT outcome FROM pasu_assistant_checkpoints WHERE stage_id=$1 AND attempt=$2`, stageID, ss.Attempt).Scan(&outcome)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err == nil && outcome == "started" {
					return domain.Conflict("this stage has an unfinished checkpoint; resume it instead")
				}
			}
			if ss.State == "running" {
				if s.stageLeaseFresh(ss) {
					return domain.Conflict("this stage is already running")
				}
			} else if ss.State != "pending" && ss.State != "failed" {
				return domain.Conflict("this stage is " + ss.State)
			}
		}
		var deps []domain.ID
		deps, err = audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
			var id domain.ID
			err := r.Scan(&id)
			return id, err
		}, `SELECT depends_on FROM pasu_assistant_stage_deps WHERE stage_id=$1`, stageID)
		if err != nil {
			return err
		}
		for _, dep := range deps {
			var depState string
			err := s.q(ctx).QueryRowContext(ctx, `SELECT state FROM pasu_assistant_stage_states WHERE stage_id=$1`, dep).Scan(&depState)
			if err != nil {
				return domain.NotFound("run")
			}
			if depState != "completed" {
				return domain.Conflict("a dependency stage is not finished")
			}
		}
		now := s.Now().UnixMicro()
		if resume {
			leaseRev++
			expiredBefore := now - int64(domain.PasuAssistantStageLease/time.Microsecond)
			res, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
				SET state='running',lease_owner=$1,lease_revision=$4,last_actor=$1,updated_at=$2
				WHERE stage_id=$3 AND (state='failed' OR (state='running' AND updated_at<=$5))`,
				p.UserID, now, stageID, leaseRev, expiredBefore)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != int64(domain.PasuTaskInitialVersion) {
				return domain.Conflict("this stage is already running")
			}
			if err := s.q(ctx).QueryRowContext(ctx, `SELECT id FROM pasu_assistant_checkpoints WHERE stage_id=$1 AND attempt=$2`, stageID, attempt).Scan(&cpID); err != nil {
				return err
			}
			if run.State == "paused" || run.State == "completed" {
				if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
					SET state='in_progress',finished_at=NULL,pause_reason='',updated_at=$1,version=version+1 WHERE id=$2`, now, run.ID); err != nil {
					return err
				}
			}
			return s.record(ctx, p, "pasu_assistant_stage", stageID, "state", ss.State, "running")
		}
		attempt++
		leaseRev++
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
			SET state='running',attempt=$1,lease_owner=$2,lease_revision=$5,last_actor=$2,updated_at=$3 WHERE stage_id=$4`,
			attempt, p.UserID, now, stageID, leaseRev); err != nil {
			return err
		}
		cpID, err = domain.NewID()
		if err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO pasu_assistant_checkpoints
			(id,run_id,stage_id,attempt,actor,created_at,outcome) VALUES ($1,$2,$3,$4,$5,$6,'started')`,
			cpID, run.ID, stageID, attempt, p.UserID, now); err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states SET checkpoint_id=$1 WHERE stage_id=$2`, cpID, stageID); err != nil {
			return err
		}
		if run.State == "paused" {
			if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
				SET state='in_progress',finished_at=NULL,pause_reason='',updated_at=$1,version=version+1 WHERE id=$2`, now, run.ID); err != nil {
				return err
			}
		}
		return s.record(ctx, p, "pasu_assistant_stage", stageID, "state", ss.State, "running")
	})
	if err != nil {
		return StageRun{}, err
	}
	now := s.Now().UnixMicro()
	// fail closes one attempt as failed, fails the stage and pauses the run,
	// fenced against the active attempt and lease_revision so a superseded
	// worker cannot clobber a newer attempt.
	fail := func(checks []CheckResult, detail string) error {
		persistCtx, stopPersist := context.WithTimeout(context.WithoutCancel(ctx), domain.PasuInferenceAuditGrace)
		defer stopPersist()
		return audit.WithTx(persistCtx, s.Pool, func(ctx context.Context) error {
			if _, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE plan_id=$1 FOR UPDATE`, planID)); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return domain.NotFound("run")
				}
				return err
			}
			cur, err := scanStageState(s.q(ctx).QueryRowContext(ctx, `SELECT `+stageStateColumns+` FROM pasu_assistant_stage_states WHERE stage_id=$1 FOR UPDATE`, stageID))
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFound("run")
			}
			if err != nil {
				return err
			}
			if cur.State != "running" || cur.Attempt != attempt || cur.LeaseRevision != leaseRev {
				return domain.Conflict("this stage attempt is no longer active")
			}
			at := s.Now().UnixMicro()
			if err := s.finishCheckpoint(ctx, s.q(ctx), stageID, attempt, in, "failed", detail, checks, nil, at); err != nil {
				return err
			}
			res, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
				SET state='failed',last_actor=$1,lease_owner=NULL,updated_at=$2
				WHERE stage_id=$3 AND state='running' AND attempt=$4 AND lease_revision=$5`,
				p.UserID, at, stageID, attempt, leaseRev)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != int64(domain.PasuTaskInitialVersion) {
				return domain.Conflict("this stage attempt is no longer active")
			}
			if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
				SET state='paused',pause_reason=$1,updated_at=$2,version=version+1 WHERE plan_id=$3`, detail, at, planID); err != nil {
				return err
			}
			return s.record(ctx, p, "pasu_assistant_stage", stageID, "state", "running", "failed")
		})
	}
	failed := func(checks []CheckResult, detail string) StageRun {
		actor := p.UserID
		return StageRun{StageID: stageID, Position: st.Position, Kind: st.Kind, Title: st.Title,
			State: "failed", Attempt: attempt, LastActor: &actor, UpdatedAt: formatTime(now)}
	}
	// The approved-route check needs no attempt effect when it denies.
	models, err := s.ApprovedModels(ctx, p, dataClass(plan.MatterID))
	if err != nil {
		if ferr := fail([]CheckResult{{Name: "model_approved", Passed: false}}, "model_list_unavailable"); ferr != nil {
			return StageRun{}, ferr
		}
		return failed(nil, "model_list_unavailable"), pasuErr(err)
	}
	approved := false
	for _, m := range models {
		if m.ConnectionID == in.ConnectionID && m.ConnectionRevision == in.ConnectionRevision && m.Model == in.Model {
			approved = true
			break
		}
	}
	if !approved {
		if ferr := fail([]CheckResult{{Name: "model_approved", Passed: false}}, "model_not_approved"); ferr != nil {
			return StageRun{}, ferr
		}
		return failed(nil, "model_not_approved"), domain.Forbidden("this model is not an approved route for this plan")
	}
	// Resolve the pinned input: revalidate current matter placement and version
	// visibility before reading and before dispatching to the model.
	var input *InputDocument
	inputOK := st.InputFileID == nil
	if st.InputFileID != nil {
		if err := s.checkPin(ctx, p, plan.MatterID, st.InputFileID, st.InputVersionID); err != nil {
			if ferr := fail([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"); ferr != nil {
				return StageRun{}, ferr
			}
			return failed([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"), nil
		}
		dl, err := s.Files.OpenForProcessing(ctx, p, *st.InputFileID, *st.InputVersionID)
		if err != nil {
			if ferr := fail([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"); ferr != nil {
				return StageRun{}, ferr
			}
			return failed([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"), nil
		}
		text, readErr := func() (string, error) {
			defer dl.Close()
			if dl.Size > domain.PasuAssistantInputMaxBytes {
				return "", domain.Invalid("input_file_id", "the pinned input is too large")
			}
			raw, err := io.ReadAll(io.LimitReader(dl.Body, domain.PasuAssistantInputMaxBytes+1))
			if err != nil {
				return "", err
			}
			if int64(len(raw)) > domain.PasuAssistantInputMaxBytes {
				return "", domain.Invalid("input_file_id", "the pinned input is too large")
			}
			return string(raw), nil
		}()
		mt, textOK := textMediaType(dl.MediaType)
		if readErr != nil || !textOK {
			detail := "input_unreadable"
			if !textOK {
				detail = "input_not_text"
			}
			if ferr := fail([]CheckResult{{Name: "input_resolved", Passed: false}}, detail); ferr != nil {
				return StageRun{}, ferr
			}
			return failed([]CheckResult{{Name: "input_resolved", Passed: false}}, detail), nil
		}
		if err := s.checkPin(ctx, p, plan.MatterID, st.InputFileID, st.InputVersionID); err != nil {
			if ferr := fail([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"); ferr != nil {
				return StageRun{}, ferr
			}
			return failed([]CheckResult{{Name: "input_resolved", Passed: false}}, "input_unresolved"), nil
		}
		input = &InputDocument{Name: dl.Name, MediaType: mt, Text: text}
		inputOK = true
	}
	// The single approved model call. It never runs under a lock.
	answer, err := s.Dispatch(ctx, p, DispatchInput{
		ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model,
		Class: dataClass(plan.MatterID), MatterID: plan.MatterID, Objective: plan.Objective,
		StageKind: st.Kind, Title: st.Title, Instructions: st.Instructions, Input: input,
		InputFileID: st.InputFileID, InputVersionID: st.InputVersionID, Attempt: attempt,
	})
	if err != nil {
		checks := []CheckResult{{Name: "input_resolved", Passed: inputOK}, {Name: "output_present", Passed: false}}
		if ferr := fail(checks, "dispatch_failed"); ferr != nil {
			return StageRun{}, ferr
		}
		_ = pasuErr(err)
		persistCtx, stopPersist := context.WithTimeout(context.WithoutCancel(ctx), domain.PasuInferenceAuditGrace)
		defer stopPersist()
		return s.projectStageRun(persistCtx, stageID)
	}
	checks := []CheckResult{
		{Name: "input_resolved", Passed: inputOK},
		{Name: "output_present", Passed: strings.TrimSpace(answer) != ""},
		{Name: "output_size", Passed: utf8.RuneCountInString(answer) <= domain.PasuAssistantOutputMaxChars},
	}
	for _, c := range checks {
		if !c.Passed {
			if ferr := fail(checks, "checks_failed"); ferr != nil {
				return StageRun{}, ferr
			}
			return failed(checks, "checks_failed"), nil
		}
	}
	// The final transaction: fence the active attempt and lease_revision before
	// writing the artifact, so a superseded worker neither creates an orphan
	// artifact nor overwrites a newer attempt's checkpoint, stage, or run state.
	outcome, stageFinal := "succeeded", "completed"
	if st.ReviewRequired {
		outcome, stageFinal = "review", "review"
	}
	var artifactErr error
	var denyDetail string
	txCtx, finishFiles := files.AfterCommit(ctx)
	err = audit.WithTx(txCtx, s.Pool, func(ctx context.Context) error {
		curRun, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE plan_id=$1 FOR UPDATE`, planID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		cur, err := scanStageState(s.q(ctx).QueryRowContext(ctx, `SELECT `+stageStateColumns+` FROM pasu_assistant_stage_states WHERE stage_id=$1 FOR UPDATE`, stageID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		if cur.State != "running" || cur.Attempt != attempt || cur.LeaseRevision != leaseRev {
			return domain.Conflict("this stage attempt is no longer active")
		}
		if err := s.requireBots(ctx); err != nil {
			denyDetail = "bots_disabled"
			return err
		}
		commitActor := p
		if s.RevalidateCommit != nil {
			var revErr error
			commitActor, revErr = s.RevalidateCommit(ctx, p, plan.MatterID, st.TaskID != nil)
			if revErr != nil {
				denyDetail = "authorization_revoked"
				return revErr
			}
		}
		artifact, err := s.writeArtifact(ctx, commitActor, plan, st, cur.ArtifactID, answer)
		if err != nil {
			artifactErr = err
			return err
		}
		at := s.Now().UnixMicro()
		if err := s.finishCheckpoint(ctx, s.q(ctx), stageID, attempt, in, outcome, "", checks, &artifact, at); err != nil {
			return err
		}
		res, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
			SET state=$1,artifact_file_id=$2,artifact_version_id=$3,last_actor=$4,lease_owner=NULL,updated_at=$5
			WHERE stage_id=$6 AND state='running' AND attempt=$7 AND lease_revision=$8`,
			stageFinal, artifact.FileID, artifact.VersionID, commitActor.UserID, at, stageID, attempt, leaseRev)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(domain.PasuTaskInitialVersion) {
			return domain.Conflict("this stage attempt is no longer active")
		}
		if st.TaskID != nil {
			if err := s.completeTask(ctx, commitActor, curRun.ID, stageID, cpID, *st.TaskID, artifact, stageFinal == "completed"); err != nil {
				return err
			}
		}
		if err := s.closeOrResumeRun(ctx, commitActor, curRun.ID, curRun.State); err != nil {
			return err
		}
		return s.record(ctx, commitActor, "pasu_assistant_stage", stageID, "state", "running", stageFinal)
	})
	finishFiles(err)
	if err != nil {
		if artifactErr != nil {
			if ferr := fail(checks, "artifact_failed"); ferr != nil {
				return StageRun{}, ferr
			}
		} else if denyDetail != "" {
			if ferr := fail(checks, denyDetail); ferr != nil {
				return StageRun{}, ferr
			}
		}
		return StageRun{}, err
	}
	return s.projectStageRun(ctx, stageID)
}

// ReviewStage is the stage review gate: an admin, attorney or staff member
// decides, and only for a stage whose attempt passed its checks and awaits
// review. authorize refuses every other caller.
// Approving completes the linked task; rejecting fails the stage and reopens
// the run for a corrected attempt.
func (s *Service) ReviewStage(ctx context.Context, p domain.Principal, rawStage domain.ID, in ReviewInput) (StageRun, error) {
	if err := authorize(p, planWrite); err != nil {
		return StageRun{}, err
	}
	if in.Decision != "approve" && in.Decision != "reject" {
		return StageRun{}, domain.Invalid("decision", "choose approve or reject")
	}
	stageID, err := idFor("stage_id", rawStage)
	if err != nil {
		return StageRun{}, domain.NotFound("stage")
	}
	var out StageRun
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		if in.Decision == "approve" {
			if err := s.requireBots(ctx); err != nil {
				return err
			}
		}
		st, planID, err := s.stageOf(ctx, stageID)
		if err != nil {
			return err
		}
		plan, err := s.plan(ctx, planID, false)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
			return err
		}
		run, err := scanRun(s.q(ctx).QueryRowContext(ctx, `SELECT `+runColumns+` FROM pasu_assistant_runs WHERE plan_id=$1 FOR UPDATE`, planID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		state, err := scanStageState(s.q(ctx).QueryRowContext(ctx, `SELECT `+stageStateColumns+` FROM pasu_assistant_stage_states WHERE stage_id=$1 FOR UPDATE`, stageID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("run")
		}
		if err != nil {
			return err
		}
		if state.State != "review" {
			return domain.Conflict("this stage is not waiting for review")
		}
		next := "completed"
		reason := ""
		if in.Decision == "reject" {
			next = "failed"
			reason = fmt.Sprintf("stage %q was rejected in review", st.Title)
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_stage_states
			SET state=$1,last_actor=$2,lease_owner=NULL,updated_at=$3 WHERE stage_id=$4`,
			next, p.UserID, s.Now().UnixMicro(), stageID); err != nil {
			return err
		}
		if in.Decision == "approve" && st.TaskID != nil {
			t, err := s.Tasks.Get(ctx, p, *st.TaskID)
			if err != nil {
				return err
			}
			if t.State != "done" {
				done := "done"
				if _, err := s.Tasks.Update(ctx, p, *st.TaskID, pasutasks.Edit{Version: t.Version, State: &done}); err != nil {
					return err
				}
			}
		}
		if in.Decision == "reject" {
			if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_runs
				SET state='paused',finished_at=NULL,pause_reason=$1,updated_at=$2,version=version+1 WHERE plan_id=$3`,
				reason, s.Now().UnixMicro(), planID); err != nil {
				return err
			}
		} else if err := s.closeOrResumeRun(ctx, p, run.ID, run.State); err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_assistant_stage", stageID, "state", "review", next); err != nil {
			return err
		}
		out, err = s.projectStageRun(ctx, stageID)
		return err
	})
	if err != nil {
		return StageRun{}, err
	}
	return out, nil
}
