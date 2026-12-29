package pasutasks

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

type Service struct {
	Pool              *sql.DB
	Audit             *audit.Service
	Access            access.Gate
	Now               func() time.Time
	RequireInbox      func(context.Context) error
	RequireFreshInbox func(context.Context) error
	RequireNewMatter  func(context.Context, domain.ID) error
	VerifyArtifact    VerifyArtifact
	VerifyStage       VerifyStage
	Notify            func(context.Context, Notice) error
}

const (
	taskColumns = `id,matter_id,assignee_id,created_by,created_at,updated_at,version,title,description,state,(state='open' AND in_progress),(cleared_at IS NOT NULL),lane,priority,
		COALESCE(to_char(due_on,'YYYY-MM-DD'),''),source,artifact_file_id,artifact_version_id,run_id,stage_id,checkpoint_id`
	taskConflict = "task changed; read the current version and retry"
)

func (s *Service) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.Pool) }

func humanStaff(p domain.Principal) bool {
	return (p.Source == domain.SourceUI || p.Source == domain.SourceAPIToken) &&
		p.ModuleID == "" && !p.UserID.IsZero() && staffRoles(p.Roles)
}

func staffRoles(roles []domain.Role) bool {
	for _, role := range roles {
		if role == domain.RoleAdmin || role == domain.RoleAttorney || role == domain.RoleStaff {
			return true
		}
	}
	return false
}

// RequireStaff guards native Pasu reads, mutations and cached write receipts.
func RequireStaff(p domain.Principal) error {
	if !humanStaff(p) {
		return domain.Forbidden("Pasu tasks require an authorized staff user")
	}
	return nil
}

const (
	taskRead   = "pasu_tasks:read"
	taskWrite  = "pasu_tasks:write"
	inboxRead  = "pasu_inbox:read"
	inboxWrite = "pasu_inbox:write"
	fileRead   = "files:read"
)

func authorize(p domain.Principal, scopes ...string) error {
	if err := RequireStaff(p); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken {
		for _, scope := range scopes {
			if !slices.Contains(p.Scopes, scope) {
				return domain.Forbidden("missing Pasu operation scope: " + scope)
			}
		}
	}
	return nil
}

func idFor(field string, raw domain.ID) (domain.ID, error) {
	id, err := domain.ParseID(string(raw))
	if err != nil {
		return "", domain.Invalid(field, "expected a UUIDv7")
	}
	return id, nil
}

func idOptional(field string, raw *domain.ID) (*domain.ID, error) {
	if raw == nil {
		return nil, nil
	}
	id, err := idFor(field, *raw)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func exactID(id *domain.ID) domain.ID {
	if id == nil {
		return ""
	}
	return *id
}

func (s *Service) allowMatter(ctx context.Context, p domain.Principal, id *domain.ID) error {
	if id == nil {
		return nil
	}
	return s.Access.VisibleMatter(ctx, p, *id)
}

func (s *Service) activeStaff(ctx context.Context, field string, id domain.ID) error {
	var raw string
	if err := s.q(ctx).QueryRowContext(ctx, `SELECT roles FROM users WHERE id=$1 AND active=1 FOR SHARE`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Invalid(field, "select an active staff user")
		}
		return err
	}
	roles, err := domain.ParseRoles(raw)
	if err != nil {
		return err
	}
	if !staffRoles(roles) {
		return domain.Invalid(field, "select an active staff user")
	}
	return nil
}

func loadTask(row audit.RowScanner) (Task, error) {
	var t Task
	var created, updated int64
	var file, ver, run, stage, checkpoint *domain.ID
	err := row.Scan(&t.ID, &t.MatterID, &t.AssigneeID, &t.CreatedBy, &created, &updated, &t.Version,
		&t.Title, &t.Description, &t.State, &t.InProgress, &t.Cleared, &t.Lane, &t.Priority, &t.DueOn, &t.Source, &file, &ver, &run, &stage, &checkpoint)
	if err != nil {
		return Task{}, err
	}
	t.CreatedAt, t.UpdatedAt = formatTime(created), formatTime(updated)
	if file != nil && ver != nil {
		t.Artifact = &Artifact{FileID: *file, VersionID: *ver}
	}
	if run != nil && stage != nil && checkpoint != nil {
		t.Stage = &Stage{RunID: *run, StageID: *stage, CheckpointID: *checkpoint}
	}
	return t, nil
}

func formatTime(us int64) string { return domain.FormatUTC(time.UnixMicro(us)) }

func (s *Service) task(ctx context.Context, id domain.ID, lock bool) (Task, error) {
	query := `SELECT ` + taskColumns + ` FROM pasu_tasks WHERE id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	t, err := loadTask(s.q(ctx).QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, domain.NotFound("task")
	}
	return t, err
}

// Public results never disclose inaccessible file or runtime references. The
// task itself remains readable to staff on its normal matter or office scope.
func (s *Service) project(ctx context.Context, p domain.Principal, t Task) Task {
	if t.Artifact != nil && !s.artifactReadable(ctx, p, t.MatterID, *t.Artifact) {
		t.Artifact = nil
	}
	if t.Stage != nil && (s.VerifyStage == nil || s.VerifyStage(ctx, p, t.MatterID, *t.Stage) != nil) {
		t.Stage = nil
	}
	return t
}

func (s *Service) Get(ctx context.Context, p domain.Principal, id domain.ID) (Task, error) {
	t, err := s.accessibleTask(ctx, p, id, taskRead)
	if err != nil {
		return Task{}, err
	}
	return s.project(ctx, p, t), nil
}

// Scope authorizes p against task id under the caller's already-checked route
// scopes (staff identity and visible matter) and returns only the canonical
// identity, matter binding, and version without disclosing task body fields
// that require pasu_tasks:read.
func (s *Service) Scope(ctx context.Context, p domain.Principal, id domain.ID, scopes ...string) (Task, error) {
	t, err := s.accessibleTask(ctx, p, id, scopes...)
	if err != nil {
		return Task{}, err
	}
	return Task{
		ID:       t.ID,
		MatterID: t.MatterID,
		Version:  t.Version,
	}, nil
}

func (s *Service) accessibleTask(ctx context.Context, p domain.Principal, id domain.ID, scopes ...string) (Task, error) {
	if err := authorize(p, scopes...); err != nil {
		return Task{}, err
	}
	id, err := idFor("task_id", id)
	if err != nil {
		return Task{}, domain.NotFound("task")
	}
	t, err := s.task(ctx, id, false)
	if err != nil {
		return Task{}, err
	}
	if err := s.allowMatter(ctx, p, t.MatterID); err != nil {
		return Task{}, err
	}
	return t, nil
}

// ReplayTask authorizes the current task and pin visibility for an authenticated
// caller replaying their stored write receipt. A create returns its own content;
// an edit returns preexisting content and therefore also needs task read scope.
func (s *Service) ReplayTask(ctx context.Context, p domain.Principal, saved Task, created bool) (Task, error) {
	scopes := []string{taskWrite}
	if !created {
		scopes = append(scopes, taskRead)
	}
	current, err := s.accessibleTask(ctx, p, saved.ID, scopes...)
	if err != nil {
		return Task{}, err
	}
	saved.MatterID = current.MatterID
	return s.project(ctx, p, saved), nil
}

// CanReadAudit applies the native record's current access rule before a
// generic audit endpoint can show a Pasu row. File pins have an extra check.
func (s *Service) CanReadAudit(ctx context.Context, p domain.Principal, entity string, id domain.ID) bool {
	var taskID domain.ID
	scope := taskRead
	switch entity {
	case "pasu_task":
		taskID = id
	case "pasu_task_comment":
		if authorize(p, taskRead) != nil || s.q(ctx).QueryRowContext(ctx,
			`SELECT task_id FROM pasu_task_comments WHERE id=$1`, id).Scan(&taskID) != nil {
			return false
		}
	case domain.PasuInboxEventRecord:
		scope = inboxRead
		// Match inbox inspection authorization, not generic event authorization.
		// Scoped admins may inspect addressed receipts; the event feed is owner-only.
		if authorize(p, scope) != nil || s.q(ctx).QueryRowContext(ctx,
			`SELECT task_id FROM pasu_inbox WHERE id=$1 AND (recipient_id=$2 OR $3)`,
			id, p.UserID, p.HasRole(domain.RoleAdmin)).Scan(&taskID) != nil {
			return false
		}
	default:
		return false
	}
	_, err := s.accessibleTask(ctx, p, taskID, scope)
	return err == nil
}

func bounds(raw int, cursor domain.ID) (int, domain.ID, error) {
	if raw < domain.APIPageSizeMin-1 || raw > domain.APIPageSizeCeiling {
		return 0, "", domain.Invalid("limit", "choose a limit from 1 to 10000")
	}
	if raw < domain.APIPageSizeMin {
		raw = domain.APIPageSizeDefault
	}
	if cursor == "" {
		return raw, "", nil
	}
	id, err := idFor("cursor", cursor)
	return raw, id, err
}

func paged[T any](rows []T, limit int, id func(T) domain.ID) Page[T] {
	if rows == nil {
		rows = []T{}
	}
	var next *domain.ID
	if len(rows) > limit {
		rows = rows[:limit]
		n := id(rows[limit-1])
		next = &n
	}
	return Page[T]{Data: rows, Page: PageInfo{Limit: limit, NextCursor: next}}
}

// RetainedAssignees returns members with existing canonical work, regardless of
// their eligibility to receive new assignments. Only firm admins may inspect it.
func (s *Service) RetainedAssignees(ctx context.Context, p domain.Principal) ([]domain.ID, error) {
	if err := authorize(p, taskRead); err != nil {
		return nil, err
	}
	if !p.HasRole(domain.RoleAdmin) {
		return nil, domain.Forbidden("Only an admin can inspect retained staff boards.")
	}
	return audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		err := r.Scan(&id)
		return id, err
	}, "SELECT DISTINCT assignee_id FROM pasu_tasks WHERE assignee_id IS NOT NULL ORDER BY assignee_id")
}

// taskWhere selects tasks by the arguments that taskArgs makes. The cursor is the first.
const taskWhere = `($1='' OR id<$1) AND ($2='' OR matter_id=$2) AND (NOT $3 OR assignee_id=$4)
	AND ($5='' OR assignee_id=$5) AND ($6='' OR ($6='assigned' AND assignee_id IS NOT NULL)
	  OR ($6='unassigned' AND assignee_id IS NULL))
	AND ($7='' OR state=$7) AND ($8='' OR lane=$8) AND ($9='' OR priority=$9)
	AND ($10::boolean IS NULL OR (state='open' AND in_progress)=$10)
	AND ($11::boolean IS NULL OR (cleared_at IS NOT NULL)=$11)`

// taskArgs checks what f asks for against what p may see.
func (s *Service) taskArgs(ctx context.Context, p domain.Principal, f TaskQuery) ([]any, error) {
	if err := authorize(p, taskRead); err != nil {
		return nil, err
	}
	_, cursor, err := bounds(f.Limit, f.Cursor)
	if err != nil {
		return nil, err
	}
	matter, err := idOptional("matter_id", f.Matter)
	if err != nil {
		return nil, err
	}
	if err := s.allowMatter(ctx, p, matter); err != nil {
		return nil, err
	}
	assignee, err := idOptional("assignee_id", f.Assignee)
	if err != nil {
		return nil, err
	}
	if assignee != nil && !p.HasRole(domain.RoleAdmin) {
		return nil, domain.Forbidden("Only a firm admin can inspect a specific person's board.")
	}
	if !choice(f.Assignment, "", "assigned", "unassigned") || (f.Mine && assignee != nil) {
		return nil, domain.Invalid("assignment", "select a valid assignment view")
	}
	if !choice(f.State, "", "open", "done", "waived") || !choice(f.Priority, "", "low", "normal", "high", "urgent") {
		return nil, domain.Invalid("filter", "select a valid state and priority")
	}
	lane, valid := clean(f.Lane, domain.PasuTaskLaneMaxChars)
	if !valid {
		return nil, domain.Invalid("lane", "choose a valid lane")
	}
	return []any{cursor, exactID(matter), f.Mine, p.UserID, exactID(assignee), f.Assignment, f.State, lane, f.Priority, f.InProgress, f.Cleared}, nil
}

func (s *Service) List(ctx context.Context, p domain.Principal, f TaskQuery) (Page[Task], error) {
	args, err := s.taskArgs(ctx, p, f)
	if err != nil {
		return Page[Task]{}, err
	}
	limit, _, err := bounds(f.Limit, f.Cursor)
	if err != nil {
		return Page[Task]{}, err
	}
	// Staff have firm-wide matter access. The predicates are applied before
	// cursor pagination; filters never replace the authenticated viewer.
	rows, err := audit.QueryRows(ctx, s.q(ctx), loadTask, `SELECT `+taskColumns+` FROM pasu_tasks
		WHERE `+taskWhere+` ORDER BY id DESC LIMIT $12`, append(args, limit+1)...)
	if err != nil {
		return Page[Task]{}, err
	}
	out := paged(rows, limit, func(t Task) domain.ID { return t.ID })
	for i := range out.Data {
		out.Data[i] = s.project(ctx, p, out.Data[i])
	}
	return out, nil
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// SearchCards returns authorized tasks whose title, owner, creator, or matter
// context matches q. An empty q lists recent authorized cards. Inaccessible
// matters never appear, even when the search text matches them. Results use
// keyset pagination on id DESC so identical titles remain reachable.
func (s *Service) SearchCards(ctx context.Context, p domain.Principal, q string, limit int, cursor domain.ID) ([]Task, domain.ID, error) {
	if err := authorize(p, taskRead); err != nil {
		return nil, "", err
	}
	q, ok := clean(q, domain.PasuTaskTitleMaxChars)
	if !ok {
		return nil, "", domain.Invalid("q", "search text is too long")
	}
	limit, cursor, err := bounds(limit, cursor)
	if err != nil {
		return nil, "", err
	}
	pattern := "%" + escapeLike(q) + "%"
	want := limit + 1
	out := make([]Task, 0, want)
	for len(out) < want {
		rows, err := audit.QueryRows(ctx, s.q(ctx), loadTask, `SELECT `+taskColumns+` FROM pasu_tasks
			WHERE ($1='' OR id<$1) AND ($2='' OR title ILIKE $3 ESCAPE '\'
			  OR EXISTS (SELECT 1 FROM users u WHERE u.id = pasu_tasks.assignee_id AND u.name ILIKE $3 ESCAPE '\')
			  OR EXISTS (SELECT 1 FROM users u WHERE u.id = pasu_tasks.created_by AND u.name ILIKE $3 ESCAPE '\')
			  OR EXISTS (SELECT 1 FROM matters m WHERE m.id = pasu_tasks.matter_id AND m.name ILIKE $3 ESCAPE '\')
			  OR (pasu_tasks.matter_id IS NULL AND 'General office' ILIKE $3 ESCAPE '\'))
			ORDER BY id DESC LIMIT $4`, cursor, q, pattern, want)
		if err != nil {
			return nil, "", err
		}
		if len(rows) == 0 {
			break
		}
		for _, t := range rows {
			cursor = t.ID
			if err := s.allowMatter(ctx, p, t.MatterID); err != nil {
				continue
			}
			out = append(out, s.project(ctx, p, t))
			if len(out) == want {
				break
			}
		}
		if len(rows) < want {
			break
		}
	}
	var next domain.ID
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

func clean(s string, max int) (string, bool) {
	v := strings.TrimSpace(s)
	return v, utf8.ValidString(v) && utf8.RuneCountInString(v) <= max && !strings.ContainsRune(v, '\x00')
}

func choice(s string, permitted ...string) bool {
	for _, option := range permitted {
		if option == s {
			return true
		}
	}
	return false
}

func checkTask(t *Task) error {
	var ok bool
	if t.Title, ok = clean(t.Title, domain.PasuTaskTitleMaxChars); !ok || t.Title == "" {
		return domain.Invalid("title", "enter a title up to 250 characters")
	}
	if t.Description, ok = clean(t.Description, domain.PasuTaskTextMaxChars); !ok {
		return domain.Invalid("description", "enter a description up to 16000 characters")
	}
	if t.Lane, ok = clean(t.Lane, domain.PasuTaskLaneMaxChars); !ok || t.Lane == "" {
		return domain.Invalid("lane", "enter a lane up to 80 characters")
	}
	if !choice(t.State, "open", "done", "waived") {
		return domain.Invalid("state", "choose open, done or waived")
	}
	if !choice(t.Priority, "low", "normal", "high", "urgent") {
		return domain.Invalid("priority", "choose low, normal, high or urgent")
	}
	if t.DueOn != "" {
		due, err := time.Parse(time.DateOnly, t.DueOn)
		if err != nil || due.Format(time.DateOnly) != t.DueOn || due.Year() < domain.PasuTaskFirstDateYear {
			return domain.Invalid("due_on", "enter a date as YYYY-MM-DD or leave it empty")
		}
	}
	return nil
}

func (s *Service) record(ctx context.Context, p domain.Principal, entity string, id domain.ID, field, old, new string) error {
	_, err := s.Audit.Record(ctx, p, audit.Change{Entity: entity, EntityID: id, Field: field, Old: old, New: new})
	return err
}

// taskEvent publishes a staff-only event without task text, comment IDs, artifacts
// or inbox metadata. The caller's transaction owns both the event and mutation.
func (s *Service) taskEvent(ctx context.Context, p domain.Principal, t Task, action, summary string) error {
	return s.event(ctx, p, "pasu_task", t.ID, t.MatterID, action, summary)
}

func (s *Service) event(ctx context.Context, p domain.Principal, recordType string, recordID domain.ID, matter *domain.ID, action, summary string) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	at := s.Now()
	return db.PublishEvent(ctx, s.q(ctx), domain.Event{
		Meta:      domain.Meta{ID: id, CreatedAt: at, UpdatedAt: at, CreatedBy: p.EventActor()},
		ActorKind: p.EventActorKind(), ActorID: p.EventActor(), Action: action,
		RecordType: recordType, RecordID: recordID, MatterID: exactID(matter), Summary: summary,
	})
}

func (s *Service) auditTaskFields(ctx context.Context, p domain.Principal, old, t Task) error {
	for _, field := range []struct{ name, before, after string }{
		{"state", old.State, t.State},
		{"in_progress", strconv.FormatBool(old.InProgress), strconv.FormatBool(t.InProgress)},
		{"cleared", strconv.FormatBool(old.Cleared), strconv.FormatBool(t.Cleared)},
		{"lane", old.Lane, t.Lane},
		{"priority", old.Priority, t.Priority},
		{"due_on", old.DueOn, t.DueOn},
		{"assignee_id", string(exactID(old.AssigneeID)), string(exactID(t.AssigneeID))},
	} {
		if field.before != field.after {
			if err := s.record(ctx, p, "pasu_task", t.ID, field.name, field.before, field.after); err != nil {
				return err
			}
		}
	}
	// Do not copy user-entered task text to the audit ledger.
	if old.Title != "" && old.Title != t.Title {
		if err := s.record(ctx, p, "pasu_task", t.ID, "title_changed", "", "true"); err != nil {
			return err
		}
	}
	if old.Title != "" && old.Description != t.Description {
		return s.record(ctx, p, "pasu_task", t.ID, "description_changed", "", "true")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, p domain.Principal, d Draft) (Task, error) {
	if err := authorize(p, taskWrite); err != nil {
		return Task{}, err
	}
	matter, err := idOptional("matter_id", d.MatterID)
	if err != nil {
		return Task{}, err
	}
	assignee, err := idOptional("assignee_id", d.AssigneeID)
	if err != nil {
		return Task{}, err
	}
	t := Task{MatterID: matter, AssigneeID: assignee, CreatedBy: p.UserID, Title: d.Title, Description: d.Description,
		Lane: d.Lane, Priority: d.Priority, DueOn: d.DueOn, State: "open", Source: "manual"}
	if t.Lane == "" {
		t.Lane = "todo"
	}
	if t.Priority == "" {
		t.Priority = "normal"
	}
	if err := checkTask(&t); err != nil {
		return Task{}, err
	}
	id, err := domain.NewID()
	if err != nil {
		return Task{}, err
	}
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		if err := s.allowMatter(ctx, p, matter); err != nil {
			return err
		}
		if matter != nil {
			if s.RequireNewMatter == nil {
				return errors.New("pasu: new matter task policy is unavailable")
			}
			if err := s.RequireNewMatter(ctx, *matter); err != nil {
				return err
			}
		}
		if assignee != nil {
			if err := s.activeStaff(ctx, "assignee_id", *assignee); err != nil {
				return err
			}
		}
		at := s.Now().UnixMicro()
		out, err := loadTask(s.q(ctx).QueryRowContext(ctx, `INSERT INTO pasu_tasks
			(id,matter_id,assignee_id,created_by,created_at,updated_at,title,description,lane,priority,due_on)
			VALUES ($1,$2,$3,$4,$5,$5,$6,$7,$8,$9,NULLIF($10,'')::date) RETURNING `+taskColumns,
			id, matter, assignee, p.UserID, at, t.Title, t.Description, t.Lane, t.Priority, t.DueOn))
		if err != nil {
			return err
		}
		t = out
		if err := s.record(ctx, p, "pasu_task", id, "created", "", "true"); err != nil {
			return err
		}
		if err := s.auditTaskFields(ctx, p, Task{}, t); err != nil {
			return err
		}
		if err := s.taskEvent(ctx, p, t, "pasu_task.created", "Pasu task created"); err != nil {
			return err
		}
		if s.Notify != nil && !d.Untold && assignee != nil && *assignee != p.UserID {
			return s.Notify(ctx, Notice{TaskID: t.ID, Recipient: *assignee})
		}
		return nil
	})
	return t, err
}

func applyText(dst *string, value *string) {
	if value != nil {
		*dst = *value
	}
}

func (s *Service) lockedChange(ctx context.Context, p domain.Principal, rawID domain.ID, version int64, change func(context.Context, *Task) error) (Task, error) {
	if err := authorize(p, taskRead, taskWrite); err != nil {
		return Task{}, err
	}
	id, err := idFor("task_id", rawID)
	if err != nil {
		return Task{}, domain.NotFound("task")
	}
	if version < domain.PasuTaskInitialVersion {
		return Task{}, domain.Invalid("version", "provide the task's current version")
	}
	var out Task
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		t, err := s.task(ctx, id, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, t.MatterID); err != nil {
			return err
		}
		if t.Version != version {
			return domain.Conflict(taskConflict)
		}
		if err := change(ctx, &t); err != nil {
			return err
		}
		out, err = s.task(ctx, id, false)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.project(ctx, p, out), nil
}

func (s *Service) Update(ctx context.Context, p domain.Principal, id domain.ID, e Edit) (Task, error) {
	return s.lockedChange(ctx, p, id, e.Version, func(ctx context.Context, t *Task) error {
		if e.Title == nil && e.Description == nil && e.State == nil && e.InProgress == nil && e.Lane == nil && e.Priority == nil && e.DueOn == nil {
			return domain.Invalid("body", "provide at least one task field to update")
		}
		old := *t
		applyText(&t.Title, e.Title)
		applyText(&t.Description, e.Description)
		applyText(&t.State, e.State)
		if e.InProgress != nil {
			t.InProgress = *e.InProgress
		}
		if t.State != "open" {
			if e.InProgress != nil && *e.InProgress {
				return domain.Invalid("in_progress", "only an open task can be in progress")
			}
			t.InProgress = false
		}
		applyText(&t.Lane, e.Lane)
		applyText(&t.Priority, e.Priority)
		applyText(&t.DueOn, e.DueOn)
		if err := checkTask(t); err != nil {
			return err
		}
		if t.State != old.State {
			t.Cleared = false // a task that moves again belongs on the boards
		}
		if *t == old {
			return nil // no semantic edit, no new version, audit entry or event
		}
		_, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_tasks SET title=$1,description=$2,state=$3,lane=$4,priority=$5,
			due_on=NULLIF($6,'')::date,updated_at=$7,in_progress=$8,version=version+1,
			cleared_at=CASE WHEN $10 THEN cleared_at END WHERE id=$9`,
			t.Title, t.Description, t.State, t.Lane, t.Priority, t.DueOn, s.Now().UnixMicro(), t.InProgress, t.ID, t.Cleared)
		if err != nil {
			return err
		}
		if err := s.auditTaskFields(ctx, p, old, *t); err != nil {
			return err
		}
		return s.taskEvent(ctx, p, *t, "pasu_task.updated", "Pasu task updated")
	})
}

func (s *Service) assign(ctx context.Context, p domain.Principal, t Task, assignee *domain.ID) error {
	if assignee != nil {
		if err := s.activeStaff(ctx, "assignee_id", *assignee); err != nil {
			return err
		}
	}
	_, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_tasks SET assignee_id=$1,version=version+1,updated_at=$2 WHERE id=$3`,
		assignee, s.Now().UnixMicro(), t.ID)
	if err != nil {
		return err
	}
	if err := s.record(ctx, p, "pasu_task", t.ID, "assignee_id", string(exactID(t.AssigneeID)), string(exactID(assignee))); err != nil {
		return err
	}
	return s.taskEvent(ctx, p, t, "pasu_task.assigned", "Pasu task assignment changed")
}

func (s *Service) Assign(ctx context.Context, p domain.Principal, id domain.ID, v int64, raw *domain.ID) (Task, error) {
	return s.assignAndTell(ctx, p, id, v, raw, s.Notify)
}

// AssignUntold leaves out the notice to the assignee, for whoever tells them in another way.
func (s *Service) AssignUntold(ctx context.Context, p domain.Principal, id domain.ID, v int64, raw *domain.ID) (Task, error) {
	return s.assignAndTell(ctx, p, id, v, raw, nil)
}

func (s *Service) assignAndTell(ctx context.Context, p domain.Principal, id domain.ID, v int64, raw *domain.ID, tell func(context.Context, Notice) error) (Task, error) {
	return s.lockedChange(ctx, p, id, v, func(ctx context.Context, t *Task) error {
		assignee, err := idOptional("assignee_id", raw)
		if err != nil {
			return err
		}
		if exactID(t.AssigneeID) == exactID(assignee) {
			return nil // same assignment, so no new revision or event
		}
		if err := s.assign(ctx, p, *t, assignee); err != nil {
			return err
		}
		if tell != nil && assignee != nil && *assignee != p.UserID {
			return tell(ctx, Notice{Recipient: *assignee, TaskID: t.ID})
		}
		return nil
	})
}
