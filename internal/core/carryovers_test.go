package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// Each carried record gets a plain noun: the document kind in the core's JSON tables,
// the core table's record, and for a module's table a record in that table.
func TestCarryLabel(t *testing.T) {
	for _, tc := range []struct{ table, kind, want string }{
		{"core.billing_records", "time_entry", "time entry"},
		{"core.billing_records", "expense", "expense"},
		{"core.billing_records", "invoice", "invoice"},
		{"core.billing_records", "payment", "payment"},
		{"core.practice_records", "matter", "matter"},
		{"core.practice_records", "contact", "contact"},
		{"core.practice_records", "note", "note"},
		{"core.practice_records", "time", "time entry"},
		{"core.practice_records", "trust", "trust entry"},
		{"practice_records", "party", "matter party"},
		{"core.practice_records", "new_thing", "new thing record"},
		{"core.trust_reconciliation_signoffs", "", "trust sign-off"},
		{"core.trust_ledger", "", "trust entry"},
		{"core.calendar_events", "", "calendar event"},
		{"core.files", "", "file"},
		{"core.contacts", "person", "contact"},
		{"core.mystery_rows", "", "record in mystery rows"},
		{"intake.intake_forms", "", "record in intake forms"},
		// A module table named like a core one is still the module's.
		{"tasks.notes", "", "record in notes"},
	} {
		if got := CarryLabel(tc.table, tc.kind); got != tc.want {
			t.Errorf("CarryLabel(%q, %q) = %q, want %q", tc.table, tc.kind, got, tc.want)
		}
	}
}

// A request names keys from the list, or all; anything else is refused before the
// supervisor is called. The audit value names the keys, or all, and stays short.
func TestCarryKeysAndAudit(t *testing.T) {
	key := strings.Repeat("ab", 16)
	if msg := carryKeys(nil, false, "bring back"); !strings.Contains(msg, "name the items to bring back") {
		t.Fatalf("no items, no all: %q", msg)
	}
	if msg := carryKeys(nil, true, "bring back"); msg != "" {
		t.Fatalf("all: %q", msg)
	}
	if msg := carryKeys([]string{key}, false, "leave out"); msg != "" {
		t.Fatalf("one key: %q", msg)
	}
	for _, bad := range []string{"../etc", strings.ToUpper(key), key + "0", ""} {
		if msg := carryKeys([]string{bad}, false, "leave out"); msg == "" {
			t.Errorf("key %q was taken", bad)
		}
	}
	many := make([]string, 10001)
	for i := range many {
		many[i] = key
	}
	if msg := carryKeys(many, false, "leave out"); msg == "" {
		t.Fatal("too many keys were taken")
	}
	if got := carryAudit([]string{key, key}, false); got != key+" "+key {
		t.Fatalf("audit value %q", got)
	}
	if got := carryAudit([]string{key}, true); got != "all" {
		t.Fatalf("audit all %q", got)
	}
	if got := carryAudit(many[:60], false); !strings.HasSuffix(got, " and 10 more") {
		t.Fatalf("long audit value %q", got)
	}
}

// A running job's zero finish time is dropped, and its items are a list.
func TestCarryJobClean(t *testing.T) {
	var j supCarryJob
	zero := j.Started
	j.Finished = &zero
	j.clean()
	if j.Finished != nil || j.Items == nil {
		t.Fatalf("clean job: %+v", j)
	}
	var none *supCarryJob
	none.clean()
}

// The detail passes through as the supervisor sent it: history_ready, the counts, the
// history count and matter_from stay, and each item gets its label. A list of history
// rows alone keeps history_ready, so the page can offer Bring back all for it.
func TestCarryShownKeepsSupervisorDetail(t *testing.T) {
	b := &backups{app: &App{}}
	key := strings.Repeat("1", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x", History: 5, HistoryReady: 4, Counts: supCarryCounts{Pending: 1}},
		Items: []supCarryItem{{Key: key, Table: "core.file_links", RecordID: "l1", MatterID: "m-a", MatterFrom: "m-b",
			Op: "added", Status: "pending"}},
	}
	shown := b.shownCarry(t.Context(), d)
	if shown.HistoryReady != 4 || shown.History != 5 || shown.Counts.Pending != 1 || shown.Items[0].Label != "file link" {
		t.Fatalf("shown %+v", shown)
	}
	raw, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"history_ready":4`) || !strings.Contains(string(raw), `"matter_from":"m-b"`) {
		t.Fatalf("shown %s", raw)
	}
	none := b.shownCarry(t.Context(), supCarryDetail{supCarry: supCarry{ID: "carry-x", History: 2, HistoryReady: 2}})
	if none.HistoryReady != 2 || none.Items == nil {
		t.Fatalf("history only %+v", none)
	}
}
