package courtcal

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

//go:embed templates/*.html templates/*.js
var pageFS embed.FS

// MatterOption is one matter a reviewer can attach a proposal to.
type MatterOption struct {
	ID    domain.ID
	Label string
}

// Handler serves the review queue, the review popup, and the JSON API.
type Handler struct {
	Svc       *Service
	Principal func(*http.Request) (domain.Principal, error)
	Matters   func(ctx context.Context, p domain.Principal) ([]MatterOption, error)
	// Save stores a dropped file and returns the version to read. Nil refuses uploads.
	Save func(ctx context.Context, p domain.Principal, matter domain.ID, name, media string, body []byte) (Source, error)
	// Read returns the source text when p may read the proposal's file.
	Read func(ctx context.Context, p domain.Principal, row Proposal) (string, error)
	// PageLimit returns api.page_size and api.max_page_size. Nil uses those settings' install defaults.
	PageLimit func(ctx context.Context) (def, max int, err error)
	// Layouts keeps each user's arrangement and named setups of the queue and the
	// review page; nil draws the default arrangement.
	Layouts   pagelayout.Layouts
	templates *template.Template
}

// NewHandler parses the court calendar pages.
func NewHandler(svc *Service, principal func(*http.Request) (domain.Principal, error)) (*Handler, error) {
	set, err := template.ParseFS(pageFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Handler{Svc: svc, Principal: principal, templates: set}, nil
}

// Routes is the queue, the review popup, manual import, and the JSON API.
func (h *Handler) Routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /calendar/court-proposals/static/court.js", h.script)
	m.HandleFunc("GET /calendar/court-proposals", h.queue)
	m.HandleFunc("POST /calendar/court-proposals/import", h.importFile)
	m.HandleFunc("POST /calendar/court-proposals/bulk", h.bulk)
	m.HandleFunc("GET /calendar/court-proposals/{id}", h.review)
	m.HandleFunc("POST /calendar/court-proposals/{id}", h.decide)
	m.HandleFunc("POST /matters/{matter_id}/court-proposals/import", h.importMatter)
	m.HandleFunc("GET /api/v1/calendar/court-proposals", h.queueJSON)
	m.HandleFunc("POST /api/v1/calendar/court-proposals/{proposal_id}/accept", h.decideJSON("accept"))
	m.HandleFunc("POST /api/v1/calendar/court-proposals/{proposal_id}/decline", h.decideJSON("decline"))
	m.HandleFunc("POST /api/v1/calendar/court-proposals/{proposal_id}/defer", h.decideJSON("defer"))
	m.HandleFunc("POST /api/v1/calendar/court-proposals:bulk", h.bulkJSON)
	return m
}

func (h *Handler) script(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(pageFS, "templates/court.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(b)
}

func (h *Handler) principal(r *http.Request) (domain.Principal, error) {
	if h.Principal == nil {
		return domain.Principal{}, domain.Unauthenticated("sign in")
	}
	p, err := h.Principal(r)
	if err != nil {
		return domain.Principal{}, err
	}
	if p.Source == domain.SourceSystem {
		return domain.Principal{}, domain.Unauthenticated("sign in")
	}
	return p, nil
}

func (h *Handler) writeCaller(r *http.Request) (domain.Principal, error) {
	p, err := h.principal(r)
	if err != nil {
		return p, err
	}
	if err := courtStaff(p); err != nil {
		return domain.Principal{}, err
	}
	if r.Header.Get("Cookie") != "" {
		c, cerr := r.Cookie(practice.CSRFCookie)
		token := r.Header.Get("X-CSRF-Token")
		if cerr != nil || c.Value == "" || token != c.Value {
			return domain.Principal{}, domain.Forbidden("the security token is missing or out of date; reload the page and try again")
		}
	}
	return p, nil
}

func courtStaff(p domain.Principal) error {
	if p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff) {
		return nil
	}
	return domain.Forbidden("admin, attorney, or staff role is required")
}

func (h *Handler) formCaller(r *http.Request) (domain.Principal, error) {
	p, err := h.principal(r)
	if err != nil {
		return p, err
	}
	if err := courtStaff(p); err != nil {
		return domain.Principal{}, err
	}
	c, cerr := r.Cookie(practice.CSRFCookie)
	if cerr != nil || c.Value == "" || c.Value != r.FormValue("csrf") {
		return domain.Principal{}, domain.Forbidden("this form is out of date; reload the page and try again")
	}
	return p, nil
}

func (h *Handler) csrf(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(practice.CSRFCookie); err == nil {
		return c.Value
	}
	return ""
}

type queueView struct {
	shell
	CSRF      string
	Rows      []Proposal
	Matters   []MatterOption
	Waiting   bool
	BulkError string
}

func (h *Handler) queue(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	f := ListFilter{}
	if id := r.URL.Query().Get("file"); id != "" {
		f.FileID = domain.ID(id)
	}
	if id := r.URL.Query().Get("matter"); id != "" {
		f.MatterID = domain.ID(id)
	}
	rows, err := h.Svc.Queue(r.Context(), p, f)
	if err != nil {
		writeErr(w, err)
		return
	}
	s, err := h.arrange(r, p, PageQueue)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.render(w, r, "queue", "Court dates to review", queueView{
		shell: s, CSRF: h.csrf(w, r), Rows: rows, Matters: h.matters(r.Context(), p), Waiting: r.URL.Query().Get("waiting") == "1",
		BulkError: r.URL.Query().Get("bulk_error"),
	})
}

func (h *Handler) matters(ctx context.Context, p domain.Principal) []MatterOption {
	if h.Matters == nil {
		return nil
	}
	rows, err := h.Matters(ctx, p)
	if err != nil {
		return nil
	}
	return rows
}

type reviewView struct {
	shell
	CSRF          string
	Row           Proposal
	Preview       string
	VersionHref   string
	RenditionHref string
	Matters       []MatterOption
	Kinds         []string
}

func versionHref(row Proposal) string {
	if row.VersionID.IsZero() {
		return "/files/" + string(row.FileID)
	}
	return "/api/v1/files/" + string(row.FileID) + "/versions/" + string(row.VersionID) + "/download"
}

func renditionHref(row Proposal) string {
	if row.RenditionID.IsZero() {
		return ""
	}
	return "/api/v1/files/" + string(row.FileID) + "/renditions/" + string(row.RenditionID)
}

func (h *Handler) review(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s, err := h.arrange(r, p, PageReview)
	if err != nil {
		writeErr(w, err)
		return
	}
	row, err := h.Svc.Get(r.Context(), p, domain.ID(r.PathValue("id")))
	if err != nil {
		h.render(w, r, "review", "Review court date", reviewView{
			shell: s, CSRF: h.csrf(w, r), Matters: h.matters(r.Context(), p),
			Kinds: []string{KindHearing, KindAppearance, KindTrial, KindDeadline, KindCancel, KindReschedule, KindHistorical, KindFiling, KindRelative, KindMention},
		})
		return
	}
	preview := row.Excerpt
	if h.Read != nil {
		if text, err := h.Read(r.Context(), p, row); err == nil && strings.TrimSpace(text) != "" {
			preview = passageWindow(text, row.Excerpt)
		}
	}
	h.render(w, r, "review", "Review court date", reviewView{
		shell: s, CSRF: h.csrf(w, r), Row: row, Preview: preview, VersionHref: versionHref(row), RenditionHref: renditionHref(row),
		Matters: h.matters(r.Context(), p),
		Kinds:   []string{KindHearing, KindAppearance, KindTrial, KindDeadline, KindCancel, KindReschedule, KindHistorical, KindFiling, KindRelative, KindMention},
	})
}

func passageWindow(text, excerpt string) string {
	text = strings.TrimSpace(text)
	excerpt = strings.TrimSpace(excerpt)
	if excerpt == "" {
		return clip(text, 1200)
	}
	at := strings.Index(text, excerpt)
	if at < 0 {
		at = strings.Index(strings.ToLower(text), strings.ToLower(excerpt))
	}
	if at < 0 {
		return clip(excerpt+"\n\n"+text, 1600)
	}
	start := at - 400
	if start < 0 {
		start = 0
	}
	end := at + len(excerpt) + 400
	if end > len(text) {
		end = len(text)
	}
	return strings.TrimSpace(text[start:end])
}

func (h *Handler) decide(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeErr(w, domain.Invalid("form", "the form could not be read"))
		return
	}
	p, err := h.formCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := domain.ID(r.PathValue("id"))
	row, err := h.apply(r, p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if row.Status == StatusDeferred || unresolved(row.Status) {
		http.Redirect(w, r, "/calendar/court-proposals/"+string(id), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/calendar/court-proposals", http.StatusSeeOther)
}

func (h *Handler) apply(r *http.Request, p domain.Principal, id domain.ID) (Proposal, error) {
	switch r.FormValue("action") {
	case "accept":
		return h.Svc.Accept(r.Context(), p, id, editsFrom(r))
	case "decline":
		return h.Svc.Decline(r.Context(), p, id, editsFrom(r))
	case "defer":
		return h.Svc.Defer(r.Context(), p, id, editsFrom(r))
	default:
		return Proposal{}, domain.Invalid("action", "action must be accept, decline, or defer")
	}
}

func editsFrom(r *http.Request) Edits {
	title, kind, date, clock, end, loc, due := r.FormValue("title"), r.FormValue("kind"), r.FormValue("date"), r.FormValue("time"), r.FormValue("end_time"), r.FormValue("location"), r.FormValue("due_on")
	matter := domain.ID(r.FormValue("matter_id"))
	target := domain.ID(r.FormValue("target_event_id"))
	return Edits{
		Title: &title, Kind: &kind, Date: &date, Time: &clock, EndTime: &end, Location: &loc, DueOn: &due,
		MatterID: &matter, TargetEventID: &target, ConfirmSource: r.FormValue("confirm_source") == "on",
		ConfirmCalendarText: r.FormValue("confirm_calendar_text") == "on",
		SeenUpdatedAt:       formSeen(r.FormValue("seen_updated_at")),
	}
}

func formSeen(raw string) *string {
	if raw == "" {
		return nil
	}
	return &raw
}

func (h *Handler) bulk(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeErr(w, domain.Invalid("form", "the form could not be read"))
		return
	}
	p, err := h.formCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var ids []domain.ID
	seen := map[domain.ID]string{}
	for _, id := range r.Form["id"] {
		ids = append(ids, domain.ID(id))
		seen[domain.ID(id)] = r.FormValue("seen_" + id)
	}
	if _, _, err := h.Svc.Bulk(r.Context(), p, ids, r.FormValue("action"), seen); err != nil {
		http.Redirect(w, r, "/calendar/court-proposals?bulk_error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/calendar/court-proposals", http.StatusSeeOther)
}

func (h *Handler) importMatter(w http.ResponseWriter, r *http.Request) {
	h.importFile(w, r)
}

func (h *Handler) importFile(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := r.ParseMultipartForm(20 << 20); err != nil {
		writeErr(w, domain.Invalid("file", "the file could not be read"))
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, domain.Invalid("file", "choose a file"))
		return
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 20<<20+1))
	if err != nil || int64(len(body)) > 20<<20 {
		writeErr(w, domain.Invalid("file", "the file is too large"))
		return
	}
	if h.Save == nil {
		writeErr(w, domain.Invalid("file", "file storage is not available"))
		return
	}
	media := hdr.Header.Get("Content-Type")
	if media == "" {
		media = "application/octet-stream"
	}
	matter := r.FormValue("matter_id")
	if matter == "" {
		matter = r.PathValue("matter_id")
	}
	src, err := h.Save(r.Context(), p, domain.ID(matter), hdr.Filename, media, body)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := h.Svc.Import(r.Context(), p, src); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/calendar/court-proposals?waiting=1", http.StatusSeeOther)
}

func (h *Handler) queueJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := h.Svc.Queue(r.Context(), p, ListFilter{})
	if err != nil {
		writeErr(w, err)
		return
	}
	page, next, err := pageProposals(r, h.PageLimit, rows)
	if err != nil {
		writeErr(w, err)
		return
	}
	if page == nil {
		page = []Proposal{}
	}
	var cursor any
	if next != "" {
		cursor = next
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": page, "next_cursor": cursor})
}

func pageProposals(r *http.Request, limits func(context.Context) (int, int, error), rows []Proposal) ([]Proposal, string, error) {
	def, max := 50, 200
	if limits != nil {
		d, m, err := limits(r.Context())
		if err != nil {
			return nil, "", err
		}
		if d > 0 {
			def = d
		}
		if m > 0 {
			max = m
		}
	}
	limit := def
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > max {
			return nil, "", domain.Invalid("limit", "limit is between 1 and api.max_page_size")
		}
		limit = n
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	start := 0
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		start = -1
		for i, row := range rows {
			if string(row.ID) == cursor {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return nil, "", domain.Invalid("cursor", "that page cursor is not in this list")
		}
	}
	if start > len(rows) {
		start = len(rows)
	}
	end := start + limit
	next := ""
	if end < len(rows) {
		next = string(rows[end-1].ID)
	} else {
		end = len(rows)
	}
	return rows[start:end], next, nil
}

func (h *Handler) decideJSON(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.writeCaller(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		var ed Edits
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&ed); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, domain.Invalid("body", "the request was not valid JSON"))
				return
			}
		}
		id := domain.ID(r.PathValue("proposal_id"))
		var row Proposal
		switch action {
		case "accept":
			row, err = h.Svc.Accept(r.Context(), p, id, ed)
		case "decline":
			row, err = h.Svc.Decline(r.Context(), p, id, ed)
		case "defer":
			row, err = h.Svc.Defer(r.Context(), p, id, ed)
		default:
			writeErr(w, domain.Invalid("action", "action must be accept, decline, or defer"))
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, row)
	}
}

func (h *Handler) bulkJSON(w http.ResponseWriter, r *http.Request) {
	p, err := h.writeCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		IDs    []domain.ID          `json:"ids"`
		Action string               `json:"action"`
		Seen   map[domain.ID]string `json:"seen_updated_at"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, domain.Invalid("body", "the request was not valid JSON"))
		return
	}
	done, failed, err := h.Svc.Bulk(r.Context(), p, body.IDs, body.Action, body.Seen)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": done, "failed": failed})
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, name, title string, data any) {
	var buf bytes.Buffer
	if err := h.templates.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "Togavsu couldn't show this page. Reload it and try again.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", help.CSP)
	frame.Write(w, r, frame.Page{Title: title, Area: "calendar", Body: template.HTML(buf.String()), Scripts: []string{"/calendar/court-proposals/static/court.js"}})
}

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
	_ = json.NewEncoder(w).Encode(domain.APIError{Code: "internal", Message: "Court dates could not be updated. Try again."})
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
