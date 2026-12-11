package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Carry-over: the work staff saved after a restored backup. The supervisor collects it
// while a restore runs (docs/platform/interfaces.md, "Carry-over") and keeps it until the
// admin deletes the list. These routes front its /v1/carryovers routes with the admin
// check, the backups:admin scope and the audit log, as the restore routes do, and add a
// matter name and a plain label to each item for display.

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
	// WallUser comes from the supervisor on a matter wall row. carryWalled reads it;
	// shownCarry clears it, so it never leaves the core.
	WallUser string `json:"wall_user,omitempty"`
	// MatterFrom is the matter a moved record had before the change; both walls apply.
	MatterFrom string `json:"matter_from,omitempty"`
	// Matters comes from the supervisor: every matter the saved and the restored rows
	// name or reach through their parents, matter_id and matter_from among them.
	// carryWalled applies each one's wall; shownCarry clears it, so it never leaves the
	// core. A supervisor that sends none leaves matter_id and matter_from to stand for it.
	Matters []string `json:"matters,omitempty"`
	// MatterNow is the matter the live record names now, when staff moved it after the
	// restore; its wall applies too.
	MatterNow string `json:"matter_now,omitempty"`
	// MattersNow comes from the supervisor: every matter the live record belongs to now
	// beyond MatterID, sorted, MatterNow among them (a link whose two files moved to two
	// other matters is on both). carryWalled applies each one's wall and carryAllowed
	// sends them back in expect; shownCarry clears it, so it never leaves the core.
	MattersNow []string `json:"matters_now,omitempty"`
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
	// WalledWork is set by shownCarry when it left out items walled from the caller.
	WalledWork bool `json:"walled_work,omitempty"`
	// HistoryReady is set by shownCarry: the history and mirror rows not walled from the
	// caller that Bring back all writes now. A list can hold such rows and no item ready
	// (a download of a file that didn't change leaves only an audit row and an event), so
	// the page offers Bring back all when this or the pending count is above zero.
	HistoryReady int `json:"history_ready,omitempty"`
	// Unreadable is set by the core's list for a set whose detail couldn't be read;
	// Problem says why in one sentence. Such a set shows no counts or job, because
	// the walls can't be applied without its items.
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
	// WallVersions comes from the supervisor: the version of each named matter's wall.
	// carryAllowed sends it back with a bring-back, so the supervisor refuses work on a
	// matter whose wall changed after the walls here were checked. shownCarry clears
	// it, so it never leaves the core.
	WallVersions map[string]string `json:"wall_versions,omitempty"`
	// SavedWalls comes from the supervisor: the walls the safety backup had, by matter,
	// for the named matters walled then; a named matter not listed had no wall. Nil for
	// a list saved before the supervisor kept them. carryWalled reads it; shownCarry
	// clears it, so it never leaves the core.
	SavedWalls map[string]supSavedWall `json:"saved_walls,omitempty"`
	// HistoryRows comes from the supervisor: the history and mirror rows the list leaves
	// out, with the matters each is on. A bring-back can write one whose record isn't
	// listed, so carryWalled checks their walls too; shownCarry clears it, so it never
	// leaves the core.
	HistoryRows []supCarryHistory `json:"history_rows,omitempty"`
}

// supCarryHistory is the supervisor's CarryHistoryView: a history or mirror row, the
// matters it is on (those it names and those of the record it goes with), its status
// and its mark.
type supCarryHistory struct {
	Key     string        `json:"key"`
	Table   string        `json:"table"`
	Mirror  bool          `json:"mirror,omitempty"`
	Matters []string      `json:"matters,omitempty"`
	Status  string        `json:"status"`
	Mark    *supCarryMark `json:"mark,omitempty"`
	// Ready is set by the supervisor on a row that Bring back all writes now, with
	// nothing skipped. shownCarry counts the ready rows it doesn't wall as
	// history_ready.
	Ready bool `json:"ready,omitempty"`
}

// supSavedWall is the supervisor's CarrySavedWall: the users a saved wall lets in.
type supSavedWall struct {
	Users []string `json:"users"`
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
	p, ok := b.admin(w, r)
	if !ok {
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
		// The counts and the latest job come from the list as p may see it, so work on
		// matters walled from p doesn't show in them.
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
		data = append(data, b.shownCarry(r.Context(), p, d).supCarry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (b *backups) getCarryover(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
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
	writeJSON(w, http.StatusOK, b.shownCarry(r.Context(), p, d))
}

func (b *backups) getCarryoverJob(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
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
	var d supCarryDetail
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+id, "", nil, &d); err != nil {
		fail(w, err)
		return
	}
	got.clean()
	writeJSON(w, http.StatusOK, carryJobShown(got, d, b.carryWalled(r.Context(), p, d)))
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
	skip, shown, expect, ok := b.carryAllowed(w, r, p, id, in.Items, in.All, "bring back")
	if !ok {
		return
	}
	value := carryAudit(in.Items, in.All)
	if in.Force {
		value += " (anyway)"
	}
	var job supCarryJob
	// expect holds the matter each record names now, and expect_walls the version of
	// each matter's wall, as the walls were checked against; the supervisor refuses a
	// record that moved since, or one on a matter whose wall changed since.
	body := jsonBody(map[string]any{"items": in.Items, "skip": skip, "all": in.All, "force": in.Force, "by": string(p.UserID),
		"expect": expect.matters, "expect_walls": expect.walls})
	// The job stops Togavsu and writes the records back, so the request is audited first.
	if err := b.audited(r.Context(), p, "bring back carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodPost, "/v1/carryovers/"+id+"/bring-back", "application/json", body, &job)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, "bring_back", job.ID+": "+value)
	}); err != nil {
		carryFail(w, err)
		return
	}
	job.clean()
	writeJSON(w, http.StatusAccepted, shown(job))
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
	skip, _, expect, ok := b.carryAllowed(w, r, p, id, in.Items, in.All, "leave out")
	if !ok {
		return
	}
	field, what := "left_out", "leave out"
	if in.Undo {
		field, what = "kept", "undo leave out"
	}
	var d supCarryDetail
	body := jsonBody(carryLeaveOutRequest(in.Items, skip, in.All, in.Undo, string(p.UserID), expect))
	if err := b.audited(r.Context(), p, what+" carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodPost, "/v1/carryovers/"+id+"/leave-out", "application/json", body, &d)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, field, carryAudit(in.Items, in.All))
	}); err != nil {
		carryFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b.shownCarry(r.Context(), p, d))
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
	var d supCarryDetail
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+id, "", nil, &d); err != nil {
		fail(w, err)
		return
	}
	if carryWalledOpen(d, b.carryWalled(r.Context(), p, d)) {
		// The keys of work p may not see stay out of the answer.
		carryWalledProblem(w, "Some of this work is on matters walled from you. An admin on those walls brings it back or leaves it out before the list can be deleted.", []string{})
		return
	}
	body := jsonBody(carryDeleteRequest(d))
	if err := b.audited(r.Context(), p, "delete carry-over "+id, func() error {
		return b.callAll(r.Context(), http.MethodDelete, "/v1/carryovers/"+id, "application/json", body, nil)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "carryover", id, "deleted", "true")
	}); err != nil {
		var se *supError
		if errors.As(err, &se) && se.Code == "carryover_not_ready" {
			// The keys of work p may not see stay out of the answer.
			se.Items = nil
		}
		carryFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// carryWalledOpen reports whether d still holds work walled from the caller that isn't
// brought back or left out: an item, or a history or mirror row checked by the matters
// it is on. A list of history rows alone, such as the audit row and event of a download
// on a walled matter, shows the caller nothing, so its rows are checked too. Such work
// keeps the list from being deleted by an admin outside the wall.
func carryWalledOpen(d supCarryDetail, walled map[string]bool) bool {
	done := func(status string) bool { return status == "applied" || status == "left_out" }
	for _, it := range d.Items {
		if walled[it.Key] && !done(it.Status) {
			return true
		}
	}
	for _, h := range d.HistoryRows {
		if walled[h.Key] && !done(h.Status) {
			return true
		}
	}
	return false
}

// shownCarry is the list as p may see it. Items on matters walled from p (by the wall
// now or by the wall the saved work had, see carryWalled) are left out, with the counts,
// the history count and the latest job worked out without them and without the walled
// history and mirror rows. Each item left gets the
// plain label for its kind of record and the name of its matter when p can see that
// matter now; a matter added after the backup gets no name.
func (b *backups) shownCarry(ctx context.Context, p domain.Principal, d supCarryDetail) supCarryDetail {
	walled := b.carryWalled(ctx, p, d)
	if d.Job != nil {
		j := carryJobShown(*d.Job, d, walled)
		d.Job = &j
	}
	d.Counts = supCarryCounts{}
	// The history count leaves out the history rows walled from p: by history_rows when
	// the supervisor sends them (a row is walled with its record, and by any matter it
	// names), else by the history_count of each walled item. Mirror rows aren't counted.
	byRows := len(d.HistoryRows) > 0
	d.HistoryReady = 0
	for _, h := range d.HistoryRows {
		if walled[h.Key] {
			d.WalledWork = true
			if !h.Mirror {
				d.History--
			}
			continue
		}
		// A row Bring back all writes now. With no item ready, these are what the
		// page offers it for.
		if h.Ready {
			d.HistoryReady++
		}
	}
	kept := make([]supCarryItem, 0, len(d.Items))
	for _, it := range d.Items {
		if walled[it.Key] {
			if !byRows {
				d.History -= it.HistoryCount
			}
			d.WalledWork = true
			continue
		}
		switch it.Status {
		case "pending":
			d.Counts.Pending++
		case "applied":
			d.Counts.Applied++
		case "waiting":
			d.Counts.Waiting++
		case "conflict":
			d.Counts.Conflict++
		case "left_out":
			d.Counts.LeftOut++
		case "refused":
			d.Counts.Refused++
		}
		kept = append(kept, it)
	}
	if d.History < 0 {
		d.History = 0
	}
	d.Items = kept
	d.WallVersions = nil
	d.SavedWalls = nil
	d.HistoryRows = nil
	names := b.matterNames(ctx, p, d.Items)
	for i := range d.Items {
		it := &d.Items[i]
		it.WallUser = ""
		it.MattersNow = nil
		it.Matters = nil
		it.Label = CarryLabel(it.Table, it.Kind)
		if m, ok := names[domain.ID(it.MatterID)]; ok {
			it.MatterName, it.MatterNumber = m.Name, m.Number
		}
	}
	return d
}

// carryExpect is what carryAllowed checked the walls against: by key, every matter each
// item showed it belongs to now (carryNowsOf, joined by commas), and by matter, the wall
// version the detail named. A bring-back sends both, and the supervisor refuses work on
// a record or wall that changed since.
type carryExpect struct {
	matters map[string]string
	walls   map[string]string
}

// carryExpectOf is what the walls are checked against on d: by key, every matter each
// item belongs to now, and d's wall versions.
func carryExpectOf(d supCarryDetail) carryExpect {
	expect := carryExpect{matters: make(map[string]string, len(d.Items)), walls: d.WallVersions}
	for _, it := range d.Items {
		if nows := carryNowsOf(it); len(nows) > 0 {
			expect.matters[it.Key] = strings.Join(nows, ",")
		}
	}
	return expect
}

// guard is expect and expect_walls for a leave-out or a delete. The supervisor refuses
// either one without both, so neither is ever nil: a detail with no wall versions (no
// item is on a matter) sends an empty object.
func (e carryExpect) guard() (map[string]string, map[string]string) {
	matters, walls := e.matters, e.walls
	if matters == nil {
		matters = map[string]string{}
	}
	if walls == nil {
		walls = map[string]string{}
	}
	return matters, walls
}

// carryLeaveOutRequest is the supervisor's leave-out body. expect and expect_walls are
// what the walls were checked against, as with a bring-back; the supervisor refuses the
// leave-out when a picked record moved or a wall changed since.
func carryLeaveOutRequest(items, skip []string, all, undo bool, by string, expect carryExpect) map[string]any {
	matters, walls := expect.guard()
	return map[string]any{"items": items, "skip": skip, "all": all, "undo": undo, "by": by,
		"expect": matters, "expect_walls": walls}
}

// carryDeleteRequest is the supervisor's delete body for the list d, which the walls
// were checked on. expect and expect_walls are built from d as for a bring-back; the
// supervisor checks them for every item and history or mirror row not brought back, and
// refuses the delete when a record moved or a wall changed since.
func carryDeleteRequest(d supCarryDetail) map[string]any {
	matters, walls := carryExpectOf(d).guard()
	return map[string]any{"expect": matters, "expect_walls": walls}
}

// carryNowsOf is every matter an item's live record belongs to now, sorted with no
// repeats: matters_now, or matter_now alone from a supervisor that sends no list.
func carryNowsOf(it supCarryItem) []string {
	var out []string
	for _, m := range append([]string{it.MatterNow}, it.MattersNow...) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}

// carryAllowed applies matter walls to a bring-back or leave-out request before it goes
// to the supervisor. A named item on a matter walled from p is refused with every such
// key listed; all leaves those items alone, returned as the skip list. It also returns
// how to show the job the request starts to p, and what the walls were checked
// against. It writes the answer and returns false when the request stops here.
func (b *backups) carryAllowed(w http.ResponseWriter, r *http.Request, p domain.Principal, id string, items []string, all bool, what string) ([]string, func(supCarryJob) supCarryJob, carryExpect, bool) {
	var d supCarryDetail
	if err := b.callAll(r.Context(), http.MethodGet, "/v1/carryovers/"+id, "", nil, &d); err != nil {
		fail(w, err)
		return nil, nil, carryExpect{}, false
	}
	walled := b.carryWalled(r.Context(), p, d)
	shown := func(j supCarryJob) supCarryJob { return carryJobShown(j, d, walled) }
	// A supervisor that names no wall versions gets none back; it then checks the walls
	// against the versions it reads when the items are chosen.
	expect := carryExpectOf(d)
	if len(walled) == 0 {
		return nil, shown, expect, true
	}
	if !all {
		var refused []string
		for _, k := range items {
			if walled[k] {
				refused = append(refused, k)
			}
		}
		if len(refused) > 0 {
			carryWalledProblem(w, "Some of these items are on matters walled from you. Only an admin on those walls can "+what+" that work.", refused)
			return nil, nil, carryExpect{}, false
		}
	}
	// skip names every walled item and history or mirror row, for all and for named
	// items alike: the history and mirror rows that come with a named record are
	// checked by the matters they are on, and none on a skipped item's record comes.
	skip := make([]string, 0, len(walled))
	for _, it := range d.Items {
		if walled[it.Key] {
			skip = append(skip, it.Key)
		}
	}
	for _, h := range d.HistoryRows {
		if walled[h.Key] {
			skip = append(skip, h.Key)
		}
	}
	return skip, shown, expect, true
}

// carryJobShown is a job as p may see it: the keys of items and history or mirror rows
// walled from p are left out, and so are they from the count of records written.
func carryJobShown(j supCarryJob, d supCarryDetail, walled map[string]bool) supCarryJob {
	j.clean()
	if len(walled) == 0 {
		return j
	}
	type state struct {
		status string
		mark   *supCarryMark
	}
	status := map[string]state{}
	for _, it := range d.Items {
		status[it.Key] = state{it.Status, it.Mark}
	}
	for _, h := range d.HistoryRows {
		status[h.Key] = state{h.Status, h.Mark}
	}
	keep := make([]string, 0, len(j.Items))
	for _, k := range j.Items {
		if !walled[k] {
			keep = append(keep, k)
			continue
		}
		if it := status[k]; it.status == "applied" && it.mark != nil && it.mark.Job == j.ID && j.Applied > 0 {
			j.Applied--
		}
	}
	j.Items = keep
	return j
}

func carryWalledProblem(w http.ResponseWriter, msg string, items []string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": "forbidden", "message": msg, "status": http.StatusForbidden, "items": items})
}

// carryWalled returns the keys of d's items on matters walled from p: p has to be let in
// both by the matter's wall now and by the wall the saved work had. The wall the saved
// work had is the safety backup's, which the supervisor kept when it listed the work
// (saved_walls), so a wall staff removed or widened after the restore never lets in
// someone the saved wall kept out, even when that wall was the same in both backups and
// left no row in the list. A list saved before the supervisor kept those walls falls back
// to working the saved wall out: the rows now, less the wall rows the saved work deleted,
// plus those it added. The wall rows of a matter are on that matter, so only someone
// both walls let in can bring a wall row back. An item that also names a second matter
// (matter_from: the matter before a move, or the other side of a link), any other matter
// its saved or restored rows reach (matters), or matters the
// live record belongs to now (matter_now, and every one in matters_now, as when both
// files of a link moved to two other matters) is walled when any of them is. A history
// or mirror row (history_rows) is walled when any matter it is on is, the matters of
// its record included, so a row whose record isn't listed is checked too. Items with no matter
// are never walled. Work on a walled matter that no admin is on waits in the list;
// nothing here removes it.
func (b *backups) carryWalled(ctx context.Context, p domain.Principal, d supCarryDetail) map[string]bool {
	type wall struct {
		walled, in, off bool
	}
	walls := map[string]*wall{}
	at := func(m string) *wall {
		if walls[m] == nil {
			walls[m] = &wall{}
		}
		return walls[m]
	}
	for _, it := range d.Items {
		for _, m := range slices.Concat([]string{it.MatterFrom}, it.Matters, carryNowsOf(it)) {
			if m != "" {
				at(m)
			}
		}
		if it.MatterID == "" {
			continue
		}
		wl := at(it.MatterID)
		if it.Kind != "wall" || !strings.HasSuffix(it.Table, "practice_records") {
			continue
		}
		mine := it.WallUser != "" && it.WallUser == string(p.UserID)
		if it.Op == "deleted" {
			wl.off = wl.off || mine
			continue
		}
		wl.walled = true
		wl.in = wl.in || mine
	}
	for _, h := range d.HistoryRows {
		for _, m := range h.Matters {
			if m != "" {
				at(m)
			}
		}
	}
	out := map[string]bool{}
	hidden := map[string]bool{}
	for m, wl := range walls {
		now, allows := false, false
		if b.app.Practice != nil {
			now, allows = b.app.Practice.WallOn(ctx, p, domain.ID(m))
		}
		inNow := !now || allows
		var inSaved bool
		if d.SavedWalls != nil {
			// The safety backup's wall: a matter it doesn't list had no wall.
			saved, walled := d.SavedWalls[m]
			inSaved = !walled || slices.Contains(saved.Users, string(p.UserID))
		} else {
			if !now && !wl.walled {
				continue
			}
			// A list from before saved_walls: the rows now, less any the saved work
			// took away, plus any it added.
			inSaved = (allows && !wl.off) || wl.in
		}
		if !inNow || !inSaved {
			hidden[m] = true
		}
	}
	for _, it := range d.Items {
		isHidden := func(m string) bool { return hidden[m] }
		if hidden[it.MatterID] || hidden[it.MatterFrom] || slices.ContainsFunc(it.Matters, isHidden) || slices.ContainsFunc(carryNowsOf(it), isHidden) {
			out[it.Key] = true
		}
	}
	for _, h := range d.HistoryRows {
		if slices.ContainsFunc(h.Matters, func(m string) bool { return hidden[m] }) {
			out[h.Key] = true
		}
	}
	return out
}

// matterNames reads the matters the items name in one pass over the matter list, with
// p's walls applied. A read that fails leaves the names off; the list still shows.
func (b *backups) matterNames(ctx context.Context, p domain.Principal, items []supCarryItem) map[domain.ID]domain.Matter {
	out := map[domain.ID]domain.Matter{}
	want := map[domain.ID]bool{}
	for _, it := range items {
		if it.MatterID != "" {
			want[domain.ID(it.MatterID)] = true
		}
	}
	if len(want) == 0 || b.app.Practice == nil {
		return out
	}
	views, _, err := b.app.Practice.ListMattersPage(ctx, p, practice.MatterQuery{Bare: true, Keep: func(m domain.Matter) bool { return want[m.ID] }})
	if err != nil {
		return out
	}
	for _, v := range views {
		out[v.Matter.ID] = v.Matter
	}
	return out
}

// carryKinds names the document kinds of the core's JSON record tables, by table.
var carryKinds = map[string]map[string]string{
	"practice_records": {
		"contact": "contact", "address": "contact address", "email": "contact email", "phone": "contact phone",
		"tag": "contact tag", "matter": "matter", "party": "matter party", "wall": "matter wall",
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
	"matter_parties": "matter party", "matter_walls": "matter wall", "notes": "note", "note_tags": "note tag",
	"calendar_events": "calendar event", "calendar_event_attendees": "calendar attendee", "deadlines": "deadline",
	"files": "file", "file_versions": "file version", "file_renditions": "file copy", "file_links": "file link",
	"folders": "folder", "events": "timeline event", "audit_log": "history row", "users": "user",
	"user_profiles": "user profile", "settings": "setting", "conflict_records": "conflict record",
	"conflict_reviews": "conflict review", "practice_areas": "practice area", "counties": "county",
	"referral_sources": "referral source", "bank_statement_imports": "bank statement import",
	"bank_statement_lines": "bank statement line", "doc_tender_results": "Doc Tender result",
	"doc_tender_exceptions": "Doc Tender exception", "court_profiles": "court profile", "doc_categories": "document category",
	"notifications": "notification", "home_layouts": "home layout", "role_layouts": "role layout",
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
