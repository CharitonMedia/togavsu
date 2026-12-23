package core

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// PASU-10: Firm-owned shared project workspaces.
// A matter or general-office engagement shares one canonical context (selected
// native document versions, versioned shared instructions, entity organization,
// explicit authorized related-matter links, shared project conversation, and
// linked canonical Pasu tasks) without duplicating files or exposing private
// threads, personal inboxes, or personal boards.

func (a *App) pasuProjectRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/projects", a.pasuProjectList)
	m.HandleFunc("POST /api/v1/pasu/projects", a.pasuProjectCreate)
	m.HandleFunc("GET /api/v1/pasu/projects/{project_id}", a.pasuProjectGet)
	m.HandleFunc("PATCH /api/v1/pasu/projects/{project_id}", a.pasuProjectUpdate)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/entities", a.pasuProjectAddEntity)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/related-matters", a.pasuProjectLinkRelatedMatter)
	m.HandleFunc("DELETE /api/v1/pasu/projects/{project_id}/related-matters/{matter_id}", a.pasuProjectUnlinkRelatedMatter)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/sources", a.pasuProjectLinkSource)
	m.HandleFunc("DELETE /api/v1/pasu/projects/{project_id}/sources/{source_id}", a.pasuProjectRemoveSource)
	m.HandleFunc("GET /api/v1/pasu/projects/{project_id}/messages", a.pasuProjectListMessages)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/messages", a.pasuProjectPostMessage)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/tasks", a.pasuProjectLinkTask)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/tasks/{task_id}/handoff", a.pasuProjectHandoffTask)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/chats", a.pasuProjectLaunchChat)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/runs", a.pasuProjectRunAssistant)
	m.HandleFunc("GET /api/v1/pasu/projects/{project_id}/drafts", a.pasuProjectListDrafts)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/drafts/{draft_id}/resume", a.pasuProjectResumeDraft)
	m.HandleFunc("POST /api/v1/pasu/projects/{project_id}/drafts/{draft_id}/promote", a.pasuProjectPromoteDraft)
}

func (a *App) pasuProjectGuard(p domain.Principal, write bool) error {
	if err := pasutasks.RequireStaff(p); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken {
		scope := "pasu_projects:read"
		if write {
			scope = "pasu_projects:write"
		}
		if !slices.Contains(p.Scopes, scope) {
			return domain.Forbidden("missing Pasu operation scope: " + scope)
		}
	}
	return nil
}

func pasuProjectFormatTime(us int64) string {
	var zero int64
	if us == zero {
		return ""
	}
	return domain.FormatUTC(time.UnixMicro(us))
}

func pasuProjectParseVersionQuery(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("version"))
	if raw == "" {
		return 0, domain.Invalid("version", "supply the current project version")
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < domain.PasuProjectVersionInitial {
		return 0, domain.Invalid("version", "version must be a positive integer")
	}
	return int64(v), nil
}

func (a *App) pasuProjectPageLimit(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return domain.PasuProjectDefaultPageLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < oneTask || n > domain.PasuProjectMaxPageLimit {
		return 0, domain.Invalid("limit", "limit must be between 1 and 200")
	}
	return n, nil
}

func (a *App) pasuProjectCanSeeMatter(ctx context.Context, p domain.Principal, matterID domain.ID) error {
	gate := access.Gate{Policy: a.Practice.Policy}
	if err := gate.VisibleMatter(ctx, p, matterID); err != nil {
		return domain.NotFound("matter")
	}
	return nil
}

func (a *App) pasuProjectCheckAccess(ctx context.Context, p domain.Principal, rec *pasuProjectRecord) error {
	if rec.ScopeKind == "matter" {
		mid, err := domain.ParseID(rec.MatterID)
		if err != nil {
			return domain.NotFound("project")
		}
		if err := a.pasuProjectCanSeeMatter(ctx, p, mid); err != nil {
			return domain.NotFound("project")
		}
	}
	return nil
}

func pasuProjectHasEntity(rec *pasuProjectRecord, id domain.ID) bool {
	if id == "" {
		return true
	}
	for _, eg := range rec.EntityGroups {
		if eg.ID == id {
			return true
		}
	}
	return false
}

func pasuProjectHasRelatedMatter(rec *pasuProjectRecord, matterID domain.ID) bool {
	for _, rm := range rec.RelatedMatters {
		if rm.MatterID == matterID {
			return true
		}
	}
	return false
}

func pasuProjectTaskAllowed(rec *pasuProjectRecord, task pasutasks.Task) bool {
	if rec.ScopeKind == "matter" {
		return task.MatterID != nil && (string(*task.MatterID) == rec.MatterID || pasuProjectHasRelatedMatter(rec, *task.MatterID))
	}
	return task.MatterID == nil || pasuProjectHasRelatedMatter(rec, *task.MatterID)
}

func (a *App) pasuProjectAuthorizeFile(ctx context.Context, p domain.Principal, rec *pasuProjectRecord, fileID, versionID domain.ID) (pasuProjectSourceRef, error) {
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:read") {
		return pasuProjectSourceRef{}, domain.Forbidden("missing scope files:read")
	}
	file, err := a.Files.Get(ctx, p, fileID)
	if err != nil {
		return pasuProjectSourceRef{}, err
	}
	if file.TrashedAt != nil {
		return pasuProjectSourceRef{}, domain.NotFound("file")
	}
	// Enforce strict scope boundary: matter workspaces only admit native files
	// from the project's own matter or an explicitly linked, authorized related
	// matter; general office workspaces admit library files or explicitly linked
	// related-matter files — never unlinked cross-matter documents.
	if file.MatterID != nil {
		allowed := rec.ScopeKind == "matter" && string(*file.MatterID) == rec.MatterID
		if !allowed && pasuProjectHasRelatedMatter(rec, *file.MatterID) {
			if err := a.pasuProjectCanSeeMatter(ctx, p, *file.MatterID); err == nil {
				allowed = true
			}
		}
		if !allowed {
			return pasuProjectSourceRef{}, domain.Forbidden("document belongs to an unlinked matter; link the related matter explicitly first")
		}
	} else if !file.Library {
		return pasuProjectSourceRef{}, domain.Forbidden("only authorized matter or firm library files can be linked to a shared project")
	}
	if versionID == "" {
		if file.CurrentVersionID == nil {
			return pasuProjectSourceRef{}, domain.Invalid("version_id", "file has no current version")
		}
		versionID = *file.CurrentVersionID
	}
	ver, err := a.Files.Version(ctx, p, fileID, versionID)
	if err != nil {
		return pasuProjectSourceRef{}, err
	}
	if ver.Quarantined {
		return pasuProjectSourceRef{}, domain.NotFound("version")
	}
	matterStr := ""
	if file.MatterID != nil {
		matterStr = string(*file.MatterID)
	}
	var folderID domain.ID
	if file.FolderID != nil {
		folderID = *file.FolderID
	}
	return pasuProjectSourceRef{
		FileID:    file.ID,
		VersionID: ver.ID,
		MatterID:  matterStr,
		FolderID:  folderID,
		FileName:  file.Name,
		MediaType: ver.MediaType,
	}, nil
}

type pasuProjectSummaryView struct {
	ID                  domain.ID `json:"id"`
	Version             int64     `json:"version"`
	ScopeKind           string    `json:"scope_kind"`
	MatterID            string    `json:"matter_id,omitempty"`
	Title               string    `json:"title"`
	InstructionRevision int64     `json:"instruction_revision"`
	Archived            bool      `json:"archived"`
	CreatedBy           domain.ID `json:"created_by"`
	UpdatedBy           domain.ID `json:"updated_by"`
	CreatedAt           string    `json:"created_at"`
	UpdatedAt           string    `json:"updated_at"`
}

type pasuProjectEntityView struct {
	ID        domain.ID `json:"id"`
	Name      string    `json:"name"`
	FolderID  domain.ID `json:"folder_id,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	CreatedBy domain.ID `json:"created_by"`
	CreatedAt string    `json:"created_at"`
}

type pasuProjectInstructionVersionView struct {
	Revision  int64     `json:"revision"`
	SHA256    string    `json:"sha256"`
	Content   string    `json:"content"`
	Note      string    `json:"note,omitempty"`
	UpdatedBy domain.ID `json:"updated_by"`
	UpdatedAt string    `json:"updated_at"`
}

type pasuProjectRelatedMatterView struct {
	MatterID domain.ID `json:"matter_id"`
	Reason   string    `json:"reason,omitempty"`
	LinkedBy domain.ID `json:"linked_by"`
	LinkedAt string    `json:"linked_at"`
}

type pasuProjectSourceVersionView struct {
	VersionID domain.ID `json:"version_id"`
	UpdatedBy domain.ID `json:"updated_by"`
	UpdatedAt string    `json:"updated_at"`
	Note      string    `json:"note,omitempty"`
}

type pasuProjectSourceView struct {
	ID            domain.ID                      `json:"id"`
	FileID        domain.ID                      `json:"file_id"`
	VersionID     domain.ID                      `json:"version_id"`
	MatterID      string                         `json:"matter_id,omitempty"`
	FolderID      domain.ID                      `json:"folder_id,omitempty"`
	EntityGroupID domain.ID                      `json:"entity_group_id,omitempty"`
	FileName      string                         `json:"file_name"`
	MediaType     string                         `json:"media_type"`
	Note          string                         `json:"note,omitempty"`
	SelectedBy    domain.ID                      `json:"selected_by"`
	SelectedAt    string                         `json:"selected_at"`
	UpdatedBy     domain.ID                      `json:"updated_by"`
	UpdatedAt     string                         `json:"updated_at"`
	History       []pasuProjectSourceVersionView `json:"history"`
}

type pasuProjectTaskView struct {
	TaskID        domain.ID      `json:"task_id"`
	EntityGroupID domain.ID      `json:"entity_group_id,omitempty"`
	LinkedBy      domain.ID      `json:"linked_by"`
	LinkedAt      string         `json:"linked_at"`
	Task          pasutasks.Task `json:"task"`
}

type pasuProjectMessageView struct {
	ID                  domain.ID   `json:"id"`
	AuthorID            domain.ID   `json:"author_id"`
	Body                string      `json:"body"`
	EntityGroupID       domain.ID   `json:"entity_group_id,omitempty"`
	SourceIDs           []domain.ID `json:"source_ids"`
	TaskID              domain.ID   `json:"task_id,omitempty"`
	InstructionRevision int64       `json:"instruction_revision"`
	CreatedAt           string      `json:"created_at"`
}

type pasuProjectView struct {
	ID                   domain.ID                           `json:"id"`
	Version              int64                               `json:"version"`
	ScopeKind            string                              `json:"scope_kind"`
	MatterID             string                              `json:"matter_id,omitempty"`
	Title                string                              `json:"title"`
	Description          string                              `json:"description,omitempty"`
	EntityGroups         []pasuProjectEntityView             `json:"entity_groups"`
	Instructions         string                              `json:"instructions"`
	InstructionRevision  int64                               `json:"instruction_revision"`
	InstructionSHA256    string                              `json:"instruction_sha256,omitempty"`
	InstructionUpdatedBy domain.ID                           `json:"instruction_updated_by,omitempty"`
	InstructionUpdatedAt string                              `json:"instruction_updated_at,omitempty"`
	InstructionHistory   []pasuProjectInstructionVersionView `json:"instruction_history"`
	RelatedMatters       []pasuProjectRelatedMatterView      `json:"related_matters"`
	Sources              []pasuProjectSourceView             `json:"sources"`
	Tasks                []pasuProjectTaskView               `json:"tasks"`
	Drafts               []pasuProjectDraftView              `json:"drafts"`
	MessageCount         int                                 `json:"message_count"`
	Archived             bool                                `json:"archived"`
	CreatedBy            domain.ID                           `json:"created_by"`
	UpdatedBy            domain.ID                           `json:"updated_by"`
	CreatedAt            string                              `json:"created_at"`
	UpdatedAt            string                              `json:"updated_at"`
}

func (a *App) pasuProjectHydrate(ctx context.Context, p domain.Principal, rec pasuProjectRecord) pasuProjectView {
	// A write-only API token without pasu_projects:read cannot recover stored
	// instructions, instruction history, sources, tasks, or draft contents
	// through write responses such as PATCH.
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_projects:read") {
		return pasuProjectView{
			ID:                  rec.ID,
			Version:             rec.Version,
			ScopeKind:           rec.ScopeKind,
			MatterID:            rec.MatterID,
			Title:               rec.Title,
			EntityGroups:        []pasuProjectEntityView{},
			Instructions:        "",
			InstructionRevision: rec.InstructionRevision,
			InstructionHistory:  []pasuProjectInstructionVersionView{},
			RelatedMatters:      []pasuProjectRelatedMatterView{},
			Sources:             []pasuProjectSourceView{},
			Tasks:               []pasuProjectTaskView{},
			Drafts:              []pasuProjectDraftView{},
			MessageCount:        len(rec.Messages),
			Archived:            rec.Archived,
			CreatedBy:           rec.CreatedBy,
			UpdatedBy:           rec.UpdatedBy,
			CreatedAt:           pasuProjectFormatTime(rec.CreatedAt),
			UpdatedAt:           pasuProjectFormatTime(rec.UpdatedAt),
		}
	}
	entities := make([]pasuProjectEntityView, none, len(rec.EntityGroups))
	for _, eg := range rec.EntityGroups {
		entities = append(entities, pasuProjectEntityView{
			ID:        eg.ID,
			Name:      eg.Name,
			FolderID:  eg.FolderID,
			Notes:     eg.Notes,
			CreatedBy: eg.CreatedBy,
			CreatedAt: pasuProjectFormatTime(eg.CreatedAt),
		})
	}
	instHist := make([]pasuProjectInstructionVersionView, 0, len(rec.InstructionHistory))
	for _, h := range rec.InstructionHistory {
		instHist = append(instHist, pasuProjectInstructionVersionView{
			Revision:  h.Revision,
			SHA256:    h.SHA256,
			Content:   h.Content,
			Note:      h.Note,
			UpdatedBy: h.UpdatedBy,
			UpdatedAt: pasuProjectFormatTime(h.UpdatedAt),
		})
	}
	related := make([]pasuProjectRelatedMatterView, 0, len(rec.RelatedMatters))
	for _, rm := range rec.RelatedMatters {
		if a.pasuProjectCanSeeMatter(ctx, p, rm.MatterID) != nil {
			continue
		}
		related = append(related, pasuProjectRelatedMatterView{
			MatterID: rm.MatterID,
			Reason:   rm.Reason,
			LinkedBy: rm.LinkedBy,
			LinkedAt: pasuProjectFormatTime(rm.LinkedAt),
		})
	}
	sources := make([]pasuProjectSourceView, 0, len(rec.Sources))
	for _, src := range rec.Sources {
		// Revalidate live file and version accessibility on every read so revoked
		// or trashed native documents never leak metadata.
		live, err := a.pasuProjectAuthorizeFile(ctx, p, &rec, src.FileID, src.VersionID)
		if err != nil {
			continue
		}
		hist := make([]pasuProjectSourceVersionView, 0, len(src.History))
		for _, h := range src.History {
			hist = append(hist, pasuProjectSourceVersionView{
				VersionID: h.VersionID,
				UpdatedBy: h.UpdatedBy,
				UpdatedAt: pasuProjectFormatTime(h.UpdatedAt),
				Note:      h.Note,
			})
		}
		sources = append(sources, pasuProjectSourceView{
			ID:            src.ID,
			FileID:        src.FileID,
			VersionID:     src.VersionID,
			MatterID:      live.MatterID,
			FolderID:      live.FolderID,
			EntityGroupID: src.EntityGroupID,
			FileName:      live.FileName,
			MediaType:     live.MediaType,
			Note:          src.Note,
			SelectedBy:    src.SelectedBy,
			SelectedAt:    pasuProjectFormatTime(src.SelectedAt),
			UpdatedBy:     src.UpdatedBy,
			UpdatedAt:     pasuProjectFormatTime(src.UpdatedAt),
			History:       hist,
		})
	}
	tasks := make([]pasuProjectTaskView, 0, len(rec.Tasks))
	for _, tl := range rec.Tasks {
		task, err := a.PasuTasks.Get(ctx, p, tl.TaskID)
		if err != nil || !pasuProjectTaskAllowed(&rec, task) {
			continue
		}
		tasks = append(tasks, pasuProjectTaskView{
			TaskID:        tl.TaskID,
			EntityGroupID: tl.EntityGroupID,
			LinkedBy:      tl.LinkedBy,
			LinkedAt:      pasuProjectFormatTime(tl.LinkedAt),
			Task:          task,
		})
	}
	drafts := make([]pasuProjectDraftView, 0, len(rec.Drafts))
	for _, dr := range rec.Drafts {
		drafts = append(drafts, a.pasuProjectDraftViewFor(ctx, p, &rec, dr))
	}
	return pasuProjectView{
		ID:                   rec.ID,
		Version:              rec.Version,
		ScopeKind:            rec.ScopeKind,
		MatterID:             rec.MatterID,
		Title:                rec.Title,
		Description:          rec.Description,
		EntityGroups:         entities,
		Instructions:         rec.Instructions,
		InstructionRevision:  rec.InstructionRevision,
		InstructionSHA256:    rec.InstructionSHA256,
		InstructionUpdatedBy: rec.InstructionUpdatedBy,
		InstructionUpdatedAt: pasuProjectFormatTime(rec.InstructionUpdatedAt),
		InstructionHistory:   instHist,
		RelatedMatters:       related,
		Sources:              sources,
		Tasks:                tasks,
		Drafts:               drafts,
		MessageCount:         len(rec.Messages),
		Archived:             rec.Archived,
		CreatedBy:            rec.CreatedBy,
		UpdatedBy:            rec.UpdatedBy,
		CreatedAt:            pasuProjectFormatTime(rec.CreatedAt),
		UpdatedAt:            pasuProjectFormatTime(rec.UpdatedAt),
	}
}

func pasuProjectMessageToView(m pasuProjectMessage) pasuProjectMessageView {
	sids := slices.Clone(m.SourceIDs)
	if sids == nil {
		sids = []domain.ID{}
	}
	return pasuProjectMessageView{
		ID:                  m.ID,
		AuthorID:            m.AuthorID,
		Body:                m.Body,
		EntityGroupID:       m.EntityGroupID,
		SourceIDs:           sids,
		TaskID:              m.TaskID,
		InstructionRevision: m.InstructionRevision,
		CreatedAt:           pasuProjectFormatTime(m.CreatedAt),
	}
}

func (a *App) pasuProjectList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, false); err != nil {
		writeErr(w, err)
		return
	}
	limit, err := a.pasuProjectPageLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.pasuProjectRowsForContext(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, err := store.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	scopeFilter := strings.TrimSpace(r.URL.Query().Get("scope_kind"))
	matterFilter := strings.TrimSpace(r.URL.Query().Get("matter_id"))
	includeArchived := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("include_archived")), "true")
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))

	pastCursor := cursor == ""
	items := make([]pasuProjectSummaryView, 0)
	var nextCursor *string
	for _, e := range entries {
		if !pastCursor {
			if string(e.ID) == cursor {
				pastCursor = true
			}
			continue
		}
		if !includeArchived && e.Archived {
			continue
		}
		if scopeFilter != "" && e.ScopeKind != scopeFilter {
			continue
		}
		if matterFilter != "" && e.MatterID != matterFilter {
			continue
		}
		if e.ScopeKind == "matter" {
			mid, err := domain.ParseID(e.MatterID)
			if err != nil || a.pasuProjectCanSeeMatter(r.Context(), p, mid) != nil {
				continue
			}
		}
		if len(items) == limit {
			c := string(items[len(items)-oneTask].ID)
			nextCursor = &c
			break
		}
		items = append(items, pasuProjectSummaryView{
			ID:                  e.ID,
			Version:             e.Version,
			ScopeKind:           e.ScopeKind,
			MatterID:            e.MatterID,
			Title:               e.Title,
			InstructionRevision: e.InstructionRevision,
			Archived:            e.Archived,
			CreatedBy:           e.CreatedBy,
			UpdatedBy:           e.UpdatedBy,
			CreatedAt:           pasuProjectFormatTime(e.CreatedAt),
			UpdatedAt:           pasuProjectFormatTime(e.UpdatedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projects": items,
		"page":     map[string]any{"limit": limit, "next_cursor": nextCursor},
	})
}

func (a *App) pasuProjectCreate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		ScopeKind    string `json:"scope_kind"`
		MatterID     string `json:"matter_id"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		Instructions string `json:"instructions"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	scopeKind := strings.TrimSpace(in.ScopeKind)
	matterRaw := strings.TrimSpace(in.MatterID)
	if scopeKind == "" {
		if matterRaw != "" {
			scopeKind = "matter"
		} else {
			scopeKind = "office"
		}
	}
	if scopeKind != "matter" && scopeKind != "office" {
		writeErr(w, domain.Invalid("scope_kind", "scope_kind must be matter or office"))
		return
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || utf8.RuneCountInString(title) > domain.PasuProjectTitleMaxChars {
		writeErr(w, domain.Invalid("title", "provide a project title between 1 and 160 characters"))
		return
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > domain.PasuProjectDescMaxChars {
		writeErr(w, domain.Invalid("description", "project description exceeds maximum length"))
		return
	}
	inst := strings.TrimSpace(in.Instructions)
	if utf8.RuneCountInString(inst) > domain.PasuProjectInstructionsMaxChars {
		writeErr(w, domain.Invalid("instructions", "project instructions exceed maximum length"))
		return
	}
	if scopeKind == "matter" {
		if matterRaw == "" {
			writeErr(w, domain.Invalid("matter_id", "a matter workspace requires matter_id"))
			return
		}
		mid, err := domain.ParseID(matterRaw)
		if err != nil {
			writeErr(w, domain.Invalid("matter_id", "supply a valid matter_id"))
			return
		}
		if err := a.pasuProjectCanSeeMatter(r.Context(), p, mid); err != nil {
			writeErr(w, err)
			return
		}
		if err := a.requireNewPasuMatter(r.Context(), mid); err != nil {
			writeErr(w, err)
			return
		}
		matterRaw = string(mid)
	} else if matterRaw != "" {
		writeErr(w, domain.Invalid("matter_id", "an office workspace cannot set matter_id"))
		return
	}
	id, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	at := domain.UnixMicroUTC(a.now())
	rec := pasuProjectRecord{
		ID:          id,
		Version:     int64(domain.PasuProjectVersionInitial),
		ScopeKind:   scopeKind,
		MatterID:    matterRaw,
		Title:       title,
		Description: desc,
		CreatedBy:   p.UserID,
		UpdatedBy:   p.UserID,
		CreatedAt:   at,
		UpdatedAt:   at,
	}
	if inst != "" {
		sum := pasuProjectSHA256(inst)
		rec.Instructions = inst
		rec.InstructionRevision = int64(domain.PasuProjectVersionInitial)
		rec.InstructionSHA256 = sum
		rec.InstructionUpdatedBy = p.UserID
		rec.InstructionUpdatedAt = at
		rec.InstructionHistory = []pasuProjectInstructionVersion{{
			Revision:  rec.InstructionRevision,
			SHA256:    sum,
			Content:   inst,
			Note:      "initial",
			UpdatedBy: p.UserID,
			UpdatedAt: at,
		}}
	}
	var saved pasuProjectRecord
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.createProject(ctx, p.UserID, rec)
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "created",
			New:      saved.ScopeKind,
			Reason:   saved.Title,
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, false); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	store, err := a.pasuProjectRowsForContext(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, found, err := store.getProject(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("project"))
		return
	}
	if err := a.pasuProjectCheckAccess(r.Context(), p, &rec); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuProjectHydrate(r.Context(), p, rec))
}

func (a *App) pasuProjectUpdate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Version         int64   `json:"version"`
		Title           *string `json:"title"`
		Description     *string `json:"description"`
		Instructions    *string `json:"instructions"`
		InstructionNote string  `json:"instruction_note"`
		Archived        *bool   `json:"archived"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < int64(domain.PasuProjectVersionInitial) {
		writeErr(w, domain.Invalid("version", "supply the current project version"))
		return
	}
	note := strings.TrimSpace(in.InstructionNote)
	if utf8.RuneCountInString(note) > domain.PasuProjectNoteMaxChars {
		writeErr(w, domain.Invalid("instruction_note", "instruction note exceeds maximum length"))
		return
	}
	var saved pasuProjectRecord
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		var changes []audit.Change
		saved, err = store.modifyProject(ctx, p.UserID, id, in.Version, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if in.Title != nil {
				t := strings.TrimSpace(*in.Title)
				if t == "" || utf8.RuneCountInString(t) > domain.PasuProjectTitleMaxChars {
					return domain.Invalid("title", "provide a project title between 1 and 160 characters")
				}
				if t != rec.Title {
					changes = append(changes, audit.Change{Entity: "pasu_project", EntityID: rec.ID, Field: "title", Old: rec.Title, New: t})
					rec.Title = t
				}
			}
			if in.Description != nil {
				d := strings.TrimSpace(*in.Description)
				if utf8.RuneCountInString(d) > domain.PasuProjectDescMaxChars {
					return domain.Invalid("description", "project description exceeds maximum length")
				}
				if d != rec.Description {
					changes = append(changes, audit.Change{Entity: "pasu_project", EntityID: rec.ID, Field: "description", Old: rec.Description, New: d})
					rec.Description = d
				}
			}
			if in.Instructions != nil {
				inst := strings.TrimSpace(*in.Instructions)
				if utf8.RuneCountInString(inst) > domain.PasuProjectInstructionsMaxChars {
					return domain.Invalid("instructions", "project instructions exceed maximum length")
				}
				oldRev := pasuInt64String(rec.InstructionRevision)
				at := domain.UnixMicroUTC(a.now())
				sum := pasuProjectSHA256(inst)
				rec.Instructions = inst
				rec.InstructionRevision += int64(oneTask)
				rec.InstructionSHA256 = sum
				rec.InstructionUpdatedBy = p.UserID
				rec.InstructionUpdatedAt = at
				rec.InstructionHistory = append(rec.InstructionHistory, pasuProjectInstructionVersion{
					Revision:  rec.InstructionRevision,
					SHA256:    sum,
					Content:   inst,
					Note:      note,
					UpdatedBy: p.UserID,
					UpdatedAt: at,
				})
				if len(rec.InstructionHistory) > domain.PasuProjectHistoryMax {
					rec.InstructionHistory = rec.InstructionHistory[len(rec.InstructionHistory)-domain.PasuProjectHistoryMax:]
				}
				changes = append(changes, audit.Change{
					Entity:   "pasu_project",
					EntityID: rec.ID,
					Field:    "instructions",
					Old:      oldRev,
					New:      pasuInt64String(rec.InstructionRevision),
					Reason:   note,
				})
			}
			if in.Archived != nil && *in.Archived != rec.Archived {
				changes = append(changes, audit.Change{
					Entity:   "pasu_project",
					EntityID: rec.ID,
					Field:    "archived",
					Old:      strconv.FormatBool(rec.Archived),
					New:      strconv.FormatBool(*in.Archived),
				})
				rec.Archived = *in.Archived
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, ch := range changes {
			if _, err := a.Audit.Record(ctx, p, ch); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectAddEntity(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Version  int64     `json:"version"`
		Name     string    `json:"name"`
		FolderID domain.ID `json:"folder_id"`
		Notes    string    `json:"notes"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < int64(domain.PasuProjectVersionInitial) {
		writeErr(w, domain.Invalid("version", "supply the current project version"))
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > domain.PasuProjectEntityNameMaxChars {
		writeErr(w, domain.Invalid("name", "provide an entity name between 1 and 120 characters"))
		return
	}
	notes := strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(notes) > domain.PasuProjectNoteMaxChars {
		writeErr(w, domain.Invalid("notes", "entity notes exceed maximum length"))
		return
	}
	var saved pasuProjectRecord
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, in.Version, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if len(rec.EntityGroups) >= domain.PasuProjectMaxEntities {
				return domain.Invalid("entities", "project entity limit reached")
			}
			if in.FolderID != "" {
				if rec.ScopeKind != "matter" {
					return domain.Invalid("folder_id", "an office workspace cannot pin a matter folder")
				}
				folder, err := a.Files.GetFolder(ctx, p, in.FolderID)
				if err != nil || string(folder.MatterID) != rec.MatterID {
					return domain.NotFound("folder")
				}
			}
			egID, err := domain.NewID()
			if err != nil {
				return err
			}
			rec.EntityGroups = append(rec.EntityGroups, pasuProjectEntityGroup{
				ID:        egID,
				Name:      name,
				FolderID:  in.FolderID,
				Notes:     notes,
				CreatedBy: p.UserID,
				CreatedAt: domain.UnixMicroUTC(a.now()),
			})
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "entity_group",
			New:      name,
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectLinkRelatedMatter(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Version  int64     `json:"version"`
		MatterID domain.ID `json:"matter_id"`
		Reason   string    `json:"reason"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < int64(domain.PasuProjectVersionInitial) {
		writeErr(w, domain.Invalid("version", "supply the current project version"))
		return
	}
	if in.MatterID == "" {
		writeErr(w, domain.Invalid("matter_id", "supply a related matter_id"))
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > domain.PasuProjectNoteMaxChars {
		writeErr(w, domain.Invalid("reason", "related matter reason exceeds maximum length"))
		return
	}
	if err := a.pasuProjectCanSeeMatter(r.Context(), p, in.MatterID); err != nil {
		writeErr(w, err)
		return
	}
	var saved pasuProjectRecord
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, in.Version, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if rec.ScopeKind == "matter" && string(in.MatterID) == rec.MatterID {
				return domain.Invalid("matter_id", "a matter workspace already owns its primary matter")
			}
			if pasuProjectHasRelatedMatter(rec, in.MatterID) {
				return domain.Conflict("this related matter is already linked")
			}
			if len(rec.RelatedMatters) >= domain.PasuProjectMaxRelatedMatters {
				return domain.Invalid("related_matters", "related matter link limit reached")
			}
			rec.RelatedMatters = append(rec.RelatedMatters, pasuProjectRelatedMatter{
				MatterID: in.MatterID,
				Reason:   reason,
				LinkedBy: p.UserID,
				LinkedAt: domain.UnixMicroUTC(a.now()),
			})
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "related_matter",
			New:      string(in.MatterID),
			Reason:   reason,
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectUnlinkRelatedMatter(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	matterID, err := domain.ParseID(r.PathValue("matter_id"))
	if err != nil {
		writeErr(w, domain.NotFound("matter"))
		return
	}
	ver, err := pasuProjectParseVersionQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var saved pasuProjectRecord
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, ver, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			var idx int
			found := false
			for i, rm := range rec.RelatedMatters {
				if rm.MatterID == matterID {
					idx = i
					found = true
					break
				}
			}
			if !found {
				return domain.NotFound("related_matter")
			}
			rec.RelatedMatters = slices.Delete(rec.RelatedMatters, idx, idx+oneTask)
			// Detach task references belonging to the unlinked related matter
			// while leaving the canonical Pasu tasks untouched.
			if len(rec.Tasks) > none {
				kept := rec.Tasks[:none]
				for _, tl := range rec.Tasks {
					task, tErr := a.PasuTasks.Scope(ctx, p, tl.TaskID)
					if tErr == nil && task.MatterID != nil && *task.MatterID == matterID && string(matterID) != rec.MatterID {
						continue
					}
					kept = append(kept, tl)
				}
				rec.Tasks = kept
			}
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "related_matter",
			Old:      string(matterID),
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectLinkSource(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Version       int64     `json:"version"`
		FileID        domain.ID `json:"file_id"`
		VersionID     domain.ID `json:"version_id"`
		EntityGroupID domain.ID `json:"entity_group_id"`
		Note          string    `json:"note"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < int64(domain.PasuProjectVersionInitial) {
		writeErr(w, domain.Invalid("version", "supply the current project version"))
		return
	}
	if in.FileID == "" {
		writeErr(w, domain.Invalid("file_id", "supply an authorized native file_id"))
		return
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > domain.PasuProjectNoteMaxChars {
		writeErr(w, domain.Invalid("note", "source note exceeds maximum length"))
		return
	}
	var (
		saved      pasuProjectRecord
		createdNew bool
		oldVer     string
		newVer     string
	)
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, in.Version, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if !pasuProjectHasEntity(rec, in.EntityGroupID) {
				return domain.NotFound("entity_group")
			}
			verified, err := a.pasuProjectAuthorizeFile(ctx, p, rec, in.FileID, in.VersionID)
			if err != nil {
				return err
			}
			at := domain.UnixMicroUTC(a.now())
			for i := range rec.Sources {
				if rec.Sources[i].FileID == verified.FileID {
					oldVer = string(rec.Sources[i].VersionID)
					newVer = string(verified.VersionID)
					rec.Sources[i].VersionID = verified.VersionID
					rec.Sources[i].MatterID = verified.MatterID
					rec.Sources[i].FolderID = verified.FolderID
					rec.Sources[i].FileName = verified.FileName
					rec.Sources[i].MediaType = verified.MediaType
					if in.EntityGroupID != "" {
						rec.Sources[i].EntityGroupID = in.EntityGroupID
					}
					if note != "" {
						rec.Sources[i].Note = note
					}
					rec.Sources[i].UpdatedBy = p.UserID
					rec.Sources[i].UpdatedAt = at
					rec.Sources[i].History = append(rec.Sources[i].History, pasuProjectSourceVersionRef{
						VersionID: verified.VersionID,
						UpdatedBy: p.UserID,
						UpdatedAt: at,
						Note:      note,
					})
					if len(rec.Sources[i].History) > domain.PasuProjectHistoryMax {
						rec.Sources[i].History = rec.Sources[i].History[len(rec.Sources[i].History)-domain.PasuProjectHistoryMax:]
					}
					return nil
				}
			}
			if len(rec.Sources) >= domain.PasuProjectMaxSources {
				return domain.Invalid("sources", "project source limit reached")
			}
			srcID, err := domain.NewID()
			if err != nil {
				return err
			}
			verified.ID = srcID
			verified.EntityGroupID = in.EntityGroupID
			verified.Note = note
			verified.SelectedBy = p.UserID
			verified.SelectedAt = at
			verified.UpdatedBy = p.UserID
			verified.UpdatedAt = at
			verified.History = []pasuProjectSourceVersionRef{{
				VersionID: verified.VersionID,
				UpdatedBy: p.UserID,
				UpdatedAt: at,
				Note:      note,
			}}
			rec.Sources = append(rec.Sources, verified)
			createdNew = true
			newVer = string(verified.VersionID)
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "source",
			Old:      oldVer,
			New:      string(in.FileID) + "@" + newVer,
			Reason:   note,
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	status := http.StatusOK
	if createdNew {
		status = http.StatusCreated
	}
	writeJSON(w, status, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectRemoveSource(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	sourceID, err := domain.ParseID(r.PathValue("source_id"))
	if err != nil {
		writeErr(w, domain.NotFound("source"))
		return
	}
	ver, err := pasuProjectParseVersionQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var (
		saved   pasuProjectRecord
		removed pasuProjectSourceRef
	)
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, ver, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			var idx int
			found := false
			for i, src := range rec.Sources {
				if src.ID == sourceID {
					idx = i
					removed = src
					found = true
					break
				}
			}
			if !found {
				return domain.NotFound("source")
			}
			rec.Sources = slices.Delete(rec.Sources, idx, idx+oneTask)
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "source",
			Old:      string(removed.FileID) + "@" + string(removed.VersionID),
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.pasuProjectHydrate(r.Context(), p, saved))
}

func (a *App) pasuProjectListMessages(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, false); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	limit, err := a.pasuProjectPageLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	store, err := a.pasuProjectRowsForContext(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, found, err := store.getProject(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("project"))
		return
	}
	if err := a.pasuProjectCheckAccess(r.Context(), p, &rec); err != nil {
		writeErr(w, err)
		return
	}
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	pastCursor := cursor == ""
	items := make([]pasuProjectMessageView, 0)
	var nextCursor *string
	for _, m := range rec.Messages {
		if !pastCursor {
			if string(m.ID) == cursor {
				pastCursor = true
			}
			continue
		}
		if len(items) == limit {
			c := string(items[len(items)-oneTask].ID)
			nextCursor = &c
			break
		}
		items = append(items, pasuProjectMessageToView(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": items,
		"page":     map[string]any{"limit": limit, "next_cursor": nextCursor},
	})
}

func (a *App) pasuProjectPostMessage(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Body          string      `json:"body"`
		EntityGroupID domain.ID   `json:"entity_group_id"`
		SourceIDs     []domain.ID `json:"source_ids"`
		TaskID        domain.ID   `json:"task_id"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	body := strings.TrimSpace(in.Body)
	if body == "" || utf8.RuneCountInString(body) > domain.PasuProjectMessageMaxChars {
		writeErr(w, domain.Invalid("body", "provide a message body between 1 and 16000 characters"))
		return
	}
	var msg pasuProjectMessage
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		var noVersion int64
		_, err = store.modifyProject(ctx, p.UserID, id, noVersion, false, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if !pasuProjectHasEntity(rec, in.EntityGroupID) {
				return domain.NotFound("entity_group")
			}
			for _, sid := range in.SourceIDs {
				found := false
				var ref pasuProjectSourceRef
				for _, s := range rec.Sources {
					if s.ID == sid {
						ref = s
						found = true
						break
					}
				}
				if !found {
					return domain.NotFound("source")
				}
				if ref.MatterID != "" {
					allowed := rec.ScopeKind == "matter" && ref.MatterID == rec.MatterID
					if !allowed {
						mid, parseErr := domain.ParseID(ref.MatterID)
						if parseErr != nil || !pasuProjectHasRelatedMatter(rec, mid) || a.pasuProjectCanSeeMatter(ctx, p, mid) != nil {
							return domain.Forbidden("source belongs to an unlinked or unauthorized matter")
						}
					}
				}
				if p.Source != domain.SourceAPIToken || slices.Contains(p.Scopes, "files:read") {
					if _, err := a.pasuProjectAuthorizeFile(ctx, p, rec, ref.FileID, ref.VersionID); err != nil {
						return err
					}
				}
			}
			if in.TaskID != "" {
				found := false
				for _, tl := range rec.Tasks {
					if tl.TaskID == in.TaskID {
						found = true
						break
					}
				}
				if !found {
					return domain.NotFound("task")
				}
			}
			msgID, err := domain.NewID()
			if err != nil {
				return err
			}
			msg = pasuProjectMessage{
				ID:                  msgID,
				AuthorID:            p.UserID,
				Body:                body,
				EntityGroupID:       in.EntityGroupID,
				SourceIDs:           slices.Clone(in.SourceIDs),
				TaskID:              in.TaskID,
				InstructionRevision: rec.InstructionRevision,
				CreatedAt:           domain.UnixMicroUTC(a.now()),
			}
			rec.Messages = append(rec.Messages, msg)
			if len(rec.Messages) > domain.PasuProjectMaxMessages {
				rec.Messages = rec.Messages[len(rec.Messages)-domain.PasuProjectMaxMessages:]
			}
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: id,
			Field:    "message",
			New:      string(msg.ID),
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pasuProjectMessageToView(msg))
}

func (a *App) pasuProjectLinkTask(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	var in struct {
		Version       int64      `json:"version"`
		TaskID        domain.ID  `json:"task_id"`
		Title         string     `json:"title"`
		Description   string     `json:"description"`
		AssigneeID    *domain.ID `json:"assignee_id"`
		Priority      string     `json:"priority"`
		DueOn         string     `json:"due_on"`
		EntityGroupID domain.ID  `json:"entity_group_id"`
		SourceID      domain.ID  `json:"source_id"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Version < int64(domain.PasuProjectVersionInitial) {
		writeErr(w, domain.Invalid("version", "supply the current project version"))
		return
	}
	var (
		saved      pasuProjectRecord
		linkedTask pasutasks.Task
	)
	includeTaskDoc := true
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		store, err := a.pasuProjectRowsForContext(ctx)
		if err != nil {
			return err
		}
		saved, err = store.modifyProject(ctx, p.UserID, id, in.Version, true, func(rec *pasuProjectRecord) error {
			if err := a.pasuProjectCheckAccess(ctx, p, rec); err != nil {
				return err
			}
			if !pasuProjectHasEntity(rec, in.EntityGroupID) {
				return domain.NotFound("entity_group")
			}
			var pinArtifact *pasutasks.Artifact
			if in.SourceID != "" {
				found := false
				for _, s := range rec.Sources {
					if s.ID == in.SourceID {
						pinArtifact = &pasutasks.Artifact{FileID: s.FileID, VersionID: s.VersionID}
						found = true
						break
					}
				}
				if !found {
					return domain.NotFound("source")
				}
			}
			if in.TaskID != "" {
				var existing pasutasks.Task
				var err error
				if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_tasks:read") {
					existing, err = a.PasuTasks.Scope(ctx, p, in.TaskID, "pasu_tasks:write")
					includeTaskDoc = false
				} else {
					existing, err = a.PasuTasks.Get(ctx, p, in.TaskID)
				}
				if err != nil {
					return err
				}
				// Verify task scope matches this project's matter or linked related matters.
				if !pasuProjectTaskAllowed(rec, existing) {
					return domain.Forbidden("task belongs to an unlinked matter")
				}
				linkedTask = existing
			} else {
				var mid *domain.ID
				if rec.ScopeKind == "matter" {
					parsed, err := domain.ParseID(rec.MatterID)
					if err != nil {
						return err
					}
					mid = &parsed
				}
				created, err := a.PasuTasks.Create(ctx, p, pasutasks.Draft{
					MatterID:    mid,
					AssigneeID:  in.AssigneeID,
					Title:       in.Title,
					Description: in.Description,
					Priority:    in.Priority,
					DueOn:       in.DueOn,
				})
				if err != nil {
					return err
				}
				linkedTask = created
			}
			if pinArtifact != nil {
				updated, err := a.PasuTasks.LinkArtifact(ctx, p, linkedTask.ID, linkedTask.Version, pinArtifact)
				if err != nil {
					return err
				}
				linkedTask = updated
			}
			for _, tl := range rec.Tasks {
				if tl.TaskID == linkedTask.ID {
					return nil
				}
			}
			if len(rec.Tasks) >= domain.PasuProjectMaxTasks {
				return domain.Invalid("tasks", "project task link limit reached")
			}
			rec.Tasks = append(rec.Tasks, pasuProjectTaskLink{
				TaskID:        linkedTask.ID,
				EntityGroupID: in.EntityGroupID,
				LinkedBy:      p.UserID,
				LinkedAt:      domain.UnixMicroUTC(a.now()),
			})
			return nil
		})
		if err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, p, audit.Change{
			Entity:   "pasu_project",
			EntityID: saved.ID,
			Field:    "task",
			New:      string(linkedTask.ID),
		})
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	resp := map[string]any{
		"project": a.pasuProjectHydrate(r.Context(), p, saved),
		"task_id": linkedTask.ID,
	}
	if includeTaskDoc {
		resp["task"] = linkedTask
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (a *App) pasuProjectHandoffTask(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuProjectGuard(p, true); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.ParseID(r.PathValue("project_id"))
	if err != nil {
		writeErr(w, domain.NotFound("project"))
		return
	}
	taskID, err := domain.ParseID(r.PathValue("task_id"))
	if err != nil {
		writeErr(w, domain.NotFound("task"))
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
	store, err := a.pasuProjectRowsForContext(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, found, err := store.getProject(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("project"))
		return
	}
	if err := a.pasuProjectCheckAccess(r.Context(), p, &rec); err != nil {
		writeErr(w, err)
		return
	}
	linked := false
	for _, tl := range rec.Tasks {
		if tl.TaskID == taskID {
			linked = true
			break
		}
	}
	if !linked {
		writeErr(w, domain.NotFound("task"))
		return
	}
	task, err := a.PasuTasks.Scope(r.Context(), p, taskID, "pasu_inbox:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !pasuProjectTaskAllowed(&rec, task) {
		writeErr(w, domain.Forbidden("task belongs to an unlinked matter"))
		return
	}
	item, created, err := a.PasuTasks.Send(r.Context(), p, pasutasks.Handoff{
		TaskID:      taskID,
		RecipientID: in.RecipientID,
		RequestKey:  in.RequestKey,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, item)
}
