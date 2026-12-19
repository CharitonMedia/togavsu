package calsync

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

//go:embed templates/*.html
var templateFS embed.FS

var pages = template.Must(template.New("calsync").Funcs(template.FuncMap{
	"kindLabel": calendar.KindLabel,
	"provider":  ProviderLabel,
	"dict":      dict,
}).ParseFS(templateFS, "templates/*.html"))

// pair is one key and its value in dict's arguments.
const pair = pgTrue + pgTrue

// dict builds a map from key, value arguments, for passing several values to a
// sub-template.
func dict(kv ...any) map[string]any {
	out := map[string]any{}
	for len(kv) >= pair {
		if k, ok := kv[0].(string); ok {
			out[k] = kv[pgTrue]
		}
		kv = kv[pair:]
	}
	return out
}

// Kinds are the event kinds the link form offers.
var kinds = []string{calendar.KindCourtDate, calendar.KindClientMeeting, calendar.KindDeadline, calendar.KindBlock, calendar.KindOther}

func (h *Handler) pageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /calendar/connected", h.connectedPage)
	m.HandleFunc("POST /calendar/connected/accounts", h.accountPost)
	m.HandleFunc("POST /calendar/connected/accounts/{id}/delete", h.accountDeletePost)
	m.HandleFunc("POST /calendar/connected/links", h.linkPost)
	m.HandleFunc("POST /calendar/connected/links/{id}/delete", h.linkDeletePost)
	m.HandleFunc("POST /calendar/connected/links/{id}/test", h.testPost)
	m.HandleFunc("POST /calendar/connected/links/{id}/sync", h.syncPost)
	m.HandleFunc("GET /calendar/connected/deleted", h.deletedPage)
	m.HandleFunc("POST /calendar/connected/deleted/{id}/restore", h.restorePost)
	m.HandleFunc("GET /calendar/connected/events/{id}/link", h.linkEventPage)
	m.HandleFunc("POST /calendar/connected/events/{id}/link", h.linkEventPost)
}

// page is what every calendar sync template gets.
type page struct {
	Title string
	CSRF  string
	Error string
	Data  any
	// Page is the layout page id and Layout the viewer's arrangement of it, for the
	// pages drawn in panels.
	Page   string
	Layout pagelayout.Arrangement
}

func (h *Handler) csrf(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(practice.CSRFCookie); err == nil && c.Value != "" {
		return c.Value
	}
	b := make([]byte, sha256.Size)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: practice.CSRFCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")})
	return token
}

// formCaller authenticates a form post and checks the double-submit csrf field.
func (h *Handler) formCaller(r *http.Request) (domain.Principal, error) {
	p, err := h.principal(r)
	if err != nil {
		return p, err
	}
	c, err := r.Cookie(practice.CSRFCookie)
	if err != nil || c.Value == "" || c.Value != r.FormValue("csrf") {
		return domain.Principal{}, domain.Forbidden("this form is out of date; reload the page and try again")
	}
	return p, nil
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, name string, v page) {
	v.CSRF = h.csrf(w, r)
	if err := h.arrange(r, name, &v); err != nil {
		var msg string
		status, msg = message(err)
		name, v = "error.html", page{Title: v.Title, CSRF: v.CSRF, Error: msg}
	}
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, name, v); err != nil {
		http.Error(w, "Togavsu couldn't show this page. Reload it and try again.", http.StatusInternalServerError)
		return
	}
	// Connected calendars uses the ordinary staff shell. Match its policy so
	// a saved confirmation can be replayed without relaxing the CSP.
	w.Header().Set("Content-Security-Policy", help.CSP)
	frame.Write(w, r, frame.Page{Title: v.Title, Area: "calendar", Body: template.HTML(buf.String()), Status: status})
}

// message is an error in plain words for the top of a page.
func message(err error) (int, string) {
	var api *domain.APIError
	if errors.As(err, &api) {
		msg := sentence(api.Message)
		if !strings.HasSuffix(msg, ".") {
			msg += "."
		}
		return api.HTTPStatus(), msg
	}
	return http.StatusInternalServerError, "Calendar sync couldn't finish that. Reload the page and try again. If it keeps failing, use Report a problem at the bottom of the sidebar."
}

// sentence starts msg with a capital letter.
func sentence(msg string) string {
	for i, r := range msg {
		if i == pgFalse {
			return strings.ToUpper(string(r)) + msg[len(string(r)):]
		}
	}
	return msg
}

func (h *Handler) pageErr(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := message(err)
	h.render(w, r, status, "error.html", page{Title: "Connected calendars", Error: msg})
}

// resultData is the plain page a successful form shows, with links on.
type resultData struct {
	Heading string
	Lines   []string
	Links   []resultLink
}

type resultLink struct{ Href, Label string }

func (h *Handler) result(w http.ResponseWriter, r *http.Request, title string, d resultData) {
	if len(d.Links) == 0 || d.Links[len(d.Links)-1].Href != "/calendar/connected" {
		d.Links = append(d.Links, resultLink{"/calendar/connected", "Back to Connected calendars"})
	}
	h.render(w, r, http.StatusOK, "result.html", page{Title: title, Data: d})
}

// --- the Connected calendars page ---

type accountRow struct {
	ID, Provider, Label, Status, LastError    string
	Email, TenantID, ClientID, DelegatedAdmin string
	SecretSet                                 bool
}

type linkRow struct {
	ID, Account, Calendar, LastSync, LastError string
	Push                                       bool
	// Failed are the changes this calendar kept refusing until they were marked failed.
	Failed []failedRow
}

// failedRow is one change marked failed: the event's title as the viewer may see it,
// a link to it when they may open it, and the provider's last message.
type failedRow struct {
	Title, Href, Error string
}

type userRow struct {
	ID, Name, Email string
	Link            *linkRow
}

type connectedData struct {
	Admin, UsersChoose, Paused bool
	Google, Microsoft          *accountRow
	Accounts                   []accountRow
	Firm                       *linkRow
	Users                      []userRow
	Me                         userRow
	CanChoose                  bool
	Deleted                    int
	// Form keeps what a refused form held, so the person can fix it.
	Form url.Values
}

func statusText(s string) string {
	switch s {
	case StatusOK:
		return "Working"
	case StatusError:
		return "Not working"
	}
	return "Not tested yet"
}

func (h *Handler) when(ctx context.Context, t time.Time) string {
	if t.IsZero() {
		return "Never"
	}
	return t.In(h.Sync.cal.Zone(ctx)).Format("Jan 2, 2006 3:04 PM")
}

func (h *Handler) connected(ctx context.Context, p domain.Principal, form url.Values) (connectedData, error) {
	d := connectedData{Admin: admin(p) == nil, Form: form}
	var err error
	if d.UsersChoose, err = h.Sync.flag(ctx, SettingUsersChoose); err != nil {
		return d, err
	}
	if d.Paused, err = h.Sync.Paused(ctx); err != nil {
		return d, err
	}
	d.CanChoose = d.Admin || d.UsersChoose
	accounts, err := h.Sync.d.Store.Accounts(ctx)
	if err != nil {
		return d, err
	}
	labels := map[domain.ID]string{}
	for _, a := range accounts {
		labels[a.ID] = a.Label
		row := accountRow{ID: string(a.ID), Provider: a.Provider, Label: a.Label, Status: statusText(a.Status), LastError: a.LastError,
			Email: a.Settings.ServiceAccountEmail, TenantID: a.Settings.TenantID, ClientID: a.Settings.ClientID, DelegatedAdmin: a.DelegatedAdmin}
		if v, err := h.Sync.d.Settings.Get(ctx, a.SecretRef); err == nil {
			row.SecretSet = v != ""
		}
		d.Accounts = append(d.Accounts, row)
		r := row
		if a.Provider == ProviderGoogle {
			d.Google = &r
		} else {
			d.Microsoft = &r
		}
	}
	links, err := h.Sync.Links(ctx, p)
	if err != nil {
		return d, err
	}
	byOwner := map[domain.ID]*linkRow{}
	for _, l := range links {
		row := &linkRow{ID: string(l.ID), Account: labels[l.AccountID], Calendar: l.ExternalCalendarID, LastSync: h.when(ctx, l.LastSyncAt),
			LastError: l.LastError, Push: l.WatchID != ""}
		if row.Failed, err = h.failedRows(ctx, p, l.ID); err != nil {
			return d, err
		}
		if l.Firm() {
			d.Firm = row
		} else {
			byOwner[l.OwnerUserID] = row
		}
	}
	me, err := h.Sync.d.Users.Get(ctx, p.UserID)
	if err != nil {
		return d, err
	}
	d.Me = userRow{ID: string(me.ID), Name: me.Name, Email: me.Email, Link: byOwner[me.ID]}
	if d.Admin && h.People != nil {
		people, err := h.People(ctx)
		if err != nil {
			return d, err
		}
		sort.Slice(people, func(i, j int) bool { return people[i].Name < people[j].Name })
		for _, u := range people {
			if !u.Active || u.ID == domain.SystemUserID {
				continue
			}
			roles, err := domain.ParseRoles(u.Roles)
			if err != nil {
				continue
			}
			pr := domain.Principal{Roles: roles}
			if !pr.HasRole(domain.RoleAdmin) && !pr.HasRole(domain.RoleAttorney) && !pr.HasRole(domain.RoleStaff) {
				continue
			}
			d.Users = append(d.Users, userRow{ID: string(u.ID), Name: u.Name, Email: u.Email, Link: byOwner[u.ID]})
		}
	}
	gone, err := h.Sync.DeletedEvents(ctx, p)
	if err != nil {
		return d, err
	}
	d.Deleted = len(gone)
	return d, nil
}

// failedRows lists a linked calendar's failed changes for p. An event p can't open
// shows without its title.
func (h *Handler) failedRows(ctx context.Context, p domain.Principal, link domain.ID) ([]failedRow, error) {
	copies, err := h.Sync.failedCopies(ctx, link)
	if err != nil {
		return nil, err
	}
	var out []failedRow
	for _, c := range copies {
		row := failedRow{Title: "An event you can't open", Error: c.LastError}
		if c.Pending == OpDelete {
			row.Title = "A deleted event"
		} else if ev, err := h.Sync.cal.GetEvent(ctx, p, c.EventID); err == nil {
			row.Title, row.Href = ev.Title, "/calendar/events/"+string(ev.ID)
		}
		out = append(out, row)
	}
	return out, nil
}

func (h *Handler) connectedPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	if err := staff(p); err != nil {
		h.pageErr(w, r, err)
		return
	}
	d, err := h.connected(r.Context(), p, nil)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	h.render(w, r, http.StatusOK, "connected.html", page{Title: "Connected calendars", Data: d})
}

// refused draws the Connected calendars page again with err at the top and the form's
// values kept.
func (h *Handler) refused(w http.ResponseWriter, r *http.Request, p domain.Principal, err error) {
	status, msg := message(err)
	d, derr := h.connected(r.Context(), p, r.PostForm)
	if derr != nil {
		h.pageErr(w, r, err)
		return
	}
	h.render(w, r, status, "connected.html", page{Title: "Connected calendars", Error: msg, Data: d})
}

func (h *Handler) accountPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	a, err := h.Sync.SaveAccount(r.Context(), p, AccountInput{Provider: r.PostFormValue("provider"), Label: r.PostFormValue("label"),
		Secret: strings.TrimSpace(r.PostFormValue("secret")), DelegatedAdmin: r.PostFormValue("delegated_admin"),
		TenantID: r.PostFormValue("tenant_id"), ClientID: r.PostFormValue("client_id")})
	if err != nil {
		h.refused(w, r, p, err)
		return
	}
	lines := []string{"The credential is stored encrypted. Togavsu never shows it again."}
	if a.Provider == ProviderGoogle && a.DelegatedAdmin == "" && a.Settings.ServiceAccountEmail != "" {
		lines = append(lines, "Share each calendar with "+a.Settings.ServiceAccountEmail+" and give it Make changes to events.")
	}
	lines = append(lines, "Next, pick the firm calendar and each person's calendar, then use Test on each one.")
	h.result(w, r, "Account saved", resultData{Heading: ProviderLabel(a.Provider) + " is connected", Lines: lines})
}

func (h *Handler) accountDeletePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	if err := h.Sync.DeleteAccount(r.Context(), p, domain.ID(r.PathValue("id"))); err != nil {
		h.refused(w, r, p, err)
		return
	}
	h.result(w, r, "Account removed", resultData{Heading: "The account is disconnected",
		Lines: []string{"Its credential was cleared and the calendars linked through it were unlinked. Events already in those calendars stay there."}})
}

func (h *Handler) linkPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	in := LinkInput{AccountID: domain.ID(r.PostFormValue("account_id")), OwnerUserID: domain.ID(r.PostFormValue("owner_user_id")),
		CalendarID: r.PostFormValue("calendar_id")}
	if in.AccountID.IsZero() {
		h.refused(w, r, p, domain.Invalid("account_id", "pick the Google or Microsoft account the calendar is in"))
		return
	}
	l, err := h.Sync.SaveLink(r.Context(), p, in)
	if err != nil {
		h.refused(w, r, p, err)
		return
	}
	whose := "The firm calendar"
	if !l.OwnerUserID.IsZero() {
		whose = "The calendar"
		if u, err := h.Sync.d.Users.Get(r.Context(), l.OwnerUserID); err == nil {
			whose = u.Name + "'s calendar"
		}
	}
	h.result(w, r, "Calendar linked", resultData{Heading: whose + " is linked",
		Lines: []string{whose + " is " + l.ExternalCalendarID + ".", "Togavsu sends events to it and reads changes every few minutes. Use Test to check it now."}})
}

func (h *Handler) linkDeletePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	if err := h.Sync.DeleteLink(r.Context(), p, domain.ID(r.PathValue("id"))); err != nil {
		h.refused(w, r, p, err)
		return
	}
	h.result(w, r, "Calendar unlinked", resultData{Heading: "The calendar is unlinked",
		Lines: []string{"Togavsu no longer sends to it or reads from it. Events already there stay."}})
}

func (h *Handler) testPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	res, err := h.Sync.TestLink(r.Context(), p, domain.ID(r.PathValue("id")))
	if err != nil {
		h.refused(w, r, p, err)
		return
	}
	heading := "The test worked"
	if !res.OK {
		heading = "The test didn't work"
	}
	h.result(w, r, "Calendar test", resultData{Heading: heading, Lines: []string{res.Message}})
}

func (h *Handler) syncPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	res, err := h.Sync.SyncNow(r.Context(), p, domain.ID(r.PathValue("id")))
	if err != nil {
		h.refused(w, r, p, err)
		return
	}
	h.result(w, r, "Calendar synced", resultData{Heading: "The calendar is up to date", Lines: []string{
		count(res.Added, "event came in", "events came in"), count(res.Changed, "event changed", "events changed"),
		count(res.Removed, "event was deleted", "events were deleted"), count(res.PutBack, "event was put back", "events were put back"),
		count(res.Sent, "event was sent out", "events were sent out"),
	}, Links: []resultLink{{"/calendar", "Open the calendar"}}})
}

func count(n int, one, many string) string {
	if n == pgTrue {
		return strconv.Itoa(n) + " " + one + "."
	}
	return strconv.Itoa(n) + " " + many + "."
}

// --- deleted events ---

type deletedRow struct {
	ID, Title, Kind, When, Summary, DeletedAt string
}

func (h *Handler) deletedPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	rows, err := h.Sync.DeletedEvents(r.Context(), p)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	var out []deletedRow
	for _, d := range rows {
		j := deletedJSON(p, d)
		out = append(out, deletedRow{ID: string(d.Event.ID), Title: j["title"].(string), Kind: d.Event.Kind,
			When: h.span(r.Context(), d.Event), Summary: d.Summary, DeletedAt: h.when(r.Context(), d.DeletedAt)})
	}
	h.render(w, r, http.StatusOK, "deleted.html", page{Title: "Deleted in outside calendars", Data: out})
}

func (h *Handler) span(ctx context.Context, e calendar.Event) string {
	loc := h.Sync.cal.Zone(ctx)
	if e.AllDay {
		return "All day " + e.Start().In(loc).Format("Mon Jan 2, 2006")
	}
	return e.Start().In(loc).Format("Mon Jan 2, 2006 3:04 PM") + " to " + e.End().In(loc).Format("3:04 PM")
}

func (h *Handler) restorePost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	e, err := h.Sync.RestoreDeleted(r.Context(), p, domain.ID(r.PathValue("id")))
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	h.result(w, r, "Event restored", resultData{Heading: e.Title + " is back on the calendar",
		Lines: []string{"It was sent out to the linked calendars again."},
		Links: []resultLink{{"/calendar/events/" + string(e.ID), "Open the event"}, {"/calendar/connected/deleted", "Back to deleted events"}}})
}

// --- linking an outside event to a matter ---

type linkEventData struct {
	ID, Title, When string
	Query           string
	Matters         []calendar.MatterChoice
	Searched        bool
	Kinds           []string
	Kind            string
}

func (h *Handler) linkEventView(r *http.Request, p domain.Principal) (linkEventData, error) {
	ctx := r.Context()
	e, err := h.Sync.cal.GetEvent(ctx, p, domain.ID(r.PathValue("id")))
	if err != nil {
		return linkEventData{}, err
	}
	if !e.IsExternal() {
		return linkEventData{}, domain.Invalid("calendar_event_id", "this event is already a Togavsu event")
	}
	if e.BusyOnly && e.ExternalOwner != p.UserID {
		return linkEventData{}, domain.Forbidden("this event is on another user's own calendar; only they can link it")
	}
	d := linkEventData{ID: string(e.ID), Title: e.Title, When: h.span(ctx, e), Kinds: kinds, Kind: calendar.KindOther}
	q := strings.TrimSpace(r.FormValue("q"))
	if q != "" {
		d.Query, d.Searched = q, true
		if d.Matters, err = h.Sync.cal.SearchMatters(ctx, p, q); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (h *Handler) linkEventPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	d, err := h.linkEventView(r, p)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	h.render(w, r, http.StatusOK, "link.html", page{Title: "Link to a matter", Data: d})
}

func (h *Handler) linkEventPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.formCaller(r)
	if err != nil {
		h.pageErr(w, r, err)
		return
	}
	id := domain.ID(r.PathValue("id"))
	matter, kind := domain.ID(r.PostFormValue("matter_id")), r.PostFormValue("kind")
	e, err := h.Sync.LinkEvent(r.Context(), p, id, matter, kind)
	if err != nil {
		status, msg := message(err)
		d, derr := h.linkEventView(r, p)
		if derr != nil {
			h.pageErr(w, r, err)
			return
		}
		d.Kind = kind
		h.render(w, r, status, "link.html", page{Title: "Link to a matter", Error: msg, Data: d})
		return
	}
	label := "the matter"
	if m, err := h.Sync.cal.PickedMatter(r.Context(), p, e.MatterID); err == nil {
		label = m.Label
	}
	h.result(w, r, "Event linked", resultData{Heading: e.Title + " is linked to " + label,
		Lines: []string{"It's a " + strings.ToLower(calendar.KindLabel(e.Kind)) + " now, and goes out to the linked calendars like any Togavsu event."},
		Links: []resultLink{{"/calendar/events/" + string(e.ID), "Open the event"}, {"/practice/matters/" + string(e.MatterID), "Open the matter"}}})
}
