package pasutasks

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

const commentColumns = `id,task_id,created_by,created_at,body`

func scanComment(row audit.RowScanner) (Comment, error) {
	var c Comment
	var created int64
	err := row.Scan(&c.ID, &c.TaskID, &c.CreatedBy, &created, &c.Body)
	if err != nil {
		return Comment{}, err
	}
	c.CreatedAt = formatTime(created)
	return c, nil
}

func (s *Service) Comments(ctx context.Context, p domain.Principal, taskID, cursor domain.ID, size int) (Page[Comment], error) {
	t, err := s.Get(ctx, p, taskID)
	if err != nil {
		return Page[Comment]{}, err
	}
	limit, cursor, err := bounds(size, cursor)
	if err != nil {
		return Page[Comment]{}, err
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanComment, `SELECT `+commentColumns+` FROM pasu_task_comments
		WHERE task_id=$1 AND ($2='' OR id<$2) ORDER BY id DESC LIMIT $3`, t.ID, cursor, limit+1)
	if err != nil {
		return Page[Comment]{}, err
	}
	return paged(rows, limit, func(c Comment) domain.ID { return c.ID }), nil
}

// CommentCounts counts the comments on tasks p was already given.
func (s *Service) CommentCounts(ctx context.Context, p domain.Principal, tasks []Task) (map[domain.ID]int, error) {
	if err := authorize(p, taskRead); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, string(t.ID))
	}
	out := map[domain.ID]int{}
	_, err := audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		var n int
		err := r.Scan(&id, &n)
		out[id] = n
		return id, err
	}, `SELECT task_id,count(*) FROM pasu_task_comments WHERE task_id=ANY(string_to_array($1,',')) GROUP BY task_id`, strings.Join(ids, ","))
	return out, err
}

func (s *Service) Comment(ctx context.Context, p domain.Principal, taskID domain.ID, raw string) (Comment, error) {
	if err := authorize(p, taskWrite); err != nil {
		return Comment{}, err
	}
	taskID, err := idFor("task_id", taskID)
	if err != nil {
		return Comment{}, domain.NotFound("task")
	}
	body, ok := clean(raw, domain.PasuTaskTextMaxChars)
	if !ok || body == "" {
		return Comment{}, domain.Invalid("body", "enter a comment up to 16000 characters")
	}
	id, err := domain.NewID()
	if err != nil {
		return Comment{}, err
	}
	var c Comment
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		task, err := s.task(ctx, taskID, false)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, task.MatterID); err != nil {
			return err
		}
		c, err = scanComment(s.q(ctx).QueryRowContext(ctx, `INSERT INTO pasu_task_comments
			(id,task_id,created_by,created_at,updated_at,body) VALUES ($1,$2,$3,$4,$4,$5) RETURNING `+commentColumns, id, taskID, p.UserID, s.Now().UnixMicro(), body))
		if err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_task_comment", id, "created", "", "true"); err != nil {
			return err
		}
		return s.taskEvent(ctx, p, task, "pasu_task.comment_added", "Pasu task comment added")
	})
	if err != nil {
		return Comment{}, err
	}
	return c, nil
}

// CanReplayComment checks the original write scope and current task access.
func (s *Service) CanReplayComment(ctx context.Context, p domain.Principal, taskID domain.ID) error {
	_, err := s.accessibleTask(ctx, p, taskID, taskWrite)
	return err
}

const ArtifactAuditField = "artifact_ref"

func artifactAudit(ref *Artifact) string {
	if ref == nil {
		return ""
	}
	return string(ref.FileID) + ":" + string(ref.VersionID)
}

func (s *Service) artifactReadable(ctx context.Context, p domain.Principal, matter *domain.ID, ref Artifact) bool {
	return s.VerifyArtifact != nil && authorize(p, fileRead) == nil && s.VerifyArtifact(ctx, p, matter, ref) == nil
}

// CanReadArtifactAudit applies current task and exact file-version access to a
// historical audit value; it never returns a file identifier or its contents.
func (s *Service) CanReadArtifactAudit(ctx context.Context, p domain.Principal, taskID domain.ID, raw string) bool {
	t, err := s.accessibleTask(ctx, p, taskID, taskRead, fileRead)
	if err != nil {
		return false
	}
	file, version, found := strings.Cut(raw, ":")
	if !found {
		return false
	}
	f, err := idFor("file_id", domain.ID(file))
	if err != nil {
		return false
	}
	v, err := idFor("version_id", domain.ID(version))
	return err == nil && s.artifactReadable(ctx, p, t.MatterID, Artifact{FileID: f, VersionID: v})
}

// LinkArtifact accepts one immutable file version, never bytes or a host path.
// Passing nil clears the link, without modifying the file or its version.
func (s *Service) LinkArtifact(ctx context.Context, p domain.Principal, id domain.ID, version int64, ref *Artifact) (Task, error) {
	if err := authorize(p, taskRead, taskWrite, fileRead); err != nil {
		return Task{}, err
	}
	return s.lockedChange(ctx, p, id, version, func(ctx context.Context, t *Task) error {
		var fileID, versionID *domain.ID
		if ref != nil {
			if s.VerifyArtifact == nil {
				return domain.Forbidden("artifact linking is unavailable")
			}
			f, err := idFor("file_id", ref.FileID)
			if err != nil {
				return err
			}
			v, err := idFor("version_id", ref.VersionID)
			if err != nil {
				return err
			}
			normalized := Artifact{FileID: f, VersionID: v}
			if err := s.VerifyArtifact(ctx, p, t.MatterID, normalized); err != nil {
				return err
			}
			ref = &normalized
			fileID, versionID = &f, &v
		}
		_, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_tasks SET artifact_file_id=$1,artifact_version_id=$2,
			version=version+1,updated_at=$3 WHERE id=$4`, fileID, versionID, s.Now().UnixMicro(), t.ID)
		if err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_task", t.ID, ArtifactAuditField, artifactAudit(t.Artifact), artifactAudit(ref)); err != nil {
			return err
		}
		return s.taskEvent(ctx, p, *t, "pasu_task.updated", "Pasu task updated")
	})
}

func flag(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// LinkStage is for the native runtime adapter. Until that adapter supplies a
// canonical scope verifier it fails closed. It never advances a run, approves
// a stage or carries out an effect.
func (s *Service) LinkStage(ctx context.Context, p domain.Principal, id domain.ID, version int64, ref Stage) (Task, error) {
	return s.lockedChange(ctx, p, id, version, func(ctx context.Context, t *Task) error {
		if s.VerifyStage == nil {
			return domain.Forbidden("stage linking is unavailable")
		}
		run, err := idFor("run_id", ref.RunID)
		if err != nil {
			return err
		}
		stage, err := idFor("stage_id", ref.StageID)
		if err != nil {
			return err
		}
		checkpoint, err := idFor("checkpoint_id", ref.CheckpointID)
		if err != nil {
			return err
		}
		ref = Stage{RunID: run, StageID: stage, CheckpointID: checkpoint}
		if err := s.VerifyStage(ctx, p, t.MatterID, ref); err != nil {
			return err
		}
		_, err = s.q(ctx).ExecContext(ctx, `UPDATE pasu_tasks SET run_id=$1,stage_id=$2,checkpoint_id=$3,
			source='stage',version=version+1,updated_at=$4 WHERE id=$5`, run, stage, checkpoint, s.Now().UnixMicro(), t.ID)
		if err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_task", t.ID, "stage_linked", flag(t.Stage != nil), "true"); err != nil {
			return err
		}
		return s.taskEvent(ctx, p, *t, "pasu_task.updated", "Pasu task updated")
	})
}
