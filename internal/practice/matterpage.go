package practice

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// none is zero for the matter page's comparisons.
const none = int(0)

// MatterPageID is the matter page's layout key: each user's arrangement of the matter
// page, and their named setups of it, are kept under it.
const MatterPageID = "matter"

// Matter page tabs.
const (
	TabOverview  = "overview"
	TabPeople    = "people"
	TabNotes     = "notes"
	TabDocuments = "documents"
	TabTime      = "time"
	TabTrust     = "trust"
	TabCalendar  = "calendar"
	TabConflicts = "conflicts"
	TabTimeline  = "timeline"
)

// Matter page panels.
const (
	PanelGlance       = "glance"
	PanelDetails      = "details"
	PanelUpcoming     = "upcoming"
	PanelDescription  = "description"
	PanelActivity     = "activity"
	PanelPeople       = "people"
	PanelTrustBalance = "trust-balance"
	PanelCustomFields = "custom-fields"
	PanelMarkers      = "markers"
	PanelParties      = "parties"
	PanelNotes        = "notes"
	PanelDocuments    = "documents"
	PanelTimeEntries  = "time-entries"
	PanelInvoices     = "invoices"
	PanelTrust        = "trust-activity"
	PanelEvents       = "events"
	PanelConflicts    = "conflicts"
	PanelTimeline     = "timeline"
	PanelHistory      = "history"
)

// MatterLayout declares the matter page's core tabs and panels in their default
// arrangement. Modules add tabs and panels per request (see matterPage); the core
// registers this declaration with the layout store at startup.
func MatterLayout() pagelayout.Page {
	tab := func(id, title string) pagelayout.Tab { return pagelayout.Tab{ID: id, Title: title} }
	panel := func(id, title, tab string, side bool) pagelayout.Panel {
		return pagelayout.Panel{ID: id, Title: title, Tab: tab, Side: side}
	}
	return pagelayout.Page{
		ID: MatterPageID, Title: "Matter",
		Tabs: []pagelayout.Tab{
			tab(TabOverview, "Overview"), tab(TabPeople, "People"), tab(TabNotes, "Notes"),
			tab(TabDocuments, "Documents"), tab(TabTime, "Time and billing"), tab(TabTrust, "Trust"),
			tab(TabCalendar, "Calendar"), tab(TabConflicts, "Conflicts"), tab(TabTimeline, "Timeline"),
		},
		Panels: []pagelayout.Panel{
			panel(PanelGlance, "At a glance", TabOverview, false),
			panel(PanelDetails, "Details", TabOverview, false),
			panel(PanelUpcoming, "Upcoming dates", TabOverview, false),
			panel(PanelDescription, "Description", TabOverview, false),
			panel(PanelActivity, "Recent activity", TabOverview, false),
			panel(PanelPeople, "People on this matter", TabOverview, false),
			panel(PanelTrustBalance, "Trust balance", TabOverview, true),
			panel(PanelCustomFields, "Custom fields", TabOverview, true),
			panel(PanelMarkers, "Markers", TabOverview, true),
			panel(PanelParties, "People", TabPeople, false),
			panel(PanelNotes, "Notes", TabNotes, false),
			panel(PanelDocuments, "Documents", TabDocuments, false),
			panel(PanelTimeEntries, "Time entries", TabTime, false),
			panel(PanelInvoices, "Invoices", TabTime, false),
			panel(PanelTrust, "Trust account", TabTrust, false),
			panel(PanelEvents, "Calendar", TabCalendar, false),
			panel(PanelConflicts, "Conflict checks", TabConflicts, false),
			panel(PanelTimeline, "Case timeline", TabTimeline, false),
			panel(PanelHistory, "Edit history", TabTimeline, false),
		},
	}
}

// MatterExtras is what other areas show on the matter page, each read as the viewer.
// A Has flag is false when the viewer may not read that area for this matter; the
// page then leaves its panel and tab out.
type MatterExtras struct {
	HasTime     bool
	Time        []TimeLine
	HasInvoices bool
	Invoices    []InvoiceLine
	HasTrust    bool
	Trust       []TrustLine
	HasEvents   bool
	Events      []EventLine
	// Upcoming is read on its own, from today forward, for the Upcoming dates panel.
	Upcoming []EventLine
	// HasFiles is true when the viewer may list the matter's files. Files counts the
	// live files the viewer may read, up to domain.MatterFilesCountMax; FilesMore is
	// true when there are more than that.
	HasFiles  bool
	Files     int
	FilesMore bool
	// HasPlans is true when the viewer may see the matter's payment plans. PlansOff is the
	// sentence shown instead of New payment plan when the processor can't run plans.
	HasPlans bool
	PlansOff string
	Plans    []PlanLine
}

// PlanLine is one payment plan on the matter page's Billing tab.
type PlanLine struct {
	ID     domain.ID
	Payer  string
	Total  domain.Cents
	Paid   domain.Cents
	Status string
	Next   string
	// Attention says, in plain words, why staff need to look at a plan on a payment
	// module: the module lost its setup, or an outcome is waiting to be checked.
	Attention string
}

// TimeLine is one time entry on the matter page.
type TimeLine struct {
	WorkedOn    string
	UserID      domain.ID
	Who         string
	Description string
	Hours       string
	Billable    bool
	Amount      domain.Cents
}

// InvoiceLine is one invoice on the matter page.
type InvoiceLine struct {
	ID       domain.ID
	Number   string
	IssuedOn string
	Status   string
	Total    domain.Cents
	Balance  domain.Cents
}

// TrustLine is one trust ledger entry for the matter.
type TrustLine struct {
	At          time.Time
	Type        string
	Method      string
	Description string
	Amount      domain.Cents
}

// EventLine is one calendar event for the matter.
type EventLine struct {
	ID       domain.ID
	Title    string
	Kind     string
	Starts   time.Time
	AllDay   bool
	Location string
}

// The staff pages' display formats, as the calendar pages show dates and times.
const (
	dayLayout   = "Jan 2, 2006"
	stampLayout = "Jan 2, 2006 3:04 PM"
)

// Day shows a stored YYYY-MM-DD date as the staff pages do; any other value shows
// as it is.
func Day(v string) string {
	t, err := time.Parse(time.DateOnly, v)
	if err != nil {
		return v
	}
	return t.Format(dayLayout)
}

// DayOf shows a time's date as the staff pages do.
func DayOf(t time.Time) string { return t.Format(dayLayout) }

// Stamp shows a time's date and clock time as the staff pages do.
func Stamp(t time.Time) string { return t.Format(stampLayout) }

// When is the event's start as the page shows it.
func (e EventLine) When() string {
	if e.AllDay {
		return DayOf(e.Starts)
	}
	return Stamp(e.Starts)
}

// StaffChoice is a firm user a matter can name as lead attorney or assigned staff.
type StaffChoice struct {
	ID       domain.ID
	Name     string
	Attorney bool
}

// MatterTab is one tab in the matter page's tab strip.
type MatterTab struct {
	ID      string
	Title   string
	Href    string
	Current bool
	Module  string
}

// FieldOption is one choice of a Details field.
type FieldOption struct {
	Value    string
	Label    string
	Selected bool
}

// DetailField is one row of the Details card: shown, and edited inline on its own.
type DetailField struct {
	Section string
	Key     string
	Label   string
	// Kind is text, date, money, textarea, select or checks (any number of Options).
	Kind    string
	Value   string
	Display string
	Options []FieldOption
	Open    bool
	// Error is why the last save of this field was refused, shown beside it.
	Error string
}

// MatterScreen is the matter page's arranged view.
type MatterScreen struct {
	Tab      string
	Tabs     []MatterTab
	Layout   pagelayout.Arrangement
	Extras   MatterExtras
	Fields   []DetailField
	Recent   []TimelineEntry
	People   []PartyLine
	Upcoming []EventLine
	Contacts []domain.Contact
	Find     string
	More     bool
	Areas    []domain.PracticeArea
	AreaName string
	// Staff names everyone assigned to the matter, separated by commas.
	Staff   string
	Modules map[string]ModulePanel
	Self    string
	Edit    string
	// EditError is why the last save of the Edit field was refused.
	EditError string
}

// AreaLabel is a practice area's name, for a marker that names one.
func (s *MatterScreen) AreaLabel(id domain.ID) string {
	for _, a := range s.Areas {
		if a.ID == id && !id.IsZero() {
			return a.Name
		}
	}
	return ""
}

// panelCell is one panel and the page it sits on, for the panel template.
type panelCell struct {
	P  pagelayout.Placed
	Pg page
	M  *MatterScreen
	pagelayout.Controls
}

// Cell pairs a panel with the page data for the matter-panel template.
func (pg page) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) panelCell {
	return panelCell{P: p, Pg: pg, M: pg.Screen, Controls: pg.Screen.Layout.Controls(p, i, col, pg.CSRF)}
}

// Module is the module's items a module panel shows.
func (c panelCell) Module() ModulePanel { return c.M.Modules[c.P.ID] }

// TabHref is the matter page link for a tab, keeping Customize on.
func (s *MatterScreen) TabHref(tab string) string {
	q := url.Values{"tab": {tab}}
	if s.Layout.Editing {
		q.Set("edit", "1")
	}
	return s.Self + "?" + q.Encode()
}

// matterPage draws the matter page (PRD 8.6): a header with the matter's facts and
// actions, a tab strip, and the viewer's arrangement of each tab's panels.
func (h *Handler) matterPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	// The matter page is a staff screen. A client reads their matter in the portal,
	// so a client-only principal gets not_found here, as for any staff screen.
	if ClientOnly(p) {
		writeErr(w, domain.NotFound("matter"))
		return
	}
	ctx := r.Context()
	id := domain.ID(r.PathValue("matter_id"))
	view, err := h.Svc.GetMatter(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.fillTime(ctx, p, &view); err != nil {
		writeErr(w, err)
		return
	}
	history, err := h.Svc.History(ctx, p, "matter", id)
	if err != nil {
		writeErr(w, err)
		return
	}
	timeline, err := h.Svc.Timeline(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	_, filesErr := h.Svc.gate(ctx, p, domain.ResourceRef{
		Resource: domain.ResFile, Action: domain.ActionRead, MatterID: id,
	})
	_, reopenErr := h.Svc.gate(ctx, p, domain.ResourceRef{
		Resource: domain.ResMatter, Action: domain.ActionConflictDecide, MatterID: id,
	})
	notes, _, err := h.Svc.ListNotes(ctx, p, NoteFilter{MatterID: id})
	if err != nil {
		writeErr(w, err)
		return
	}
	checks, err := h.Svc.ConflictChecks(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var panels []ModulePanel
	if h.Panels != nil {
		if panels, err = h.Panels(r, p, id); err != nil {
			writeErr(w, err)
			return
		}
	}
	var extras MatterExtras
	if h.Extras != nil {
		if extras, err = h.Extras(r, p, view.Matter); err != nil {
			writeErr(w, err)
			return
		}
	}
	for i := range extras.Time {
		extras.Time[i].Who = h.userName(ctx, extras.Time[i].UserID)
	}
	// Times show in the firm's time zone, as on the calendar pages.
	if loc, err := domain.LoadZone(h.Svc.setting(ctx, "firm.time_zone", "UTC")); err == nil {
		for i := range history {
			history[i].At = history[i].At.In(loc)
		}
		for i := range timeline {
			timeline[i].At = timeline[i].At.In(loc)
		}
		for i := range extras.Trust {
			extras.Trust[i].At = extras.Trust[i].At.In(loc)
		}
	}
	m := &MatterScreen{Extras: extras, Self: "/practice/matters/" + string(id), Modules: map[string]ModulePanel{}}

	// The page holds only what this viewer may read: a panel whose area they may not
	// read, and a tab left with no panels, are not offered at all.
	decl := MatterLayout()
	drop := map[string]bool{
		PanelDocuments: filesErr != nil, PanelTimeEntries: !extras.HasTime, PanelInvoices: !extras.HasInvoices,
		PanelTrust: !extras.HasTrust, PanelEvents: !extras.HasEvents, PanelUpcoming: !extras.HasEvents,
	}
	pg := pagelayout.Page{ID: decl.ID, Title: decl.Title}
	used := map[string]bool{}
	for _, panel := range decl.Panels {
		if !drop[panel.ID] {
			pg.Panels = append(pg.Panels, panel)
			used[panel.Tab] = true
		}
	}
	for _, mp := range panels {
		pid := pagelayout.ModulePanelID(mp.Module, "items")
		if !pagelayout.IsModulePanel(pid) {
			continue
		}
		if len(mp.Items) > 0 || len(mp.Rows) > 0 || len(mp.Tabs) > 0 {
			pg.Panels = append(pg.Panels, pagelayout.Panel{ID: pid, Title: mp.Name, Tab: TabOverview, Module: mp.Module})
			m.Modules[pid] = mp
		}
	}
	for _, t := range decl.Tabs {
		if used[t.ID] {
			pg.Tabs = append(pg.Tabs, t)
		}
	}
	m.Tab = r.URL.Query().Get("tab")
	if !used[m.Tab] {
		m.Tab = TabOverview
	}
	back := m.Self + "?tab=" + url.QueryEscape(m.Tab)
	if h.Layouts != nil {
		if m.Layout, err = h.Layouts.Arrange(r, p, pg, back); err != nil {
			writeErr(w, err)
			return
		}
	} else {
		m.Layout = pagelayout.Default(pg, back)
	}
	m.Layout.Back = back
	for _, t := range pg.Tabs {
		m.Tabs = append(m.Tabs, MatterTab{ID: t.ID, Title: t.Title, Current: t.ID == m.Tab, Href: m.TabHref(t.ID)})
	}
	// Module matter tabs open the module's framed page (PRD 9.4).
	for _, mp := range panels {
		for _, t := range mp.Tabs {
			m.Tabs = append(m.Tabs, MatterTab{ID: "module-" + mp.Module, Title: t.Title, Href: t.Path, Module: mp.Module})
		}
	}

	m.Edit = r.URL.Query().Get("field")
	m.EditError = fieldErrorFrom(r.URL.Query(), view.Matter.ID, m.Edit)
	m.Areas, _ = h.Svc.ListAreas(ctx, p)
	for _, a := range m.Areas {
		if a.ID == view.Matter.PracticeAreaID {
			m.AreaName = a.Name
		}
	}
	var staffNames []string
	for _, id := range view.Matter.AssignedStaff() {
		if name := h.userName(ctx, id); name != "" {
			staffNames = append(staffNames, name)
		}
	}
	m.Staff = strings.Join(staffNames, ", ")
	attorney := h.userName(ctx, view.Matter.ResponsibleAttorneyID)
	if m.Tab == TabOverview {
		m.Fields = h.detailFields(ctx, p, view, m, attorney)
		m.Recent = timeline[:min(len(timeline), domain.MatterRecentRows)]
		m.People = view.PartyLines[:min(len(view.PartyLines), domain.MatterPeopleRows)]
		m.Upcoming = extras.Upcoming
	}
	if m.Tab == TabPeople {
		m.Find = strings.TrimSpace(r.URL.Query().Get("find"))
		m.Contacts, m.More = h.partyChoices(ctx, p, view, m.Find)
	}

	needBridge := false
	for _, panel := range panels {
		for _, it := range panel.Items {
			if it.Kind == "panel" && it.ContextTokenURL != "" && m.Tab == TabOverview && m.Layout.Visible(pagelayout.ModulePanelID(panel.Module, "items")) {
				needBridge = true
			}
		}
	}
	if needBridge {
		// External module-bridge.js (script-src 'self') plus connect-src for context.refresh.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; connect-src 'self'; frame-src 'self'; frame-ancestors 'self'; form-action 'self'; base-uri 'none'")
	}
	h.renderMatter(w, r, page{
		Title: view.Matter.Number + " " + view.Matter.Name, CSRF: h.csrf(w, r),
		Matter: view, History: history, Timeline: timeline, MatterNotes: h.noteLines(ctx, notes), Checks: checks,
		CanFiles:      filesErr == nil,
		CanReopen:     reopenErr == nil && view.Matter.Status == StatusClosed,
		MarkerChoices: h.Svc.markerChoices(ctx),
		PartyRoles:    h.Svc.listSetting(ctx, "practice.party_roles", domain.DefaultPartyRoles()),
		AttorneyName:  attorney,
		Panels:        panels,
		Areas:         m.Areas,
		Screen:        m,
	}, needBridge)
}

func (h *Handler) userName(ctx context.Context, id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	if u, err := h.Svc.db.User(ctx, id); err == nil {
		return u.Name
	}
	return ""
}

// partyChoices are the contacts the People tab's picker offers, by name: those
// matching find, not already on the matter, at most 50.
func (h *Handler) partyChoices(ctx context.Context, p domain.Principal, view MatterView, find string) ([]domain.Contact, bool) {
	all, err := h.Svc.ListContacts(ctx, p)
	if err != nil {
		return nil, false
	}
	on := map[domain.ID]bool{}
	for _, party := range view.Parties {
		on[party.ContactID] = true
	}
	needle := strings.ToLower(find)
	var out []domain.Contact
	for _, c := range all {
		if on[c.ID] || c.Archived || c.FullName == "" {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(c.FullName), needle) {
			continue
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	if len(out) > domain.MatterPartyChoices {
		return out[:domain.MatterPartyChoices], true
	}
	return out, false
}

// billingTypes are the billing choices the new matter form offers.
var billingTypes = []FieldOption{{Value: "hourly", Label: "Hourly"}, {Value: "flat", Label: "Flat fee"},
	{Value: "mixed", Label: "Mixed"}, {Value: "contingency", Label: "Contingency"}, {Value: "pro_bono", Label: "Pro bono"}}

// Money is an amount as the practice screens show it: $1,234.56.
func Money(c domain.Cents) string {
	s := c.String()
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > none && (len(whole)-i)%3 == none {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := "$" + b.String()
	if frac != "" {
		out += "." + frac
	}
	if neg {
		return "-" + out
	}
	return out
}

// templateFuncs are the helpers the practice templates use.
var templateFuncs = template.FuncMap{"money": Money, "billing": BillingLabel, "day": Day, "dayOf": DayOf, "stamp": Stamp}

// BillingLabel is a billing type as the page shows it.
func BillingLabel(v string) string {
	for _, o := range billingTypes {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

func (h *Handler) staffChoices(ctx context.Context) []StaffChoice {
	if h.Staff == nil {
		return nil
	}
	list, err := h.Staff(ctx)
	if err != nil {
		return nil
	}
	return list
}

// detailFields are the Details card's rows, grouped by section.
func (h *Handler) detailFields(ctx context.Context, p domain.Principal, view MatterView, m *MatterScreen, attorney string) []DetailField {
	mt := view.Matter
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	money := func(c domain.Cents) string {
		if c == domain.Cents(none) {
			return ""
		}
		return c.String()
	}
	pick := func(cur string, opts []FieldOption) []FieldOption {
		out := []FieldOption{{Value: "", Label: "None"}}
		found := cur == ""
		for _, o := range opts {
			o.Selected = o.Value == cur
			found = found || o.Selected
			out = append(out, o)
		}
		if !found {
			out = append(out, FieldOption{Value: cur, Label: "Current value", Selected: true})
		}
		out[0].Selected = cur == ""
		return out
	}
	var areas, counties, referrals, attorneys, staff []FieldOption
	for _, a := range m.Areas {
		areas = append(areas, FieldOption{Value: string(a.ID), Label: a.Name})
	}
	if cs, err := h.Svc.ListCounties(ctx, p); err == nil {
		for _, c := range cs {
			label := c.Name
			if c.State != "" {
				label += ", " + c.State
			}
			counties = append(counties, FieldOption{Value: string(c.ID), Label: label})
		}
	}
	if rs, err := h.Svc.ListReferrals(ctx, p); err == nil {
		for _, r := range rs {
			referrals = append(referrals, FieldOption{Value: string(r.ID), Label: r.Name})
		}
	}
	for _, s := range h.staffChoices(ctx) {
		staff = append(staff, FieldOption{Value: string(s.ID), Label: s.Name})
		if s.Attorney {
			attorneys = append(attorneys, FieldOption{Value: string(s.ID), Label: s.Name})
		}
	}
	// A current lead or assigned person the list does not hold still shows by name.
	named := func(opts []FieldOption, id domain.ID, name string) []FieldOption {
		if id.IsZero() {
			return opts
		}
		for _, o := range opts {
			if o.Value == string(id) {
				return opts
			}
		}
		if name == "" {
			name = "Current person"
		}
		return append(opts, FieldOption{Value: string(id), Label: name})
	}
	attorneys = named(attorneys, mt.ResponsibleAttorneyID, attorney)
	for _, id := range mt.AssignedStaff() {
		staff = named(staff, id, h.userName(ctx, id))
	}
	for i := range staff {
		staff[i].Selected = slices.Contains(mt.AssignedStaff(), domain.ID(staff[i].Value))
	}
	label := func(opts []FieldOption, v string) string {
		for _, o := range opts {
			if o.Value == v && v != "" {
				return o.Label
			}
		}
		return ""
	}
	f := func(section, key, lbl, kind, value string, opts []FieldOption) DetailField {
		d := DetailField{Section: section, Key: key, Label: lbl, Kind: kind, Value: value, Display: value, Open: m.Edit == key}
		if d.Open {
			d.Error = m.EditError
		}
		switch kind {
		case "checks":
			d.Options = opts
		case "select":
			d.Options = pick(value, opts)
			d.Display = label(opts, value)
		case "money":
			if value != "" {
				d.Display = "$" + value
			}
		case "date":
			d.Display = Day(value)
		}
		return d
	}
	billing := billingTypes
	// Zero is a real choice here, none for this matter, so it shows; unset is the firm default.
	evergreen := ""
	if view.EvergreenMinimumCents != nil {
		evergreen = view.EvergreenMinimumCents.String()
	}
	return []DetailField{
		f("Matter", "name", "Name", "text", mt.Name, nil),
		f("Matter", "practice_area", "Practice area", "select", string(mt.PracticeAreaID), areas),
		f("Matter", "stage", "Stage", "text", mt.Stage, nil),
		f("Matter", "opened_on", "Opened", "date", mt.OpenedOn, nil),
		f("Matter", "description", "Description", "textarea", str(mt.SituationBrief), nil),
		f("Matter", "opposing_party", "Opposing party", "text", str(mt.OpposingParty), nil),
		f("Matter", "referral", "Referral source", "select", string(mt.ReferralSourceID), referrals),
		f("Court", "court", "Court", "text", mt.Court, nil),
		f("Court", "case_number", "Case number", "text", mt.CaseNumber, nil),
		f("Court", "state_case_number", "State case number", "text", mt.StateCaseNumber, nil),
		f("Court", "county", "County", "select", string(mt.CountyID), counties),
		f("Court", "client_position", "Client position", "text", mt.ClientPosition, nil),
		f("Court", "statute_of_limitations", "Statute of limitations", "date", mt.StatuteOfLimitations, nil),
		f("Billing", "billing_type", "Billing type", "select", mt.BillingType, billing),
		f("Billing", "flat_fee", "Flat fee", "money", money(mt.FlatFeeCents), nil),
		f("Billing", "matter_rate", "Matter rate", "money", money(mt.MatterRateCents), nil),
		f("Billing", "evergreen_minimum", "Evergreen minimum", "money", evergreen, nil),
		f("Team", "attorney", "Lead attorney", "select", string(mt.ResponsibleAttorneyID), attorneys),
		f("Team", fieldAssignedStaff, "Assigned staff", "checks", m.Staff, staff),
	}
}

// fieldAssignedStaff is the Details row that posts any number of values.
const fieldAssignedStaff = "assigned_staff"

// fieldPatch is the one-field change a Details row posts.
func fieldPatch(key string, values []string) (MatterPatch, string, error) {
	v := ""
	if len(values) > 0 {
		v = strings.TrimSpace(values[0])
	}
	id := domain.ID(v)
	opt := func() **string {
		var inner *string
		if v != "" {
			inner = &v
		}
		return &inner
	}
	cents := func() (*domain.Cents, error) {
		if v == "" {
			var zero domain.Cents
			return &zero, nil
		}
		c, err := domain.ParseCents(strings.ReplaceAll(strings.TrimPrefix(v, "$"), ",", ""))
		if err != nil {
			return nil, domain.Invalid(key, "enter a dollar amount like 1,500.00")
		}
		return &c, nil
	}
	var p MatterPatch
	label := key
	switch key {
	case "name":
		p.Name, label = &v, "Name"
	case "practice_area":
		p.PracticeAreaID, label = &id, "Practice area"
	case "stage":
		p.Stage, label = &v, "Stage"
	case "opened_on":
		p.OpenedOn, label = &v, "Opened"
	case "description":
		p.SituationBrief, label = opt(), "Description"
	case "opposing_party":
		p.OpposingParty, label = opt(), "Opposing party"
	case "referral":
		p.ReferralSourceID, label = &id, "Referral source"
	case "court":
		p.Court, label = &v, "Court"
	case "case_number":
		p.CaseNumber, label = &v, "Case number"
	case "state_case_number":
		p.StateCaseNumber, label = &v, "State case number"
	case "county":
		p.CountyID, label = &id, "County"
	case "client_position":
		p.ClientPosition, label = &v, "Client position"
	case "statute_of_limitations":
		p.StatuteOfLimitations, label = &v, "Statute of limitations"
	case "billing_type":
		p.BillingType, label = &v, "Billing type"
	case "flat_fee", "matter_rate":
		c, err := cents()
		if err != nil {
			return p, "", err
		}
		if key == "flat_fee" {
			p.FlatFeeCents, label = c, "Flat fee"
		} else {
			p.MatterRateCents, label = c, "Matter rate"
		}
	case "evergreen_minimum":
		// Blank goes back to the firm default; 0 means none for this matter.
		var minimum *domain.Cents
		if v != "" {
			c, err := cents()
			if err != nil {
				return p, "", err
			}
			minimum = c
		}
		p.EvergreenMinimumCents, label = &minimum, "Evergreen minimum"
	case "attorney":
		p.ResponsibleAttorneyID, label = &id, "Lead attorney"
	case fieldAssignedStaff, "paralegal":
		// paralegal is the older form's field: one person, or blank for no one.
		p.AssignedStaffIDs, label = []domain.ID{}, "Assigned staff"
		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" {
				p.AssignedStaffIDs = append(p.AssignedStaffIDs, domain.ID(value))
			}
		}
	default:
		return p, "", domain.Invalid("field", "unknown matter field")
	}
	return p, label, nil
}

// matterFieldPost saves one Details field through PatchMatter, with the same checks
// and audit as the full edit form.
func (h *Handler) matterFieldPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	key := r.FormValue("field")
	patch, label, err := fieldPatch(key, r.Form["value"])
	if err == nil {
		_, err = h.Svc.PatchMatter(r.Context(), p, id, patch)
	}
	if err != nil {
		if key == "paralegal" {
			key = fieldAssignedStaff
		}
		h.fieldRefused(w, r, id, key, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id)+"?"+url.Values{"tab": {TabOverview}, "notice": {"Saved " + strings.ToLower(label) + "."}}.Encode()+"#details", http.StatusSeeOther)
}

// fieldErrorKey signs the refusal messages this process puts in a matter page link.
// A new key each start only costs an open link its exact wording.
var fieldErrorKey = func() []byte {
	k := make([]byte, sha256.Size)
	if _, err := rand.Read(k); err != nil {
		panic("practice: no randomness for the field error key: " + err.Error())
	}
	return k
}()

// fieldErrorCheck ties a refusal message to the matter and field it was made for.
func fieldErrorCheck(matter domain.ID, field, msg string) string {
	mac := hmac.New(sha256.New, fieldErrorKey)
	mac.Write([]byte(string(matter) + "\x00" + field + "\x00" + msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// fieldErrorFrom is the refusal message a matter page link carries for field. Only a
// message this app signed shows as written; anything else shows a fixed line, so a
// crafted link can't put its own words beside a field.
func fieldErrorFrom(q url.Values, matter domain.ID, field string) string {
	msg := q.Get("field_error")
	if msg == "" {
		return ""
	}
	want := fieldErrorCheck(matter, field, msg)
	if hmac.Equal([]byte(want), []byte(q.Get("field_check"))) {
		return msg
	}
	return fieldErrorFallback
}

// fieldErrorFallback shows for a refusal link the app didn't make or no longer knows.
const fieldErrorFallback = "That change wasn't saved. Check the value and try again."

// fieldRefused answers a Details field save that failed. A refusal the person can fix goes
// back to the matter page with the field open and its plain message beside it. A role
// refusal gets the not-allowed page; a missing or unreadable matter, a post that names no
// Details field and a server error keep their plain answers.
func (h *Handler) fieldRefused(w http.ResponseWriter, r *http.Request, id domain.ID, key string, err error) {
	var api *domain.APIError
	if !errors.As(err, &api) || api.Code == domain.CodeNotFound || api.Field == "field" {
		writeErr(w, err)
		return
	}
	if api.Code == domain.CodeForbidden {
		h.notAllowed(w, r, "You don't have permission to change this matter.", "/practice/matters/"+string(id), "Back to the matter")
		return
	}
	msg := sentence(api.Message)
	q := url.Values{"tab": {TabOverview}, "field": {key}, "field_error": {msg}, "field_check": {fieldErrorCheck(id, key, msg)}}
	http.Redirect(w, r, "/practice/matters/"+string(id)+"?"+q.Encode()+"#details", http.StatusSeeOther)
}
