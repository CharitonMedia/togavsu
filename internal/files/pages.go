package files

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

type fileRowView struct {
	FileView
	Folder       string
	Size         int64
	Versions     int
	VersionID    domain.ID
	Quarantined  bool
	Markdown     domain.ID
	MarkdownName string
	Doc          *DocStatus
	// Summary is the file's Doc Tender summary for the popup on its link; "" for none.
	Summary string
	// Attention is the file's open Doc Tender items: it shows Needs attention.
	Attention []DocFlag
	// SourceDay is an imported file's source date; "" when the source had none.
	SourceDay string
	// CategoryByStaff is true when a person set the category, so it isn't Doc Tender's.
	CategoryByStaff bool
}

type pageData struct {
	Title        string
	CSRF         string
	Admin        bool
	Error        string
	MatterID     domain.ID
	MatterNumber string
	MatterStatus string
	FolderID     domain.ID
	Folders      []FolderView
	Files        []fileRowView
	Trashed      bool
	Query        string
	ChunkBytes   int64
	MaxBytes     int64
	Backends     []BackendView
	Moves        []moveRowView
	Alerts       []Alert
	// Layout is the viewer's arrangement of the page's panels and its setup bar.
	Layout pagelayout.Arrangement
	// File page.
	File   *fileRowView
	Matter string
	Viewer *DocViewer
	Notice string
	// DocumentTypes is what a person at the firm can set the file's type to; CanType is
	// true for them. Everyone else reads the type as text.
	DocumentTypes []DocumentTypeOption
	CanType       bool
	Editable      bool
	// CanShare is true for a person at the firm, who may edit any file these pages show:
	// they get the Share with Client switch.
	CanShare bool
	// CanChange is true for a person at the firm who may change the page's file, or on
	// the matter's page its folders and files. They get the controls; a client gets none.
	CanChange bool
	// The file page's controls: the statuses and categories to choose from, the file's
	// matter's folders, and the matter picker for a move to another matter (CanMove).
	Statuses   []string
	Categories []CategoryOption
	Matters    practice.MatterLists
	CanMove    bool
	// VersionRows and HistoryRows are the file page's Versions and History panels.
	VersionRows []versionRow
	HistoryRows []historyRow
	// The matter's page: the open folder, and the link to the next page of files.
	Folder   *FolderView
	NextPage string
}

// IsType reports whether key is the document type set on the page's file.
func (d *pageData) IsType(key string) bool {
	return d.File != nil && d.File.DocumentTypeID != nil && *d.File.DocumentTypeID == key
}

type moveRowView struct {
	MoveView
	From, To, Label, Started string
}

var moveLabels = map[string]string{
	"running": "Copying", "stopped": "Stopped; resumes when the core restarts", "checking": "Checking",
	"awaiting_confirmation": "Checked; waiting for your confirmation", "completed": "Completed", "failed": "Failed; see storage alerts",
}

func csrfOf(r *http.Request) string {
	if c, err := r.Cookie(practice.CSRFCookie); err == nil {
		return c.Value
	}
	return ""
}

// render draws the named files screen inside the app shell.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, name string, data pageData) {
	h.renderPage(w, r, name, data, "")
}

func (h *Handler) renderPage(w http.ResponseWriter, r *http.Request, name string, data pageData, notice string) {
	var buf bytes.Buffer
	if err := h.Templates.ExecuteTemplate(&buf, name, &data); err != nil {
		http.Error(w, "Togavsu couldn't show this files page. Reload it and try again.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; frame-ancestors 'self'; base-uri 'none'")
	frame.Write(w, r, frame.Page{Title: data.Title, Area: "files", Body: template.HTML(buf.String()), Error: data.Error, Notice: notice,
		Scripts: []string{"/files/static/files.js"}})
}

func (h *Handler) pageError(w http.ResponseWriter, r *http.Request, err error) {
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeUnauthenticated {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if errors.As(err, &api) && api.Code == domain.CodeNotFound {
		http.NotFound(w, r)
		return
	}
	if errors.As(err, &api) && api.Code == domain.CodeForbidden {
		http.Error(w, api.Message, http.StatusForbidden)
		return
	}
	http.Error(w, "Togavsu hit an error on this files page. Reload it and try again. If it keeps failing, go back and use Report a problem at the bottom of the sidebar.", http.StatusInternalServerError)
}

// filePageError draws the file page's refusal inside the app shell: a file that does
// not exist and one the reader may not see get the same not-found message, so a refusal
// does not tell anyone the file is there.
func (h *Handler) filePageError(w http.ResponseWriter, r *http.Request, err error) {
	var api *domain.APIError
	if !errors.As(err, &api) || (api.Code != domain.CodeNotFound && api.Code != domain.CodeForbidden) {
		h.pageError(w, r, err)
		return
	}
	status, msg := http.StatusNotFound, "That file does not exist, or you do not have access to it."
	if api.Code == domain.CodeForbidden {
		status, msg = http.StatusForbidden, api.Message
	}
	frame.Write(w, r, frame.Page{Title: "File", Area: "files", Status: status, Error: msg})
}

// static serves files.js from the template tree.
func (h *Handler) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	types := map[string]string{"files.js": "text/javascript; charset=utf-8"}
	ct, ok := types[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := fs.ReadFile(h.FS, path.Clean(name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(body)
}

// matterPage is the matter's Files tab. Every row comes from Service.List, so roles
// and client scope apply exactly as they do to the API.
func (h *Handler) matterPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	ctx := r.Context()
	matterID := pathID(r, "matter_id")
	if _, err := domain.ParseID(string(matterID)); err != nil {
		http.NotFound(w, r)
		return
	}
	folders, err := h.Svc.Folders(ctx, p, matterID)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	m, err := h.Svc.dir.Matter(ctx, matterID)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	q := r.URL.Query()
	data := pageData{
		Title: "Files", CSRF: csrfOf(r), Admin: p.HasRole(domain.RoleAdmin), MatterID: matterID, MatterNumber: m.Number,
		MatterStatus: m.Status, CanShare: domain.FirmPerson(p), Folders: folders, Trashed: q.Get("trashed") == "true", Query: q.Get("q"),
	}
	lq := ListQuery{MatterID: matterID, Trashed: data.Trashed, Text: data.Query}
	if id := domain.ID(q.Get("folder_id")); id != "" {
		data.FolderID = id
		lq.FolderID = &id
	}
	if data.ChunkBytes, err = h.Svc.intSetting(ctx, "files.upload_chunk_bytes"); err != nil {
		h.pageError(w, r, err)
		return
	}
	if data.MaxBytes, err = h.Svc.intSetting(ctx, "files.max_upload_bytes"); err != nil {
		h.pageError(w, r, err)
		return
	}
	// One page of files at a time, at the firm's page size. The link to the next page
	// keeps the folder, search and trash choices.
	size, err := h.Svc.intSetting(ctx, "api.page_size")
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	lq.Limit, lq.Cursor = int(size), domain.ID(q.Get("cursor"))
	if lq.Cursor != "" {
		if _, err := domain.ParseID(string(lq.Cursor)); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	rows, next, err := h.Svc.List(ctx, p, lq)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	if next != "" {
		more := url.Values{"cursor": {string(next)}}
		for _, k := range []string{"folder_id", "trashed", "q"} {
			if v := q.Get(k); v != "" {
				more.Set(k, v)
			}
		}
		data.NextPage = "?" + more.Encode()
	}
	data.CanChange = domain.FirmPerson(p)
	names := map[domain.ID]string{}
	for i, f := range folders {
		names[f.ID] = f.Name
		if f.ID == data.FolderID {
			data.Folder = &folders[i]
		}
	}
	for _, f := range rows {
		row := fileRowView{FileView: f, MarkdownName: f.MarkdownName}
		if f.FolderID != nil {
			row.Folder = names[*f.FolderID]
		}
		vs, err := h.Svc.Versions(ctx, p, f.ID)
		if err != nil {
			h.pageError(w, r, err)
			return
		}
		row.Versions = len(vs)
		for _, v := range vs {
			if f.CurrentVersionID != nil && v.ID == *f.CurrentVersionID {
				row.Size, row.VersionID, row.Quarantined = v.SizeBytes, v.ID, v.Quarantined
			}
		}
		if rs, err := h.Svc.Renditions(ctx, p, f.ID); err == nil {
			for _, rd := range rs {
				if rd.Kind == "markdown" {
					row.Markdown = rd.ID
				}
			}
		}
		if h.DocStatus != nil {
			st, err := h.DocStatus(ctx, p, f.ID)
			var api *domain.APIError
			switch {
			case err == nil:
				row.Doc = &st
			case errors.As(err, &api) && api.Code == domain.CodeNotFound:
				// Doc Tender does not show this reader the file's state; the row stays.
			default:
				h.pageError(w, r, err)
				return
			}
		}
		data.Files = append(data.Files, row)
	}
	if err := h.addSummaries(ctx, p, data.Files); err != nil {
		h.pageError(w, r, err)
		return
	}
	back := viewPath("/practice/matters/"+string(matterID)+"/files", q, "folder_id", "trashed", "q", "cursor")
	if err := h.arrange(r, p, pagelayout.MatterFilesLayout(), back, &data); err != nil {
		h.pageError(w, r, err)
		return
	}
	if !data.CanChange {
		data.Layout.Panels = slices.DeleteFunc(data.Layout.Panels, func(pl pagelayout.Placed) bool {
			return pl.ID == pagelayout.PanelFilesUpload
		})
	}
	h.render(w, r, "matter_files.html", data)
}

// openFlags is the file's open Doc Tender items.
func openFlags(st *DocStatus) []DocFlag {
	if st == nil {
		return nil
	}
	var out []DocFlag
	for _, f := range st.Flags {
		if f.Open {
			out = append(out, f)
		}
	}
	return out
}

// addSummaries puts each row's Doc Tender summary on it, read in one batch as p.
func (h *Handler) addSummaries(ctx context.Context, p domain.Principal, rows []fileRowView) error {
	for i := range rows {
		rows[i].Attention = openFlags(rows[i].Doc)
	}
	if h.Summaries == nil || len(rows) == 0 {
		return nil
	}
	ids := make([]domain.ID, 0, len(rows))
	for _, f := range rows {
		ids = append(ids, f.ID)
	}
	sums, err := h.Summaries(ctx, p, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].Summary = sums[rows[i].ID]
	}
	return nil
}

// editableExt are the types the document editor opens (editor.editable).
var editableExt = map[string]bool{"docx": true, "doc": true, "odt": true, "rtf": true, "html": true, "htm": true, "md": true, "markdown": true, "txt": true}

// filePage is one file: its name with the summary popup, the summary itself, Doc
// Tender's state with what failed, the Process or Re-run button for admins and
// attorneys, and Open, Download and Edit, in panels each user arranges
// (pagelayout.FileLayout). Every read goes through the files service
// as p, so a role, client scope or attorney-only hides the page exactly as it hides the file.
func (h *Handler) filePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.filePageError(w, r, err)
		return
	}
	ctx := r.Context()
	id := pathID(r, "file_id")
	if _, err := domain.ParseID(string(id)); err != nil {
		h.filePageError(w, r, domain.NotFound("file"))
		return
	}
	f, err := h.Svc.Get(ctx, p, id)
	if err != nil {
		h.filePageError(w, r, err)
		return
	}
	row := fileRowView{FileView: f, MarkdownName: f.MarkdownName, SourceDay: h.Svc.sourceDay(ctx, f.ImportMetadata)}
	vs, err := h.Svc.Versions(ctx, p, f.ID)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	row.Versions = len(vs)
	for _, v := range vs {
		if f.CurrentVersionID != nil && v.ID == *f.CurrentVersionID {
			row.Size, row.VersionID, row.Quarantined = v.SizeBytes, v.ID, v.Quarantined
		}
	}
	if rs, err := h.Svc.Renditions(ctx, p, f.ID); err == nil {
		for _, rd := range rs {
			if rd.Kind == "markdown" {
				row.Markdown = rd.ID
			}
		}
	}
	q := r.URL.Query()
	data := pageData{Title: f.Name, CSRF: csrfOf(r), Admin: p.HasRole(domain.RoleAdmin), Notice: q.Get("notice"), Error: q.Get("error"),
		Editable: domain.FirmPerson(p) && editableExt[strings.TrimPrefix(strings.ToLower(f.Extension), ".")] && f.TrashedAt == nil && !f.Record,
		CanShare: domain.FirmPerson(p) && !f.Library}
	if f.MatterID != nil {
		data.MatterID = *f.MatterID
		if m, err := h.Svc.dir.Matter(ctx, *f.MatterID); err == nil {
			data.MatterNumber, data.MatterStatus = m.Number, m.Status
		}
	}
	if f.FolderID != nil && f.MatterID != nil {
		if folders, err := h.Svc.Folders(ctx, p, *f.MatterID); err == nil {
			for _, fo := range folders {
				if fo.ID == *f.FolderID {
					row.Folder = fo.Name
				}
			}
		}
	}
	if h.DocViewer != nil {
		v, err := h.DocViewer(ctx, p, f.ID)
		var api *domain.APIError
		switch {
		case err == nil:
			data.Viewer = &v
		case errors.As(err, &api) && api.Code == domain.CodeNotFound:
			// Doc Tender does not show this reader the file's state; the page stays.
		default:
			h.pageError(w, r, err)
			return
		}
	}
	if data.CanType = domain.FirmPerson(p); data.CanType {
		current := ""
		if f.DocumentTypeID != nil {
			current = *f.DocumentTypeID
		}
		if data.DocumentTypes, err = h.Svc.st.documentTypes(ctx, current); err != nil {
			h.pageError(w, r, err)
			return
		}
	}
	if row.FileView, err = h.labeled(r, p, row.FileView, nil); err != nil {
		h.pageError(w, r, err)
		return
	}
	row.CategoryByStaff = slices.Contains(f.LockedFields, "category")
	if err := h.fileControls(ctx, p, f, vs, &data); err != nil {
		h.pageError(w, r, err)
		return
	}
	rows := []fileRowView{row}
	if err := h.addSummaries(ctx, p, rows); err != nil {
		h.pageError(w, r, err)
		return
	}
	data.File = &rows[0]
	if err := h.arrange(r, p, pagelayout.FileLayout(), "/files/"+string(f.ID), &data); err != nil {
		h.pageError(w, r, err)
		return
	}
	if clientOnly(p) {
		data.Layout.Panels = slices.DeleteFunc(data.Layout.Panels, func(pl pagelayout.Placed) bool {
			return pl.ID == pagelayout.PanelFileVersions || pl.ID == pagelayout.PanelFileHistory
		})
	}
	h.renderPage(w, r, "file.html", data, data.Notice)
}

// storagePage is the Files and storage admin tab: backends with Test, moves with
// progress and Confirm, and storage alerts.
func (h *Handler) storagePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	if practice.ClientOnly(p) {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	data := pageData{Title: "Files and storage", CSRF: csrfOf(r), Admin: true}
	if data.Backends, err = h.Svc.Backends(ctx, p); err != nil {
		h.pageError(w, r, err)
		return
	}
	moves, err := h.Svc.Moves(ctx, p)
	if err != nil {
		h.pageError(w, r, err)
		return
	}
	names := map[domain.ID]string{}
	for _, b := range data.Backends {
		names[b.ID] = b.Name
	}
	for _, m := range moves {
		started := m.CreatedAt
		if t, err := domain.ParseUTC(m.CreatedAt); err == nil {
			started = h.Svc.firmTime(ctx, t).Format("2006-01-02 15:04 MST")
		}
		data.Moves = append(data.Moves, moveRowView{MoveView: m, From: names[m.FromBackendID], To: names[m.ToBackendID], Label: moveLabels[m.Status], Started: started})
	}
	if data.Alerts, err = h.Svc.Alerts(ctx, p); err != nil {
		h.pageError(w, r, err)
		return
	}
	if err := h.arrange(r, p, pagelayout.FileStorageLayout(), "/files/admin/storage", &data); err != nil {
		h.pageError(w, r, err)
		return
	}
	h.render(w, r, "storage.html", data)
}
