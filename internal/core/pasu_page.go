package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/web"
)

const (
	pasuPath      = "/pasu"
	pasuLayoutID  = "pasu"
	pasuMy        = "my"
	pasuFirm      = "firm"
	pasuInbox     = "inbox"
	pasuBots      = "bots"
	pasuChat      = "chat"
	pasuMyPanel   = "my-board"
	pasuFirmPanel = "firm-board"
	// pasuInProgress is a board column, not a task state. Its cards are open
	// tasks that someone has started.
	pasuInProgress = "in_progress"
)

var pasuPageTemplate = template.Must(template.ParseFS(web.Pasu, "templates/pasu/*.html"))

func pasuPageDefinition() pagelayout.Page {
	return pagelayout.Page{
		ID: pasuLayoutID, Title: "Pasu",
		Roles:         []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
		ValidatePanel: validatePasuPreferences,
		Tabs: []pagelayout.Tab{
			{ID: pasuMy, Title: "My Board"}, {ID: pasuFirm, Title: "Firm Board"},
			{ID: pasuInbox, Title: "Inbox"}, {ID: pasuBots, Title: "Bots"}, {ID: pasuChat, Title: "Chat"},
		},
		Panels: []pagelayout.Panel{
			{ID: pasuMyPanel, Title: "My Board", Tab: pasuMy},
			{ID: "my-guide", Title: "Board guide", Tab: pasuMy, Side: true, Hidden: true},
			{ID: pasuFirmPanel, Title: "Firm Board", Tab: pasuFirm},
			{ID: "firm-guide", Title: "Board guide", Tab: pasuFirm, Side: true, Hidden: true},
			{ID: "inbox-items", Title: "Task handoffs", Tab: pasuInbox},
			{ID: "inbox-guide", Title: "Inbox guide", Tab: pasuInbox, Side: true},
			{ID: "bot-activity", Title: "Bot jobs", Tab: pasuBots},
			{ID: "chat", Title: "Chat", Tab: pasuChat},
		},
	}
}

func pasuTabEnabled(sw pasu.Surfaces, tab string) bool {
	switch tab {
	case pasuMy, pasuFirm, pasuInbox:
		return sw.Boards
	case pasuBots:
		return sw.Bots
	case pasuChat:
		return sw.Chat
	}
	return false
}

func wirePasuPage(ui *UI) error {
	def := pasuPageDefinition()
	if err := ui.Dashboard.RegisterPage(def); err != nil {
		return err
	}
	ui.dash.HandleFunc("GET "+pasuPath, ui.pasuPage)
	ui.dash.HandleFunc("GET "+pasuPath+"/meetings", ui.pasuMeetingScreen)
	ui.dash.HandleFunc("GET "+pasuMeetingPath+"{meeting_id}", ui.pasuMeetingScreen)
	ui.dash.HandleFunc("GET "+pasuRailPath, ui.pasuRailPage)
	ui.dash.HandleFunc("GET "+pasuOpenTaskPath, ui.pasuTaskPage)
	ui.dash.HandleFunc("POST "+pasuPath+"/actions/{action}", ui.pasuPageAction)
	wireMoveIn(ui)
	ui.App.PasuTasks.Notify = ui.pasuNotice
	return nil
}

func (u *UI) pasuNotice(ctx context.Context, notice pasutasks.Notice) error {
	a := u.App
	tx := audit.Tx(ctx, a.Pool)
	if err := db.LockSettingRead(ctx, tx, string(pasu.KanbanInbox)); err != nil {
		return err
	}
	ctx = db.SettingsReadInTx(ctx, a.Pool, tx)
	on, err := pasu.Enabled(ctx, a.Settings, pasu.KanbanInbox)
	if err != nil || !on {
		return nil // the regular task API does not depend on the board switch
	}
	want, err := u.Dashboard.WantsCoreInApp(ctx, notice.Recipient, domain.PasuTaskNoticeKind)
	if err != nil || !want {
		return err
	}
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	sel := pasuSelection{Tab: pasuMy, Task: string(notice.TaskID)}
	title := "A Pasu task was assigned to you"
	if !notice.ReceiptID.IsZero() {
		sel.Tab, sel.Task, sel.Receipt = pasuInbox, "", string(notice.ReceiptID)
		title = "A Pasu task was sent to your inbox"
	}
	// Notification is generic and always addressed. The linked page rechecks current
	// viewer access. The insert joins the canonical mutation, never an email queue.
	_, err = audit.Conn(ctx, a.Pool).ExecContext(ctx, `INSERT INTO notifications
		(id,created_at,updated_at,created_by,user_id,kind,title,link,read_at)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,0)`,
		id, domain.UnixMicroUTC(a.now()), domain.SystemUserID, notice.Recipient, domain.PasuTaskNoticeKind, title, sel.path())
	if err != nil {
		return err
	}
	return a.Trust.RecordPasuNotificationCreated(ctx, id)
}

type pasuSelection struct {
	UseFilters, Live, Cleared                                 bool
	Tab                                                       string
	Member, Matter, Cursor, State, Priority, Lane, Assignment string
	Task, Receipt, Card, Return, Bot                          string
}

func readPasuSelection(v url.Values) pasuSelection {
	return pasuSelection{UseFilters: v.Get("filters") == "1", Live: v.Get("live") == "1", Cleared: v.Get("cleared") == "1", Tab: v.Get("view"), Member: v.Get("member"), Matter: v.Get("matter_id"),
		Cursor: v.Get("cursor"), State: v.Get("state"), Priority: v.Get("priority"),
		Lane: v.Get("lane"), Assignment: v.Get("assignment"), Task: v.Get("focus_task"), Receipt: v.Get("focus_receipt"),
		Card: v.Get("card"), Return: v.Get("return"), Bot: v.Get("bot")}
}

func (s pasuSelection) path() string {
	q := url.Values{}
	for k, v := range map[string]string{"view": s.Tab, "member": s.Member, "matter_id": s.Matter,
		"cursor": s.Cursor, "state": s.State, "priority": s.Priority, "lane": s.Lane, "assignment": s.Assignment,
		"focus_task": s.Task, "focus_receipt": s.Receipt, "card": s.Card} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if safe := pasuSafeReturnPath(s.Return); safe != "" {
		q.Set("return", safe)
	}
	if s.Live && (s.Task != "" || s.Receipt != "") {
		q.Set("live", "1")
	}
	if s.UseFilters {
		q.Set("filters", "1")
	}
	if s.Cleared {
		q.Set("cleared", "1")
	}
	if len(q) == 0 {
		return pasuPath
	}
	return pasuPath + "?" + q.Encode()
}

func (s pasuSelection) taskScope(p domain.Principal) (pasutasks.TaskQuery, error) {
	out := pasutasks.TaskQuery{Mine: s.Tab == pasuMy, Cursor: domain.ID(s.Cursor),
		State: s.State, Priority: s.Priority, Lane: s.Lane, Assignment: s.Assignment}
	if s.State == pasuInProgress {
		started := true
		out.State, out.InProgress = "open", &started
	}
	if s.Matter != "" {
		id, err := domain.ParseID(s.Matter)
		if err != nil {
			return out, domain.Invalid("matter_id", "Select a valid matter.")
		}
		out.Matter = &id
	}
	if s.Member != "" {
		if !p.HasRole(domain.RoleAdmin) {
			return out, domain.Forbidden("Only a firm admin can inspect someone else's board.")
		}
		id, err := domain.ParseID(s.Member)
		if err != nil {
			return out, domain.NotFound("staff member")
		}
		out.Assignee, out.Mine = &id, false
	}
	return out, nil
}

type pasuTabLink struct {
	Title, URL string
	Active     bool
}
type pasuOption struct{ ID, Label string }

// FilterLabel names a state filter. Filtering by open keeps started work in view.
func (o pasuOption) FilterLabel() string {
	if o.ID == "open" {
		return "Open and in progress"
	}
	return o.Label
}

type pasuCard struct {
	pasutasks.Task
	MatterName, AssigneeName, ActionKey string
	AssigneeUnavailable                 bool
	Person                              pasuPerson
	Due                                 pasuDue
	Comments                            int
}

// Finished reports a card in a column that holds no more work.
func (c pasuCard) Finished() bool { return c.State != "open" }

// IsBoard reports one of the two task boards.
func (v pasuWorkspace) IsBoard() bool {
	return v.Selection.Tab == pasuMy || v.Selection.Tab == pasuFirm
}

// Filtering reports that the shown tasks are narrowed by the filter form.
func (v pasuWorkspace) Filtering() bool {
	s := v.Selection
	return s.Matter+s.State+s.Lane+s.Priority+s.Assignment != ""
}

// pasuUrgency is the urgency choice with its current answer.
type pasuUrgency struct {
	Now     string
	Options []pasuOption
}

// Urgency offers the priorities, lowest first.
func (pasuWorkspace) Urgency(now string) pasuUrgency {
	return pasuUrgency{Now: now, Options: pasuPriorities()}
}

func pasuPriorities() []pasuOption {
	return []pasuOption{{"low", "Low"}, {"normal", "Normal"}, {"high", "High"}, {"urgent", "Urgent"}}
}

// PriorityName is the word on a card.
func (pasuWorkspace) PriorityName(id string) string {
	for _, option := range pasuPriorities() {
		if option.ID == id {
			return option.Label
		}
	}
	return id
}

// QuickMatter keeps a board that shows one matter on it when a task is added.
func (v pasuWorkspace) QuickMatter() string {
	if slices.ContainsFunc(v.CreateMatters, func(o pasuOption) bool { return o.ID == v.Selection.Matter }) {
		return v.Selection.Matter
	}
	return ""
}

// TaskQuery is what the board's script adds a card's id to when it opens one.
func (v pasuWorkspace) TaskQuery() string {
	_, query, _ := strings.Cut(v.CardPath(""), "?")
	return query
}

// CardPath opens a card without the board's script.
func (v pasuWorkspace) CardPath(id domain.ID) string {
	sel := v.Selection
	sel.Card = string(id)
	return sel.path()
}

// ClosePath is the same board with no card open.
func (v pasuWorkspace) ClosePath() string { return v.CardPath("") }

// Column is the board column that holds this card.
func (c pasuCard) Column() string { return pasuTaskColumn(c.Task) }

func pasuTaskColumn(t pasutasks.Task) string {
	if t.InProgress {
		return pasuInProgress
	}
	return t.State
}

type pasuReceipt struct {
	pasutasks.InboxItem
	Card   pasuCard
	Sender string
}
type pasuColumn struct {
	State, Label string
	Cards        []pasuCard
	// More is the page of older tasks in this column, when there is one.
	More string
	// Finished counts all of the column's tasks, of which Cards may be the latest.
	Finished pasutasks.FinishedCount
	Unfolded bool
}

// Folded starts Waived narrow. It holds work that nobody has to do.
func (c pasuColumn) Folded() bool { return c.State == "waived" && !c.Unfolded }

type pasuStageRow struct {
	pasuassist.PlanStage
	Run     *pasuassist.StageRun
	Blocked bool
}

// StateLabel is the plan card's plain-language stage progress.
func (s pasuStageRow) StateLabel() string {
	if s.Run == nil || s.Run.Attempt == none {
		return "not started"
	}
	switch s.Run.State {
	case "pending":
		return "not started"
	case "running":
		if s.expiredRunningLease() {
			return "didn't finish"
		}
		return "being worked on"
	case "failed":
		return "didn't finish"
	case "review":
		return "waits for your check"
	case "completed":
		return "done"
	}
	return s.Run.State
}

func (s pasuStageRow) unfinishedCheckpoint() bool {
	return s.Run != nil && s.Run.Checkpoint != nil && s.Run.Checkpoint.Outcome == "started"
}

// stageLeaseFresh uses the same lease window as POST .../resume. An unreadable
// timestamp stays treated as live so a running dispatch is not hijacked.
func (s pasuStageRow) stageLeaseFresh() bool {
	if s.Run == nil {
		return false
	}
	at, err := domain.ParseUTC(s.Run.UpdatedAt)
	if err != nil {
		return true
	}
	return pasuassist.StageLeaseFresh(at, time.Now().UTC())
}

func (s pasuStageRow) expiredRunningLease() bool {
	return s.Run != nil && s.Run.State == "running" && !s.stageLeaseFresh()
}

// CanStart is the first attempt of a pending stage with no checkpoint yet.
func (s pasuStageRow) CanStart() bool {
	return !s.Blocked && s.Run != nil && s.Run.State == "pending" && s.Run.Attempt == none
}

// CanRetry starts a new attempt after a finished failure. Resume is reserved
// for an unfinished checkpoint.
func (s pasuStageRow) CanRetry() bool {
	if s.Run == nil || s.unfinishedCheckpoint() {
		return false
	}
	return s.Run.State == "failed" || s.expiredRunningLease()
}

// CanResume continues an interrupted attempt that already wrote a checkpoint.
// A live running dispatch is not resumable; the lease still owns that attempt.
// An expired running lease is recoverable the same way POST .../resume allows.
func (s pasuStageRow) CanResume() bool {
	if s.Run == nil || !s.unfinishedCheckpoint() {
		return false
	}
	return s.Run.State == "failed" || s.expiredRunningLease()
}

// CanReview is the human gate after a review-required attempt.
func (s pasuStageRow) CanReview() bool {
	return s.Run != nil && s.Run.State == "review"
}

type pasuPlanRow struct {
	pasuassist.Plan
	MatterName string
	ActionKey  string
	StageRows  []pasuStageRow
	Models     []pasuassist.ModelOption
}

// StateLabel says where a job in steps stands.
func (p pasuPlanRow) StateLabel() string {
	switch {
	case p.State == "proposed":
		return "waits for your yes"
	case p.State == "rejected":
		return "turned down"
	case p.Run == nil:
		return "ready to start"
	case p.Run.State == "completed":
		return "done"
	case p.Run.State == "paused":
		return "stopped partway"
	}
	return "under way"
}

type pasuCell struct {
	Panel    pagelayout.Placed
	Controls pagelayout.Controls
}
type pasuProposeStageRow struct {
	Kind, Title, Instructions, DependsOn string
}

type pasuProposeDraft struct {
	Open                            bool
	Error, Matter, Objective, Title string
	Stages                          []pasuProposeStageRow
}

type pasuWorkspace struct {
	Selection                                              pasuSelection
	Layout                                                 pagelayout.Arrangement
	Tabs                                                   []pasuTabLink
	Staff                                                  []practice.StaffChoice
	Members                                                []pasuOption
	Matters, CreateMatters                                 []pasuOption
	Plans                                                  []pasuPlanRow
	GeneralModels, ProtectedModels                         []pasuassist.ModelOption
	Main, Side                                             []pasuCell
	Columns                                                []pasuColumn
	States                                                 []pasuColumn // every column a task can stand in, shown or not
	Receipts                                               []pasuReceipt
	Options                                                []pasuOption
	ProposeDraft                                           pasuProposeDraft
	CSRF, Back, Next, MemberName, MatterName, CreateKey    string
	QuickKey                                               string
	ReturnPath, OpenCard                                   string
	Rail                                                   pasuRail
	People                                                 []pasuPerson
	Late, Week, ClearedCount                               int
	Seen, Undo                                             int64
	Open                                                   *pasuOpened
	names                                                  map[domain.ID]string
	Inspecting, Admin, CanChange, Focused, InboxOnlyMember bool
}

func (v pasuWorkspace) Cell(p pagelayout.Placed, n int, col []pagelayout.Placed) pasuCell {
	return pasuCell{Panel: p, Controls: v.Layout.Controls(p, n, col, v.CSRF)}
}

func (v pasuWorkspace) Hidden() []pagelayout.Placed { return v.Layout.HiddenIn(v.Selection.Tab) }

func pasuBoardOptions() []pasuOption {
	return []pasuOption{{"open", "Open"}, {pasuInProgress, "In progress"}, {"done", "Done"}, {"waived", "Waived"}}
}

// pasuBoardColumns reads a saved column order. The order names the task states,
// and In progress always follows Open, so an order saved before that column
// existed keeps its places and an older core can still read a new one.
func pasuBoardColumns(order string) []string {
	if order == "" {
		order = "open,done,waived"
	}
	var columns []string
	for _, state := range strings.Split(order, ",") {
		columns = append(columns, state)
		if state == "open" {
			columns = append(columns, pasuInProgress)
		}
	}
	return columns
}

func pasuError(w http.ResponseWriter, r *http.Request, err error) {
	body := `<p><a href="/pasu">Return to Pasu</a></p>`
	if r != nil {
		if safe := pasuSafeReturnPath(r.URL.Query().Get("return")); safe != "" {
			body = `<p class="pasu-return"><a href="` + template.HTMLEscapeString(safe) + `">Return to conversation</a></p>`
		}
	}
	frame.Write(w, r, frame.Page{Title: "Pasu", Area: "pasu", Status: status(err), Error: message(err),
		Body: template.HTML(body)})
}

func (u *UI) pasuPrincipal(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	p, err := u.principal(r)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeUnauthenticated {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return p, false
	}
	if err == nil {
		err = pasutasks.RequireStaff(p)
	}
	if err != nil {
		pasuError(w, r, err)
		return p, false
	}
	return p, true
}

func (u *UI) pasuPage(w http.ResponseWriter, r *http.Request) {
	sel := readPasuSelection(r.URL.Query())
	if !sel.Live && sel.Member == "" &&
		(sel.Tab == pasuMy && sel.Task != "" && sel.Receipt == "" ||
			sel.Tab == pasuInbox && sel.Receipt != "" && sel.Task == "") {
		original := (pasuSelection{Tab: sel.Tab, Task: sel.Task, Receipt: sel.Receipt}).path()
		if viewer, err := u.App.principal(r); err == nil {
			history, err := u.App.Trust.HistoricalPasuLink(r.Context(), viewer, original)
			if err != nil {
				pasuError(w, r, err)
				return
			}
			if history != "" {
				http.Redirect(w, r, history, http.StatusSeeOther)
				return
			}
		}
	}
	p, ok := u.pasuPrincipal(w, r)
	if !ok {
		return
	}
	u.writePasuWorkspace(w, r, p, sel, pasuProposeDraft{}, nil)
}

func (u *UI) writePasuWorkspace(w http.ResponseWriter, r *http.Request, p domain.Principal, sel pasuSelection, draft pasuProposeDraft, refused error) {
	sw := pasu.ReadSurfaces(r.Context(), u.App.Settings)
	var page = pasuPageDefinition()
	page.Tabs = slices.DeleteFunc(page.Tabs, func(t pagelayout.Tab) bool { return !pasuTabEnabled(sw, t.ID) })
	page.Panels = slices.DeleteFunc(page.Panels, func(p pagelayout.Panel) bool { return !pasuTabEnabled(sw, p.Tab) })
	if sel.Tab == "" && r != nil && strings.TrimSpace(r.URL.Query().Get("conversation")) != "" && pasuTabEnabled(sw, pasuChat) {
		sel.Tab = pasuChat
	}
	if sel.Tab == "" && len(page.Tabs) > 0 {
		sel.Tab = page.Tabs[0].ID
	}
	if !pasuTabEnabled(sw, sel.Tab) {
		pasuError(w, r, domain.Forbidden("This Pasu surface is turned off."))
		return
	}
	if sel.Member != "" && !p.HasRole(domain.RoleAdmin) {
		pasuError(w, r, domain.Forbidden("Only a firm admin can inspect another person's workspace."))
		return
	}
	if sel.Tab == pasuBots && len(draft.Stages) == 0 {
		draft.Stages = emptyProposeStages()
	}
	v := pasuWorkspace{Selection: sel, CSRF: csrfOf(r), Back: sel.path(), Admin: p.HasRole(domain.RoleAdmin),
		Inspecting: sel.Member != "" && sel.Member != string(p.UserID), Options: pasuBoardOptions(), ProposeDraft: draft,
		ReturnPath: pasuSafeReturnPath(sel.Return), OpenCard: sel.Card}
	v.CanChange = !v.Inspecting && (sel.Tab == pasuBots && sw.Bots || sel.Tab != pasuBots && sw.Boards)
	v.CreateKey, v.QuickKey = pageKey(), pageKey()
	if v.CanChange && r.Method == http.MethodGet {
		v.Undo, _ = strconv.ParseInt(r.URL.Query().Get("undo"), 10, 64)
	}
	v.Focused = sel.Task != "" || sel.Receipt != ""
	if v.Focused && (sel.Member != "" ||
		!(sel.Tab == pasuMy && sel.Task != "" && sel.Receipt == "" ||
			sel.Tab == pasuInbox && sel.Receipt != "" && sel.Task == "")) {
		pasuError(w, r, domain.NotFound("notification item"))
		return
	}
	if v.Inspecting {
		// Inspection starts from the declared visible panels, not either
		// person's saved visibility/filters. It never saves an arrangement.
		v.Layout = pagelayout.Default(page, v.Back)
		for i := range v.Layout.Panels {
			panel := &v.Layout.Panels[i]
			panel.Width, panel.Height = domain.PanelMainW, domain.PanelHeight
			if panel.Side {
				panel.Width = domain.PanelSideW
			}
		}
	} else {
		// Shared preset apply/reset redirects must not retain an old manual
		// filter or page cursor and mask the newly restored defaults.
		setupBack := (pasuSelection{Tab: sel.Tab}).path()
		var err error
		v.Layout, err = u.dashH.Arrange(r, p, page, setupBack)
		if err != nil {
			pasuError(w, r, err)
			return
		}
	}
	main, side := v.Layout.In(sel.Tab, false, false), v.Layout.In(sel.Tab, true, false)
	for i, panel := range main {
		v.Main = append(v.Main, v.Cell(panel, i, main))
	}
	for i, panel := range side {
		v.Side = append(v.Side, v.Cell(panel, i, side))
	}
	if (sw.Boards && (sel.Tab == pasuMy || sel.Tab == pasuFirm || sel.Tab == pasuInbox)) ||
		(sw.Bots && sel.Tab == pasuBots) {
		if err := u.loadPasuWorkspace(r, p, &v); err != nil {
			pasuError(w, r, err)
			return
		}
	}
	if sel.Card != "" && (sel.Tab == pasuMy || sel.Tab == pasuFirm) {
		if err := u.resolvePasuOpenCard(r, p, &v, refused); err != nil {
			pasuError(w, r, err)
			return
		}
		revealPasuOpenCardPanel(&v)
	}
	for _, tab := range page.Tabs {
		link := pasuSelection{Tab: tab.ID}
		if tab.ID == pasuInbox || !v.InboxOnlyMember && (tab.ID == pasuMy || tab.ID == pasuFirm) {
			link.Member = sel.Member
		}
		v.Tabs = append(v.Tabs, pasuTabLink{tab.Title, link.path(), tab.ID == sel.Tab})
	}
	v.Rail = u.App.pasuRailFor(r, p, sw, sel)
	var buf bytes.Buffer
	if err := pasuPageTemplate.ExecuteTemplate(&buf, "workspace", v); err != nil {
		pasuError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	out := frame.Page{Title: "Pasu", Area: "pasu", Body: template.HTML(buf.String())}
	if draft.Error != "" {
		out.Status = http.StatusBadRequest
	}
	if refused != nil {
		out.Status = status(refused)
	}
	frame.Write(w, r, out)
}

func validatePasuPreferences(panel string, prefs pagelayout.PanelPreferences) error {
	board := panel == pasuMyPanel || panel == pasuFirmPanel
	for key, value := range prefs.Filters {
		if !board || !pasuPreference(key, value, panel == pasuFirmPanel) {
			return domain.Invalid("filters", "Choose a supported Pasu board preference.")
		}
	}
	return nil
}

func pasuPreference(key, value string, firm bool) bool {
	switch key {
	case "state":
		return value == "" || slices.ContainsFunc(pasuBoardOptions(), func(o pasuOption) bool { return o.ID == value })
	case "priority":
		return value == "" || value == "low" || value == "normal" || value == "high" || value == "urgent"
	case "assignment":
		return firm && (value == "" || value == "assigned" || value == "unassigned")
	case "lane", "label_open", "label_in_progress", "label_done", "label_waived":
		return utf8.ValidString(value) && utf8.RuneCountInString(value) <= domain.PasuTaskLaneMaxChars && !strings.ContainsRune(value, '\x00')
	case "columns":
		if value == "" {
			return true
		}
		columns := pasuBoardColumns(value)
		return len(columns) == len(pasuBoardOptions()) && !slices.ContainsFunc(pasuBoardOptions(),
			func(o pasuOption) bool { return !slices.Contains(columns, o.ID) })
	}
	return false
}

func (u *UI) loadPasuWorkspace(r *http.Request, p domain.Principal, v *pasuWorkspace) error {
	ctx := r.Context()
	var err error
	v.Staff, err = u.App.matterStaff(ctx)
	if err != nil {
		return err
	}
	names := map[domain.ID]string{}
	for _, member := range v.Staff {
		names[member.ID] = member.Name
	}
	if v.Admin {
		users, err := ListUsers(ctx, u.App)
		if err != nil {
			return err
		}
		assignees, err := u.App.PasuTasks.RetainedAssignees(ctx, p)
		if err != nil {
			return err
		}
		retainedBoards, retainedInboxes := map[domain.ID]bool{}, map[domain.ID]bool{}
		for _, id := range assignees {
			retainedBoards[id] = true
		}
		if v.Selection.Tab == pasuInbox {
			recipients, err := u.App.PasuTasks.RetainedInboxRecipients(ctx, p)
			if err != nil {
				return err
			}
			for _, recipient := range recipients {
				retainedInboxes[recipient] = true
			}
		}
		for _, user := range users {
			if user.ID == domain.SystemUserID {
				continue
			}
			roles, err := domain.ParseRoles(user.Roles)
			staff := err == nil && (slices.Contains(roles, domain.RoleStaff) ||
				slices.Contains(roles, domain.RoleAdmin) || slices.Contains(roles, domain.RoleAttorney))
			board, inbox := retainedBoards[user.ID], retainedInboxes[user.ID]
			if staff || board || inbox {
				names[user.ID] = user.Name
			}
			if !staff && !board && !(v.Selection.Tab == pasuInbox && inbox) {
				continue
			}
			label := user.Name
			switch {
			case !staff && v.Selection.Tab == pasuInbox && inbox:
				label += " (retained inbox)"
				if !board && v.Selection.Member == string(user.ID) {
					v.InboxOnlyMember = true
				}
			case !staff:
				label += " (retained board)"
			case !user.Active:
				label += " (inactive)"
			}
			v.Members = append(v.Members, pasuOption{string(user.ID), label})
		}
	}
	if v.Selection.Member != "" {
		v.MemberName = names[domain.ID(v.Selection.Member)]
		if !slices.ContainsFunc(v.Members, func(member pasuOption) bool { return member.ID == v.Selection.Member }) || v.MemberName == "" {
			return domain.NotFound("staff member")
		}
	}
	size, err := u.App.pasuLimit(r)
	if err != nil {
		return err
	}
	v.names = names
	matterNames := map[domain.ID]string{}
	card := func(t pasutasks.Task) (pasuCard, error) {
		cards, err := u.pasuCards(ctx, p, v.Staff, names, []pasutasks.Task{t})
		if err != nil {
			return pasuCard{}, err
		}
		return cards[none], nil
	}
	if v.Selection.Task != "" {
		t, err := u.App.PasuTasks.Get(ctx, p, domain.ID(v.Selection.Task))
		if err != nil {
			return err
		}
		if t.AssigneeID == nil || *t.AssigneeID != p.UserID {
			return domain.NotFound("assigned task")
		}
		one, err := card(t)
		if err != nil {
			return err
		}
		for _, option := range v.Options {
			col := pasuColumn{State: option.ID, Label: option.Label}
			if option.ID == pasuTaskColumn(t) {
				col.Cards = append(col.Cards, one)
			}
			v.Columns = append(v.Columns, col)
		}
		return nil
	}
	if v.Selection.Tab == pasuInbox {
		if v.Selection.Receipt != "" {
			one, err := u.App.PasuTasks.OwnInboxItem(ctx, p, domain.ID(v.Selection.Receipt))
			if err != nil {
				return err
			}
			task, err := u.App.PasuTasks.Get(ctx, p, one.TaskID)
			if err != nil {
				return err
			}
			name := names[one.SenderID]
			if name == "" {
				name = "Firm staff"
			}
			shown, err := card(task)
			if err != nil {
				return err
			}
			v.Receipts = append(v.Receipts, pasuReceipt{InboxItem: one, Card: shown, Sender: name})
			return nil
		}
		if !v.Layout.Visible("inbox-items") {
			return nil
		}
		box, err := u.App.PasuTasks.Inbox(ctx, p, domain.ID(v.Selection.Member), domain.ID(v.Selection.Cursor), size)
		if err != nil {
			return err
		}
		var tasks []pasutasks.Task
		for _, receipt := range box.Data {
			task, err := u.App.PasuTasks.Get(ctx, p, receipt.TaskID)
			if err != nil {
				return err
			}
			tasks = append(tasks, task)
		}
		cards, err := u.pasuCards(ctx, p, v.Staff, names, tasks)
		if err != nil {
			return err
		}
		for i, receipt := range box.Data {
			name := names[receipt.SenderID]
			if name == "" {
				name = "Firm staff"
			}
			v.Receipts = append(v.Receipts, pasuReceipt{InboxItem: receipt, Card: cards[i], Sender: name})
		}
		if box.Page.NextCursor != nil {
			sel := v.Selection
			sel.Cursor = string(*box.Page.NextCursor)
			v.Next = sel.path()
		}
		return nil
	}
	if v.Selection.Tab == pasuBots {
		if !v.Layout.Visible("bot-activity") {
			return nil
		}
		pickers, err := u.App.Practice.PickerMatters(ctx, p)
		if err != nil {
			return err
		}
		for _, m := range pickers.Pickable.Choices {
			v.Matters = append(v.Matters, pasuOption{string(m.ID), m.Label})
		}
		u.keepPasuProposeMatter(ctx, p, v)
		if models, err := u.App.PasuAssistant.ApprovedModels(ctx, p, inference.General); err == nil {
			v.GeneralModels = models
		}
		if models, err := u.App.PasuAssistant.ApprovedModels(ctx, p, inference.Protected); err == nil {
			v.ProtectedModels = models
		}
		plans, err := u.App.PasuAssistant.List(ctx, p, domain.ID(v.Selection.Cursor), size)
		if err != nil {
			return err
		}
		for _, plan := range plans.Data {
			row := pasuPlanRow{Plan: plan, MatterName: "General office", ActionKey: pageKey(), Models: v.GeneralModels}
			if plan.MatterID != nil {
				id := *plan.MatterID
				if _, ok := matterNames[id]; !ok {
					matterNames[id] = "Linked matter"
					if m, err := u.App.Practice.GetMatter(ctx, p, id); err == nil {
						matterNames[id] = m.Matter.Name
					}
				}
				row.MatterName = matterNames[id]
				row.Models = v.ProtectedModels
			}
			runs := map[domain.ID]pasuassist.StageRun{}
			if plan.Run != nil {
				for _, sr := range plan.Run.Stages {
					runs[sr.StageID] = sr
				}
			}
			for _, st := range plan.Stages {
				item := pasuStageRow{PlanStage: st}
				if sr, ok := runs[st.ID]; ok {
					item.Run = &sr
				}
				for _, dep := range st.DependsOn {
					ready := false
					for _, other := range plan.Stages {
						if other.Position != dep {
							continue
						}
						if sr, ok := runs[other.ID]; ok && sr.State == "completed" {
							ready = true
						}
					}
					if !ready {
						item.Blocked = true
					}
				}
				row.StageRows = append(row.StageRows, item)
			}
			v.Plans = append(v.Plans, row)
		}
		if plans.Page.NextCursor != nil {
			sel := v.Selection
			sel.Cursor = string(*plans.Page.NextCursor)
			v.Next = sel.path()
		}
		return nil
	}
	key := pasuMyPanel
	if v.Selection.Tab == pasuFirm {
		key = pasuFirmPanel
	}
	// A linked card reveals a hidden board for this request, so load the same
	// columns, matter pickers, and cards the visible panel would have shown.
	if !v.Layout.Visible(key) && v.Selection.Card == "" {
		return nil
	}
	pickers, err := u.App.Practice.PickerMatters(ctx, p)
	if err != nil {
		return err
	}
	for _, m := range pickers.Readable.Choices {
		v.Matters = append(v.Matters, pasuOption{string(m.ID), m.Label})
	}
	for _, m := range pickers.Pickable.Choices {
		v.CreateMatters = append(v.CreateMatters, pasuOption{string(m.ID), m.Label})
	}
	if selected := v.Selection.Matter; selected != "" {
		id, err := domain.ParseID(selected)
		if err != nil {
			return domain.Invalid("matter_id", "Select a valid matter.")
		}
		view, err := u.App.Practice.GetMatter(ctx, p, id)
		if err != nil {
			return err
		}
		choice := pasuOption{selected, practice.MatterLabel(view.Matter)}
		v.Matters = appendPasuOption(v.Matters, choice)
		if practice.PickableMatter(view.Matter) {
			v.CreateMatters = appendPasuOption(v.CreateMatters, choice)
		}
		v.MatterName = view.Matter.Name
	}
	var prefs map[string]string
	for _, pl := range v.Layout.Panels {
		if pl.ID == key {
			prefs = pl.Filters
			break
		}
	}
	if !v.Inspecting && !v.Selection.UseFilters {
		if v.Selection.State == "" {
			v.Selection.State = prefs["state"]
		}
		if v.Selection.Lane == "" {
			v.Selection.Lane = prefs["lane"]
		}
		if v.Selection.Priority == "" {
			v.Selection.Priority = prefs["priority"]
		}
		if v.Selection.Tab == pasuFirm && v.Selection.Assignment == "" {
			v.Selection.Assignment = prefs["assignment"]
		}
	}
	return u.loadPasuBoard(r, p, v, names, prefs)
}

func (u *UI) pasuPageAction(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	p, ok := u.pasuPrincipal(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		pasuError(w, r, domain.Invalid("form", "The Pasu form could not be read."))
		return
	}
	form := r.PostForm
	sel := readPasuSelection(form)
	sel.Return = pasuSafeReturnPath(sel.Return)
	sw := pasu.ReadSurfaces(r.Context(), u.App.Settings)
	if !pasuTabEnabled(sw, sel.Tab) {
		pasuError(w, r, domain.Forbidden("This Pasu surface is turned off."))
		return
	}
	if sel.Member != "" && sel.Member != string(p.UserID) {
		pasuError(w, r, domain.Forbidden("Another user's workspace is inspection only."))
		return
	}
	action := r.PathValue("action")
	switch action {
	case "create":
		// Creating a task is board-scoped, not card-scoped. A leftover highlighted
		// card must not follow the redirect, especially after that card is gone.
		sel.Card = ""
	case "move", "assign", "send", "save", "restore":
		if taskID := strings.TrimSpace(form.Get("task_id")); taskID != "" && sel.Card != "" {
			sel.Card = taskID
		}
	}
	// The Bots tab owns the assistant plan actions; every other action stays
	// on the board surfaces.
	botAction := action == "propose" || action == "decide" || action == "start" || action == "execute" || action == "retry" || action == "resume" || action == "review"
	blocked := !sw.Boards || sel.Tab == pasuBots || sel.Tab == pasuChat
	if botAction {
		blocked = sel.Tab != pasuBots || !sw.Bots
	}
	if action != "preferences" && blocked {
		pasuError(w, r, domain.Forbidden("This Pasu action is unavailable."))
		return
	}
	var notice string
	var undo int64
	var err error
	switch action {
	case "preferences":
		notice, err = u.applyPasuForm(r, p, sel, action)
	case "create":
		notice, err = u.createPasuForm(r, p, sel)
	case "propose":
		notice, err = u.proposePasuPlanForm(r, p)
	case "decide":
		notice, err = u.decidePasuPlanForm(r, p)
	case "start":
		notice, err = u.startPasuPlanForm(r, p)
	case "execute", "retry":
		notice, err = u.executePasuStageForm(r, p, action)
	case "resume":
		notice, err = u.resumePasuStageForm(r, p)
	case "review":
		notice, err = u.reviewPasuStageForm(r, p)
	default:
		if action == "save" && form.Get("stay") == "" {
			sel.Card = "" // saved and done: the board comes back without the box
		}
		err = audit.WithTx(r.Context(), u.App.Pool, func(ctx context.Context) error {
			ctx = db.SettingsReadInTx(ctx, u.App.Pool, audit.Tx(ctx, u.App.Pool))
			if err := pasu.Require(ctx, u.App.Settings, pasu.KanbanInbox); err != nil {
				return err
			}
			if action == "clear" {
				notice, undo, err = u.clearPasuTasksForm(ctx, p, sel, form)
			} else {
				notice, err = u.applyPasuForm(r.WithContext(ctx), p, sel, action)
			}
			if err != nil {
				return err
			}
			return u.App.requireCommittedPasuBoard(ctx)
		})
	}
	if err != nil {
		if action == "propose" {
			u.writePasuWorkspace(w, r, p, sel, proposeDraftFromForm(r.PostForm, message(err)), nil)
			return
		}
		if action == "save" {
			sel.Card = form.Get("task_id")
			u.writePasuWorkspace(w, r, p, sel, pasuProposeDraft{}, err)
			return
		}
		pasuError(w, r, err)
		return
	}
	if action == "preferences" {
		// Apply the new defaults, rather than freezing the previous filters.
		sel = pasuSelection{Tab: sel.Tab, Matter: sel.Matter}
	}
	if action == "assign" || action == "save" {
		sel.Task = "" // reassignment can move this item out of My Board
	}
	target, err := url.Parse(sel.path())
	if err != nil {
		pasuError(w, r, err)
		return
	}
	q := target.Query()
	q.Set("notice", notice)
	if action == "preferences" {
		q.Set("edit", "1")
	}
	if undo != noUndo {
		q.Set("undo", strconv.Itoa(int(undo)))
	}
	if action != "preferences" && r.PostForm.Get("filters") == "1" {
		q.Set("filters", "1")
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func appendPasuOption(options []pasuOption, candidate pasuOption) []pasuOption {
	for _, option := range options {
		if option.ID == candidate.ID {
			return options
		}
	}
	return append(options, candidate)
}

func optionalPasuID(v string) *domain.ID {
	if v == "" {
		return nil
	}
	id := domain.ID(v)
	return &id
}

func (u *UI) createPasuForm(r *http.Request, p domain.Principal, sel pasuSelection) (string, error) {
	f := r.PostForm
	key, err := domain.ParseID(f.Get("idempotency_key"))
	if err != nil {
		return "", domain.Invalid("idempotency_key", "Refresh the page before creating a task.")
	}
	assignee := optionalPasuID(f.Get("assignee_id"))
	if sel.Tab == pasuMy && assignee == nil {
		assignee = &p.UserID
	}
	draft := pasutasks.Draft{Title: f.Get("title"), MatterID: optionalPasuID(f.Get("task_matter_id")),
		AssigneeID: assignee, Description: strings.ReplaceAll(f.Get("description"), "\r\n", "\n"), Lane: f.Get("new_lane"), Priority: f.Get("new_priority"), DueOn: f.Get("due_on")}
	if draft.MatterID != nil {
		id, err := domain.ParseID(string(*draft.MatterID))
		if err != nil {
			return "", domain.Invalid("task_matter_id", "Choose a valid matter.")
		}
		draft.MatterID = &id
	}
	body, err := json.Marshal(draft)
	if err != nil {
		return "", err
	}
	a := u.App
	_, _, err = a.idempotentTx(r.Context(), p, "createPasuTaskForm", string(key), body, func(ctx context.Context) (idemResult, error) {
		ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		if err := pasu.Require(ctx, a.Settings, pasu.KanbanInbox); err != nil {
			return idemResult{}, err
		}
		task, err := a.PasuTasks.Create(ctx, p, draft)
		if err != nil {
			return idemResult{}, err
		}
		if err := a.requireCommittedPasuBoard(ctx); err != nil {
			return idemResult{}, err
		}
		// Only the internal receipt carries the task ID, to keep replay and
		// task together on restore. The browser only receives the redirect.
		return idemResult{Status: http.StatusSeeOther, Body: pasuWriteReceipt{ID: task.ID}}, nil
	})
	return "Task created.", err
}

// proposePasuPlanForm turns the Bots tab's propose form into one plan. The
// plan mutation commits with the stored idempotency answer, like a new task,
// so a repeated submit replays instead of proposing twice.
func (u *UI) proposePasuPlanForm(r *http.Request, p domain.Principal) (string, error) {
	f := r.PostForm
	key, err := domain.ParseID(f.Get("idempotency_key"))
	if err != nil {
		return "", domain.Invalid("idempotency_key", "Refresh the page, then try again.")
	}
	matter := optionalPasuID(f.Get("matter_id"))
	if matter != nil {
		id, err := domain.ParseID(string(*matter))
		if err != nil {
			return "", domain.Invalid("matter_id", "Choose a valid matter.")
		}
		matter = &id
	}
	stages, err := parsePasuPlanStages(f)
	if err != nil {
		return "", err
	}
	in := pasuassist.ProposeInput{MatterID: matter, Objective: f.Get("objective"), Title: f.Get("title"), Stages: stages}
	body, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	a := u.App
	_, _, err = a.idempotentTx(r.Context(), p, "proposePasuAssistantPlanForm", string(key), body, func(ctx context.Context) (idemResult, error) {
		ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		if err := pasu.Require(ctx, a.Settings, pasu.Bots); err != nil {
			return idemResult{}, err
		}
		plan, err := a.PasuAssistant.Propose(ctx, p, in)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusSeeOther, Body: pasuWriteReceipt{ID: plan.ID}}, nil
	})
	return "Here are the steps. Say yes to use them.", err
}

func emptyProposeStages() []pasuProposeStageRow {
	return make([]pasuProposeStageRow, domain.PasuAssistantFormStageRows)
}

// keepPasuProposeMatter puts a submitted pickable matter back on the Bots
// form when the initial picker cap left it out. Invisible, closed and unknown
// matters stay off the rebuilt list.
func (u *UI) keepPasuProposeMatter(ctx context.Context, p domain.Principal, v *pasuWorkspace) {
	selected := v.ProposeDraft.Matter
	if selected == "" {
		return
	}
	id, err := domain.ParseID(selected)
	if err != nil {
		return
	}
	for _, option := range v.Matters {
		if option.ID == selected {
			return
		}
	}
	view, err := u.App.Practice.GetMatter(ctx, p, id)
	if err != nil || !practice.PickableMatter(view.Matter) {
		return
	}
	v.Matters = appendPasuOption(v.Matters, pasuOption{selected, practice.MatterLabel(view.Matter)})
}

func proposeDraftFromForm(f url.Values, errMsg string) pasuProposeDraft {
	draft := pasuProposeDraft{
		Open: true, Error: errMsg, Matter: f.Get("matter_id"),
		Objective: f.Get("objective"), Title: f.Get("title"),
	}
	kinds, titles := f["stage_kind"], f["stage_title"]
	instructions, deps := f["stage_instructions"], f["stage_depends_on"]
	for i := range kinds {
		row := pasuProposeStageRow{Kind: kinds[i]}
		if i < len(titles) {
			row.Title = titles[i]
		}
		if i < len(instructions) {
			row.Instructions = instructions[i]
		}
		if i < len(deps) {
			row.DependsOn = deps[i]
		}
		draft.Stages = append(draft.Stages, row)
	}
	for len(draft.Stages) < domain.PasuAssistantFormStageRows {
		draft.Stages = append(draft.Stages, pasuProposeStageRow{})
	}
	return draft
}

func parsePasuPlanStages(f url.Values) ([]pasuassist.StageDraft, error) {
	kinds := f["stage_kind"]
	titles, instructions, deps := f["stage_title"], f["stage_instructions"], f["stage_depends_on"]
	out := make([]pasuassist.StageDraft, 0, len(kinds))
	for i, rawKind := range kinds {
		kind := strings.TrimSpace(rawKind)
		if kind == "" {
			continue
		}
		draft := pasuassist.StageDraft{Kind: pasuassist.StageKind(kind)}
		if i < len(titles) {
			draft.Title = titles[i]
		}
		if i < len(instructions) {
			draft.Instructions = instructions[i]
		}
		if i < len(deps) {
			depends, err := parseStageDepends(deps[i])
			if err != nil {
				return nil, err
			}
			draft.DependsOn = depends
		}
		out = append(out, draft)
	}
	return out, nil
}

func parseStageDepends(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return nil, domain.Invalid("stages", "a dependency names an earlier stage position only, without duplicates")
		}
		out = append(out, n)
	}
	return out, nil
}

// decidePasuPlanForm records a plan's single accept/reject decision. The
// idempotency key and the plan's version keep a repeated submit from deciding
// twice with a different outcome.
func (u *UI) decidePasuPlanForm(r *http.Request, p domain.Principal) (string, error) {
	f := r.PostForm
	key, err := domain.ParseID(f.Get("idempotency_key"))
	if err != nil {
		return "", domain.Invalid("idempotency_key", "Refresh the page, then try again.")
	}
	version, err := strconv.ParseInt(f.Get("version"), 10, 64)
	if err != nil {
		return "", domain.Invalid("version", "Use the plan's current version.")
	}
	decision := f.Get("decision")
	if decision != "accept" && decision != "reject" {
		return "", domain.Invalid("decision", "Choose accept or reject.")
	}
	in := pasuassist.DecisionInput{Version: version, Decision: decision}
	body, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	a := u.App
	_, _, err = a.idempotentTx(r.Context(), p, "decidePasuAssistantPlanForm", string(key), body, func(ctx context.Context) (idemResult, error) {
		ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		if err := pasu.Require(ctx, a.Settings, pasu.Bots); err != nil {
			return idemResult{}, err
		}
		if _, err := a.PasuAssistant.Decide(ctx, p, domain.ID(f.Get("plan_id")), in); err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusSeeOther, Body: pasuWriteReceipt{ID: domain.ID(f.Get("plan_id"))}}, nil
	})
	if decision == "accept" {
		return "The steps are set. Those with a person on them are on the board.", err
	}
	return "The steps were turned down.", err
}

// startPasuPlanForm opens an accepted plan's single run. The unique run keeps
// a repeated submit from opening a second run.
func (u *UI) startPasuPlanForm(r *http.Request, p domain.Principal) (string, error) {
	f := r.PostForm
	key, err := domain.ParseID(f.Get("idempotency_key"))
	if err != nil {
		return "", domain.Invalid("idempotency_key", "Refresh the page, then try again.")
	}
	planID := domain.ID(f.Get("plan_id"))
	var body []byte
	body, err = json.Marshal(struct{}{})
	if err != nil {
		return "", err
	}
	a := u.App
	_, _, err = a.idempotentTx(r.Context(), p, "startPasuAssistantRunForm", string(key), body, func(ctx context.Context) (idemResult, error) {
		ctx = db.SettingsReadInTx(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		if err := pasu.Require(ctx, a.Settings, pasu.Bots); err != nil {
			return idemResult{}, err
		}
		run, err := a.PasuAssistant.StartRun(ctx, p, planID)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusSeeOther, Body: pasuWriteReceipt{ID: run.ID}}, nil
	})
	return "The job is open. Start its first step.", err
}

func pasuStageExecuteInput(f url.Values) (pasuassist.ExecuteInput, error) {
	conn, revRaw, model := f.Get("connection_id"), f.Get("connection_revision"), f.Get("model")
	if left, rest, ok := strings.Cut(model, "|"); ok {
		if rev, name, cut := strings.Cut(rest, "|"); cut && !strings.Contains(name, "|") {
			conn, revRaw, model = left, rev, name
		}
	}
	rev, err := strconv.ParseUint(revRaw, 10, 64)
	if err != nil || rev < domain.PasuTaskInitialVersion || strings.TrimSpace(conn) == "" || strings.TrimSpace(model) == "" {
		return pasuassist.ExecuteInput{}, domain.Invalid("model", "Choose a model for this step first.")
	}
	return pasuassist.ExecuteInput{
		ConnectionID: conn, ConnectionRevision: rev, Model: model,
	}, nil
}

func (u *UI) executePasuStageForm(r *http.Request, p domain.Principal, action string) (string, error) {
	in, err := pasuStageExecuteInput(r.PostForm)
	if err != nil {
		return "", err
	}
	stage, err := u.App.PasuAssistant.ExecuteStage(r.Context(), p, domain.ID(r.PostForm.Get("stage_id")), in)
	if err != nil {
		return "", err
	}
	if stage.State == "failed" {
		return "The step didn't finish. Try it again, or pick another model.", nil
	}
	if action == "retry" {
		return "The step ran again.", nil
	}
	return "The step ran.", nil
}

func (u *UI) resumePasuStageForm(r *http.Request, p domain.Principal) (string, error) {
	in, err := pasuStageExecuteInput(r.PostForm)
	if err != nil {
		return "", err
	}
	stage, err := u.App.PasuAssistant.ResumeStage(r.Context(), p, domain.ID(r.PostForm.Get("stage_id")), in)
	if err != nil {
		return "", err
	}
	if stage.State == "failed" {
		return "It couldn't carry on. Try again in a moment.", nil
	}
	return "The step carried on where it stopped.", nil
}

func (u *UI) reviewPasuStageForm(r *http.Request, p domain.Principal) (string, error) {
	decision := r.PostForm.Get("decision")
	stage, err := u.App.PasuAssistant.ReviewStage(r.Context(), p, domain.ID(r.PostForm.Get("stage_id")), pasuassist.ReviewInput{Decision: decision})
	if err != nil {
		return "", err
	}
	if stage.State == "completed" {
		return "Checked. The next step can start.", nil
	}
	return "The step was sent back. Try it again.", nil
}

func (u *UI) applyPasuForm(r *http.Request, p domain.Principal, sel pasuSelection, action string) (string, error) {
	svc, ctx, f := u.App.PasuTasks, r.Context(), r.PostForm
	task, inbox, recipient := domain.ID(f.Get("task_id")), domain.ID(f.Get("inbox_id")), domain.ID(f.Get("recipient_id"))
	switch action {
	case "move", "assign", "accept":
		version, err := strconv.ParseInt(f.Get("version"), 10, 64)
		if err != nil {
			return "", domain.Invalid("version", "Use the task's current version.")
		}
		switch action {
		case "move":
			state, started := pasuColumnState(f.Get("new_state"))
			_, err = svc.Update(ctx, p, task, pasutasks.Edit{Version: version, State: state, InProgress: started})
			return "Task moved.", err
		case "assign":
			if !slices.Equal(f["assignee_id"], []string{f.Get("assignee_id")}) {
				return "", domain.Invalid("assignee_id", "Choose an assignment or leave the current selection.")
			}
			_, err = svc.Assign(ctx, p, task, version, optionalPasuID(f.Get("assignee_id")))
			return "Assignment saved.", err
		default:
			_, err = svc.Accept(ctx, p, inbox, version)
			return "Handoff accepted.", err
		}
	case "save":
		return u.savePasuTaskForm(ctx, p, f)
	case "restore":
		return u.restorePasuTasksForm(ctx, p, f)
	case "send":
		_, _, err := svc.Send(ctx, p, pasutasks.Handoff{TaskID: task, RecipientID: recipient, RequestKey: f.Get("request_key")})
		return "Handoff sent.", err
	case "delegate":
		_, _, err := svc.Delegate(ctx, p, inbox, recipient, f.Get("request_key"))
		return "Handoff forwarded.", err
	case "preferences":
		panel := f.Get("panel")
		valid := false
		for _, p := range pasuPageDefinition().Panels {
			if p.ID == panel && p.Tab == sel.Tab {
				valid = true
				break
			}
		}
		if !valid {
			return "", domain.NotFound("panel")
		}
		width, werr := strconv.Atoi(f.Get("width"))
		height, herr := strconv.Atoi(f.Get("height"))
		if werr != nil || herr != nil {
			return "", domain.Invalid("size", "Choose a width and height.")
		}
		filters := map[string]string{}
		for _, k := range []string{"state", "lane", "priority", "assignment", "columns", "label_open", "label_in_progress", "label_done", "label_waived"} {
			if val := f.Get("default_" + k); val != "" {
				filters[k] = strings.TrimSpace(val)
			}
		}
		err := u.Dashboard.CustomizePanel(ctx, p, pasuLayoutID, panel, pagelayout.PanelPreferences{Width: width, Height: height, Filters: filters})
		return "Panel preferences saved.", err
	}
	return "", domain.NotFound("Pasu action")
}

type pasuPanelData struct {
	V pasuWorkspace
	C pasuCell
}

func (v pasuWorkspace) Panel(c pasuCell) pasuPanelData { return pasuPanelData{V: v, C: c} }

func (v *pasuWorkspace) pasuBoardPrefs() map[string]string {
	if v == nil {
		return nil
	}
	key := pasuMyPanel
	if v.Selection.Tab == pasuFirm {
		key = pasuFirmPanel
	}
	for _, pl := range v.Layout.Panels {
		if pl.ID == key {
			return pl.Filters
		}
	}
	return nil
}

func (v *pasuWorkspace) initPasuBoardColumns(prefs map[string]string) {
	if v == nil || len(v.Columns) > 0 {
		return
	}
	order := ""
	if prefs != nil {
		order = prefs["columns"]
	}
	for _, state := range pasuBoardColumns(order) {
		name := ""
		if prefs != nil {
			name = prefs["label_"+state]
		}
		if name == "" {
			for _, option := range v.Options {
				if state == option.ID {
					name = option.Label
					break
				}
			}
		}
		if name == "" {
			name = state
		}
		v.Columns = append(v.Columns, pasuColumn{State: state, Label: name})
	}
	v.States = slices.Clone(v.Columns)
}

// resolvePasuOpenCard shows the linked card, even one the filters leave out, and
// opens it. refused is the change that was just turned down, if any.
func (u *UI) resolvePasuOpenCard(r *http.Request, p domain.Principal, v *pasuWorkspace, refused error) error {
	id, err := domain.ParseID(v.Selection.Card)
	if err != nil {
		return domain.NotFound("task")
	}
	task, err := u.App.PasuTasks.Get(r.Context(), p, id)
	if err != nil {
		return err
	}
	cards, err := u.pasuCards(r.Context(), p, v.Staff, v.names, []pasutasks.Task{task})
	if err != nil {
		return err
	}
	item := cards[none]
	found := false
	for i := range v.Columns {
		if slices.ContainsFunc(v.Columns[i].Cards, func(card pasuCard) bool { return card.ID == task.ID }) {
			found = true
		}
	}
	if !found {
		if len(v.Columns) == 0 {
			v.initPasuBoardColumns(v.pasuBoardPrefs())
		}
		for i := range v.Columns {
			if v.Columns[i].State == item.Column() {
				v.Columns[i].Cards = append([]pasuCard{item}, v.Columns[i].Cards...)
				break
			}
		}
	}
	v.OpenCard = string(task.ID)
	if err := u.openPasuTask(r.Context(), p, v, item, v.names); err != nil {
		return err
	}
	if refused != nil {
		v.Open.keepTyped(r.PostForm, refused)
	}
	return nil
}

func revealPasuOpenCardPanel(v *pasuWorkspace) {
	if v == nil || v.OpenCard == "" {
		return
	}
	want := pasuFirmPanel
	if v.Selection.Tab == pasuMy {
		want = pasuMyPanel
	}
	for _, cell := range v.Main {
		if cell.Panel.ID == want {
			return
		}
	}
	for _, cell := range v.Side {
		if cell.Panel.ID == want {
			return
		}
	}
	for _, panel := range v.Layout.Panels {
		if panel.ID != want {
			continue
		}
		panel.Hidden = false
		col := make([]pagelayout.Placed, 0, len(v.Main)+1)
		for _, cell := range v.Main {
			col = append(col, cell.Panel)
		}
		col = append(col, panel)
		v.Main = append(v.Main, v.Cell(panel, len(v.Main), col))
		return
	}
}

func pasuSafeReturnPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\\\x00") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return ""
	}
	if u.Path != pasuPath || strings.Contains(u.Path, "..") {
		return ""
	}
	query := u.Query()
	conversation := strings.TrimSpace(query.Get("conversation"))
	if conversation == "" {
		return ""
	}
	if query.Get("view") != pasuChat {
		return ""
	}
	out := u.Path
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if strings.Contains(out, "..") {
		return ""
	}
	return out
}
