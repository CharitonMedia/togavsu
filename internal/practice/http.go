package practice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Handler serves practice HTML and the practice JSON API.
// Principal is supplied by identity. Until that integration, a nil Principal rejects every call.
type Handler struct {
	Svc       *Service
	Templates *template.Template
	Root      string
	FS        fs.FS
	Principal func(*http.Request) (domain.Principal, error)
	// Panels adds the matter screen's module items (PRD 9.4, 9.9): enabled modules' matter
	// tabs as framed pages and their extension rows for this matter, read as the viewer.
	// The core sets it when it wires the module runtime; nil shows none.
	PhoneItems func(*http.Request, domain.Principal, domain.ID) ([]PhoneRow, error)
	Panels     func(r *http.Request, p domain.Principal, matter domain.ID) ([]ModulePanel, error)
	// Relink moves module rows onto a merge's survivor inside the merge's transaction
	// (PRD 9.9). The core sets it to the module runtime's Schemas.Relink; nil moves none.
	Relink Relinker
	// Layouts keeps each user's arrangement and named setups of the matter page
	// (internal/pagelayout). The core sets it to the dashboard; nil draws the page's
	// declared arrangement with no setup controls.
	Layouts pagelayout.Layouts
	// Extras reads the matter's time, invoices, trust activity and calendar events as
	// the viewer, for the matter page. nil shows none of those panels.
	Extras func(r *http.Request, p domain.Principal, m domain.Matter) (MatterExtras, error)
	// Staff lists the firm users a matter can name as lead attorney or assigned staff, for
	// the Details card's pickers. nil offers only the matter's current people.
	Staff func(ctx context.Context) ([]StaffChoice, error)
	// Source reads dropped files and filed documents for the new contact form.
	// Nil still accepts pasted text, vCard and email. The core sets it to Doc Tender.
	Source SourceReader

	captureMu sync.Mutex
	captures  map[string]keptCapture
}

// keptCapture is one contact review, so Customize can return to it. The browser
// only sees its id.
type keptCapture struct {
	owner   domain.ID
	kind    string
	form    url.Values
	view    *CaptureView
	at      time.Time
	file    domain.ID
	version domain.ID
}

// captureOrigin names a filed document a review was read from. A paste has neither.
type captureOrigin struct {
	file, version domain.ID
}

// SetSource wires document reading for contact capture. Nil leaves paste, vCard and email.
func (h *Handler) SetSource(s SourceReader) {
	if h != nil {
		h.Source = s
	}
}

// keepCapture stores a contact review for this caller. current, when it is theirs,
// is updated so Customize keeps one address.
func (h *Handler) keepCapture(owner domain.ID, current, kind string, form url.Values, view *CaptureView, origin captureOrigin) string {
	if h == nil || view == nil || owner.IsZero() {
		return ""
	}
	now := time.Now().UTC()
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	if h.captures == nil {
		h.captures = map[string]keptCapture{}
	}
	for id, d := range h.captures {
		if d.at.IsZero() || now.Sub(d.at) > domain.SavedAnswerBackTTL {
			delete(h.captures, id)
		}
	}
	copied := url.Values{}
	for k, v := range form {
		copied[k] = append([]string(nil), v...)
	}
	current = strings.TrimSpace(current)
	if d, ok := h.captures[current]; ok && d.owner == owner {
		if origin.file.IsZero() {
			origin.file, origin.version = d.file, d.version
		}
		d.kind, d.form, d.view, d.at, d.file, d.version = kind, copied, view, now, origin.file, origin.version
		h.captures[current] = d
		return current
	}
	nid, err := domain.NewID()
	if err != nil {
		return ""
	}
	h.captures[string(nid)] = keptCapture{owner: owner, kind: kind, form: copied, view: view, at: now, file: origin.file, version: origin.version}
	return string(nid)
}

// loadCapture reads a review this caller stored. A filed document is read again,
// including its access and quarantine checks, before the review is shown. A refusal
// or an expired review removes the stored review and does not renew it.
func (h *Handler) loadCapture(ctx context.Context, p domain.Principal, id string) (string, url.Values, *CaptureView, bool) {
	if h == nil || p.UserID.IsZero() || strings.TrimSpace(id) == "" {
		return "", nil, nil, false
	}
	now := time.Now().UTC()
	h.captureMu.Lock()
	d, ok := h.captures[id]
	// A different account's review stays. Only this caller's expired review is removed.
	if !ok || d.owner != p.UserID {
		h.captureMu.Unlock()
		return "", nil, nil, false
	}
	if d.at.IsZero() || now.Sub(d.at) > domain.SavedAnswerBackTTL {
		delete(h.captures, id)
		h.captureMu.Unlock()
		return "", nil, nil, false
	}
	file, version, seen, matter := d.file, d.version, d.at, d.form.Get("matter")
	var target domain.ID
	if d.view != nil {
		target = d.view.Target
	}
	h.captureMu.Unlock()
	if !file.IsZero() {
		if err := h.recheckFiled(ctx, p, file, version); err != nil {
			h.dropCapture(id, p.UserID, seen)
			return "", nil, nil, false
		}
	}
	if !target.IsZero() && h.Svc != nil {
		if err := h.Svc.readableContact(ctx, p, target); err != nil {
			h.dropCapture(id, p.UserID, seen)
			return "", nil, nil, false
		}
	}
	// Matches are checked again, including a pasted review, so access lost after
	// the read is not shown from the stored list.
	var fresh []CaptureMatch
	if d.view != nil && len(d.view.Candidates) > 0 && h.Svc != nil {
		found, err := h.Svc.CaptureDuplicates(ctx, p, d.view.Candidates[0])
		if err == nil {
			fresh = found
		}
	}
	// An attached matter is an authorized reference too. If access was revoked, keep
	// the review but drop the matter and its role from every copy.
	matterAllowed := h.matterAllowed(ctx, p, matter)
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	d, ok = h.captures[id]
	// A newer save, or another owner, is left in place. This restore does not replace it.
	if !ok || d.owner != p.UserID || !d.at.Equal(seen) {
		return "", nil, nil, false
	}
	if now.Sub(d.at) > domain.SavedAnswerBackTTL {
		delete(h.captures, id)
		return "", nil, nil, false
	}
	if !matterAllowed {
		delete(d.form, "matter")
		delete(d.form, "role")
	}
	d.at = now
	if d.view != nil {
		copiedView := *d.view
		copiedView.Duplicates = fresh
		d.view = &copiedView
	}
	h.captures[id] = d
	copied := url.Values{}
	for k, v := range d.form {
		copied[k] = append([]string(nil), v...)
	}
	return d.kind, copied, d.view, true
}

// matterAllowed reports whether text names an open matter this caller may still read
// and write. Blank text attaches no matter and is allowed.
func (h *Handler) matterAllowed(ctx context.Context, p domain.Principal, text string) bool {
	if strings.TrimSpace(text) == "" {
		return true
	}
	if h == nil || h.Svc == nil {
		return false
	}
	_, err := h.Svc.MatchMatter(ctx, p, text)
	return err == nil
}

// reviewOrigin is the filed document behind a stored review. An empty id is a
// paste with no document. A known id is read again, including access and
// quarantine, before a candidate choice or a kind switch may store it.
func (h *Handler) reviewOrigin(ctx context.Context, p domain.Principal, id string) (captureOrigin, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return captureOrigin{}, true
	}
	now := time.Now().UTC()
	h.captureMu.Lock()
	d, ok := h.captures[id]
	if !ok || d.owner != p.UserID || d.at.IsZero() || now.Sub(d.at) > domain.SavedAnswerBackTTL {
		if ok && d.owner == p.UserID {
			delete(h.captures, id)
		}
		h.captureMu.Unlock()
		return captureOrigin{}, false
	}
	file, version, seen := d.file, d.version, d.at
	h.captureMu.Unlock()
	if !file.IsZero() {
		if err := h.recheckFiled(ctx, p, file, version); err != nil {
			h.dropCapture(id, p.UserID, seen)
			return captureOrigin{}, false
		}
	}
	return captureOrigin{file: file, version: version}, true
}

// discardCapture removes this caller's review. Another account's review is left alone.
func (h *Handler) discardCapture(owner domain.ID, id string) {
	if h == nil || owner.IsZero() || strings.TrimSpace(id) == "" {
		return
	}
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	d, ok := h.captures[id]
	if ok && d.owner == owner {
		delete(h.captures, id)
	}
}

// cancelCapture drops the review Cancel names and returns to the contact list.
// The previous address can no longer restore it.
func (h *Handler) cancelCapture(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	h.discardCapture(p.UserID, r.PostForm.Get("capture"))
	http.Redirect(w, r, "/practice/contacts", http.StatusSeeOther)
}

func (h *Handler) dropCapture(id string, owner domain.ID, seen time.Time) {
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	d, ok := h.captures[id]
	if ok && d.owner == owner && d.at.Equal(seen) {
		delete(h.captures, id)
	}
}

// recheckFiled repeats the filed-document read. A different version, lost
// access, or a quarantine refuses the stored review.
func (h *Handler) recheckFiled(ctx context.Context, p domain.Principal, file, version domain.ID) error {
	if h == nil || h.Source == nil {
		return domain.NotFound("markdown copy")
	}
	if meta, ok := h.Source.(FiledMetaReader); ok {
		got, err := meta.ReadFiledMeta(ctx, p, file)
		if err != nil {
			return err
		}
		if !version.IsZero() && got.VersionID != version {
			return domain.NotFound("markdown copy")
		}
		return nil
	}
	_, err := h.Source.ReadFiled(ctx, p, file)
	return err
}

// ModulePanel is one module's items on the matter screen.
type ModulePanel struct {
	Module string
	Name   string
	Tabs   []ModuleTab
	Items  []ModuleItem
	Rows   []ModuleRow
}

// ModuleItem is a matter-screen panel or action a module declares (manifest
// matter_items). Kind is "panel" (shown inline in a sandboxed frame) or "action" (a
// button that opens the framed page). For panels, Path is the module /m/ frame URL and
// ContextTokenURL is the session refresh route the matter page's module-bridge.js uses
// (CORE-09; staff sandbox without allow-same-origin). For actions, Path is the core
// page that frames the module.
type ModuleItem struct {
	ID              string
	Kind            string
	Title           string
	Path            string
	ContextTokenURL string
}

// ModuleTab is a matter tab a module serves; Path is the core page that frames it.
type ModuleTab struct {
	Title string
	Path  string
}

// ModuleRow is one extension row (include=) for the matter in view.
type ModuleRow struct {
	Extension string
	Fields    []ModuleField
}

// ModuleField is one column of an extension row. Value is what the include= read gave
// this viewer: attorney-only columns are already redacted for the others.
type ModuleField struct {
	Name  string
	Value any
}

// NewHandler parses templates in root and returns a handler. root may be empty for JSON-only tests.
func NewHandler(svc *Service, root string, principal func(*http.Request) (domain.Principal, error)) (*Handler, error) {
	if root == "" {
		return &Handler{Svc: svc, Principal: principal}, nil
	}
	h, err := NewHandlerFS(svc, os.DirFS(root), principal)
	if err != nil {
		return nil, err
	}
	h.Root = root
	return h, nil
}

// NewHandlerFS parses templates and static files from fsys, such as the embedded web tree.
func NewHandlerFS(svc *Service, fsys fs.FS, principal func(*http.Request) (domain.Principal, error)) (*Handler, error) {
	set, err := template.New("practice").Funcs(templateFuncs).ParseFS(fsys, "*.html")
	if err != nil {
		return nil, err
	}
	return &Handler{Svc: svc, FS: fsys, Templates: set, Principal: principal}, nil
}

// Routes returns the practice mux.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /practice/static/practice.css", h.staticCSS)
	mux.HandleFunc("GET /practice/matters", h.staffPage(h.mattersPage))
	mux.HandleFunc("POST /practice/matters", h.staffPage(h.createMatterPost))
	mux.HandleFunc("GET /practice/matters/new", h.staffPage(h.newMatterPage))
	mux.HandleFunc("GET /practice/areas", h.staffPage(h.areasPage))
	mux.HandleFunc("POST /practice/areas", h.staffPage(h.createAreaPost))
	mux.HandleFunc("GET /practice/matters/needs-case-number", h.staffPage(h.needsCasePage))
	mux.HandleFunc("GET /practice/matters/{matter_id}", h.staffPage(h.matterPage))
	mux.HandleFunc("GET /practice/matters/{matter_id}/close", h.staffPage(h.closePage))
	mux.HandleFunc("POST /practice/matters/{matter_id}/close", h.staffPage(h.closePost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/reopen", h.staffPage(h.reopenPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/markers", h.staffPage(h.markerPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/markers/remove", h.staffPage(h.markerRemovePost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/custom-fields", h.staffPage(h.customPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}", h.staffPage(h.editMatterPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/field", h.staffPage(h.matterFieldPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/parties", h.staffPage(h.partyPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/parties/{party_id}", h.staffPage(h.partyEditPost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/parties/{party_id}/remove", h.staffPage(h.partyRemovePost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/notes", h.staffPage(h.matterNotePost))
	mux.HandleFunc("POST /practice/matters/{matter_id}/conflict-checks", h.staffPage(h.checkPost))
	mux.HandleFunc("POST /practice/conflict-checks/{conflict_check_id}/decisions", h.staffPage(h.decisionPost))
	mux.HandleFunc("POST /practice/contacts", h.staffPage(h.createContactPost))
	mux.HandleFunc("POST /practice/contacts/capture", h.staffPage(h.captureContactPost))
	mux.HandleFunc("POST /practice/contacts/capture/cancel", h.staffPage(h.cancelCapture))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/from-capture", h.staffPage(h.applyCapturePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}", h.staffPage(h.editContactPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/archive", h.staffPage(h.archiveContactPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/custom-fields", h.staffPage(h.contactCustomPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/unarchive", h.staffPage(h.unarchiveContactPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/identifier", h.staffPage(h.contactIdentifierPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/identifier/show", h.staffPage(h.contactIdentifierShowPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/phones", h.staffPage(h.contactPhonePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/phones/{phone_id}", h.staffPage(h.contactPhonePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/phones/{phone_id}/remove", h.staffPage(h.contactPhoneRemovePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/emails", h.staffPage(h.contactEmailPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/emails/{email_id}", h.staffPage(h.contactEmailPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/emails/{email_id}/remove", h.staffPage(h.contactEmailRemovePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/addresses", h.staffPage(h.contactAddressPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/addresses/{address_id}", h.staffPage(h.contactAddressPost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/addresses/{address_id}/remove", h.staffPage(h.contactAddressRemovePost))
	mux.HandleFunc("POST /practice/contacts/{contact_id}/matters", h.staffPage(h.contactMatterPost))
	mux.HandleFunc("GET /practice/search", h.staffPage(h.searchPage))
	mux.HandleFunc("GET /practice/notes", h.staffPage(h.notesPage))
	mux.HandleFunc("GET /practice/contacts", h.staffPage(h.contactsPage))
	mux.HandleFunc("GET /practice/contacts/new", h.staffPage(h.newContactPage))
	mux.HandleFunc("GET /practice/contacts/{contact_id}", h.staffPage(h.contactPage))
	mux.HandleFunc("GET /practice/activity", h.staffPage(h.activityPage))

	mux.HandleFunc("GET /api/v1/matters", h.mattersJSON)
	mux.HandleFunc("GET /api/v1/matters/lookup", h.matterLookupJSON)
	mux.HandleFunc("GET /api/v1/matters/{matter_id}", h.matterJSON)
	mux.HandleFunc("GET /api/v1/matters/{matter_id}/history", h.historyJSON)
	mux.HandleFunc("GET /api/v1/contacts/{contact_id}/history", h.contactHistoryJSON)
	mux.HandleFunc("POST /api/v1/matters/{matter_id}/close", h.closeJSON)
	mux.HandleFunc("POST /api/v1/matters/{matter_id}/reopen", h.reopenJSON)
	mux.HandleFunc("PUT /api/v1/matters/{matter_id}/custom-fields", h.customJSON)
	mux.HandleFunc("GET /api/v1/search", h.searchJSON)
	h.practiceRoutes(mux)
	mux.HandleFunc("GET /api/v1/reports/matters", h.reportMatters)
	mux.HandleFunc("GET /api/v1/reports/ar-aging", h.reportAging)
	mux.HandleFunc("GET /api/v1/reports/trust-balances", h.reportTrust)
	mux.HandleFunc("GET /api/v1/widgets/my-open-matters", h.widgetOpen)
	mux.HandleFunc("GET /api/v1/widgets/pending-conflict-checks", h.widgetConflicts)
	return mux
}

// staffPage hides a practice HTML screen from a client-only user (A07). APIs stay
// on their own routes and keep the service-layer client scope.
func (h *Handler) staffPage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p, err := h.principal(r); err == nil && ClientOnly(p) {
			writeErr(w, domain.NotFound("page"))
			return
		}
		next(w, r)
	}
}

func (h *Handler) principal(r *http.Request) (domain.Principal, error) {
	if h.Principal == nil {
		return domain.Principal{}, domain.Unauthenticated("sign in required")
	}
	return h.Principal(r)
}

func (h *Handler) staticCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	http.ServeFileFS(w, r, h.FS, "practice.css")
}

// SearchScope is one choice in the search form's scope picker: its value and label.
type SearchScope struct {
	ID    string
	Label string
}

// searchScopeChoices is the search form's scope picker minus All, in form order.
var searchScopeChoices = []SearchScope{
	{ScopeMatters, "Matters"}, {ScopePeople, "People"}, {ScopeInvoices, "Invoices"}, {ScopeFiles, "Files"},
}

type page struct {
	Title       string
	CSRF        string
	Query       string
	Scope       string
	Notice      string
	Matters     []MatterView
	MattersNext string
	Matter      MatterView
	History     []HistoryRow
	Timeline    []TimelineEntry
	Warnings    []Warning
	Search      SearchResult
	// SearchScopes is the search form's scope choices: All plus the scopes the
	// viewer may search, in form order (F01).
	SearchScopes []SearchScope
	// SearchTooShort is true when the query is shorter than search.min_chars, so the
	// search screen drew its form without asking the service. SearchMinChars is that
	// floor, for the form's hint.
	SearchTooShort bool
	SearchMinChars int
	Notes          []NoteLine
	NoteNext       string
	NoteMatter     string
	// NoteMatters is the notes filter's matter picker. NoteMatterPick is false when
	// matters can't be listed, and the filter takes a typed matter id instead.
	NoteMatters    MatterList
	NoteMatterPick bool
	NoteAuthor     string
	NoteAuthors    []StaffChoice // author picker; empty falls back to a user id field
	NoteTag        string
	NoteFrom       string
	NoteTo         string
	Contacts       []domain.Contact
	ArchivedList   bool
	Contact        domain.Contact
	PhoneRows      []PhoneRow
	Activity       []ActivityGroup
	Feed           ActivityView
	Needs          []domain.Matter
	CanFiles       bool
	CanReopen      bool
	MarkerChoices  []string
	Areas          []domain.PracticeArea
	CanManageAreas bool
	MatterNotes    []NoteLine
	Checks         []ConflictRun
	ContactFields  []ShownField
	AttorneyName   string
	PartyRoles     []string
	Panels         []ModulePanel
	Screen         *MatterScreen
	ContactScreen  ContactScreen
	NewMatter      *NewMatterScreen
	// Scripts are script addresses an arranged screen loads.
	Scripts []string
	// Arranged is the viewer's arrangement of a list screen's panels (practicelayouts.go).
	Arranged *Arranged
	// Error is a refusal to show under the title; Status, when set, is the HTTP status.
	Error  string
	Status int
	// CloseReason and CloseDate refill the close form after a refused close date.
	CloseReason string
	CloseDate   string
}

// render draws the named practice screen inside the app shell.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, name string, data page) {
	h.renderWithScripts(w, r, name, data, nil)
}

// renderMatter draws the matter screen; withBridge loads module-bridge.js for CORE-09 panels.
func (h *Handler) renderMatter(w http.ResponseWriter, r *http.Request, data page, withBridge bool) {
	var scripts []string
	if withBridge {
		scripts = []string{"/ui/static/module-bridge.js"}
	}
	h.renderWithScripts(w, r, "matter.html", data, scripts)
}

func (h *Handler) renderWithScripts(w http.ResponseWriter, r *http.Request, name string, data page, scripts []string) {
	h.renderFramed(w, r, name, data, scripts, len(scripts) > 0)
}

// renderFramed draws a practice screen. workInFrame turns off the shell's idle
// sign-out for a page whose typing happens inside an iframe. A script on the page
// itself does not.
func (h *Handler) renderFramed(w http.ResponseWriter, r *http.Request, name string, data page, scripts []string, workInFrame bool) {
	if h.Templates == nil {
		http.Error(w, "templates are not loaded", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := h.Templates.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	frame.Write(w, r, frame.Page{Title: data.Title, Area: "practice", Body: template.HTML(buf.String()), Notice: data.Notice, Error: data.Error, Status: data.Status, Scripts: scripts, WorkInFrame: workInFrame})
}

func (h *Handler) mattersPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	keep, err := archivedFilter(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	from, limit, err := h.pageArgs(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	// The screen shows a page of matters, as the notes and invoices screens do, with a link
	// to the next; the list shows number, name and status, so its rows need no parties.
	q := r.URL.Query()
	rows, more, err := h.Svc.ListMattersPage(r.Context(), p, MatterQuery{Status: q.Get("status"), Bare: true, Offset: from, Max: limit,
		Keep: func(m domain.Matter) bool { return keep(m.Archived) }})
	if err != nil {
		writeErr(w, err)
		return
	}
	pg := page{Title: "Matters", CSRF: h.csrf(w, r), Matters: rows}
	if more {
		next := url.Values{}
		for _, k := range []string{"status", "archived", "limit"} {
			if v := q.Get(k); v != "" {
				next.Set(k, v)
			}
		}
		next.Set("cursor", pageInfo(limit, from+len(rows), true)["next_cursor"].(string))
		pg.MattersNext = "/practice/matters?" + next.Encode()
	}
	h.renderArranged(w, r, p, "matters.html", pg)
}

func (h *Handler) closePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.showClose(w, r, p, domain.ID(r.PathValue("matter_id")), page{})
}

// showClose draws the close form with what data already carries: nothing, or a refused
// close's message and typed values.
func (h *Handler) showClose(w http.ResponseWriter, r *http.Request, p domain.Principal, id domain.ID, data page) {
	row, warnings, err := h.Svc.PreviewClose(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, row.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	data.Title, data.CSRF, data.Matter, data.Warnings = "Close "+row.Number, h.csrf(w, r), view, warnings
	h.renderArranged(w, r, p, "close.html", data)
}

func (h *Handler) matterForm(w http.ResponseWriter, r *http.Request) (domain.Principal, domain.ID, bool) {
	p, ok := h.caller(w, r, false)
	if !ok {
		return p, "", false
	}
	if err := r.ParseForm(); err != nil {
		writeErr(w, domain.Invalid("form", "the form couldn't be read; reload the page and try again"))
		return p, "", false
	}
	if err := h.checkCSRF(r); err != nil {
		writeErr(w, err)
		return p, "", false
	}
	return p, domain.ID(r.PathValue("matter_id")), true
}

func (h *Handler) reopenPost(w http.ResponseWriter, r *http.Request) {
	p, id, ok := h.matterForm(w, r)
	if !ok {
		return
	}
	if _, err := h.Svc.ReopenMatter(r.Context(), p, id, r.FormValue("reason")); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) markerPost(w http.ResponseWriter, r *http.Request) {
	p, id, ok := h.matterForm(w, r)
	if !ok {
		return
	}
	if _, err := h.Svc.PinMarker(r.Context(), p, id, r.FormValue("label"), domain.ID(r.FormValue("practice_area_id"))); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) markerRemovePost(w http.ResponseWriter, r *http.Request) {
	p, id, ok := h.matterForm(w, r)
	if !ok {
		return
	}
	if err := h.Svc.RemoveMarker(r.Context(), p, id, r.FormValue("label"), domain.ID(r.FormValue("practice_area_id"))); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) closePost(w http.ResponseWriter, r *http.Request) {
	p, id, ok := h.matterForm(w, r)
	if !ok {
		return
	}
	// A blank close date is today.
	closedOn := strings.TrimSpace(r.FormValue("closed_on"))
	_, _, err := h.Svc.CloseMatter(r.Context(), p, id, CloseInput{
		Reason: r.FormValue("reason"), Acknowledge: r.FormValue("acknowledge") == "1", ClosedOn: closedOn,
	})
	var refused *domain.APIError
	if errors.As(err, &refused) && refused.Field == "closed_on" {
		msg := "Enter the close date as a calendar date."
		if validDate(closedOn) {
			msg = "The close date can't be before the date the matter was opened."
		}
		h.showClose(w, r, p, id, page{Error: msg, Status: refused.HTTPStatus(), CloseReason: r.FormValue("reason"), CloseDate: closedOn})
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) customPost(w http.ResponseWriter, r *http.Request) {
	p, id, ok := h.matterForm(w, r)
	if !ok {
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var values []CustomInput
	for key, vals := range r.Form {
		if !strings.HasPrefix(key, "cf_") || len(vals) == 0 {
			continue
		}
		values = append(values, CustomInput{DefinitionID: domain.ID(strings.TrimPrefix(key, "cf_")), Value: vals[0]})
	}
	if err := h.Svc.SetCustomFields(r.Context(), p, RecordMatter, id, view.Matter.PracticeAreaID, values); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) searchPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query().Get("q")
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = ScopeAll
	}
	if !knownSearchScope(scope) {
		writeErr(w, domain.Invalid("scope", "unknown scope"))
		return
	}
	// F01: the screen enforces the same scopes the service would. A viewer the
	// policy lets through no scope is refused outright, and a scope the role may
	// not read is refused before the query's length is even considered.
	allowed := h.Svc.AllowedSearchScopes(r.Context(), p)
	if len(allowed) == 0 || (scope != ScopeAll && !containsScope(allowed, scope)) {
		writeErr(w, domain.Forbidden(domain.ReasonRole))
		return
	}
	scopes := make([]SearchScope, 0, len(allowed)+1)
	scopes = append(scopes, SearchScope{ID: ScopeAll, Label: "All"})
	for _, c := range searchScopeChoices {
		if containsScope(allowed, c.ID) {
			scopes = append(scopes, c)
		}
	}
	q = strings.TrimSpace(q)
	// A blank or short query is not a refusal: the screen keeps its search form and
	// asks for more characters, the way the header search does. The service still
	// enforces the roles of every scope once a real query runs.
	if min := h.Svc.intSetting(r.Context(), "search.min_chars", domain.SearchMinChars); utf8.RuneCountInString(q) < min {
		h.renderArranged(w, r, p, "search.html", page{Title: "Search", CSRF: h.csrf(w, r), Query: q, Scope: scope, SearchTooShort: true, SearchMinChars: min, SearchScopes: scopes})
		return
	}
	result, err := h.Svc.Search(r.Context(), p, q, scope)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.renderArranged(w, r, p, "search.html", page{Title: "Search", CSRF: h.csrf(w, r), Query: q, Scope: scope, Search: result, SearchScopes: scopes})
}

// containsScope reports whether list holds scope.
func containsScope(list []string, scope string) bool {
	for _, s := range list {
		if s == scope {
			return true
		}
	}
	return false
}

// knownSearchScope reports whether scope is one of the search scopes.
func knownSearchScope(scope string) bool {
	switch scope {
	case ScopeAll, ScopeMatters, ScopePeople, ScopeInvoices, ScopeFiles:
		return true
	}
	return false
}

func (h *Handler) notesPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	notes, next, err := h.Svc.ListNotes(r.Context(), p, NoteFilter{
		Query: q.Get("q"), MatterID: domain.ID(q.Get("matter")), AuthorID: domain.ID(q.Get("author")),
		Tag: q.Get("tag"), From: q.Get("from"), To: q.Get("to"), Cursor: q.Get("cursor"),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	data := page{
		Title: "Notes", CSRF: h.csrf(w, r), Notes: h.noteLines(r.Context(), notes), Query: q.Get("q"), NoteNext: next,
		NoteMatter: q.Get("matter"), NoteAuthor: q.Get("author"), NoteAuthors: h.noteAuthors(r.Context(), q.Get("author")), NoteTag: q.Get("tag"),
		NoteFrom: q.Get("from"), NoteTo: q.Get("to"),
	}
	if lists, err := h.Svc.PickerMatters(r.Context(), p); err == nil {
		data.NoteMatters, data.NoteMatterPick = lists.Readable, true
	}
	h.renderArranged(w, r, p, "notes.html", data)
}

// noteAuthors is the Author filter's list. The staff list holds active users only, so a
// filter on anyone else is added by name (or id), to stay selected on the next submit.
func (h *Handler) noteAuthors(ctx context.Context, current string) []StaffChoice {
	list := h.staffChoices(ctx)
	if len(list) == 0 || current == "" {
		return list
	}
	for _, c := range list {
		if string(c.ID) == current {
			return list
		}
	}
	name := h.userName(ctx, domain.ID(current))
	if name == "" {
		name = current
	}
	return append(list[:len(list):len(list)], StaffChoice{ID: domain.ID(current), Name: name})
}

func (h *Handler) contactsPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, archived, err := h.filteredContacts(r, p)
	if err != nil {
		writeErr(w, err)
		return
	}
	pg := page{Title: "Contacts", CSRF: h.csrf(w, r), Contacts: rows, ArchivedList: archived}
	if err := h.arrangeContact(r, p, &pg.ContactScreen, ContactsPageID, "/practice/contacts", nil); err != nil {
		writeErr(w, err)
		return
	}
	h.render(w, r, "contacts.html", pg)
}

func (h *Handler) activityPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	feed, err := h.Svc.Activity(r.Context(), p, ActivityQuery{
		Tab: q.Get("tab"), UserID: domain.ID(q.Get("user")), Cursor: q.Get("cursor"),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	loc := h.firmZone(r.Context())
	for _, g := range feed.Groups {
		for i := range g.Rows {
			g.Rows[i].At = g.Rows[i].At.In(loc)
		}
	}
	h.renderArranged(w, r, p, "activity.html", page{Title: "Activities Feed", CSRF: h.csrf(w, r), Feed: feed, Activity: feed.Groups})
}

// firmZone is the firm's time zone for times a page shows. Unreadable is UTC.
func (h *Handler) firmZone(ctx context.Context) *time.Location { return h.Svc.firmZone(ctx) }

func (h *Handler) needsCasePage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.NeedsCaseNumber(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.renderArranged(w, r, p, "needs_case_number.html", page{Title: "Matters missing a case number", CSRF: h.csrf(w, r), Needs: rows})
}

func (h *Handler) mattersJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	keep, err := archivedFilter(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		if ClientOnly(p) {
			writeErr(w, domain.Forbidden("csv export is not available to clients"))
			return
		}
		csv, err := h.Svc.exportMattersCSV(r.Context(), p, keep)
		if err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte(csv))
		return
	}
	from, limit, err := h.pageArgs(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	custom := customQuery(r)
	rows, more, err := h.Svc.ListMattersPage(r.Context(), p, MatterQuery{
		Status: r.URL.Query().Get("status"), Area: domain.ID(r.URL.Query().Get("practice_area_id")), Offset: from, Max: limit,
		Keep: func(m domain.Matter) bool {
			return keep(m.Archived) && (len(custom) == 0 || h.Svc.matchesCustom(m.ID, custom))
		},
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": h.matterItemsFor(r.Context(), p, rows), "page": pageInfo(limit, from+len(rows), more)})
}

// matterLookupJSON is GET /api/v1/matters/lookup: the matters the caller can read whose
// number, name or client's name holds q, or whose number or id is q (those come first),
// for the matter pickers' search box and for agents. pickable=true leaves out the matters the pickers' pickable list leaves out.
// The practice service checks the gate, roles and client scope.
func (h *Handler) matterLookupJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	pickable := false
	if raw := r.URL.Query().Get("pickable"); raw != "" {
		if pickable, err = strconv.ParseBool(raw); err != nil {
			writeErr(w, domain.Invalid("pickable", "must be true or false"))
			return
		}
	}
	found, err := h.Svc.LookupMatters(r.Context(), p, r.URL.Query().Get("q"), pickable)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

func (h *Handler) matterJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.matterItemFor(r.Context(), p, view))
}

func (h *Handler) historyJSON(w http.ResponseWriter, r *http.Request) {
	h.writeHistory(w, r, "matter", r.PathValue("matter_id"))
}

func (h *Handler) contactHistoryJSON(w http.ResponseWriter, r *http.Request) {
	h.writeHistory(w, r, "contact", r.PathValue("contact_id"))
}

func (h *Handler) writeHistory(w http.ResponseWriter, r *http.Request, entity, id string) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.History(r.Context(), p, entity, domain.ID(id))
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, HistoryItem(row))
	}
	writeJSON(w, http.StatusOK, listEnvelope(items, len(items), ""))
}

func historyActorKind(source, role string) string {
	switch domain.ActorSource(source) {
	case domain.SourceSystem:
		return "system"
	case domain.SourceAPIToken:
		return "agent"
	case domain.SourceUI, "":
		if role == string(domain.RoleClient) {
			return "client"
		}
		return "staff"
	default:
		return "module"
	}
}

func historyValue(row HistoryRow, value string) any {
	if row.Redacted {
		return map[string]bool{"redacted": true}
	}
	return value
}

func (h *Handler) closeJSON(w http.ResponseWriter, r *http.Request) {
	if err := h.requireWriteCSRF(r); err != nil {
		writeErr(w, err)
		return
	}
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Reason          string         `json:"reason"`
		Acknowledge     bool           `json:"acknowledge"`
		ClosedOn        nullableIntake `json:"closed_on"`
		Imported        bool           `json:"imported"`
		DefaultClosedOn bool           `json:"default_closed_on"`
	}
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	in := CloseInput{
		Reason: body.Reason, Acknowledge: body.Acknowledge, Imported: body.Imported, DefaultClosedOn: body.DefaultClosedOn,
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
	}
	if body.ClosedOn.present {
		in.ClosedOnSet = true
		if body.ClosedOn.value != nil {
			in.ClosedOn = *body.ClosedOn.value
		}
	}
	matter, record, err := h.Svc.CloseMatter(r.Context(), p, domain.ID(r.PathValue("matter_id")), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, matter.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"matter": matterItem(view), "warnings": record.Warnings, "acknowledged": record.Acknowledged,
	})
}

func (h *Handler) reopenJSON(w http.ResponseWriter, r *http.Request) {
	if err := h.requireWriteCSRF(r); err != nil {
		writeErr(w, err)
		return
	}
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, domain.Invalid("body", "body is invalid"))
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	if _, err := h.Svc.gate(r.Context(), p, domain.ResourceRef{
		Resource: domain.ResMatter, Action: domain.ActionConflictDecide, MatterID: id,
	}); err != nil {
		writeErr(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	var replay map[string]any
	hit, hold, err := h.Svc.idemBegin(r.Context(), p, key, "reopen_matter", r.PathValue("matter_id"), body, &replay)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer hold.abort()
	if hit {
		writeJSON(w, http.StatusOK, replay)
		return
	}
	matter, err := h.Svc.ReopenMatter(r.Context(), p, id, body.Reason)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, matter.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	doc := matterItem(view)
	if err := hold.finish(r.Context(), doc); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (h *Handler) customJSON(w http.ResponseWriter, r *http.Request) {
	if err := h.requireWriteCSRF(r); err != nil {
		writeErr(w, err)
		return
	}
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	view, err := h.Svc.GetMatter(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	values, err := decodeCustom(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	var replay []CustomInput
	hit, hold, err := h.Svc.idemBegin(r.Context(), p, key, "custom_fields", string(id), values, &replay)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer hold.abort()
	if !hit {
		if err := h.Svc.SetCustomFields(r.Context(), p, RecordMatter, id, view.Matter.PracticeAreaID, values); err != nil {
			writeErr(w, err)
			return
		}
		if err := hold.finish(r.Context(), values); err != nil {
			writeErr(w, err)
			return
		}
	}
	view, err = h.Svc.GetMatter(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, matterItem(view))
}

func (h *Handler) searchJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	result, err := h.Svc.Search(r.Context(), p, r.URL.Query().Get("q"), r.URL.Query().Get("scope"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) reportMatters(w http.ResponseWriter, r *http.Request) {
	h.report(w, r, func(p domain.Principal) (ReportTable, error) {
		return h.Svc.MattersReport(r.Context(), p)
	})
}

func (h *Handler) reportAging(w http.ResponseWriter, r *http.Request) {
	h.report(w, r, func(p domain.Principal) (ReportTable, error) {
		return h.Svc.ARAging(r.Context(), p, r.URL.Query().Get("as_of"))
	})
}

func (h *Handler) reportTrust(w http.ResponseWriter, r *http.Request) {
	h.report(w, r, func(p domain.Principal) (ReportTable, error) {
		return h.Svc.TrustBalancesReport(r.Context(), p)
	})
}

func (h *Handler) report(w http.ResponseWriter, r *http.Request, load func(domain.Principal) (ReportTable, error)) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	table, err := load(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte(reportCSV(table)))
		return
	}
	writeJSON(w, http.StatusOK, table)
}

func (h *Handler) widgetOpen(w http.ResponseWriter, r *http.Request) {
	h.widget(w, r, func(p domain.Principal) (Widget, error) {
		return h.Svc.OpenMattersWidget(r.Context(), p)
	})
}

func (h *Handler) widgetConflicts(w http.ResponseWriter, r *http.Request) {
	h.widget(w, r, func(p domain.Principal) (Widget, error) {
		return h.Svc.ConflictWidget(r.Context(), p)
	})
}

func (h *Handler) widget(w http.ResponseWriter, r *http.Request, load func(domain.Principal) (Widget, error)) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if matter := domain.ID(r.URL.Query().Get("matter_id")); !matter.IsZero() {
		if err := h.Svc.gateMatter(r.Context(), p, matter, domain.ActionRead); err != nil {
			writeErr(w, err)
			return
		}
	}
	widget, err := load(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": widget.ID, "title": widget.Title, "page_path": widget.PagePath,
		"target": map[string]any{"path": widget.PagePath, "query": widget.Query},
		"rows":   widget.Rows,
	})
}

func (h *Handler) matterItemsFor(ctx context.Context, p domain.Principal, rows []MatterView) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, h.matterItemFor(ctx, p, row))
	}
	return out
}

func (h *Handler) matterItemFor(ctx context.Context, p domain.Principal, view MatterView) map[string]any {
	if ClientOnly(p) {
		return h.matterClientItem(ctx, view)
	}
	return matterItem(view)
}

// matterClientItem is the MatterClient allowlist (CORE-11).
func (h *Handler) matterClientItem(ctx context.Context, view MatterView) map[string]any {
	row := view.Matter
	areaName := ""
	if area, err := h.Svc.db.Area(ctx, row.PracticeAreaID); err == nil {
		areaName = area.Name
	}
	attorneyName := ""
	if !row.ResponsibleAttorneyID.IsZero() {
		if u, err := h.Svc.db.User(ctx, row.ResponsibleAttorneyID); err == nil {
			attorneyName = u.Name
		}
	}
	var closed any
	if row.ClosedOn != "" {
		closed = row.ClosedOn
	}
	return map[string]any{
		"id": row.ID, "number": row.Number, "name": row.Name, "status": row.Status,
		"practice_area_name": areaName, "opened_on": row.OpenedOn, "closed_on": closed,
		"responsible_attorney_name": attorneyName,
	}
}

func matterItem(view MatterView) map[string]any {
	fields := make([]map[string]string, 0, len(view.CustomFields))
	for _, field := range view.CustomFields {
		fields = append(fields, map[string]string{
			"definition_id": string(field.DefinitionID), "key": field.Key, "label": field.Label, "value": field.Value,
		})
	}
	markers := make([]string, 0, len(view.Markers))
	zeroFee := false
	proBono := false
	for _, marker := range view.Markers {
		markers = append(markers, marker.Label)
		if marker.Label == MarkerZeroFee {
			zeroFee = true
		}
		if marker.Label == MarkerProBono {
			proBono = true
		}
	}
	staff := append([]domain.ID{}, view.Matter.AssignedStaff()...)
	row := view.Matter
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"number": row.Number, "name": row.Name, "practice_area_id": row.PracticeAreaID, "status": row.Status,
		"intake_dob": row.IntakeDOB, "opposing_party": row.OpposingParty, "situation_brief": row.SituationBrief,
		"intake_flags": append([]string{}, row.IntakeFlags...), "intake_conflicts_result": row.IntakeConflictsResult,
		"stage": row.Stage, "case_number": row.CaseNumber, "state_case_number": row.StateCaseNumber, "court": row.Court, "county_id": idOrNil(row.CountyID),
		"client_position": row.ClientPosition, "opened_on": row.OpenedOn, "closed_on": row.ClosedOn,
		"close_reason": row.CloseReason, "statute_of_limitations_on": row.StatuteOfLimitations,
		"billing_type": row.BillingType, "flat_fee_cents": row.FlatFeeCents, "matter_rate_cents": row.MatterRateCents,
		"responsible_attorney_user_id": idOrNil(row.ResponsibleAttorneyID), "assigned_staff_user_ids": staff,
		"referral_source_id": idOrNil(row.ReferralSourceID), "pro_bono": proBono, "zero_fee": zeroFee,
		"also_asked_about_practice_area_id": idOrNil(alsoAskedArea(view.Markers)), "evergreen_minimum_cents": view.EvergreenMinimumCents,
		"unchecked_conflicts": view.Unchecked, "custom_fields": fields, "markers": markers, "archived": row.Archived,
	}
}

func decodeCustom(r *http.Request) ([]CustomInput, error) {
	var body struct {
		Values []map[string]any `json:"values"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, domain.Invalid("body", "body is invalid")
	}
	return CustomInputs(body.Values)
}

// CustomInputs reads the contract's CustomFieldValue list (values of
// putMatterCustomFields and its siblings, and each custom-field-values:bulk item).
func CustomInputs(values []map[string]any) ([]CustomInput, error) {
	var out []CustomInput
	for _, raw := range values {
		id, _ := raw["definition_id"].(string)
		key, _ := raw["key"].(string)
		value, err := oneCustomValue(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, CustomInput{DefinitionID: domain.ID(id), Key: key, Value: value})
	}
	return out, nil
}

func oneCustomValue(raw map[string]any) (string, error) {
	// value is the contract's CustomFieldValue.value; the typed keys are the older form.
	keys := []string{"value", "text", "long_text", "number", "money_cents", "date", "boolean", "pick", "contact_id"}
	found := ""
	count := 0
	for _, key := range keys {
		val, ok := raw[key]
		if !ok {
			continue
		}
		count++
		switch v := val.(type) {
		case nil:
			found = ""
		case string:
			found = v
		case float64:
			found = strconvTrim(v)
		case bool:
			if v {
				found = "true"
			} else {
				found = "false"
			}
		default:
			return "", domain.Invalid("custom_fields", "value is invalid")
		}
	}
	if count != 1 {
		return "", domain.Invalid("custom_fields", "set exactly one value")
	}
	return found, nil
}

func strconvTrim(v float64) string {
	if v == float64(int64(v)) {
		return jsonNumber(int64(v))
	}
	return jsonNumberFloat(v)
}

func jsonNumber(v int64) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(
		func() string { b, _ := json.Marshal(v); return string(b) }(), " ", ""), "\n", ""))
}

func jsonNumberFloat(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func reportCSV(table ReportTable) string {
	rows := [][]string{table.Columns}
	for _, row := range table.Rows {
		line := make([]string, len(table.Columns))
		for i, col := range table.Columns {
			line[i] = row[col]
		}
		rows = append(rows, line)
	}
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(csvJoin(row))
		b.WriteByte('\n')
	}
	return b.String()
}

const timeRFC3339 = "2006-01-02T15:04:05Z"

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, err error) {
	var api *domain.APIError
	if errors.As(err, &api) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(api.HTTPStatus())
		_ = json.NewEncoder(w).Encode(api)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(domain.APIError{Code: "internal", Message: "Practice couldn't finish that. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."})
}

func (h *Handler) csrf(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(csrfCookie); err == nil && len(c.Value) >= 32 {
		return c.Value
	}
	token := newToken()
	http.SetCookie(w, &http.Cookie{
		Name: csrfCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: cookieSecure(r),
	})
	return token
}

func cookieSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// requireWriteCSRF applies when the request carries any cookie, which is how a browser
// session reaches /api/v1. The CSRF cookie is scoped to Path=/ so the browser sends it
// with those API calls. A bearer call with no Cookie header is not a browser session.
func (h *Handler) requireWriteCSRF(r *http.Request) error {
	if r.Header.Get("Cookie") == "" {
		return nil
	}
	c, err := r.Cookie(csrfCookie)
	token := r.Header.Get("X-CSRF-Token")
	if err != nil || c.Value == "" || token == "" || token != c.Value {
		return domain.Forbidden("the security token is missing or out of date; reload the page and try again. A call that sends cookies must also send the X-CSRF-Token header")
	}
	return nil
}

func (h *Handler) checkCSRF(r *http.Request) error {
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" || c.Value != r.FormValue("csrf") {
		return domain.Forbidden("this form is out of date; reload the page and try again")
	}
	return nil
}
