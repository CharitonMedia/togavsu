package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// Carry-over: the work staff saved after a restored backup. The supervisor collects it
// while a restore runs (docs/platform/interfaces.md, "Carry-over") and keeps it until the
// admin deletes the list. These routes front its /v1/carryovers routes with the admin
// check, the backups:admin scope and the audit log, as the restore routes do, and add a
// matter name and a plain label to each item for display.
//
// Carry-over is admin-only: a restore puts back every matter, and the admin who runs it
// sees and brings back the work on every matter.

func (b *backups) mountCarryovers(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/carryovers", b.listCarryovers)
	m.HandleFunc("GET /api/v1/carryovers/{carryover_id}", b.getCarryover)
	m.HandleFunc("DELETE /api/v1/carryovers/{carryover_id}", b.deleteCarryover)
	m.HandleFunc("POST /api/v1/carryovers/{carryover_id}/bring-back", b.bringBackCarryover)
	m.HandleFunc("GET /api/v1/carryovers/{carryover_id}/jobs/{job_id}", b.getCarryoverJob)
	m.HandleFunc("POST /api/v1/carryovers/{carryover_id}/leave-out", b.leaveOutCarryover)
}

var (
	carryID    = regexp.MustCompile(`^carry-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)
	carryJobID = regexp.MustCompile(`^job-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)
	carryKey   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// supCarryCounts .. supCarryDetail are the supervisor's CarryCounts, CarryJob, CarryMark,
// CarryItemView, CarrySummary and CarryDetail. The core answers in the same shape.
type supCarryCounts struct {
	Pending  int `json:"pending"`
	Applied  int `json:"applied"`
	Waiting  int `json:"waiting"`
	Conflict int `json:"conflict"`
	LeftOut  int `json:"left_out"`
	Refused  int `json:"refused"`
}

type supCarryJob struct {
	ID       string     `json:"id"`
	SetID    string     `json:"carryover_id"`
	Status   string     `json:"status"`
	Items    []string   `json:"items"`
	Force    bool       `json:"force,omitempty"`
	By       string     `json:"by,omitempty"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	Applied  int        `json:"applied"`
	Error    string     `json:"error,omitempty"`
	Stopped  []string   `json:"stopped,omitempty"`
	Restart  bool       `json:"restart,omitempty"`
}

// clean drops the zero finish time a running job carries and gives items a list.
func (j *supCarryJob) clean() {
	if j == nil {
		return
	}
	if j.Finished != nil && j.Finished.IsZero() {
		j.Finished = nil
	}
	if j.Items == nil {
		j.Items = []string{}
	}
}

type supCarryMark struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
	By    string    `json:"by,omitempty"`
	Job   string    `json:"job,omitempty"`
}

type supCarryItem struct {
	Key          string `json:"key"`
	Table        string `json:"table"`
	Kind         string `json:"kind,omitempty"`
	RecordID     string `json:"record_id"`
	MatterID     string `json:"matter_id,omitempty"`
	MatterName   string `json:"matter_name,omitempty"`
	MatterNumber string `json:"matter_number,omitempty"`
	// MatterFrom is a second matter the record touches: the matter a moved record had
	// before the change, or the other matter a link joins.
	MatterFrom string `json:"matter_from,omitempty"`
	// Needs are the keys of other new work the record comes back with.
	Needs        []string      `json:"needs,omitempty"`
	Label        string        `json:"label"`
	Op           string        `json:"op"`
	Fields       []string      `json:"fields,omitempty"`
	Status       string        `json:"status"`
	Reason       string        `json:"reason,omitempty"`
	HistoryCount int           `json:"history_count"`
	Mark         *supCarryMark `json:"mark,omitempty"`
}

type supCarry struct {
	ID        string         `json:"id"`
	RestoreID string         `json:"restore_id"`
	BackupID  string         `json:"backup_id"`
	SafetyID  string         `json:"safety_backup_id"`
	Source    string         `json:"source,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	Counts    supCarryCounts `json:"counts"`
	History   int            `json:"history"`
	Job       *supCarryJob   `json:"job,omitempty"`
	// HistoryReady comes from the supervisor: the history and mirror rows that Bring back
	// all writes now. A list can hold such rows and no item ready (a download of a file
	// that didn't change leaves only an audit row and an event), so the page offers Bring
	// back all when this or the pending count is above zero.
	HistoryReady int `json:"history_ready,omitempty"`
	// Unreadable is set by the core's list for a set whose detail couldn't be read;
	// Problem says why in one sentence. Such a set shows no counts or job.
	Unreadable bool   `json:"unreadable,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

// carryUnreadableMsg is the line for a list the supervisor can't open with the backup
// passphrase it reads now (409 carryover_unreadable): the Backup passphrase setting
// changed while the supervisor wasn't running to seal the list again.
const carryUnreadableMsg = "Togavsu can't open this list with the current Backup passphrase setting; it opens again if that setting goes back to the passphrase in use when the list was saved."

// carryOpenFailedMsg is the line for a list whose detail failed another way.
const carryOpenFailedMsg = "Togavsu couldn't open this list just now; try again in a moment, and if it keeps failing check the supervisor's log on the server."

// carryUnopened is the list entry for a set whose detail couldn't be read, or false
// when err should fail the whole list (the supervisor didn't answer at all) or the set
// went away after the list was read.
func carryUnopened(c supCarry, err error) (supCarry, bool, bool) {
	var se *supError
	if !errors.As(err, &se) {
		return supCarry{}, false, false
	}
	if se.Status == http.StatusNotFound {
		return supCarry{}, true, false
	}
	out := supCarry{ID: c.ID, RestoreID: c.RestoreID, BackupID: c.BackupID, SafetyID: c.SafetyID, Source: c.Source,
		CreatedAt: c.CreatedAt, Unreadable: true, Problem: carryOpenFailedMsg}
	if se.Code == "carryover_unreadable" {
		out.Problem = carryUnreadableMsg
	}
	return out, true, true
}

type supCarryDetail struct {
	supCarry
	Items []supCarryItem `json:"items"`
}

// carrySet checks the {carryover_id} path value; anything else is not found.
func carrySet(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("carryover_id")
	if !carryID.MatchString(id) {
		writeErr(w, domain.NotFound("carry-over list"))
		return "", false
	}
	return id, true
}

// carryFail answers a supervisor error. A 422 carryover_not_ready keeps its code and
// the keys it names, so the caller can see which items aren't ready; every other error
// goes the way every backup route answers it.
func carryFail(w http.ResponseWriter, err error) {
	var se *supError
	if errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity && se.Code == "carryover_not_ready" {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		items := se.Items
		if items == nil {
			items = []string{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": se.Code, "message": se.Message, "status": http.StatusUnprocessableEntity, "items": items})
		return
	}
	fail(w, err)
}

func (b *backups) listCarryovers(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	var got struct {
		Carryovers []supCarry `json:"carryovers"`
	}
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers", "", nil, &got); err != nil {
		// A supervisor from before carry-over has no such route; it holds no lists.
		var se *supError
		if !errors.As(err, &se) || se.Status != http.StatusNotFound {
			fail(w, err)
			return
		}
	}
	data := make([]supCarry, 0, len(got.Carryovers))
	for _, c := range got.Carryovers {
		// Each list's detail gives the exact counts, the latest job and history_ready.
		// One set that can't be read doesn't keep the others from the list.
		var d supCarryDetail
		if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+c.ID, "", nil, &d); err != nil {
			entry, ok, show := carryUnopened(c, err)
			if !ok {
				fail(w, err)
				return
			}
			if show {
				data = append(data, entry)
			}
			continue
		}
		data = append(data, b.shownCarry(r.Context(), d).supCarry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (b *backups) getCarryover(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	id, ok := carrySet(w, r)
	if !ok {
		return
	}
	var d supCarryDetail
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+id, "", nil, &d); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b.shownCarry(r.Context(), d))
}

func (b *backups) getCarryoverJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	id, ok := carrySet(w, r)
	if !ok {
		return
	}
	job := r.PathValue("job_id")
	if !carryJobID.MatchString(job) {
		writeErr(w, domain.NotFound("bring-back job"))
		return
	}
	var got supCarryJob
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+id+"/jobs/"+job, "", nil, &got); err != nil {
		fail(w, err)
		return
	}
	got.clean()
	writeJSON(w, http.StatusOK, got)
}

// carryKeys checks the keys a request names and returns why they won't do, or "".
func carryKeys(items []string, all bool, what string) string {
	if len(items) == 0 && !all {
		return "name the items to " + what + ", or set all"
	}
	// The API contract caps a request at this many keys (CarryoverBringBack and
	// CarryoverLeaveOut, maxItems).
	const maxItems = 10000
	if len(items) > maxItems {
		return fmt.Sprintf("name at most %d items in one request", maxItems)
	}
	for _, k := range items {
		if !carryKey.MatchString(k) {
			return "each item is a key from the carry-over list"
		}
	}
	return ""
}

// carryAudit is the audit value for a request: the keys it names, or all.
func carryAudit(items []string, all bool) string {
	if all {
		return "all"
	}
	const shown = 50
	if len(items) <= shown {
		return strings.Join(items, " ")
	}
	return strings.Join(items[:shown], " ") + fmt.Sprintf(" and %d more", len(items)-shown)
}

// Inspect the database first so normal startup and older Supervisors do not
// require the new route. A matching name alone cannot hold startup.
func waitForCarryover(ctx context.Context, pool *sql.DB, cfg Config) error {
	ctx, cancel := context.WithTimeout(ctx, domain.CarryoverStartupLimit)
	defer cancel()
	target := cfg.SupervisorURL
	if target == "" {
		target = SupervisorURL
	}
	b := backups{url: strings.TrimRight(target, "/"), secret: cfg.SupervisorSecret, client: http.DefaultClient}
	// A transaction already prepared by an older supervisor cannot mark
	// its owners for rebuild. Remember only confirmed bring-back writers.
	prepared := []string{}
	err := modules.WaitCarryOver(ctx, pool, log.Printf, func(ctx context.Context) (bool, error) {
		ids, err := audit.QueryRows(ctx, pool, func(row audit.RowScanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT transaction::text FROM pg_catalog.pg_prepared_xacts
			WHERE database=current_database() AND owner=current_user AND starts_with(gid,$1)
			AND transaction::text <> ALL($2)`, modules.CarryPrefix, prepared)
		if err != nil {
			return false, err
		}
		var state struct {
			Active bool `json:"active"`
		}
		err = b.call(ctx, http.MethodGet, "/v1/carryover-write-status", "", nil, &state)
		if state.Active {
			prepared = append(prepared, ids...)
		}
		return state.Active, err
	})
	if err != nil || len(prepared) == 0 {
		return err
	}
	// Restoring an effective date alone leaves the ledger row's xmin unchanged.
	// Match either committed row and preserve every other owner's cutoff.
	_, err = pool.ExecContext(ctx, `UPDATE trust_balance_cache c SET balance_day=''
		FROM trust_ledger l LEFT JOIN trust_ledger_details d ON d.ledger_id=l.id
		WHERE (l.xmin::text = ANY($1) OR d.xmin::text = ANY($1))
		AND (c.trust_account_id,c.client_id,c.matter_id)=(l.trust_account_id,l.client_id,l.matter_id)`, prepared)
	return err
}

func (b *backups) bringBackCarryover(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id, ok := carrySet(w, r)
	if !ok {
		return
	}
	var in struct {
		Items []string `json:"items"`
		All   bool     `json:"all"`
		Force bool     `json:"force"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if msg := carryKeys(in.Items, in.All, "bring back"); msg != "" {
		problem(w, http.StatusUnprocessableEntity, "validation_failed", msg)
		return
	}
	value := carryAudit(in.Items, in.All)
	if in.Force {
		value += " (anyway)"
	}
	var job supCarryJob
	body := jsonBody(map[string]any{"items": in.Items, "all": in.All, "force": in.Force, "by": string(p.UserID)})
	key := r.Header.Get("Idempotency-Key")
	if len(key) > domain.IdempotencyKeyMaxChars {
		writeErr(w, domain.Invalid("Idempotency-Key", "the key is too long"))
		return
	}
	hdr := http.Header{}
	if key != "" {
		hdr.Set("Idempotency-Key", key)
	}
	// The job stops Togavsu and writes the records back, so the request is audited first.
	if err := b.audited(r.Context(), p, "bring back carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodPost, "/v1/carryovers/"+id+"/bring-back", "application/json", body, &job, hdr)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, "bring_back", job.ID+": "+value)
	}); err != nil {
		carryFail(w, err)
		return
	}
	job.clean()
	writeJSON(w, http.StatusAccepted, job)
}

func (b *backups) leaveOutCarryover(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id, ok := carrySet(w, r)
	if !ok {
		return
	}
	var in struct {
		Items []string `json:"items"`
		All   bool     `json:"all"`
		Undo  bool     `json:"undo"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if msg := carryKeys(in.Items, in.All, "leave out"); msg != "" {
		problem(w, http.StatusUnprocessableEntity, "validation_failed", msg)
		return
	}
	field, what := "left_out", "leave out"
	if in.Undo {
		field, what = "kept", "undo leave out"
	}
	var d supCarryDetail
	body := jsonBody(map[string]any{"items": in.Items, "all": in.All, "undo": in.Undo, "by": string(p.UserID)})
	if err := b.audited(r.Context(), p, what+" carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodPost, "/v1/carryovers/"+id+"/leave-out", "application/json", body, &d)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, field, carryAudit(in.Items, in.All))
	}); err != nil {
		carryFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b.shownCarry(r.Context(), d))
}

func (b *backups) deleteCarryover(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id, ok := carrySet(w, r)
	if !ok {
		return
	}
	if err := b.audited(r.Context(), p, "delete carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodDelete, "/v1/carryovers/"+id, "", nil, nil)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, "deleted", "true")
	}); err != nil {
		carryFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// shownCarry is the list as the admin sees it: each item gets the plain label for its
// kind of record and the name and number of its matter. A matter that
// isn't in the database now, such as one added after the backup, gets no name.
func (b *backups) shownCarry(ctx context.Context, d supCarryDetail) supCarryDetail {
	d.Job.clean()
	if d.Items == nil {
		d.Items = []supCarryItem{}
	}
	names := b.matterNames(ctx, d.Items)
	for i := range d.Items {
		it := &d.Items[i]
		it.Label = CarryLabel(it.Table, it.Kind)
		if m, ok := names[domain.ID(it.MatterID)]; ok {
			it.MatterName, it.MatterNumber = m.Name, m.Number
		}
	}
	return d
}

// matterNames reads the matters the items name from the store: carry-over is
// admin-only and shows the admin every matter's work. A matter the store
// doesn't hold is left off; the list still shows.
func (b *backups) matterNames(ctx context.Context, items []supCarryItem) map[domain.ID]domain.Matter {
	out := map[domain.ID]domain.Matter{}
	if b.app == nil || b.app.Store == nil {
		return out
	}
	read := map[domain.ID]bool{}
	for _, it := range items {
		id := domain.ID(it.MatterID)
		if it.MatterID == "" || read[id] {
			continue
		}
		read[id] = true
		if m, err := b.app.Store.Matter(ctx, id); err == nil {
			out[id] = m
		}
	}
	return out
}

// carryKinds names the document kinds of the core's JSON record tables, by table.
var carryKinds = map[string]map[string]string{
	"practice_records": {
		"contact": "contact", "address": "contact address", "email": "contact email", "phone": "contact phone",
		"tag": "contact tag", "matter": "matter", "party": "matter party",
		"area": "practice area", "county": "county", "referral": "referral source", "note": "note",
		"note_tag": "note tag", "conflict": "conflict record", "review": "conflict review", "invoice": "invoice",
		"trust": "trust entry", "time": "time entry", "user": "user", "field": "custom field", "marker": "marker",
		"matter_marker": "matter marker", "party_role": "party role", "value": "custom field value",
		"audit": "history row", "event": "timeline event", "close": "matter closing", "run": "conflict check",
		"checked": "conflict check mark", "idem": "saved request",
	},
	"billing_records": {
		"time_entry": "time entry", "expense": "expense", "invoice": "invoice", "payment": "payment",
		"payment_refund": "refund", "operating_payment": "operating payment", "fee_agreement": "fee agreement",
		"fee_item": "fee item", "activity_type": "activity type", "expense_type": "expense type",
		"event": "billing event", "timer": "timer", "idempotency": "saved request", "starter_types": "starter list",
		"processor_initialization": "payment processor setup",
	},
}

// carryTables names the core's other tables.
var carryTables = map[string]string{
	"trust_reconciliation_signoffs": "trust sign-off", "trust_reconciliations": "trust reconciliation",
	"trust_ledger": "trust entry", "trust_ledger_details": "trust entry detail", "trust_accounts": "trust account",
	"trust_flags": "trust flag", "trust_matches": "trust match", "trust_replenishment_requests": "trust replenishment request",
	"trust_flat_fee_applications": "flat fee application", "trust_evergreen": "evergreen retainer",
	"time_entries": "time entry", "timers": "timer", "expenses": "expense", "invoices": "invoice",
	"invoice_lines": "invoice line", "payments": "payment", "payment_refunds": "refund", "payment_plans": "payment plan",
	"payment_plan_occurrences": "payment plan installment", "fee_agreements": "fee agreement",
	"contacts": "contact", "contact_addresses": "contact address", "contact_emails": "contact email",
	"contact_phones": "contact phone", "contact_tags": "contact tag", "matters": "matter",
	"matter_parties": "matter party", "notes": "note", "note_tags": "note tag",
	"calendar_events": "calendar event", "calendar_event_attendees": "calendar attendee", "deadlines": "deadline",
	"files": "file", "file_versions": "file version", "file_renditions": "file copy", "file_links": "file link",
	"folders": "folder", "events": "timeline event", "audit_log": "history row", "users": "user",
	"user_profiles": "user profile", "settings": "setting", "conflict_records": "conflict record",
	"conflict_reviews": "conflict review", "practice_areas": "practice area", "counties": "county",
	"referral_sources": "referral source", "bank_statement_imports": "bank statement import",
	"bank_statement_lines": "bank statement line", "doc_tender_results": "Doc Tender result",
	"doc_tender_exceptions": "Doc Tender exception", "court_profiles": "court profile", "doc_categories": "document category",
	"document_types": "document type",
	"notifications":  "notification", "home_layouts": "home layout", "role_layouts": "role layout",
}

// CarryLabel is a plain noun for a carried record: its document kind in the core's JSON
// tables, the core table's record otherwise, and for any other table (a module's) a
// record in that table, in words.
func CarryLabel(table, kind string) string {
	schema, name, found := strings.Cut(table, ".")
	if !found {
		schema, name = "", table
	}
	core := schema == "" || schema == "core" || schema == "public"
	if core {
		if kinds, ok := carryKinds[name]; ok {
			if label := kinds[kind]; label != "" {
				return label
			}
			if kind != "" {
				return strings.ReplaceAll(kind, "_", " ") + " record"
			}
		}
		if label := carryTables[name]; label != "" {
			return label
		}
	}
	return "record in " + strings.ReplaceAll(name, "_", " ")
}
