package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// serviceCall is the audit entity of a module's API call (auditServiceCall).
const serviceCall = "service_call"

// AuditPage is one page of the audit log as a caller may read it, newest first. More
// reports rows past the page in the direction it was read.
type AuditPage struct {
	Rows []practice.HistoryRow
	More bool
}

// AuditPage reads q's page as p. The API and the System tab both read through it. Rows
// pass practice's audit scope, which can drop some, so it reads further batches until the
// page is full or the log ends. The last row it returns is the last one it used, so a
// next page from there skips and repeats nothing.
func (a *App) AuditPage(ctx context.Context, p domain.Principal, q audit.PageQuery) (AuditPage, error) {
	var out AuditPage
	size := q.Limit
	q.Limit = size + 1
	for {
		batch, err := a.Audit.Page(ctx, q)
		if err != nil {
			return AuditPage{}, err
		}
		shown := map[domain.ID]practice.HistoryRow{}
		for _, row := range a.Practice.AuditLog(ctx, p, batch) {
			shown[row.ID] = row
		}
		full := len(batch) == q.Limit
		for i, e := range batch {
			row, ok := shown[e.ID]
			if !ok {
				continue
			}
			out.Rows = append(out.Rows, row)
			if len(out.Rows) == size {
				out.More = full || i+1 < len(batch)
				break
			}
		}
		if len(out.Rows) == size || !full {
			if q.Newer {
				slices.Reverse(out.Rows)
			}
			return out, nil
		}
		last := audit.CursorOf(batch[len(batch)-1])
		q.After = &last
	}
}

// auditCursor is the cursor text for row, in the form listEvents uses.
func auditCursor(row practice.HistoryRow) string {
	return eventCursor{At: domain.UnixMicroUTC(row.At), ID: row.ID}.String()
}

func parseAuditCursor(v string) (*audit.Cursor, error) {
	c, err := parseEventCursor(v)
	if err != nil {
		return nil, err
	}
	return &audit.Cursor{At: c.At, ID: c.ID}, nil
}

func (a *App) parseAuditQuery(ctx context.Context, q url.Values) (audit.PageQuery, error) {
	out := audit.PageQuery{Entity: q.Get("entity_type"), EntityID: domain.ID(q.Get("entity_id")), ActorID: domain.ID(q.Get("actor_id"))}
	if id := string(out.ActorID); id != "" && !validID(id) && !domain.ValidModuleID(id) {
		return out, domain.Invalid("actor_id", "actor_id is a user's UUID or a module id")
	}
	var err error
	if out.From, err = queryTime(q, "from_time"); err != nil {
		return out, err
	}
	if out.To, err = queryTime(q, "to_time"); err != nil {
		return out, err
	}
	if out.Limit, err = a.queryLimit(ctx, q, "api.page_size"); err != nil {
		return out, err
	}
	if v := q.Get("cursor"); v != "" {
		out.After, err = parseAuditCursor(v)
	}
	return out, err
}

// auditJSON serves the shared ledger to an admin, newest first. Each row keeps its
// record's practice read scope: attorney-only values are redacted, exactly as matter
// history does.
func (a *App) auditJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.adminCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	p := c.Principal
	p.Scopes = c.Scopes
	q, err := a.parseAuditQuery(r.Context(), r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := a.AuditPage(r.Context(), p, q)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(page.Rows))
	for _, row := range page.Rows {
		data = append(data, practice.HistoryItem(row))
	}
	var next any
	if page.More {
		next = auditCursor(page.Rows[len(page.Rows)-1])
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": map[string]any{"limit": q.Limit, "next_cursor": next}})
}

// auditPages are the staff pages of the records that have one. A payment and a trust
// entry have none, so the log shows their ids.
var auditPages = map[string]string{
	"matter": "/practice/matters/", "contact": "/practice/contacts/", "invoice": "/billing/invoices/", "file": "/files/",
	"calendar_event": "/calendar/events/", "deadline": "/calendar/deadlines/", "user": "/admin/users/",
}

// auditKinds are the record types the System tab's filter suggests. Any type can be typed.
var auditKinds = []string{"api_token", "calendar_event", "contact", "deadline", "expense", "file", "folder", "invoice", "matter",
	"matter_party", "module", "note", "payment", "restore", "session", "setting", "time_entry", "trust_entry", "user"}

// auditPanel is the System tab's audit log: the filters in r's address, a page of rows,
// and the links to the pages either side. A filter it can't read shows its message in
// place of the rows.
func (a *App) auditPanel(r *http.Request, p domain.Principal) (*dashboard.AuditPanel, error) {
	ctx, q := r.Context(), r.URL.Query()
	v := &dashboard.AuditPanel{Who: q.Get("audit_who"), Kind: strings.TrimSpace(q.Get("audit_type")), Record: strings.TrimSpace(q.Get("audit_record")),
		From: q.Get("audit_from"), To: q.Get("audit_to"), ServiceCalls: q.Get("audit_calls") == "1", Kinds: auditKinds}
	names := map[string]string{}
	if a.Modules != nil {
		var err error
		if names, err = a.Modules.Names(ctx); err != nil {
			return nil, err
		}
	}
	users, err := ListUsers(ctx, a)
	if err != nil {
		return nil, err
	}
	people := map[string]string{}
	for _, u := range users {
		if u.ID == domain.SystemUserID {
			continue
		}
		people[string(u.ID)] = u.Name
		v.People = append(v.People, dashboard.AuditChoice{Value: "user:" + string(u.ID), Label: u.Name})
	}
	for id, name := range names {
		v.Modules = append(v.Modules, dashboard.AuditChoice{Value: "module:" + id, Label: name})
	}
	sort.Slice(v.Modules, func(i, j int) bool { return v.Modules[i].Label < v.Modules[j].Label })

	page, err := a.auditPanelPage(ctx, p, q, v)
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeValidation {
			v.Error = api.Message
			return v, nil
		}
		return nil, err
	}
	for _, row := range page.Rows {
		module, why := audit.SplitReason(row.Source, row.Reason)
		if row.Redacted {
			why = row.Reason
		}
		out := dashboard.AuditRow{At: row.At, Actor: auditActor(people, names, row.ActorID, module), Role: row.Role, Source: row.Source, Entity: row.Entity,
			RecordID: string(row.EntityID), Field: row.Field, Old: row.Old, New: row.New, Reason: why, Redacted: row.Redacted}
		if path, ok := auditPages[row.Entity]; ok && validID(string(row.EntityID)) {
			out.RecordPath = path + string(row.EntityID)
		}
		v.Rows = append(v.Rows, out)
	}
	paths := make([]string, len(v.Rows))
	for i, row := range v.Rows {
		paths[i] = row.RecordPath
	}
	gone, err := a.deletedPages(ctx, paths)
	if err != nil {
		return nil, err
	}
	for i := range v.Rows {
		if gone[v.Rows[i].RecordPath] {
			v.Rows[i].RecordPath = ""
		}
	}
	return v, nil
}

// auditActor names who made a change: a module, a person, a person through a module, or
// the system.
func auditActor(people, modules map[string]string, actor domain.ID, module string) string {
	person := people[string(actor)]
	if module == "" && domain.ValidModuleID(string(actor)) {
		module = string(actor)
	}
	name := modules[module]
	if name == "" {
		name = module
	}
	switch {
	case person != "" && name != "":
		return person + " through " + name
	case person != "":
		return person
	case name != "":
		return name
	}
	return "System"
}

// auditPanelPage reads the page the panel's filters ask for and sets its paging links.
func (a *App) auditPanelPage(ctx context.Context, p domain.Principal, q url.Values, v *dashboard.AuditPanel) (AuditPage, error) {
	query := audit.PageQuery{Entity: v.Kind, EntityID: domain.ID(v.Record)}
	if !v.ServiceCalls && v.Kind != serviceCall {
		query.NotEntity = serviceCall
	}
	if id, ok := strings.CutPrefix(v.Who, "user:"); ok && validID(id) {
		query.ActorID = domain.ID(id)
	} else if id, ok := strings.CutPrefix(v.Who, "module:"); ok && domain.ValidModuleID(id) {
		query.Module = id
	} else if v.Who != "" {
		return AuditPage{}, domain.Invalid("audit_who", "Pick a person or module from the list.")
	}
	loc := a.firmTime(ctx, a.now()).Location()
	from, err := auditDay(v.From)
	if err != nil {
		return AuditPage{}, err
	}
	if !from.IsZero() {
		query.From = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	}
	to, err := auditDay(v.To)
	if err != nil {
		return AuditPage{}, err
	}
	if !to.IsZero() {
		// The "to" day is included, so the page ends where the next day starts.
		query.To = time.Date(to.Year(), to.Month(), to.Day()+1, 0, 0, 0, 0, loc)
	}
	if query.Limit, err = a.intSetting(ctx, "api.page_size"); err != nil {
		return AuditPage{}, err
	}
	after := q.Get("audit_after")
	if newer := q.Get("audit_newer"); newer != "" {
		after, query.Newer = newer, true
	}
	if after != "" {
		if query.After, err = parseAuditCursor(after); err != nil {
			return AuditPage{}, domain.Invalid("cursor", "This link to a page of the log is broken. Click Filter to start from the newest row.")
		}
	}
	page, err := a.AuditPage(ctx, p, query)
	if err != nil {
		return AuditPage{}, err
	}
	if query.Newer && !page.More {
		// Reached the newest row: show the first page, full.
		query.After, query.Newer = nil, false
		if page, err = a.AuditPage(ctx, p, query); err != nil {
			return AuditPage{}, err
		}
	}
	link := func(key, cursor string) string {
		out := url.Values{"tab": {pagelayout.AdminTabSystem}}
		for k, val := range map[string]string{"audit_who": v.Who, "audit_type": v.Kind, "audit_record": v.Record, "audit_from": v.From, "audit_to": v.To, key: cursor} {
			if val != "" {
				out.Set(k, val)
			}
		}
		if v.ServiceCalls {
			out.Set("audit_calls", "1")
		}
		return "/admin?" + out.Encode() + "#audit-log"
	}
	if query.After != nil {
		if len(page.Rows) == 0 {
			v.Newer = link("", "")
		} else {
			v.Newer = link("audit_newer", auditCursor(page.Rows[0]))
		}
	}
	if query.Newer || page.More {
		v.Older = link("audit_after", auditCursor(page.Rows[len(page.Rows)-1]))
	}
	return page, nil
}

// auditDay reads a date filter; a blank one is the zero time.
func auditDay(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	day, err := time.Parse(time.DateOnly, v)
	if err != nil {
		return time.Time{}, domain.Invalid("audit_date", "Enter each date as year-month-day, such as 2026-12-24.")
	}
	return day, nil
}

// queryTime reads an RFC 3339 query parameter; a missing one is the zero time.
func queryTime(q url.Values, name string) (time.Time, error) {
	v := q.Get(name)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, domain.Invalid(name, name+" is an RFC 3339 timestamp")
	}
	return t, nil
}

// queryLimit reads a list's limit: at least 1 and at most api.max_page_size, or the
// setting named def when the request has none.
func (a *App) queryLimit(ctx context.Context, q url.Values, def string) (int, error) {
	v := q.Get("limit")
	if v == "" {
		return a.intSetting(ctx, def)
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= none {
		return 0, domain.Invalid("limit", "limit is a whole number of at least 1")
	}
	cap, err := a.intSetting(ctx, "api.max_page_size")
	if err != nil {
		return 0, err
	}
	if n > cap {
		return 0, domain.Invalid("limit", "limit is above api.max_page_size ("+strconv.Itoa(cap)+")")
	}
	return n, nil
}

// deletedPages reports which of these page addresses belong to a record that is gone: a
// deleted event or deadline, or a file emptied from the trash. No other record with a
// page can be deleted. An address it doesn't know is left out.
func (a *App) deletedPages(ctx context.Context, paths []string) (map[string]bool, error) {
	gone := map[string]bool{}
	for kind, query := range map[string]string{
		"calendar_event": `SELECT id FROM calendar_events WHERE id = ANY($1) AND deleted_at = 0`,
		"deadline":       `SELECT id FROM deadlines WHERE id = ANY($1)`,
		"file":           `SELECT id FROM files WHERE id = ANY($1) AND purged_at = 0`,
	} {
		page := auditPages[kind]
		var ids []string
		for _, path := range paths {
			if id, ok := strings.CutPrefix(path, page); ok && validID(id) {
				ids = append(ids, id)
				gone[path] = true
			}
		}
		if len(ids) == none {
			continue
		}
		rows, err := audit.Conn(ctx, a.Pool).QueryContext(ctx, query, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			delete(gone, page+id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return gone, nil
}
