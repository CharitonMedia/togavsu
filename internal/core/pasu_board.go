package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The boards' cards, their colors' meaning, and the box that opens a task.

const pasuOpenTaskPath = "/pasu/task"

// pasuPerson is a task's owner as the boards show them: initials in a color of
// their own. The color follows the order people joined, so it stays theirs.
type pasuPerson struct {
	ID, Name, Initials, Tint string
}

func pasuInitialsOf(name string) string {
	words := strings.Fields(name)
	var out string
	for i, word := range words {
		if i == none || i == len(words)-oneTask {
			r, _ := utf8.DecodeRuneInString(word)
			out += string(r)
		}
	}
	return strings.ToUpper(out)
}

func pasuPeople(staff []practice.StaffChoice) map[domain.ID]pasuPerson {
	ids := make([]domain.ID, 0, len(staff))
	for _, member := range staff {
		ids = append(ids, member.ID)
	}
	slices.Sort(ids)
	out := make(map[domain.ID]pasuPerson, len(staff))
	for _, member := range staff {
		out[member.ID] = pasuPerson{ID: string(member.ID), Name: member.Name, Initials: pasuInitialsOf(member.Name),
			Tint: strconv.Itoa(slices.Index(ids, member.ID) % domain.PasuPersonTints)}
	}
	return out
}

// pasuDue says in words when an unfinished task is due. Tone picks the color,
// and the words always say the same thing without it.
type pasuDue struct {
	Label, Tone string
	Week        bool
}

func pasuDueOn(raw string, today time.Time) pasuDue {
	day, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return pasuDue{}
	}
	today = time.Date(today.Year(), today.Month(), today.Day(), none, none, none, none, time.UTC)
	sunday := today.AddDate(none, none, (int(time.Saturday)+oneTask-int(today.Weekday()))%(int(time.Saturday)+oneTask))
	due := pasuDue{Tone: "later", Label: day.Format("Mon, Jan 2"), Week: !day.Before(today) && !day.After(sunday)}
	switch n := int(day.Sub(today) / domain.PasuBotDay); {
	case n == -oneTask:
		due.Tone, due.Label = "late", "1 day late"
	case n < none:
		due.Tone, due.Label = "late", strconv.Itoa(-n)+" days late"
	case n == none:
		due.Tone, due.Label = "soon", "Today"
	case n == oneTask:
		due.Tone, due.Label = "soon", "Tomorrow"
	case n > domain.PasuPlainDueDays:
		due.Label = day.Format("Jan 2, 2006")
	}
	return due
}

func pasuPriorityRank(p string) int {
	return slices.Index([]string{"urgent", "high", "normal", "low"}, p)
}

// sortPasuCards puts the work to do first in every column: by due date, then by
// priority, with undated tasks last. Finished columns show the latest change first.
func sortPasuCards(state string, cards []pasuCard) {
	slices.SortStableFunc(cards, func(a, b pasuCard) int {
		if pasuFinished(state) {
			return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
		}
		if (a.DueOn == "") != (b.DueOn == "") {
			if a.DueOn == "" {
				return oneTask
			}
			return -oneTask
		}
		return cmp.Or(cmp.Compare(a.DueOn, b.DueOn), cmp.Compare(pasuPriorityRank(a.Priority), pasuPriorityRank(b.Priority)))
	})
}

// pasuCards draws tasks as cards. Matter names come from one read of the matters
// p may see, however many cards there are.
func (u *UI) pasuCards(ctx context.Context, p domain.Principal, staff []practice.StaffChoice, names map[domain.ID]string, tasks []pasutasks.Task) ([]pasuCard, error) {
	wanted := map[domain.ID]bool{}
	for _, t := range tasks {
		if t.MatterID != nil {
			wanted[*t.MatterID] = true
		}
	}
	matters := map[domain.ID]string{}
	if len(wanted) > none {
		views, _, err := u.App.Practice.ListMattersPage(ctx, p, practice.MatterQuery{Bare: true,
			Keep: func(m domain.Matter) bool { return wanted[m.ID] }})
		if err != nil {
			return nil, err
		}
		for _, view := range views {
			matters[view.Matter.ID] = view.Matter.Name
		}
	}
	comments, err := u.App.PasuTasks.CommentCounts(ctx, p, tasks)
	if err != nil {
		return nil, err
	}
	people, today := pasuPeople(staff), u.App.firmTime(ctx, u.App.now())
	out := make([]pasuCard, none, len(tasks))
	for _, t := range tasks {
		item := pasuCard{Task: t, AssigneeName: "Unassigned", MatterName: "General office", ActionKey: pageKey(), Comments: comments[t.ID]}
		if t.State == "open" {
			item.Due = pasuDueOn(t.DueOn, today)
		}
		if t.AssigneeID != nil {
			var known bool
			item.Person, known = people[*t.AssigneeID]
			item.AssigneeName, item.AssigneeUnavailable = names[*t.AssigneeID], !known
			if item.AssigneeName == "" {
				item.AssigneeName = cmp.Or(item.Person.Name, "Firm staff")
			}
			if !known {
				item.Person = pasuPerson{ID: string(*t.AssigneeID), Name: item.AssigneeName, Initials: pasuInitialsOf(item.AssigneeName)}
			}
		}
		if t.MatterID != nil {
			item.MatterName = cmp.Or(matters[*t.MatterID], "Linked matter")
		}
		out = append(out, item)
	}
	return out, nil
}

// loadPasuBoard fills the columns. Each task state is read on its own, so finished
// work never pushes unfinished work off the board. A state filter or a page of
// older tasks reads just that.
func (u *UI) loadPasuBoard(r *http.Request, p domain.Principal, v *pasuWorkspace, names map[domain.ID]string, prefs map[string]string) error {
	ctx := r.Context()
	query, err := v.Selection.taskScope(p)
	if err != nil {
		return err
	}
	if query.Limit, err = u.App.pasuLimit(r); err != nil {
		return err
	}
	all, err := u.App.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return err
	}
	v.initPasuBoardColumns(prefs)
	v.Seen, query.Cleared = u.App.now().UnixMicro(), &v.Selection.Cleared
	counts, err := u.App.PasuTasks.CountFinished(ctx, p, query)
	if err != nil {
		return err
	}
	for i := range v.Columns {
		v.Columns[i].Finished = counts[v.Columns[i].State]
		v.ClearedCount += v.Columns[i].Finished.Cleared
	}
	states := []string{query.State}
	if query.State == "" && query.Cursor == "" {
		states = []string{"open", "done", "waived"}
	}
	if v.Selection.Cleared {
		// Only finished work can be cleared, so the page of cleared tasks has no other columns.
		v.Columns = slices.DeleteFunc(v.Columns, func(c pasuColumn) bool { return !pasuFinished(c.State) })
		for i := range v.Columns {
			v.Columns[i].Unfolded = true
		}
	}
	var tasks []pasutasks.Task
	for _, state := range states {
		one := query
		one.State = state
		if state == "open" || v.Selection.Cleared {
			one.Limit = all
		}
		page, err := u.App.PasuTasks.List(ctx, p, one)
		if err != nil {
			return err
		}
		tasks = append(tasks, page.Data...)
		if page.Page.NextCursor == nil {
			continue
		}
		sel := v.Selection
		sel.Card, sel.UseFilters, sel.Cursor = "", true, string(*page.Page.NextCursor)
		if sel.State == "" {
			sel.State = state
		}
		for i := range v.Columns {
			if v.Columns[i].State == cmp.Or(sel.State, "open") {
				v.Columns[i].More = sel.path()
			}
		}
	}
	cards, err := u.pasuCards(ctx, p, v.Staff, names, tasks)
	if err != nil {
		return err
	}
	people := map[string]pasuPerson{}
	for _, card := range cards {
		for i := range v.Columns {
			if v.Columns[i].State == card.Column() {
				v.Columns[i].Cards = append(v.Columns[i].Cards, card)
			}
		}
		if card.State != "open" {
			continue
		}
		people[card.Person.ID] = card.Person
		if card.Due.Tone == "late" {
			v.Late++
		}
		if card.Due.Week {
			v.Week++
		}
	}
	for i := range v.Columns {
		sortPasuCards(v.Columns[i].State, v.Columns[i].Cards)
	}
	for _, person := range people {
		v.People = append(v.People, person)
	}
	// People in the order they joined, then the tasks that nobody has.
	slices.SortFunc(v.People, func(a, b pasuPerson) int {
		if (a.ID == "") != (b.ID == "") {
			return cmp.Compare(b.ID, a.ID)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return nil
}

// pasuNote is one comment in the opened task.
type pasuNote struct {
	Person   pasuPerson
	Body, At string
}

// pasuOpened is the box that shows one task and changes all of it at once.
type pasuOpened struct {
	Card pasuCard
	// Column is the chosen column, which differs from the card's own while a
	// refused change is shown again.
	Column, Assignee string
	Notes            []pasuNote
	NewNote, Error   string
	Today            string
}

func (u *UI) openPasuTask(ctx context.Context, p domain.Principal, v *pasuWorkspace, card pasuCard, names map[domain.ID]string) error {
	open := &pasuOpened{Card: card, Column: card.Column(), Today: u.App.firmTime(ctx, u.App.now()).Format(time.DateOnly)}
	if card.AssigneeID != nil {
		open.Assignee = string(*card.AssigneeID)
	}
	// The box shows the whole conversation, so it asks for as much as one read may give.
	notes, err := u.App.PasuTasks.Comments(ctx, p, card.ID, "", domain.APIPageSizeCeiling)
	if err != nil {
		return err
	}
	people := pasuPeople(v.Staff)
	for _, note := range notes.Data {
		person, known := people[note.CreatedBy]
		if !known {
			name := cmp.Or(names[note.CreatedBy], "Firm staff")
			person = pasuPerson{Name: name, Initials: pasuInitialsOf(name)}
		}
		at := note.CreatedAt
		if made, err := domain.ParseUTC(at); err == nil {
			at = u.App.firmTime(ctx, made).Format("Jan 2, 3:04 PM")
		}
		open.Notes = append(open.Notes, pasuNote{Person: person, Body: note.Body, At: at})
	}
	slices.Reverse(open.Notes) // oldest first, the way a conversation reads
	v.Open = open
	return nil
}

// keepTyped puts a refused change back into the box, so nothing typed is lost.
func (o *pasuOpened) keepTyped(f url.Values, err error) {
	if o == nil {
		return
	}
	o.Card.Title, o.Card.Description = f.Get("title"), f.Get("description")
	o.Card.DueOn, o.Card.Priority, o.Card.Lane = f.Get("due_on"), f.Get("new_priority"), f.Get("new_lane")
	o.Column, o.Assignee, o.NewNote = f.Get("new_state"), f.Get("assignee_id"), f.Get("comment")
	o.Error = message(err)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeConflict {
		o.Error = "Someone changed this task while you had it open. What you typed is still here. Save again to keep yours."
	}
}

// pasuTaskPage answers with the opened task alone, for the board already on screen.
func (u *UI) pasuTaskPage(w http.ResponseWriter, r *http.Request) {
	p, err := u.principal(r)
	if err == nil {
		err = pasutasks.RequireStaff(p)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	sw, sel := pasu.ReadSurfaces(r.Context(), u.App.Settings), readPasuSelection(r.URL.Query())
	if !sw.Boards || sel.Tab != pasuMy && sel.Tab != pasuFirm {
		writeErr(w, domain.Forbidden("This Pasu surface is turned off."))
		return
	}
	if sel.Member != "" && !p.HasRole(domain.RoleAdmin) {
		writeErr(w, domain.Forbidden("Only a firm admin can inspect another person's workspace."))
		return
	}
	v := pasuWorkspace{Selection: sel, CSRF: csrfOf(r), Options: pasuBoardOptions(), ReturnPath: pasuSafeReturnPath(sel.Return)}
	v.Inspecting = sel.Member != "" && sel.Member != string(p.UserID)
	v.CanChange = !v.Inspecting
	if v.Inspecting {
		v.Layout = pagelayout.Default(pasuPageDefinition(), "")
	} else if v.Layout, err = u.dashH.Arrange(r, p, pasuPageDefinition(), (pasuSelection{Tab: sel.Tab}).path()); err != nil {
		writeErr(w, err)
		return
	}
	v.initPasuBoardColumns(v.pasuBoardPrefs())
	if v.Staff, err = u.App.matterStaff(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	if err := u.resolvePasuOpenCard(r, p, &v, nil); err != nil {
		writeErr(w, err)
		return
	}
	var buf bytes.Buffer
	if err := pasuPageTemplate.ExecuteTemplate(&buf, "pasu-task", v); err != nil {
		writeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// savePasuTaskForm applies everything in the opened task's box as one change.
// Only fields the form sent are touched.
func (u *UI) savePasuTaskForm(ctx context.Context, p domain.Principal, f url.Values) (string, error) {
	version, err := strconv.ParseInt(f.Get("version"), 10, 64)
	if err != nil {
		return "", domain.Invalid("version", "Use the task's current version.")
	}
	sent := func(key string) *string {
		if !f.Has(key) {
			return nil
		}
		// A form sends CRLF; the task keeps the line breaks it was given.
		value := strings.ReplaceAll(f.Get(key), "\r\n", "\n")
		return &value
	}
	id := domain.ID(f.Get("task_id"))
	edit := pasutasks.Edit{Version: version, Title: sent("title"), Description: sent("description"),
		Priority: sent("new_priority"), Lane: sent("new_lane"), DueOn: sent("due_on")}
	edit.State, edit.InProgress = pasuColumnState(f.Get("new_state"))
	task, err := u.App.PasuTasks.Update(ctx, p, id, edit)
	if err != nil {
		return "", err
	}
	if f.Has("assignee_id") {
		if _, err = u.App.PasuTasks.Assign(ctx, p, id, task.Version, optionalPasuID(f.Get("assignee_id"))); err != nil {
			return "", err
		}
	}
	if note := sent("comment"); note != nil && strings.TrimSpace(*note) != "" {
		if _, err = u.App.PasuTasks.Comment(ctx, p, id, *note); err != nil {
			return "", err
		}
	}
	return "Task saved.", nil
}

func pasuFinished(state string) bool { return state == "done" || state == "waived" }

// ClearedPath is this board's page of cleared tasks, and BoardPath leads back.
func (v pasuWorkspace) ClearedPath() string { return v.clearedPath(true) }
func (v pasuWorkspace) BoardPath() string   { return v.clearedPath(false) }

func (v pasuWorkspace) clearedPath(cleared bool) string {
	sel := v.Selection
	sel.Card, sel.Cursor, sel.Cleared, sel.UseFilters = "", "", cleared, sel.UseFilters || cleared
	if cleared && !pasuFinished(sel.State) {
		sel.State = ""
	}
	return sel.path()
}

// Scope names exactly what the board shows, saved default filters included, so
// Clear all takes away what is on screen and nothing more.
func (v pasuWorkspace) Scope() string {
	sel := v.Selection
	sel.Card, sel.Cursor, sel.UseFilters = "", "", true
	_, query, _ := strings.Cut(sel.path(), "?")
	return query
}

// noUndo is the mark of a change that took nothing off the boards.
const noUndo = int64(none)

// clearPasuTasksForm takes one finished task off the boards, or all of a column.
func (u *UI) clearPasuTasksForm(ctx context.Context, p domain.Principal, sel pasuSelection, f url.Values) (string, int64, error) {
	if id := f.Get("task_id"); id != "" {
		_, undo, err := u.App.PasuTasks.Clear(ctx, p, pasutasks.TaskQuery{}, domain.ID(id), noUndo)
		return "Cleared off the board.", undo, err
	}
	seen, err := strconv.ParseInt(f.Get("seen"), 10, 64)
	if err != nil || !pasuFinished(f.Get("column")) {
		return "", noUndo, domain.Invalid("column", "Choose a finished column to clear.")
	}
	shown, err := url.ParseQuery(f.Get("scope"))
	if err != nil {
		return "", noUndo, domain.Invalid("scope", "Refresh the board and clear it again.")
	}
	scope := readPasuSelection(shown)
	scope.Tab, scope.Member, scope.Cursor, scope.State = sel.Tab, sel.Member, "", f.Get("column")
	query, err := scope.taskScope(p)
	if err != nil {
		return "", noUndo, err
	}
	n, undo, err := u.App.PasuTasks.Clear(ctx, p, query, "", seen)
	if err == nil && n == none {
		return "Nothing here was left to clear.", noUndo, nil
	}
	return "Cleared " + pasuTaskCount(n) + ".", undo, err
}

func (u *UI) restorePasuTasksForm(ctx context.Context, p domain.Principal, f url.Values) (string, error) {
	id, mark := f.Get("task_id"), noUndo
	if id == "" {
		var err error
		if mark, err = strconv.ParseInt(f.Get("undo"), 10, 64); err != nil {
			return "", domain.Invalid("undo", "Choose the task to put back.")
		}
	}
	n, err := u.App.PasuTasks.PutBack(ctx, p, domain.ID(id), mark)
	return "Put " + pasuTaskCount(n) + " back on the board.", err
}

func pasuTaskCount(n int) string {
	if n == oneTask {
		return "1 task"
	}
	return strconv.Itoa(n) + " tasks"
}

// ClearAsk is what Clear all asks first. The count is of everything in the column, of
// which the page may show only the latest.
func (c pasuColumn) ClearAsk() string {
	return "Clear " + pasuTaskCount(c.Finished.Shown) + " from " + c.Label + "? They leave the board for everyone, stay on record, and can be put back."
}

// pasuColumnState turns a board column into the task state behind it.
func pasuColumnState(column string) (state *string, started *bool) {
	if column == "" {
		return nil, nil
	}
	in := column == pasuInProgress
	if in {
		column = "open"
	}
	return &column, &in
}
