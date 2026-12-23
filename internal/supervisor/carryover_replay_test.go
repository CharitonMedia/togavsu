package supervisor

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	carryCoreIdemCols = []string{"actor", "operation", "idem_key", "request_hash", "status", "response", "created_at"}
	carryCalIdemCols  = []string{"idem_key", "request_hash", "status", "body"}
	carryDocCols      = []string{"kind", "id", "body"}
	carryEventCols    = []string{"id", "title", "matter_id"}
)

// carryCalEvent is a calendar event saved after the backup.
func carryCalEvent(key, id string) CarryItem {
	return CarryItem{Key: key, Table: "core.calendar_events", RecordID: id, Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: carryEventCols, Saved: []string{id, "Hearing", "m1"}}
}

// carryCalIdem is the calendar replay record of a request, answered with body.
func carryCalIdem(key, body string) CarryItem {
	return CarryItem{Key: key, Table: "core.calendar_idempotency", RecordID: "u1|POST /v1/calendar/events|" + key, Op: CarryAdded,
		History: true, Mirror: true, KeyColumns: []string{"idem_key"}, SavedColumns: carryCalIdemCols,
		Saved: []string{"u1|POST /v1/calendar/events|" + key, "hash-" + key, "201", body}}
}

func carryDoc(table, kind, id, body string) CarryItem {
	return CarryItem{Key: kind + "-" + id, Table: table, Kind: kind, RecordID: id, Op: CarryAdded, KeyColumns: []string{"kind", "id"},
		SavedColumns: carryDocCols, Saved: []string{kind, id, body}}
}

// Every kind of replay record is found by one rule, and a record that only keeps its
// request's key is not one.
func TestCarryReplayRowKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		it   CarryItem
		want bool
	}{
		{"trust", carryIdemItem("i1", "trust.post", `{}`), true},
		{"core", CarryItem{Table: "core.core_idempotency", SavedColumns: carryCoreIdemCols}, true},
		{"calendar", carryCalIdem("k1", `{}`), true},
		{"billing document", carryDoc("core.billing_records", "idempotency", "h1", `{}`), true},
		{"practice document", carryDoc("core.practice_records", "idem", "h1", `{}`), true},
		{"module table by shape", CarryItem{Table: "mod_x.replays", SavedColumns: []string{"idempotency_key", "fingerprint", "response"}}, true},
		{"deleted row by shape", CarryItem{Table: "mod_x.replays", Op: CarryDeleted, RestoredColumns: []string{"idem_key", "request_hash", "body"}}, true},
		{"billing payment", carryDoc("core.billing_records", "payment", "p1", `{}`), false},
		{"practice matter", carryDoc("core.practice_records", "matter", "m1", `{}`), false},
		{"grant keeps its key", CarryItem{Table: "core.file_publication_grants",
			SavedColumns: []string{"id", "idempotency_key", "request_hash", "authorization_body"}}, false},
		{"event", carryCalEvent("e", "e1"), false},
	} {
		if got := carryReplayRow(tc.it); got != tc.want {
			t.Errorf("%s: replay %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, name := range []string{"core.core_idempotency", "core.calendar_idempotency", carryIdemTable} {
		if CarrySkipped(name) || !CarryHistory(name) || !CarryMirror(name) {
			t.Errorf("%s: skipped %v history %v mirror %v", name, CarrySkipped(name), CarryHistory(name), CarryMirror(name))
		}
	}
}

// A dump's replay records come out as mirror rows, the stores' replay documents too.
func TestCarryReplayDiffMarksMirrors(t *testing.T) {
	saved := CarryData{
		"core.calendar_idempotency": carryTable("core.calendar_idempotency", []string{"idem_key"}, carryCalIdemCols,
			"k1\th\t201\t{\"id\":\"e1\"}"),
		"core.billing_records": carryTable("core.billing_records", []string{"kind", "id"}, carryDocCols,
			"idempotency\th1\t{\"body\":{\"id\":\"t1\"}}", "time\tt1\t{\"matter_id\":\"m1\"}"),
	}
	items := CarryDiff(saved, CarryData{})
	got := map[string]bool{}
	for _, it := range items {
		got[it.Table+"/"+it.RecordID] = it.History && it.Mirror
	}
	want := map[string]bool{"core.calendar_idempotency/k1": true, "core.billing_records/h1": true, "core.billing_records/t1": false}
	for k, v := range want {
		if m, ok := got[k]; !ok || m != v {
			t.Fatalf("items %v, want %v", got, want)
		}
	}
}

// The ids a stored answer names, for each kind of replay record.
func TestCarryReplayIDs(t *testing.T) {
	practice := func(response string) string {
		return `{"Actor":"u1","Op":"createMatter","Target":"","Fingerprint":"f","Body":"` +
			base64.StdEncoding.EncodeToString([]byte(response)) + `","Pending":false}`
	}
	// COPY text doubles each backslash the response holds.
	core := func(response string) CarryItem {
		return CarryItem{Table: "core.core_idempotency", SavedColumns: carryCoreIdemCols,
			Saved: []string{"u1", "chargePortalPay", "k", "h", "200", strings.ReplaceAll(response, `\`, `\\`), "1"}}
	}
	for _, tc := range []struct {
		name string
		it   CarryItem
		want []string
	}{
		// An event's matter_id points at a record the request didn't write.
		{"calendar event", carryCalIdem("k1", `{"id":"e1","matter_id":"m1","attendee_user_ids":["u2"]}`+"\n"), []string{"e1"}},
		{"calendar bulk", carryCalIdem("k2", `{"data":[{"id":"e2","matter_id":"m1"},{"id":"e3"}]}`), []string{"e2", "e3"}},
		// A LawPay charge keeps the answer it sent as a string; the answer names the
		// records it wrote by field.
		{"lawpay charge", core(`{"content_type":"application/json","data":"{\"ok\":true,\"payment_id\":\"p1\",\"ledger_id\":\"l1\",\"amount_cents\":500}\n"}`), []string{"l1", "p1"}},
		{"lawpay reservation", core(`{"content_type":"application/json","data":"{\"code\":\"payment_outcome_unknown\"}","attempt":"a1"}`), nil},
		{"core record", core(`{"id":"k9","label":"key"}`), []string{"k9"}},
		{"billing document", carryDoc("core.billing_records", "idempotency", "h1", `{"fingerprint":"f","status":201,"body":{"id":"t1","matter_id":"m1"}}`), []string{"t1"}},
		{"billing no content", carryDoc("core.billing_records", "idempotency", "h2", `{"fingerprint":"f","status":204,"body":null}`), nil},
		{"practice document", carryDoc("core.practice_records", "idem", "h3", practice(`{"ID":"m2","Parties":[{"ID":"pa1","ContactID":"c1"}]}`)), []string{"m2", "pa1"}},
		{"module numbers", CarryItem{Table: "mod_x.replays", SavedColumns: []string{"idem_key", "request_hash", "response"},
			Saved: []string{"k", "h", `{"id":12345678901234567890}`}}, []string{"12345678901234567890"}},
		{"deleted", CarryItem{Table: "core.calendar_idempotency", Op: CarryDeleted, RestoredColumns: carryCalIdemCols,
			Restored: []string{"k", "h", "201", `{"id":"e0"}`}}, nil},
	} {
		got, ok := carryReplayIDs(tc.it)
		slices.Sort(got)
		if !ok || !slices.Equal(got, tc.want) {
			t.Errorf("%s: ids %v ok %v, want %v", tc.name, got, ok, tc.want)
		}
	}
	if _, ok := carryReplayIDs(carryCalIdem("k", "not json")); ok {
		t.Error("a response that isn't JSON was read")
	}
}

// carryReplayFixture adds calendar and billing writes and their replay records:
//   - ev1 and its replay record c1;
//   - ev2 and ev3, written by one bulk request, replay record c2;
//   - ev4, whose request ran again after the restore: c4's key is live with another answer;
//   - ev5, whose replay record c5 is live already, byte for byte;
//   - c6, a replay record whose event was there before the backup;
//   - pay1, a billing payment, and its replay document h1 from a set collected before
//     replay documents were mirror rows (listed then);
//   - ev7, left out, and its replay record c7.
func carryReplayFixture(set *CarrySet, db *fakeCarryDB) {
	h1 := carryDoc("core.billing_records", "idempotency", "h1", `{"fingerprint":"f","status":201,"body":{"id":"pay1","invoice_id":"i1"}}`)
	h1.Key = "h1"
	pay := carryDoc("core.billing_records", "payment", "pay1", `{"id":"pay1","amount":500}`)
	pay.Key = "pay1"
	set.Items = append(set.Items,
		carryCalEvent("ev1", "e1"), carryCalIdem("c1", `{"id":"e1","matter_id":"m1"}`),
		carryCalEvent("ev2", "e2"), carryCalEvent("ev3", "e3"), carryCalIdem("c2", `{"data":[{"id":"e2"},{"id":"e3"}]}`),
		carryCalEvent("ev4", "e4"), carryCalIdem("c4", `{"id":"e4"}`),
		carryCalEvent("ev5", "e5"), carryCalIdem("c5", `{"id":"e5"}`),
		carryCalIdem("c6", `{"id":"e-before"}`),
		pay, h1,
		carryCalEvent("ev7", "e7"), carryCalIdem("c7", `{"id":"e7"}`),
	)
	db.schema["core.calendar_events"] = CarryLiveTable{Columns: carryEventCols, Key: []string{"id"}}
	db.schema["core.calendar_idempotency"] = CarryLiveTable{Columns: carryCalIdemCols, Key: []string{"idem_key"}}
	db.schema["core.billing_records"] = CarryLiveTable{Columns: carryDocCols, Key: []string{"kind", "id"}}
	// The client retried c4's request after the restore: it made e40 and stored that.
	db.rows["c4"] = []string{"u1|POST /v1/calendar/events|c4", "hash-c4", "201", `{"id":"e40"}`}
	db.rows["c5"] = append([]string(nil), carryCalIdem("c5", `{"id":"e5"}`).Saved...)
}

func carryReplaySetup(t *testing.T) (*Carryover, *fakeCarryDB) {
	t.Helper()
	c, db, _, _ := testCarryoverWith(t, carryReplayFixture)
	if err := c.Store.Mark(carryTestSet, []string{"ev7"}, CarryMark{State: CarryLeftOut, By: "u1"}); err != nil {
		t.Fatal(err)
	}
	return c, db
}

func TestCarryReplayDetail(t *testing.T) {
	c, _ := carryReplaySetup(t)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	for _, k := range []string{"c1", "c2", "c4", "c5", "c6", "c7", "h1"} {
		if _, listed := st[k]; listed {
			t.Fatalf("replay record %s is listed", k)
		}
	}
	for _, k := range []string{"ev1", "ev2", "ev3", "ev5", "pay1"} {
		if st[k].Status != CarryPending {
			t.Fatalf("%s %+v", k, st[k])
		}
	}
	if got := st["ev2"].Needs; len(got) != 1 || got[0] != "ev3" {
		t.Fatalf("ev2 needs %v", got)
	}
	if r := st["ev4"]; r.Status != CarryConflict || r.Reason != carryReplayRerun {
		t.Fatalf("ev4 %+v", r)
	}
	rows := carryEvalsByKey(t, c)
	if r := rows["c4"]; r.status != CarryRefused || r.reason != carryReplayLive {
		t.Fatalf("c4 %+v", r)
	}
	if r := rows["c5"]; r.status != CarryApplied {
		t.Fatalf("c5 %+v", r)
	}
	if r := rows["h1"]; !r.item.History || !r.item.Mirror || r.status != CarryPending {
		t.Fatalf("h1 %+v", r)
	}
}

func TestCarryReplayComesWithItsRecord(t *testing.T) {
	c, db := carryReplaySetup(t)
	ctx := t.Context()
	job := carryJobOf(t, c, []string{"ev1"}, nil, false, false)
	if strings.Join(job.Items, ",") != "ev1,c1" {
		t.Fatalf("items %v", job.Items)
	}
	// A replay record is never named alone.
	for _, k := range []string{"c2", "h1"} {
		if _, err := c.BringBack(ctx, carryTestSet, []string{k}, nil, false, false, "u1"); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s named: %v", k, err)
		}
	}
	// One event of a bulk save needs the other.
	_, err := c.BringBack(ctx, carryTestSet, []string{"ev2"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != "ev3" {
		t.Fatalf("ev2 alone: %v", err)
	}
	job = carryJobOf(t, c, []string{"ev2", "ev3"}, nil, false, false)
	if strings.Join(job.Items, ",") != "ev2,ev3,c2" {
		t.Fatalf("items %v", job.Items)
	}
	job = carryJobOf(t, c, []string{"pay1"}, nil, false, false)
	if strings.Join(job.Items, ",") != "pay1,h1" {
		t.Fatalf("items %v", job.Items)
	}
	// A replay record live already is not written again with its record.
	job = carryJobOf(t, c, []string{"ev5"}, nil, false, false)
	if strings.Join(job.Items, ",") != "ev5" {
		t.Fatalf("items %v", job.Items)
	}
	if len(db.applied) != 4 {
		t.Fatalf("applied %d jobs", len(db.applied))
	}
}

// Pasu sends neither receipt to the client. Carry-over still recognizes the
// stored row identities, keeping each request key with its actual write.
func TestCarryPasuReplayComesWithWrites(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		coreReplay := func(key, op, status, response string) CarryItem {
			return CarryItem{Key: key, Table: "core.core_idempotency", RecordID: "u|" + op + "|" + key, Op: CarryAdded,
				History: true, Mirror: true, KeyColumns: []string{"actor", "operation", "idem_key"}, SavedColumns: carryCoreIdemCols,
				Saved: []string{"u", op, key, "h", status, response, "1"}}
		}
		task := CarryItem{Key: "p-task", Table: "core.pasu_tasks", RecordID: "p-task", Op: CarryAdded,
			KeyColumns: []string{"id"}, SavedColumns: []string{"id"}, Saved: []string{"p-task"}}
		note := func(id string) CarryItem {
			return CarryItem{Key: id, Table: "core.notifications", RecordID: id, Op: CarryChanged,
				KeyColumns: []string{"id"}, SavedColumns: []string{"id", "read_at"}, Saved: []string{id, "1"},
				RestoredColumns: []string{"id", "read_at"}, Restored: []string{id, "0"}}
		}
		set.Items = append(set.Items, task, note("p-note1"), note("p-note2"),
			coreReplay("p-create", "createPasuTaskForm", "303", `{"id":"p-task"}`),
			coreReplay("p-ack", "markAllNotificationsRead", "204", `[{"id":"p-note1"},{"id":"p-note2"}]`))
		db.schema["core.core_idempotency"] = CarryLiveTable{Columns: carryCoreIdemCols, Key: []string{"actor", "operation", "idem_key"}}
		db.schema["core.pasu_tasks"] = CarryLiveTable{Columns: task.SavedColumns, Key: task.KeyColumns}
		db.schema["core.notifications"] = CarryLiveTable{Columns: note("unused").SavedColumns, Key: []string{"id"}}
		db.rows["p-note1"] = note("p-note1").Restored
		db.rows["p-note2"] = note("p-note2").Restored
	})
	task := carryJobOf(t, c, []string{"p-task"}, nil, false, false)
	if !slices.Equal(task.Items, []string{"p-task", "p-create"}) {
		t.Fatalf("native task restoration did not include its replay: %v", task.Items)
	}
	_, err := c.BringBack(t.Context(), carryTestSet, []string{"p-note1"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || !slices.Equal(refusal.Items, []string{"p-note2"}) {
		t.Fatalf("partial bulk acknowledgement should need its other row: %v", err)
	}
	bulk := carryJobOf(t, c, []string{"p-note1", "p-note2"}, nil, false, false)
	if !slices.Equal(bulk.Items, []string{"p-note1", "p-note2", "p-ack"}) {
		t.Fatalf("bulk notice restoration did not include its replay: %v", bulk.Items)
	}
}

// The request ran again after the restore: without force its event stays out; with
// force it comes back and the live replay record keeps the newer answer.
func TestCarryReplayRerunNeedsForce(t *testing.T) {
	c, db := carryReplaySetup(t)
	ctx := t.Context()
	_, err := c.BringBack(ctx, carryTestSet, []string{"ev4"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != "ev4" {
		t.Fatalf("ev4 without force: %v", err)
	}
	job := carryJobOf(t, c, []string{"ev4"}, nil, false, true)
	if job.Status != "completed" || strings.Join(job.Items, ",") != "ev4" {
		t.Fatalf("%+v", job)
	}
	if got := db.rows["c4"][3]; got != `{"id":"e40"}` {
		t.Fatalf("live answer replaced: %s", got)
	}
}

// Bring back all writes each replay record with its records, the one that names a
// record from before the backup alone, and none whose record stays out.
func TestCarryReplayBringBackAll(t *testing.T) {
	c, _ := carryReplaySetup(t)
	job := carryJobOf(t, c, nil, nil, true, false)
	for _, k := range []string{"ev1", "c1", "ev2", "ev3", "c2", "ev5", "c6", "pay1", "h1"} {
		if !slices.Contains(job.Items, k) {
			t.Fatalf("%s missing from %v", k, job.Items)
		}
	}
	for _, k := range []string{"ev4", "c4", "c5", "ev7", "c7"} {
		if slices.Contains(job.Items, k) {
			t.Fatalf("%s in %v", k, job.Items)
		}
	}
	// With force the rerun event comes too, still without its saved replay record.
	job = carryJobOf(t, c, nil, nil, true, true)
	if !slices.Contains(job.Items, "ev4") || slices.Contains(job.Items, "c4") || slices.Contains(job.Items, "c7") {
		t.Fatalf("forced items %v", job.Items)
	}
}

// A replay record that waits holds its record back, and one whose answer Togavsu can't
// read waits without holding anything.
func TestCarryReplayWaitingHoldsRecord(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryReplayFixture(set, db)
		set.Items = append(set.Items, carryCalIdem("c8", "not json"))
		db.schema["core.calendar_idempotency"] = CarryLiveTable{Columns: []string{"idem_key", "request_hash", "status"}, Key: []string{"idem_key"}}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if r := carryStatuses(d)["ev1"]; r.Status != CarryWaiting || !strings.HasPrefix(r.Reason, carryIdemHeld) {
		t.Fatalf("ev1 %+v", r)
	}
	c, _, _, _ = testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryReplayFixture(set, db)
		set.Items = append(set.Items, carryCalIdem("c8", "not json"))
	})
	rows := carryEvalsByKey(t, c)
	if r := rows["c8"]; r.status != CarryWaiting || r.reason != carryReplayUnknown {
		t.Fatalf("c8 %+v", r)
	}
	if rows["ev1"].status != CarryPending {
		t.Fatalf("ev1 %+v", rows["ev1"])
	}
}

// A replay record handed to the write as forced is refused there, whatever its table.
func TestCarryReplayForcedRefusedInWrite(t *testing.T) {
	it := carryCalIdem("c9", `{"id":"e9"}`)
	forced := map[string]carryLive{"c9": {row: []string{"k", "h", "201", `{"id":"e99"}`}, found: true}}
	if err := carryIdemForced([]CarryItem{it}, forced); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("forced: %v", err)
	}
}

// carryNeedSourceTree skips a test that reads the other packages' sources when the
// supervisor was copied out of the repository alone (the no-go.mod fallback of
// scripts/ci/test-supervisor.sh). In the repository it always runs.
func carryNeedSourceTree(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join("..", "core", "migrations")); err != nil {
		t.Skip("the core's migrations are not in this tree")
	}
}

// carryMigrationTables reads every CREATE TABLE and ALTER TABLE ... ADD COLUMN in the
// core and built-in migrations: schema-qualified table name to its columns. A name the
// migration doesn't qualify is the core's.
func carryMigrationTables(t *testing.T) map[string][]string {
	t.Helper()
	carryNeedSourceTree(t)
	files, err := filepath.Glob(filepath.Join("..", "*", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no migrations found")
	}
	create := regexp.MustCompile(`(?i)CREATE\s+(?:UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([\w."]+)\s*\(`)
	alter := regexp.MustCompile(`(?i)ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?([\w."]+)\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?"?(\w+)"?`)
	comment := regexp.MustCompile(`--[^\n]*`)
	qualify := func(name string) string {
		name = strings.ReplaceAll(name, `"`, "")
		if !strings.Contains(name, ".") {
			name = "core." + name
		}
		return name
	}
	// parts splits a column list at its top-level commas, up to the parenthesis that
	// closes it.
	parts := func(s string) []string {
		var out []string
		depth, start := 0, 0
		for i, r := range s {
			switch r {
			case '(':
				depth++
			case ')':
				if depth == 0 {
					return append(out, s[start:i])
				}
				depth--
			case ',':
				if depth == 0 {
					out = append(out, s[start:i])
					start = i + 1
				}
			}
		}
		return append(out, s[start:])
	}
	out := map[string][]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if i := strings.Index(src, "-- +goose Down"); i >= 0 {
			src = src[:i]
		}
		src = comment.ReplaceAllString(src, "")
		for _, m := range create.FindAllStringSubmatchIndex(src, -1) {
			name := qualify(src[m[2]:m[3]])
			for _, part := range parts(src[m[1]:]) {
				fields := strings.Fields(part)
				if len(fields) < 2 {
					continue
				}
				switch strings.ToUpper(fields[0]) {
				case "PRIMARY", "UNIQUE", "CHECK", "CONSTRAINT", "FOREIGN", "EXCLUDE", "LIKE":
					continue
				}
				out[name] = append(out[name], strings.Trim(fields[0], `"`))
			}
		}
		for _, m := range alter.FindAllStringSubmatch(src, -1) {
			name := qualify(m[1])
			out[name] = append(out[name], m[2])
		}
	}
	return out
}

// Every core or built-in table with an idempotency key column is one carry-over knows:
// a replay table, whose rows come back with the records they answer, or a record that
// keeps its request's key. A new one fails here until carryover_idem.go handles it.
func TestCarryMigrationsReplayTablesKnown(t *testing.T) {
	tables := carryMigrationTables(t)
	replay := map[string]bool{}
	for name, cols := range tables {
		keyed := slices.ContainsFunc(cols, func(c string) bool { return strings.Contains(strings.ToLower(c), "idem") })
		switch {
		case carryReplayTable(name, cols):
			replay[name] = true
			if !carryReplayShape(cols) {
				t.Errorf("%s is listed as a replay table but has no key, request hash and response columns: %v", name, cols)
			}
		case carryKeyedRecords[name]:
		case keyed:
			t.Errorf("%s holds an idempotency key (%v) that carry-over doesn't know: make it a replay table or list it in carryKeyedRecords", name, cols)
		}
	}
	for name := range carryReplayTables {
		if !replay[name] {
			t.Errorf("replay table %s is in no migration", name)
		}
	}
	for name := range carryKeyedRecords {
		if _, ok := tables[name]; !ok {
			t.Errorf("keyed record table %s is in no migration", name)
		}
	}
}

// Every document kind of a store that holds Idempotency-Key answers is a replay kind.
func TestCarryStoreReplayKindsKnown(t *testing.T) {
	carryNeedSourceTree(t)
	stores := map[string]string{"billing": "core.billing_records", "practice": "core.practice_records"}
	files, err := filepath.Glob(filepath.Join("..", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	kind := regexp.MustCompile(`[kK]ind\w*\s*(?:=|:)\s*"(\w*idem\w*)"`)
	found := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || filepath.Base(filepath.Dir(f)) == "supervisor" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range kind.FindAllStringSubmatch(string(raw), -1) {
			pkg := filepath.Base(filepath.Dir(f))
			table, ok := stores[pkg]
			if !ok {
				t.Errorf("%s keeps documents of kind %q in a store carry-over doesn't know", f, m[1])
				continue
			}
			if carryReplayKinds[table] != m[1] {
				t.Errorf("%s: kind %q of %s is not a replay kind", f, m[1], table)
			}
			found[table] = true
		}
	}
	for _, table := range stores {
		if !found[table] {
			t.Errorf("no replay kind found for %s", table)
		}
	}
}
