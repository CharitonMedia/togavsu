package core

import (
	"context"
	"net/http"
	"testing"
)

// Codex checkpoint on PR 134: deleting a time entry deletes its custom field values in the
// same transaction, so none are left keyed to an entry that no longer exists.
func TestReleaseDeleteTimeEntryClearsCustomFields(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Deleted Time", "", nil)
	phase := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{
		"record_type": "time_entry", "key": "phase", "label": "Phase", "field_type": "text"}).json, "id")
	entry := f.timeEntry(open, 3, 100_00)
	keep := f.timeEntry(open, 2, 100_00)
	for _, id := range []string{entry, keep} {
		f.staff.must(http.StatusOK, "PUT", "/api/v1/time-entries/"+id+"/custom-fields",
			map[string]any{"values": []map[string]any{{"definition_id": phase, "key": "phase", "value": "Discovery"}}})
	}
	values := func(id string) int {
		return f.count(`SELECT COUNT(*) FROM practice_records WHERE kind = 'value' AND id = $1`, phase+"|"+id)
	}
	if values(entry) != 1 || values(keep) != 1 {
		t.Fatalf("stored values: %d %d", values(entry), values(keep))
	}
	if r := f.staff.do("DELETE", "/api/v1/time-entries/"+entry, nil); r.code != http.StatusNoContent {
		t.Fatalf("delete time entry: %d %s", r.code, r.body)
	}
	if values(entry) != 0 {
		t.Fatal("the deleted entry's custom field value is still stored")
	}
	if values(keep) != 1 {
		t.Fatal("another entry's value was deleted")
	}
	if g := f.atty.must(http.StatusOK, "GET", "/api/v1/time-entries/"+keep, nil); len(g.json["custom_fields"].([]any)) == 0 {
		t.Fatalf("the kept entry lost its value: %s", g.body)
	}
	if n := f.count(`SELECT COUNT(*) FROM audit_log WHERE entity_id = $1 AND field = 'custom:phase'`, entry); n < 2 {
		t.Fatalf("audit rows for the value: %d", n)
	}
}

// Codex checkpoint on PR 134: when billing's transaction fails after the custom field
// clear joined it, the values roll back in Postgres and practice reloads them into Memory,
// so the entry still shows them.
func TestReleaseFailedTimeDeleteKeepsCustomFields(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Kept Time", "", nil)
	phase := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{
		"record_type": "time_entry", "key": "phase", "label": "Phase", "field_type": "text"}).json, "id")
	entry := f.timeEntry(open, 3, 100_00)
	f.staff.must(http.StatusOK, "PUT", "/api/v1/time-entries/"+entry+"/custom-fields",
		map[string]any{"values": []map[string]any{{"definition_id": phase, "key": "phase", "value": "Discovery"}}})

	// Billing's own audit row for the delete fails, after practice's clear has run.
	super := f.superuser()
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE OR REPLACE FUNCTION test_refuse_time_delete() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.entity = 'time_entry' AND NEW.field = 'delete' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_refuse_time_delete BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION test_refuse_time_delete()`)
	if r := f.staff.do("DELETE", "/api/v1/time-entries/"+entry, nil); r.code < 500 {
		t.Fatalf("delete with billing's audit row refused: %d %s", r.code, r.body)
	}
	exec(`DROP TRIGGER IF EXISTS test_refuse_time_delete ON audit_log`)

	if n := f.count(`SELECT COUNT(*) FROM practice_records WHERE kind = 'value' AND id = $1`, phase+"|"+entry); n != 1 {
		t.Fatalf("stored values after the failed delete: %d", n)
	}
	g := f.atty.must(http.StatusOK, "GET", "/api/v1/time-entries/"+entry, nil)
	shown := ""
	if cf, _ := g.json["custom_fields"].([]any); len(cf) == 1 {
		if v, ok := cf[0].(map[string]any); ok {
			shown, _ = v["value"].(string)
		}
	}
	if shown != "Discovery" {
		t.Fatalf("the entry lost its custom field value after a failed delete: %s", g.body)
	}
	// The values still change normally afterwards.
	f.staff.must(http.StatusOK, "PUT", "/api/v1/time-entries/"+entry+"/custom-fields",
		map[string]any{"values": []map[string]any{{"definition_id": phase, "key": "phase", "value": "Trial"}}})
	if r := f.staff.do("DELETE", "/api/v1/time-entries/"+entry, nil); r.code != http.StatusNoContent {
		t.Fatalf("delete after the failure: %d %s", r.code, r.body)
	}
}
