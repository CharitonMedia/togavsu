package billing

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The time screens follow the PMS: the Time entries table with its filters and
// totals, the Timers popout (up to billing.timers_active_max timers, pause, reset, discard, then a save
// review) and the Log time popout. The popouts are fragments the shell loads into its
// slide-in panel; each also has a full page for a browser without scripts.
//
// The time page is a stack of panels, each its own template block with a stable id:
// time-summary, time-filters, time-log, time-review, time-entries and time-bulk.
//
// Another screen opens Log time with a matter chosen by linking to
// /billing/time/log?matter_id=ID with data-popout="/billing/ui/log-time?matter_id=ID".

// timeScreenMax is how many entries the table shows, newest first, as the PMS does.
const timeScreenMax = domain.TimeScreenRowsMax

// timeRow is one row of the time entries table.
type timeRow struct {
	TimeEntry
	Staff, StaffFull, EnteredBy string
	MatterNumber, MatterName    string
	Client, Activity            string
	Hours, Value                string
	// Editable is an unbilled entry on a matter the viewer may write time on. Locked is a
	// billed entry, which changes only after its invoice is voided.
	Editable, Locked bool
	CSRF             string
	Error            string
}

// timeEdit is one row opened for inline editing.
type timeEdit struct {
	timeRow
	// Picks is the row's matter picker, tied to the row's edit form.
	Picks      practice.MatterList
	Activities []NamedType
}

// timeQuery is the filter form as the viewer set it.
type timeQuery struct{ UserID, MatterID, From, To, Billable, Status string }

// userOption is one person in a staff picker.
type userOption struct {
	ID       domain.ID
	Name     string
	Selected bool
}

// timeScreen is the time entries table and its panels.
type timeScreen struct {
	Rows          []timeRow
	Drafts        []TimeEntry // timer drafts that wait for review
	Filter        timeQuery
	Staff         []userOption
	MatterLabel   string
	Count         int
	Hours, Value  string
	WIP, WIPHours string
	Truncated     bool
	Limit         int
}

// logForm is the Log time form, inline on the time page and in the popout.
type logForm struct {
	MatterID    domain.ID
	Matter      string
	Users       []userOption
	Date        string
	Hours       string
	Description string
	Activity    string
	Billable    bool
	Flat        bool
	Hint        string
	Error       string
}

// timerCard is one active timer in the popout.
type timerCard struct {
	ID          domain.ID
	Matter      string
	Running     bool
	Seconds     int64
	Clock       string
	Description string
	// MatterID is the timer's matter; Picks keeps it listed even when it's closed.
	MatterID domain.ID
	Picks    practice.MatterList
	// NoMatter is a timer started before its matter was picked, as the PMS allows.
	NoMatter bool
}

// timerReview is the save review a timer opens on Stop and save.
type timerReview struct {
	ID          domain.ID
	Matter      string
	Clock       string
	Hours       string
	Picks       practice.MatterList
	Selected    string
	Users       []userOption
	Date        string
	Activity    string
	Description string
	Billable    bool
	Flat        bool
	Hint        string
	// Increments is the timed duration in whole firm increments. The form sends it back with
	// the hours it showed, so an unchanged duration saves exactly, whatever the increment.
	Increments int
	Shown      string
}

// timersPanel is the Timers popout.
type timersPanel struct {
	Cards     []timerCard
	Review    *timerReview
	Used, Max int
	Full      bool
	CanWrite  bool
	Notice    string
	Error     string
}

func isHX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// hrs writes minutes as hours with one decimal when that is exact (the 6-minute
// increment) and two otherwise.
func hrs(minutes int64) string {
	s := fmt.Sprintf("%.2f", float64(minutes)/60)
	if strings.HasSuffix(s, "0") {
		s = s[:len(s)-1]
	}
	return s
}

// clock writes seconds as H:MM:SS.
func clock(seconds int64) string {
	seconds = max(seconds, int64(0))
	return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds%3600/60, seconds%60)
}

func firstName(name string) string {
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	return name
}

// formMinutes reads a duration as hours ("1.5") or, from older forms, minutes.
func formMinutes(r *http.Request, prefix string) (int64, error) {
	if v := strings.TrimSpace(r.FormValue(prefix + "hours")); v != "" {
		h, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(h) || math.IsInf(h, 0) || h > domain.TimeEntryHoursMax {
			return 0, domain.Invalid(prefix+"hours", "Enter the hours worked, up to 24, such as 1.5.")
		}
		minutes := int64(math.Ceil(h*60 - 1e-6))
		if !positive(minutes) {
			return 0, domain.Invalid(prefix+"hours", "Enter the hours worked, up to 24, such as 1.5.")
		}
		return minutes, nil
	}
	minutes, err := strconv.Atoi(strings.TrimSpace(r.FormValue(prefix + "minutes")))
	if err != nil || !positive(int64(minutes)) {
		return 0, domain.Invalid(prefix+"minutes", "Enter the minutes worked as a whole number above zero.")
	}
	return int64(minutes), nil
}

// incrementHint says how a duration rounds.
func incrementHint(inc int) string {
	if inc == domain.BillingTimeIncrementMinutes {
		return "Rounds up to the next 0.1 (6 minutes)."
	}
	if inc <= domain.TimeIncrementMinutesMin {
		return "Logged to the minute."
	}
	return fmt.Sprintf("Rounds up to the next %d minutes.", inc)
}

// staffOptions lists the firm's active staff, attorneys and admins, the caller always
// among them, with selected chosen.
func (h *Handler) staffOptions(ctx context.Context, p domain.Principal, selected domain.ID) []userOption {
	var list []domain.User
	if h.Svc.d.Users != nil {
		list, _ = h.Svc.d.Users(ctx)
	}
	seen := map[domain.ID]bool{}
	var out []userOption
	for _, u := range list {
		if !u.Active || seen[u.ID] || !staffUser(u) {
			continue
		}
		seen[u.ID] = true
		out = append(out, userOption{ID: u.ID, Name: u.Name})
	}
	if !seen[p.UserID] {
		if u, err := h.Svc.d.Practice.User(ctx, p.UserID); err == nil {
			out = append(out, userOption{ID: u.ID, Name: u.Name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	for i := range out {
		out[i].Selected = out[i].ID == selected
	}
	return out
}

func staffUser(u domain.User) bool {
	roles, _ := domain.ParseRoles(u.Roles)
	for _, r := range roles {
		if r == domain.RoleAdmin || r == domain.RoleAttorney || r == domain.RoleStaff {
			return true
		}
	}
	return false
}

// rowNamer fills the table's names, reading each matter, person and client once.
type rowNamer struct {
	h       *Handler
	ctx     context.Context
	p       domain.Principal
	pg      *page
	matters map[domain.ID]domain.Matter
	users   map[domain.ID]string
	clients map[domain.ID]string
	write   map[domain.ID]bool
}

func (h *Handler) namer(ctx context.Context, p domain.Principal, pg *page) *rowNamer {
	n := &rowNamer{h: h, ctx: ctx, p: p, pg: pg, matters: map[domain.ID]domain.Matter{}, users: map[domain.ID]string{},
		clients: map[domain.ID]string{}, write: map[domain.ID]bool{}}
	if h.Svc.d.Users != nil {
		if list, err := h.Svc.d.Users(ctx); err == nil {
			for _, u := range list {
				n.users[u.ID] = u.Name
			}
		}
	}
	return n
}

func (n *rowNamer) user(id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	name, ok := n.users[id]
	if !ok {
		if u, err := n.h.Svc.d.Practice.User(n.ctx, id); err == nil {
			name = u.Name
		}
		n.users[id] = name
	}
	return name
}

func (n *rowNamer) matter(id domain.ID) domain.Matter {
	m, ok := n.matters[id]
	if !ok {
		m, _ = n.h.Svc.d.Practice.Matter(n.ctx, id)
		n.matters[id] = m
	}
	return m
}

func (n *rowNamer) client(matter domain.ID) string {
	name, ok := n.clients[matter]
	if !ok {
		if ids := n.h.Svc.clientParties(matter); len(ids) > 0 {
			name = n.h.Svc.clientName(n.ctx, ids[0])
		}
		n.clients[matter] = name
	}
	return name
}

func (n *rowNamer) writable(matter domain.ID) bool {
	ok, seen := n.write[matter]
	if !seen {
		ok = n.h.Svc.allow(n.ctx, n.p, domain.ResTime, domain.ActionWrite, matter) == nil
		n.write[matter] = ok
	}
	return ok
}

func (n *rowNamer) row(e TimeEntry) timeRow {
	m := n.matter(e.MatterID)
	full := n.user(e.UserID)
	r := timeRow{TimeEntry: e, Staff: firstName(full), StaffFull: full, MatterNumber: m.Number, MatterName: m.Name,
		Client: n.client(e.MatterID), Activity: n.pg.TypeNames[e.ActivityType], Hours: hrs(e.Minutes()), CSRF: n.pg.CSRF}
	if r.MatterNumber == "" {
		r.MatterNumber = m.Name
	}
	if !e.CreatedBy.IsZero() && e.CreatedBy != e.UserID {
		r.EnteredBy = firstName(n.user(e.CreatedBy))
	}
	v, _ := timeAmount(e.RateCents, e.Minutes())
	r.Value = v.String()
	r.Locked = !e.InvoiceID.IsZero()
	r.Editable = !r.Locked && n.writable(e.MatterID)
	return r
}

func (h *Handler) timePage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	qf := timeQuery{UserID: q(r, "user_id"), MatterID: q(r, "matter_id"), From: q(r, "from_date"), To: q(r, "to_date"),
		Billable: q(r, "billable"), Status: q(r, "status")}
	f := TimeFilter{MatterID: domain.ID(qf.MatterID), UserID: domain.ID(qf.UserID), FromDate: qf.From, ToDate: qf.To, Newest: true, Max: timeScreenMax}
	switch qf.Billable {
	case "yes":
		f.Billable = boolPtr(true)
	case "no":
		f.Billable = boolPtr(false)
	default:
		qf.Billable = ""
	}
	switch qf.Status {
	case "unbilled":
		f.Unbilled = true
	case "billed":
		f.Billed = true
	default:
		qf.Status = ""
	}
	rows, err := h.Svc.TimeEntries(ctx, p, f)
	if err != nil {
		return "", err
	}
	pg.Title, pg.Time = "Time Entries", rows
	pg.Activities = h.typeNames(ctx, p, false, pg)
	pg.CanWrite = h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, "") == nil
	h.pickers(ctx, p, pg)
	n := h.namer(ctx, p, pg)
	v := timeScreen{Filter: qf, Count: len(rows), Limit: timeScreenMax, Truncated: len(rows) >= timeScreenMax}
	var minutes, wipMinutes int64
	var value, wip domain.Cents
	for _, e := range rows {
		row := n.row(e)
		v.Rows = append(v.Rows, row)
		if e.NeedsReview && row.Editable {
			v.Drafts = append(v.Drafts, e)
		}
		amt, _ := timeAmount(e.RateCents, e.Minutes())
		minutes += e.Minutes()
		value += amt
		if e.Billable && e.InvoiceID.IsZero() {
			wip += amt
			wipMinutes += e.Minutes()
		}
		pg.MatterNames[e.MatterID] = row.MatterNumber + " " + row.MatterName
	}
	v.Hours, v.Value, v.WIP, v.WIPHours = hrs(minutes), value.String(), wip.String(), hrs(wipMinutes)
	v.Staff = h.staffOptions(ctx, p, domain.ID(qf.UserID))
	if qf.UserID != "" {
		found := false
		for _, o := range v.Staff {
			found = found || o.ID == domain.ID(qf.UserID)
		}
		if !found {
			v.Staff = append(v.Staff, userOption{ID: domain.ID(qf.UserID), Name: n.user(domain.ID(qf.UserID)), Selected: true})
		}
	}
	for _, c := range pg.Matters.Readable.Choices {
		if c.ID == domain.ID(qf.MatterID) {
			v.MatterLabel = c.Label
		}
	}
	if v.MatterLabel == "" && qf.MatterID != "" {
		// A matter past the picker's cap: label it when p may read it, as the filter checks.
		if ok, err := h.Svc.visible(ctx, p, domain.ID(qf.MatterID)); err == nil && ok {
			if m := n.matter(domain.ID(qf.MatterID)); !m.ID.IsZero() {
				v.MatterLabel = practice.MatterLabel(m)
			}
		}
	}
	pg.TimeView = v
	pg.Log = h.newLogForm(ctx, p, pg, domain.ID(qf.MatterID))
	return "time.html", nil
}

// newLogForm is a blank Log time form, matter chosen when the caller may log time on it.
func (h *Handler) newLogForm(ctx context.Context, p domain.Principal, pg *page, matter domain.ID) logForm {
	f := logForm{Users: h.staffOptions(ctx, p, p.UserID), Date: pg.Today, Billable: true, Hint: incrementHint(h.Svc.incrementMinutes(ctx))}
	if matter.IsZero() {
		return f
	}
	listed := false
	for _, c := range pg.Matters.Pickable.Choices {
		if c.ID == matter {
			f.MatterID, f.Matter, listed = c.ID, c.Label, true
		}
	}
	// A matter past the picker's cap stays chosen when p may log time on it and it's open.
	if !listed && h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, matter) != nil {
		return f
	}
	full, err := h.Svc.d.Practice.Matter(ctx, matter)
	if err != nil || (!listed && !practice.PickableMatter(full)) {
		return f
	}
	if !listed {
		f.MatterID, f.Matter = full.ID, practice.MatterLabel(full)
	}
	if full.BillingType == "flat" {
		f.Flat, f.Billable = true, false
	}
	return f
}

// logFormFrom keeps what the person typed when a Log time form is refused.
func (h *Handler) logFormFrom(ctx context.Context, p domain.Principal, pg *page, r *http.Request, err error) logForm {
	f := h.newLogForm(ctx, p, pg, domain.ID(r.FormValue("matter_id")))
	if f.MatterID.IsZero() {
		// Keep a typed matter id the picker doesn't list.
		f.MatterID = domain.ID(strings.TrimSpace(r.FormValue("matter_id")))
	}
	f.Users = h.staffOptions(ctx, p, domain.ID(r.FormValue("user_id")))
	f.Date, f.Hours, f.Description = r.FormValue("worked_on"), r.FormValue("hours"), r.FormValue("description")
	f.Activity, f.Billable = r.FormValue("activity_type_id"), r.FormValue("billable") != ""
	f.Error = errText(err)
	return f
}

func errText(err error) string {
	var api *domain.APIError
	if asAPI(err, &api) {
		return api.Message
	}
	return "Togavsu hit an unexpected error. Try again. If it keeps happening, tell an admin."
}

// logPage is the full page for Log time.
func (h *Handler) logPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	pg.Title = "Log time"
	pg.CanWrite = h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, "") == nil
	if !pg.CanWrite {
		return "", domain.Forbidden("time")
	}
	pg.Activities = h.typeNames(ctx, p, false, pg)
	h.pickers(ctx, p, pg)
	pg.Log = h.newLogForm(ctx, p, pg, domain.ID(q(r, "matter_id")))
	return "time_log.html", nil
}

// timersPage is the full page for the Timers popout.
func (h *Handler) timersPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	pg.Title = "Timers"
	if err := h.fillTimers(r.Context(), p, pg, domain.ID(q(r, "review")), nil); err != nil {
		return "", err
	}
	// The page frame shows the notice and error already.
	pg.TimerPanel.Notice, pg.TimerPanel.Error = "", ""
	return "timers.html", nil
}

// fillTimers builds the Timers popout. review opens that timer's save review; form, when
// set, keeps what the person typed into a refused review.
func (h *Handler) fillTimers(ctx context.Context, p domain.Principal, pg *page, review domain.ID, form url.Values) error {
	timers, err := h.Svc.Timers(ctx, p)
	if err != nil {
		return err
	}
	limit := h.Svc.timersMax(ctx)
	tp := timersPanel{Max: limit, Used: len(timers), Full: len(timers) >= limit,
		CanWrite: h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, "") == nil, Notice: pg.Notice, Error: pg.Error}
	pg.Activities = h.typeNames(ctx, p, false, pg)
	if tp.CanWrite {
		h.pickers(ctx, p, pg)
	}
	now := h.Svc.now()
	for _, t := range timers {
		var m domain.Matter
		label := "No matter yet"
		if !t.MatterID.IsZero() {
			m, _ = h.Svc.d.Practice.Matter(ctx, t.MatterID)
			label = strings.TrimSpace(m.Number + " " + m.Name)
		}
		secs := t.Seconds(now)
		card := timerCard{ID: t.ID, Matter: label, Running: t.RunningSince != nil, Seconds: secs, Clock: clock(secs), Description: t.Description,
			MatterID: t.MatterID, NoMatter: t.MatterID.IsZero()}
		if tp.CanWrite {
			card.Picks = keepMatter(pg.Matters.Pickable, pg.Matters.Readable, t.MatterID)
		}
		picks := card.Picks
		// The card posts on change and a blank matter is ignored, so a timer with a
		// matter gets no blank choice.
		card.Picks.NoBlank = !t.MatterID.IsZero()
		tp.Cards = append(tp.Cards, card)
		if t.ID == review && tp.CanWrite {
			inc := h.Svc.incrementMinutes(ctx)
			n := incrementsFor(secs, inc)
			rv := &timerReview{ID: t.ID, Matter: label, Clock: clock(secs), Hours: hrs(int64(n * inc)), Increments: n,
				Picks: picks, Selected: string(t.MatterID), Users: h.staffOptions(ctx, p, p.UserID), Date: pg.Today, Activity: t.ActivityType,
				Description: t.Description, Billable: m.BillingType != "flat", Flat: m.BillingType == "flat", Hint: incrementHint(inc)}
			if form != nil {
				rv.Selected = form.Get("matter_id")
				rv.Users = h.staffOptions(ctx, p, domain.ID(form.Get("user_id")))
				rv.Date, rv.Hours, rv.Description = form.Get("worked_on"), form.Get("hours"), form.Get("description")
				rv.Shown = form.Get("hours_shown")
				rv.Activity, rv.Billable = form.Get("activity_type_id"), form.Get("billable") != ""
			}
			tp.Review = rv
		}
	}
	pg.TimerPanel = tp
	return nil
}

// fragment writes one template on its own, for the shell's popout or a table row.
func (h *Handler) fragment(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := h.Templates.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "This part of the page didn't load because of a server error. Reload the page; if it still fails, tell your admin.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// formPost runs the checks every browser form gets: a signed-in principal, a readable
// form and the CSRF token. It answers a refusal itself.
func (h *Handler) formPost(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	p, err := h.principal(r)
	if err == nil {
		err = h.parseForm(w, r)
	}
	if err == nil {
		err = checkCSRF(r)
	}
	if err != nil {
		formFail(w, err)
		return domain.Principal{}, false
	}
	return p, true
}

// redirectBack sends a plain form back to back with its notice or error.
func redirectBack(w http.ResponseWriter, r *http.Request, back, notice string, err error) {
	v := url.Values{}
	if err != nil {
		var api *domain.APIError
		if !asAPI(err, &api) {
			writeErr(w, err)
			return
		}
		v.Set("error", api.Message)
	} else if notice != "" {
		v.Set("notice", notice)
	}
	if len(v) > 0 {
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		back += sep + v.Encode()
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// backTo is the form's own return path when it is a billing screen, else def.
func backTo(r *http.Request, def string) string {
	b := r.FormValue("back")
	if strings.HasPrefix(b, "/billing/") && !strings.HasPrefix(b, "//") && !strings.ContainsAny(b, "\\\r\n") {
		return b
	}
	return def
}

// timerForm reads the timer card's fields; a field the form did not send stays as it is.
func timerForm(r *http.Request) TimerInput {
	var in TimerInput
	if _, ok := r.PostForm["matter_id"]; ok && r.PostForm.Get("matter_id") != "" {
		id := domain.ID(r.PostForm.Get("matter_id"))
		in.MatterID = &id
	}
	if _, ok := r.PostForm["description"]; ok {
		d := r.PostForm.Get("description")
		in.Description = &d
	}
	if v := r.PostForm.Get("activity_type_id"); v != "" {
		id := domain.ID(v)
		in.ActivityTypeID = &id
	}
	return in
}

// saveForm reads the timer save review into a time entry input.
// unchangedHours reports that a save review's duration is the one it was drawn with.
func unchangedHours(r *http.Request) bool {
	return strings.TrimSpace(r.PostForm.Get("hours")) == strings.TrimSpace(r.PostForm.Get("hours_shown"))
}

func (h *Handler) saveForm(r *http.Request) (TimeInput, error) {
	var in TimeInput
	if v := r.PostForm.Get("matter_id"); v != "" {
		id := domain.ID(v)
		in.MatterID = &id
	}
	if v := r.PostForm.Get("user_id"); v != "" {
		id := domain.ID(v)
		in.UserID = &id
	}
	if v := r.PostForm.Get("worked_on"); v != "" {
		in.WorkedOn = &v
	}
	hours := strings.TrimSpace(r.PostForm.Get("hours"))
	if n, err := strconv.Atoi(r.PostForm.Get("increments")); err == nil && positive(int64(n)) && unchangedHours(r) {
		// The duration was not changed: save the timed increments exactly. Shown hours are
		// rounded (10 minutes shows as 0.17), and reading them back would round up again.
		in.Increments = &n
	} else if hours != "" {
		minutes, err := formMinutes(r, "")
		if err != nil {
			return in, err
		}
		n := incrementsFor(minutes*60, h.Svc.incrementMinutes(r.Context()))
		in.Increments = &n
	}
	d := r.PostForm.Get("description")
	in.Description = &d
	act := domain.ID(r.PostForm.Get("activity_type_id"))
	in.ActivityTypeID = &act
	billable := r.PostForm.Get("billable") != ""
	in.Billable = &billable
	return in, nil
}

// editRow builds the inline edit row for one entry.
func (h *Handler) editRow(ctx context.Context, p domain.Principal, pg *page, e TimeEntry) timeEdit {
	acts := h.typeNames(ctx, p, false, pg, e.ActivityType)
	row := h.namer(ctx, p, pg).row(e)
	h.pickers(ctx, p, pg)
	picks := keepMatter(pg.Matters.Pickable, pg.Matters.Readable, e.MatterID)
	picks.Form = "edit-" + string(e.ID)
	return timeEdit{timeRow: row, Picks: picks, Activities: acts}
}

func (h *Handler) timeRoutes(mux *http.ServeMux,
	screen func(string, func(http.ResponseWriter, *http.Request, domain.Principal, *page) (string, error)),
	post func(string, func(*http.Request, domain.Principal) (string, string, error))) {
	screen("GET /billing/time", h.timePage)
	screen("GET /billing/time/log", h.logPage)
	screen("GET /billing/timers", h.timersPage)

	frag := func(pattern string, fn func(*http.Request, domain.Principal, *page) (string, any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := h.principal(r)
			if err != nil {
				writeErr(w, err)
				return
			}
			if ClientOnly(p) {
				writeErr(w, domain.NotFound("page"))
				return
			}
			if h.Templates == nil {
				http.NotFound(w, r)
				return
			}
			pg := h.basePage(w, r, p)
			name, data, err := fn(r, p, pg)
			if err != nil {
				writeErr(w, err)
				return
			}
			h.fragment(w, name, data)
		})
	}
	frag("GET /billing/ui/timers", func(r *http.Request, p domain.Principal, pg *page) (string, any, error) {
		err := h.fillTimers(r.Context(), p, pg, domain.ID(q(r, "review")), nil)
		return "timers_panel", pg, err
	})
	frag("GET /billing/ui/log-time", func(r *http.Request, p domain.Principal, pg *page) (string, any, error) {
		ctx := r.Context()
		pg.CanWrite = h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, "") == nil
		if pg.CanWrite {
			pg.Activities = h.typeNames(ctx, p, false, pg)
			h.pickers(ctx, p, pg)
		}
		pg.Log = h.newLogForm(ctx, p, pg, domain.ID(q(r, "matter_id")))
		return "log_panel", pg, nil
	})
	frag("GET /billing/ui/time/{time_entry_id}/row", func(r *http.Request, p domain.Principal, pg *page) (string, any, error) {
		e, err := h.Svc.TimeEntry(r.Context(), p, domain.ID(r.PathValue("time_entry_id")))
		if err != nil {
			return "", nil, err
		}
		h.typeNames(r.Context(), p, false, pg)
		return "time_row", h.namer(r.Context(), p, pg).row(e), nil
	})
	frag("GET /billing/ui/time/{time_entry_id}/edit", func(r *http.Request, p domain.Principal, pg *page) (string, any, error) {
		ctx := r.Context()
		e, err := h.Svc.TimeEntry(ctx, p, domain.ID(r.PathValue("time_entry_id")))
		if err != nil {
			return "", nil, err
		}
		if !e.InvoiceID.IsZero() {
			return "", nil, domain.Conflict("This time entry is on an invoice. It can change only after that invoice is voided.")
		}
		if err := h.Svc.allow(ctx, p, domain.ResTime, domain.ActionWrite, e.MatterID); err != nil {
			return "", nil, err
		}
		return "time_row_edit", h.editRow(ctx, p, pg, e), nil
	})

	// Log time: the inline form posts plainly; the popout posts with htmx and closes on
	// success (the time-logged event) or shows the refusal in place.
	mux.HandleFunc("POST /billing/time", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.formPost(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		in, err := h.timeForm(r, "")
		if err == nil && strings.TrimSpace(r.FormValue("description")) == "" {
			err = domain.Invalid("description", "Describe the work. Clients read this on the invoice.")
		}
		if err == nil {
			if v := r.FormValue("user_id"); v != "" {
				id := domain.ID(v)
				in.UserID = &id
			}
			_, err = h.Svc.CreateTime(ctx, p, in)
		}
		if !isHX(r) {
			back := "/billing/time"
			if err != nil {
				back = backTo(r, "/billing/time?new=1")
			}
			redirectBack(w, r, back, "Time logged.", err)
			return
		}
		if err == nil {
			w.Header().Set("HX-Trigger", `{"time-logged":"Time logged."}`)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		pg := h.basePage(w, r, p)
		pg.CanWrite = true
		pg.Activities = h.typeNames(ctx, p, false, pg)
		h.pickers(ctx, p, pg)
		pg.Log = h.logFormFrom(ctx, p, pg, r, err)
		// This is the Quick create fragment, including a refused POST.
		pg.Path = "/billing/ui/log-time"
		h.fragment(w, "log_panel", pg)
	})

	// Edit one entry, from the table's inline row (htmx) or the entry page (plain).
	mux.HandleFunc("POST /billing/time/{time_entry_id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.formPost(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		id := domain.ID(r.PathValue("time_entry_id"))
		before, err := h.Svc.TimeEntry(ctx, p, id)
		var in TimeInput
		if err == nil {
			in, err = h.timeForm(r, "")
		}
		if err == nil && strings.TrimSpace(r.FormValue("description")) == "" {
			err = domain.Invalid("description", "Describe the work. Clients read this on the invoice.")
		}
		if err == nil {
			if minutes, _ := formMinutes(r, ""); minutes == before.Minutes() || strings.TrimSpace(r.FormValue("hours")) == hrs(before.Minutes()) {
				in.Increments = nil // unchanged duration keeps the increment it was written in
			}
			if rate := strings.TrimSpace(r.FormValue("rate")); rate != "" {
				c, cerr := formCents(r, "rate")
				if cerr != nil {
					err = cerr
				} else {
					in.RateCents = &c
				}
			}
		}
		if err == nil {
			_, err = h.Svc.UpdateTime(ctx, p, id, in)
		}
		if !isHX(r) {
			redirectBack(w, r, "/billing/time/"+string(id), "Time entry saved.", err)
			return
		}
		if err == nil {
			w.Header().Set("HX-Refresh", "true")
			w.WriteHeader(http.StatusOK)
			return
		}
		if before.ID.IsZero() {
			writeErr(w, err)
			return
		}
		pg := h.basePage(w, r, p)
		row := h.editRow(ctx, p, pg, before)
		row.Error = errText(err)
		h.fragment(w, "time_row_edit", row)
	})

	mux.HandleFunc("POST /billing/time/{time_entry_id}/delete", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.formPost(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		id := domain.ID(r.PathValue("time_entry_id"))
		err := h.Svc.DeleteTime(ctx, p, id)
		if !isHX(r) {
			back := "/billing/time"
			if err != nil {
				back = "/billing/time/" + string(id)
			}
			redirectBack(w, r, back, "Time entry deleted.", err)
			return
		}
		if err == nil {
			w.Header().Set("HX-Refresh", "true")
			w.WriteHeader(http.StatusOK)
			return
		}
		e, rerr := h.Svc.TimeEntry(ctx, p, id)
		if rerr != nil {
			writeErr(w, err)
			return
		}
		pg := h.basePage(w, r, p)
		h.typeNames(ctx, p, false, pg)
		row := h.namer(ctx, p, pg).row(e)
		row.Error = errText(err)
		h.fragment(w, "time_row", row)
	})

	post("POST /billing/time/{time_entry_id}/review", func(r *http.Request, p domain.Principal) (string, string, error) {
		desc, act := r.FormValue("description"), domain.ID(r.FormValue("activity_type_id"))
		if strings.TrimSpace(desc) == "" {
			return "/billing/time", "", domain.Invalid("description", "Describe the work before you save this timer entry.")
		}
		_, err := h.Svc.UpdateTime(r.Context(), p, domain.ID(r.PathValue("time_entry_id")), TimeInput{Description: &desc, ActivityTypeID: &act})
		return "/billing/time", "Time entry saved.", err
	})

	// Timers. htmx requests get the Timers panel back; plain forms go back to the page
	// they came from.
	timersReply := func(w http.ResponseWriter, r *http.Request, p domain.Principal, back string, review domain.ID, notice string, err error) {
		if !isHX(r) {
			if review != "" && err == nil {
				back = "/billing/timers?review=" + url.QueryEscape(string(review))
			}
			redirectBack(w, r, back, notice, err)
			return
		}
		pg := h.basePage(w, r, p)
		// An htmx reply always goes back into the popout: the full Timers page sends plain
		// forms, apart from field saves that answer 204. Render the popout variant.
		pg.Path = "/billing/ui/timers"
		pg.Notice, pg.Error = "", ""
		var form url.Values
		if err != nil {
			var api *domain.APIError
			if !asAPI(err, &api) {
				writeErr(w, err)
				return
			}
			pg.Error = api.Message
			if review != "" {
				form = r.PostForm
			}
		} else {
			pg.Notice = notice
		}
		if ferr := h.fillTimers(r.Context(), p, pg, review, form); ferr != nil {
			writeErr(w, ferr)
			return
		}
		h.fragment(w, "timers_panel", pg)
	}
	mux.HandleFunc("POST /billing/timers", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.formPost(w, r)
		if !ok {
			return
		}
		_, _, err := h.Svc.StartTimerWith(r.Context(), p, domain.ID(r.FormValue("matter_id")), r.FormValue("description"))
		timersReply(w, r, p, backTo(r, "/billing/timers"), "", "Timer running.", err)
	})
	mux.HandleFunc("POST /billing/timers/{timer_id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.formPost(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		id := domain.ID(r.PathValue("timer_id"))
		back := backTo(r, "/billing/timers")
		var err error
		notice := "Timer updated."
		switch r.PathValue("action") {
		case "pause":
			_, err = h.Svc.PauseTimer(ctx, p, id)
			notice = "Timer paused."
		case "resume":
			_, err = h.Svc.ResumeTimer(ctx, p, id)
			notice = "Timer running."
		case "reset":
			_, err = h.Svc.ResetTimer(ctx, p, id)
			notice = "Timer reset to 0:00."
		case "discard":
			err = h.Svc.DiscardTimer(ctx, p, id)
			notice = "Timer discarded. No time was logged."
		case "update":
			_, err = h.Svc.UpdateTimer(ctx, p, id, timerForm(r))
			if isHX(r) && err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			notice = "Timer changes saved."
		case "review":
			var t Timer
			if t, err = h.Svc.UpdateTimer(ctx, p, id, timerForm(r)); err == nil && t.RunningSince != nil {
				_, err = h.Svc.PauseTimer(ctx, p, id)
			}
			timersReply(w, r, p, back, id, "", err)
			return
		case "save":
			var in TimeInput
			if in, err = h.saveForm(r); err == nil {
				// A review opened by a plain link leaves the timer running. If it still runs and
				// the duration was not changed, save the time counted when the timer stops, not
				// the increments counted when the review was drawn.
				if tm, terr := h.Svc.Timer(ctx, p, id); terr == nil && tm.RunningSince != nil && unchangedHours(r) {
					in.Increments = nil
				}
				_, _, err = h.Svc.SaveTimer(ctx, p, id, in)
			}
			if err != nil {
				timersReply(w, r, p, "/billing/timers?review="+url.QueryEscape(string(id)), id, "", err)
				return
			}
			if isHX(r) {
				w.Header().Set("HX-Trigger", `{"time-saved":"Time entry saved."}`)
			}
			timersReply(w, r, p, back, "", "Time entry saved.", nil)
			return
		case "stop":
			// The older Stop: a draft time entry that waits for review on Time entries.
			_, _, err = h.Svc.StopTimer(ctx, p, id)
			timersReply(w, r, p, backTo(r, "/billing/time"), "", "Timer stopped. Fill in its time entry under Review timer entry.", err)
			return
		default:
			redirectBack(w, r, back, "", domain.NotFound("action"))
			return
		}
		timersReply(w, r, p, back, "", notice, err)
	})
}
