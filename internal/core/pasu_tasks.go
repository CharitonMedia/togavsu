package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// pasuWriteReceipt names only the row a request changed. It is stored privately
// to carry replay protection with that row; it is never used as a response.
type pasuWriteReceipt struct {
	ID domain.ID `json:"id"`
}

// pasuReadAllReceipt summarizes a large keyed mark-all acknowledgement in
// constant size so replay stays bounded above APIMaxPageSize without rejecting
// bulk acknowledgement.
type pasuReadAllReceipt struct {
	Count  int    `json:"count"`
	Digest string `json:"digest,omitempty"`
}

const pasuReadAllOperation = "markAllNotificationsRead"

func (a *App) pasuNotificationReadAllIdem(ctx context.Context, p domain.Principal, key string, run func(context.Context) ([]domain.ID, error)) error {
	_, _, err := a.idempotentTx(ctx, p, pasuReadAllOperation, key, []byte("{}"), func(ctx context.Context) (idemResult, error) {
		ids, err := run(ctx)
		if err != nil {
			return idemResult{}, err
		}
		if len(ids) <= domain.APIMaxPageSize {
			rows := make([]pasuWriteReceipt, none, len(ids))
			for _, id := range ids {
				rows = append(rows, pasuWriteReceipt{ID: id})
			}
			return idemResult{Status: http.StatusNoContent, Body: rows}, nil
		}
		h := sha256.New()
		for _, id := range ids {
			_, _ = h.Write([]byte(id))
			_, _ = h.Write([]byte{'\n'})
		}
		return idemResult{Status: http.StatusNoContent, Body: pasuReadAllReceipt{
			Count:  len(ids),
			Digest: hex.EncodeToString(h.Sum(nil)),
		}}, nil
	})
	return err
}

func (a *App) openPasuTasks() {
	a.PasuTasks = &pasutasks.Service{
		Pool: a.Pool, Audit: a.Audit, Access: access.Gate{Policy: a.Practice.Policy}, Now: a.now,
		RequireInbox: func(ctx context.Context) error {
			return pasu.Require(db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool)), a.Settings, pasu.KanbanInbox)
		},
		RequireFreshInbox: a.requireCommittedPasuBoard,
		RequireNewMatter:  a.requireNewPasuMatter,
		VerifyArtifact:    a.verifyPasuArtifact,
		VerifyStage:       a.verifyPasuBotStage,
	}
	a.Practice.SetPasuAudit(a.PasuTasks.CanReadAudit, a.PasuTasks.CanReadArtifactAudit)
	a.Practice.SetPasuNoticeEventReadable(a.pasuNoticeEventReadable)
	a.Practice.SetPasuNoticeAudit(a.Trust.PasuNoticeArchiveReadable)
}

// pasuNoticeEventReadable has no admin or module bypass. A token needs both
// notification and source-record access in addition to the outer event route.
func (a *App) pasuNoticeEventReadable(ctx context.Context, p domain.Principal, row domain.Event) bool {
	if pasutasks.RequireStaff(p) != nil ||
		(p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "notifications:read")) {
		return false
	}
	switch row.RecordType {
	case domain.PasuNoticeEventRecord:
		if row.Action != domain.PasuNoticeCreatedEvent && row.Action != domain.PasuNoticeReadEvent {
			return false
		}
		notice, err := a.Trust.Notification(ctx, p, row.RecordID)
		return err == nil && notice.Kind == domain.PasuTaskNoticeKind
	case domain.PasuTaskNoticeDeletionRecord, domain.PasuInboxNoticeDeletionRecord:
		// Dismissal retains the notice. The ordinary event feed still
		// requires current source visibility, unlike the separate archive.
		if row.Action != domain.PasuNoticeDeletedEvent || row.ActorID != p.UserID {
			return false
		}
		scope := "pasu_tasks:read"
		if row.RecordType == domain.PasuInboxNoticeDeletionRecord {
			scope = "pasu_inbox:read"
		}
		if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, scope) {
			return false
		}
		return a.Trust.PasuNoticeSourceReadable(ctx, p, row.RecordID)
	default:
		return false
	}
}

// requireNewPasuMatter is called after the canonical service has authorized
// matter visibility. Lock the projected row in the creation transaction so
// closure/archive/No-Go cannot race past the shared native picker policy.
func (a *App) requireNewPasuMatter(ctx context.Context, id domain.ID) error {
	var m domain.Matter
	err := audit.Conn(ctx, a.Pool).QueryRowContext(ctx,
		"SELECT status, archived <> 0 FROM matters WHERE id=$1 FOR SHARE", id).Scan(&m.Status, &m.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("matter")
	}
	if err != nil {
		return err
	}
	if !practice.PickableMatter(m) {
		return domain.Invalid("matter_id", "Choose a matter available for new tasks.")
	}
	return nil
}

func (a *App) verifyPasuArtifact(ctx context.Context, p domain.Principal, matter *domain.ID, ref pasutasks.Artifact) error {
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:read") {
		return domain.NotFound("version")
	}
	file, err := a.Files.Get(ctx, p, ref.FileID)
	if err != nil {
		return err
	}
	if file.TrashedAt != nil || !samePasuMatter(file.MatterID, matter) || (matter != nil && file.Library) {
		return domain.NotFound("version")
	}
	v, err := a.Files.Version(ctx, p, ref.FileID, ref.VersionID)
	if err != nil {
		return err
	}
	if v.Quarantined {
		return domain.NotFound("version")
	}
	return nil
}

func samePasuMatter(a, b *domain.ID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (a *App) pasuTaskRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/tasks", a.pasuTaskList)
	m.HandleFunc("POST /api/v1/pasu/tasks", a.pasuTaskCreate)
	m.HandleFunc("GET /api/v1/pasu/tasks/{task_id}", a.pasuTaskGet)
	m.HandleFunc("PATCH /api/v1/pasu/tasks/{task_id}", a.pasuTaskEdit)
	m.HandleFunc("POST /api/v1/pasu/tasks/{task_id}/assignment", a.pasuTaskAssign)
	m.HandleFunc("POST /api/v1/pasu/tasks/{task_id}/artifact", a.pasuTaskArtifact)
	m.HandleFunc("GET /api/v1/pasu/tasks/{task_id}/comments", a.pasuTaskComments)
	m.HandleFunc("POST /api/v1/pasu/tasks/{task_id}/comments", a.pasuTaskComment)
	m.HandleFunc("GET /api/v1/pasu/inbox", a.pasuInboxList)
	m.HandleFunc("POST /api/v1/pasu/inbox", a.pasuInboxSend)
	m.HandleFunc("POST /api/v1/pasu/inbox/{inbox_id}/accept", a.pasuInboxAccept)
	m.HandleFunc("POST /api/v1/pasu/inbox/{inbox_id}/delegate", a.pasuInboxDelegate)
}

func pasuID(r *http.Request, key string) domain.ID { return domain.ID(r.PathValue(key)) }

func pasuResult(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

// pasuWrite shares the core transport idempotency contract across REST and MCP.
func pasuWrite[T any](a *App, w http.ResponseWriter, r *http.Request, p domain.Principal, op string, body any, run func(context.Context) (int, T, error)) {
	if err := pasutasks.RequireStaff(p); err != nil {
		writeErr(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		status, value, err := run(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, value)
		return
	}
	request, err := json.Marshal(struct {
		Path string
		Body any
	}{r.URL.Path, body})
	if err != nil {
		writeErr(w, err)
		return
	}
	res, replay, err := a.idempotentTx(r.Context(), p, op, key, request, func(ctx context.Context) (idemResult, error) {
		status, value, err := run(ctx)
		return idemResult{Status: status, Body: value}, err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if replay {
		// An idempotency receipt is not an access grant. Recheck the current task
		// scope and project any historical pins through the existing resolver.
		var value T
		raw, ok := res.Body.(json.RawMessage)
		if !ok || json.Unmarshal(raw, &value) != nil {
			writeErr(w, domain.NotFound("receipt"))
			return
		}
		switch v := any(value).(type) {
		case pasutasks.Task:
			res.Body, err = a.PasuTasks.ReplayTask(r.Context(), p, v, op == "createPasuTask")
		case pasutasks.Comment:
			err = a.PasuTasks.CanReplayComment(r.Context(), p, v.TaskID)
		case pasutasks.InboxItem:
			err = a.PasuTasks.CanReplayInbox(r.Context(), p, v, op == "acceptPasuInboxHandoff")
			if err == nil && op == "delegatePasuInboxHandoff" {
				err = a.PasuTasks.CanReplayDelegation(r.Context(), p, pasuID(r, "inbox_id"), v.TaskID)
			}
		case pasuassist.Plan:
			err = a.PasuAssistant.CanReplayPlan(r.Context(), p, v.ID)
		case pasuassist.RunView:
			err = a.PasuAssistant.CanReplayRun(r.Context(), p, v.ID)
		default:
			err = domain.NotFound("receipt")
		}
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, res.Status, res.Body)
}

func (a *App) pasuLimit(r *http.Request) (int, error) {
	ctx := r.Context()
	cap, err := a.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return 0, err
	}
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		n, err := a.intSetting(ctx, "api.page_size")
		return min(n, cap), err
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < domain.APIPageSizeMin || n > cap {
		return 0, domain.Invalid("limit", "choose a positive limit up to api.max_page_size")
	}
	return n, nil
}

// Preserve presence before decoding into Go zero values. Only explicitly
// nullable references can be null; omitted fields still receive normal defaults.
func decodePasu(r *http.Request, dst any, nullable ...string) (map[string]json.RawMessage, error) {
	var raw json.RawMessage
	if err := decodePasuFields(http.MaxBytesReader(nil, r.Body, 1<<20), &raw); err != nil {
		return nil, err
	}
	return decodePasuObject(raw, dst, nullable...)
}

func decodePasuObject(raw json.RawMessage, dst any, nullable ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, domain.Invalid("body", "provide one JSON object")
	}
	for key, value := range fields {
		// encoding/json matches tag names case-insensitively; this contract does not.
		if key != strings.ToLower(key) {
			return nil, domain.Invalid("body", "provide only the documented Pasu fields")
		}
		if bytes.Equal(value, []byte("null")) && !slices.Contains(nullable, key) {
			return nil, domain.Invalid(key, "null is not allowed for this field")
		}
	}
	if err := decodePasuFields(bytes.NewReader(raw), dst); err != nil {
		return nil, err
	}
	return fields, nil
}

func decodePasuFields(r io.Reader, dst any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.Invalid("body", "provide only the documented Pasu fields")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return domain.Invalid("body", "provide one JSON object")
	}
	return nil
}

func (a *App) pasuTaskList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	f := pasutasks.TaskQuery{Cursor: domain.ID(q.Get("cursor")), Limit: size,
		State: q.Get("state"), Priority: q.Get("priority"), Assignment: q.Get("assignment"),
		Lane: q.Get("lane"), Assignee: optionalPasuID(q.Get("assignee_id"))}
	switch q.Get("scope") {
	case "", "firm":
	case "mine":
		f.Mine = true
	default:
		writeErr(w, domain.Invalid("scope", "choose mine or firm"))
		return
	}
	if raw := q.Get("matter_id"); raw != "" {
		id := domain.ID(raw)
		f.Matter = &id
	}
	v, err := a.PasuTasks.List(r.Context(), p, f)
	pasuResult(w, v, err)
}

func (a *App) pasuTaskCreate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasutasks.Draft
	fields, err := decodePasu(r, &in, "matter_id", "assignee_id")
	if err != nil {
		writeErr(w, err)
		return
	}
	if fields["lane"] != nil && strings.TrimSpace(in.Lane) == "" {
		writeErr(w, domain.Invalid("lane", "omit the lane to use the default, or provide a nonempty lane"))
		return
	}
	if fields["priority"] != nil && in.Priority == "" {
		writeErr(w, domain.Invalid("priority", "omit the priority to use the default, or provide a valid priority"))
		return
	}
	pasuWrite(a, w, r, p, "createPasuTask", in, func(ctx context.Context) (int, pasutasks.Task, error) {
		value, err := a.PasuTasks.Create(ctx, p, in)
		return http.StatusCreated, value, err
	})
}

func (a *App) pasuTaskGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Get(r.Context(), p, pasuID(r, "task_id"))
	pasuResult(w, v, err)
}

func (a *App) pasuTaskEdit(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasutasks.Edit
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "updatePasuTask", in, func(ctx context.Context) (int, pasutasks.Task, error) {
		value, err := a.PasuTasks.Update(ctx, p, pasuID(r, "task_id"), in)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuTaskAssign(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Version    int64           `json:"version"`
		AssigneeID json.RawMessage `json:"assignee_id"`
	}
	if _, err := decodePasu(r, &in, "assignee_id"); err != nil {
		writeErr(w, err)
		return
	}
	var assignee *domain.ID
	if len(in.AssigneeID) == 0 || json.Unmarshal(in.AssigneeID, &assignee) != nil {
		writeErr(w, domain.Invalid("assignee_id", "supply a user ID or null"))
		return
	}
	normalized := struct {
		Version  int64
		Assignee *domain.ID
	}{in.Version, assignee}
	pasuWrite(a, w, r, p, "assignPasuTask", normalized, func(ctx context.Context) (int, pasutasks.Task, error) {
		value, err := a.PasuTasks.Assign(ctx, p, pasuID(r, "task_id"), in.Version, assignee)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuTaskArtifact(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Version  int64           `json:"version"`
		Artifact json.RawMessage `json:"artifact"`
	}
	if _, err := decodePasu(r, &in, "artifact"); err != nil {
		writeErr(w, err)
		return
	}
	var ref *pasutasks.Artifact
	if len(in.Artifact) == 0 {
		writeErr(w, domain.Invalid("artifact", "supply a file and version ID or null"))
		return
	}
	if !bytes.Equal(in.Artifact, []byte("null")) {
		if _, err := decodePasuObject(in.Artifact, &ref); err != nil {
			writeErr(w, err)
			return
		}
	}
	normalized := struct {
		Version  int64
		Artifact *pasutasks.Artifact
	}{in.Version, ref}
	pasuWrite(a, w, r, p, "linkPasuTaskArtifact", normalized, func(ctx context.Context) (int, pasutasks.Task, error) {
		value, err := a.PasuTasks.LinkArtifact(ctx, p, pasuID(r, "task_id"), in.Version, ref)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuTaskComments(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Comments(r.Context(), p, pasuID(r, "task_id"), domain.ID(r.URL.Query().Get("cursor")), size)
	pasuResult(w, v, err)
}

func (a *App) pasuTaskComment(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "commentOnPasuTask", in, func(ctx context.Context) (int, pasutasks.Comment, error) {
		value, err := a.PasuTasks.Comment(ctx, p, pasuID(r, "task_id"), in.Body)
		return http.StatusCreated, value, err
	})
}

func (a *App) pasuInboxList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	v, err := a.PasuTasks.Inbox(r.Context(), p, domain.ID(q.Get("recipient_id")), domain.ID(q.Get("cursor")), size)
	pasuResult(w, v, err)
}

func (a *App) pasuInboxSend(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in pasutasks.Handoff
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "sendPasuInboxHandoff", in, func(ctx context.Context) (int, pasutasks.InboxItem, error) {
		value, created, err := a.PasuTasks.Send(ctx, p, in)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		return status, value, err
	})
}

func (a *App) pasuInboxAccept(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Version int64 `json:"version"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "acceptPasuInboxHandoff", in, func(ctx context.Context) (int, pasutasks.InboxItem, error) {
		value, err := a.PasuTasks.Accept(ctx, p, pasuID(r, "inbox_id"), in.Version)
		return http.StatusOK, value, err
	})
}

func (a *App) pasuInboxDelegate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		RecipientID domain.ID `json:"recipient_id"`
		RequestKey  string    `json:"request_key"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	pasuWrite(a, w, r, p, "delegatePasuInboxHandoff", in, func(ctx context.Context) (int, pasutasks.InboxItem, error) {
		item, created, err := a.PasuTasks.Delegate(ctx, p, pasuID(r, "inbox_id"), in.RecipientID, in.RequestKey)
		if created {
			return http.StatusCreated, item, err
		}
		return http.StatusOK, item, err
	})
}
