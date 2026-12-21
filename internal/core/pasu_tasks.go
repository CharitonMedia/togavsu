package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

func (a *App) openPasuTasks() {
	a.PasuTasks = &pasutasks.Service{
		Pool: a.Pool, Audit: a.Audit, Access: access.Gate{Policy: a.Practice.Policy}, Now: a.now,
		RequireInbox:   func(ctx context.Context) error { return pasu.Require(ctx, a.Settings, pasu.KanbanInbox) },
		VerifyArtifact: a.verifyPasuArtifact,
	}
}

func (a *App) verifyPasuArtifact(ctx context.Context, p domain.Principal, matter *domain.ID, ref pasutasks.Artifact) error {
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:read") {
		return domain.NotFound("version")
	}
	file, err := a.Files.Get(ctx, p, ref.FileID)
	if err != nil {
		return err
	}
	if file.TrashedAt != nil || file.Library || !samePasuMatter(file.MatterID, matter) {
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
}

func pasuID(r *http.Request, key string) domain.ID { return domain.ID(r.PathValue(key)) }

func pasuResult(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func pasuCreated(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, value)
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

func decodePasu(r *http.Request, dst any) error {
	return decodePasuFields(http.MaxBytesReader(nil, r.Body, 1<<20), dst)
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
	f := pasutasks.TaskQuery{Cursor: domain.ID(q.Get("cursor")), Limit: size}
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Create(r.Context(), p, in)
	pasuCreated(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Update(r.Context(), p, pasuID(r, "task_id"), in)
	pasuResult(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	var assignee *domain.ID
	if len(in.AssigneeID) == 0 || json.Unmarshal(in.AssigneeID, &assignee) != nil {
		writeErr(w, domain.Invalid("assignee_id", "supply a user ID or null"))
		return
	}
	v, err := a.PasuTasks.Assign(r.Context(), p, pasuID(r, "task_id"), in.Version, assignee)
	pasuResult(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	var ref *pasutasks.Artifact
	if len(in.Artifact) == 0 || decodePasuFields(bytes.NewReader(in.Artifact), &ref) != nil {
		writeErr(w, domain.Invalid("artifact", "supply a file and version ID or null"))
		return
	}
	v, err := a.PasuTasks.LinkArtifact(r.Context(), p, pasuID(r, "task_id"), in.Version, ref)
	pasuResult(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Comment(r.Context(), p, pasuID(r, "task_id"), in.Body)
	pasuCreated(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, created, err := a.PasuTasks.Send(r.Context(), p, in)
	if created {
		pasuCreated(w, v, err)
		return
	}
	pasuResult(w, v, err)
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
	if err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.PasuTasks.Accept(r.Context(), p, pasuID(r, "inbox_id"), in.Version)
	pasuResult(w, v, err)
}
