package practice

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestIMPORT05HistoricalNoteProvenance covers IMPORT-05: an authorized import
// preserves original note date and original author identity or source author text,
// keeps the real importing actor and import timestamp in created_by, created_at,
// and audit_log, reports missing original values instead of fabricating them, and
// leaves normal notes and permissions unchanged.
func TestIMPORT05HistoricalNoteProvenance(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	importTime := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return importTime })

	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	client := person(tid(3), domain.RoleClient)
	acct := person(tid(4), domain.RoleAccountant)
	formerID := tid(5)

	putUser(t, db, admin, "Ada Admin")
	putUser(t, db, staff, "Sam Staff")
	putUser(t, db, client, "Casey Client")
	putUser(t, db, acct, "Alex Accountant")
	if err := db.PutUser(ctx, domain.User{
		Meta:   domain.Meta{ID: formerID},
		Name:   "Former Attorney",
		Roles:  `["attorney"]`,
		Active: false,
	}); err != nil {
		t.Fatal(err)
	}

	area := makeArea(t, svc, admin, "Civil")
	matter := makeMatter(t, svc, admin, area, "Historical Note Matter", staff.UserID)

	// 1. Authorized import preserving original date + inactive original author user identity.
	code, raw := postJSON(t, svc, staff, "/api/v1/notes", map[string]any{
		"matter_id":          matter.ID,
		"title":              "Initial intake call (2021)",
		"body":               "Synthetic historical call summary.",
		"imported":           true,
		"original_date":      "2021-05-14",
		"original_author_id": formerID,
		"source_author":      "Former Attorney (Legacy)",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("import note with original author = %d %s", code, raw)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["imported"] != true || doc["original_date"] != "2021-05-14" ||
		doc["original_author_id"] != string(formerID) || doc["author_id"] != string(formerID) ||
		doc["source_author"] != "Former Attorney (Legacy)" {
		t.Fatalf("imported note provenance = %v", doc)
	}
	if doc["created_by"] != string(staff.UserID) || doc["created_at"] != importTime.Format(time.RFC3339) {
		t.Fatalf("real importing actor/timestamp not preserved: %v", doc)
	}
	missingFields, _ := doc["missing_original_fields"].([]any)
	if len(missingFields) != 0 {
		t.Fatalf("missing_original_fields = %v, want empty", missingFields)
	}
	noteID := domain.ID(doc["id"].(string))

	// Audit log keeps real importing actor and import timestamp, plus provenance detail.
	hist, err := svc.History(ctx, staff, "matter", matter.ID)
	if err != nil {
		t.Fatal(err)
	}
	var foundCreate, foundProv bool
	for _, row := range hist {
		if row.Entity != "note" || row.EntityID != noteID {
			continue
		}
		if row.ActorID != staff.UserID || !row.At.Equal(importTime) {
			t.Fatalf("audit row did not keep real importing actor/time: %+v", row)
		}
		if row.Field == "body" {
			foundCreate = true
		}
		if row.Field == "import_provenance" {
			foundProv = true
			if !strings.Contains(row.New, "original_date=2021-05-14") ||
				!strings.Contains(row.New, "original_author_id="+string(formerID)) ||
				!strings.Contains(row.New, "missing=none") {
				t.Fatalf("unexpected import_provenance audit value: %q", row.New)
			}
		}
	}
	if !foundCreate || !foundProv {
		t.Fatalf("expected create and import_provenance audit rows, got %+v", hist)
	}

	// 2. Bulk import: one note with RFC3339 timestamp + source_author text only,
	// and one note with missing original date and missing original author.
	code, raw = postJSON(t, svc, staff, "/api/v1/notes:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id":     matter.ID,
				"title":         "Legacy counsel memo",
				"body":          "Synthetic source-author text note.",
				"imported":      true,
				"original_date": "2020-02-01T10:30:00-05:00",
				"source_author": "J. Legacy, Esq.",
			},
			map[string]any{
				"matter_id": matter.ID,
				"title":     "Undated legacy note",
				"body":      "Synthetic note missing original date and author.",
				"imported":  true,
			},
		},
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("bulk import notes = %d %s", code, raw)
	}
	var bulkResp struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &bulkResp); err != nil || len(bulkResp.Data) != 2 {
		t.Fatalf("bulk response = %s (%v)", raw, err)
	}
	textOnly := bulkResp.Data[0]
	if textOnly["original_date"] != "2020-02-01T15:30:00Z" || textOnly["original_author_id"] != nil ||
		textOnly["source_author"] != "J. Legacy, Esq." || textOnly["author_id"] != string(domain.SystemUserID) ||
		textOnly["created_by"] != string(staff.UserID) {
		t.Fatalf("source_author-only imported note = %v", textOnly)
	}
	if m, _ := textOnly["missing_original_fields"].([]any); len(m) != 0 {
		t.Fatalf("source_author-only missing_original_fields = %v, want empty", m)
	}

	missingNote := bulkResp.Data[1]
	if missingNote["imported"] != true || missingNote["original_date"] != nil ||
		missingNote["original_author_id"] != nil || missingNote["source_author"] != nil ||
		missingNote["author_id"] != string(domain.SystemUserID) ||
		missingNote["created_by"] != string(staff.UserID) ||
		missingNote["created_at"] != importTime.Format(time.RFC3339) {
		t.Fatalf("missing-provenance note fabricated or lost values: %v", missingNote)
	}
	gotMissing := []string{}
	for _, item := range missingNote["missing_original_fields"].([]any) {
		gotMissing = append(gotMissing, item.(string))
	}
	if !slices.Equal(gotMissing, []string{"original_date", "original_author"}) {
		t.Fatalf("missing_original_fields = %v, want [original_date original_author]", gotMissing)
	}

	// Verify audit record explicitly logs missing original values with real importing actor/time.
	missingNoteID := domain.ID(missingNote["id"].(string))
	hist, err = svc.History(ctx, staff, "matter", matter.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundMissingProv := false
	for _, row := range hist {
		if row.Entity == "note" && row.EntityID == missingNoteID && row.Field == "import_provenance" {
			foundMissingProv = true
			if row.ActorID != staff.UserID || !row.At.Equal(importTime) ||
				!strings.Contains(row.New, "original_date=missing") ||
				!strings.Contains(row.New, "original_author=missing") {
				t.Fatalf("missing-provenance audit row = %+v", row)
			}
		}
	}
	if !foundMissingProv {
		t.Fatal("missing import_provenance audit row for undated/unauthored imported note")
	}

	// 3. PATCH keeps original provenance intact and refuses attempts to overwrite it.
	code, raw = patchJSON(t, svc, staff, "/api/v1/notes/"+string(noteID), map[string]any{
		"title": "Initial intake call (2021, edited)",
	})
	if code != http.StatusOK {
		t.Fatalf("patch title on imported note = %d %s", code, raw)
	}
	var patched map[string]any
	if err := json.Unmarshal([]byte(raw), &patched); err != nil {
		t.Fatal(err)
	}
	if patched["imported"] != true || patched["original_date"] != "2021-05-14" ||
		patched["original_author_id"] != string(formerID) || patched["source_author"] != "Former Attorney (Legacy)" {
		t.Fatalf("patch lost import provenance: %v", patched)
	}
	if code, raw = patchJSON(t, svc, staff, "/api/v1/notes/"+string(noteID), map[string]any{
		"original_date": "2019-01-01",
	}); code != http.StatusBadRequest {
		t.Fatalf("patch original_date should fail 400, got %d %s", code, raw)
	}

	// 4. Normal notes and permissions remain unchanged.
	code, raw = postJSON(t, svc, staff, "/api/v1/notes", map[string]any{
		"matter_id": matter.ID,
		"title":     "Ordinary current note",
		"body":      "Created normally today.",
	}, "")
	if code != http.StatusCreated {
		t.Fatalf("normal note = %d %s", code, raw)
	}
	var normal map[string]any
	if err := json.Unmarshal([]byte(raw), &normal); err != nil {
		t.Fatal(err)
	}
	if _, has := normal["imported"]; has {
		t.Fatalf("normal note unexpectedly carried imported field: %v", normal)
	}
	if normal["author_id"] != string(staff.UserID) || normal["created_by"] != string(staff.UserID) {
		t.Fatalf("normal note author/created_by changed: %v", normal)
	}

	// Negative validation & permission cases.
	for name, body := range map[string]map[string]any{
		"invalid date": {
			"matter_id": matter.ID, "title": "Bad date", "body": "x", "imported": true, "original_date": "2021-02-30",
		},
		"unknown original author": {
			"matter_id": matter.ID, "title": "Bad author", "body": "x", "imported": true, "original_author_id": tid(99),
		},
		"imported false with provenance": {
			"matter_id": matter.ID, "title": "Contradiction", "body": "x", "imported": false, "original_date": "2021-05-14",
		},
	} {
		if code, raw = postJSON(t, svc, staff, "/api/v1/notes", body, ""); code != http.StatusBadRequest {
			t.Fatalf("%s: got %d %s, want 400", name, code, raw)
		}
	}
	for roleName, denied := range map[string]domain.Principal{"client": client, "accountant": acct} {
		code, raw = postJSON(t, svc, denied, "/api/v1/notes", map[string]any{
			"matter_id": matter.ID, "title": "Unauthorized import", "body": "x", "imported": true, "original_date": "2021-05-14",
		}, "")
		if code != http.StatusForbidden && code != http.StatusNotFound {
			t.Fatalf("%s note import: got %d %s, want 403/404", roleName, code, raw)
		}
	}
	// Bulk atomicity: one bad item rejects the whole batch with nothing written.
	code, raw = postJSON(t, svc, staff, "/api/v1/notes:bulk", map[string]any{
		"items": []any{
			map[string]any{"matter_id": matter.ID, "title": "Rolled back note", "body": "x", "imported": true, "original_date": "2021-05-14"},
			map[string]any{"matter_id": matter.ID, "title": "Invalid date note", "body": "x", "imported": true, "original_date": "not-a-date"},
		},
	}, "")
	if code != http.StatusBadRequest || !strings.Contains(raw, "items[1]") {
		t.Fatalf("bad bulk import = %d %s", code, raw)
	}
	listed, _, err := svc.ListNotes(ctx, staff, NoteFilter{MatterID: matter.ID, Query: "Rolled back note"})
	if err != nil || len(listed) != 0 {
		t.Fatalf("rolled back bulk note persisted: %+v %v", listed, err)
	}
}

// TestIMPORT05NoteProvenanceSurvivesDurableReloadPG verifies historical note provenance
// persists in Postgres practice_records and survives reload and updates.
func TestIMPORT05NoteProvenanceSurvivesDurableReloadPG(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnableProjection(ctx); err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	importTime := time.Date(2026, 12, 23, 19, 30, 0, 0, time.UTC)
	svc.SetClockForTest(func() time.Time { return importTime })

	admin := person(tid(11), domain.RoleAdmin)
	staff := person(tid(12), domain.RoleStaff)
	if _, err := pool.ExecContext(ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active,
default_hourly_rate_cents, contact_id, bar_number, bar_state)
VALUES ($1,0,0,$1,'System','system@local','[]',0,0,NULL,'','') ON CONFLICT DO NOTHING`,
		string(domain.SystemUserID)); err != nil {
		t.Fatal(err)
	}
	area := makeArea(t, svc, admin, "Probate")
	matter := makeMatter(t, svc, admin, area, "Durable Provenance Matter", staff.UserID)

	yes := true
	note, err := svc.CreateNote(ctx, staff, NoteInput{
		MatterID:     matter.ID,
		Title:        "Persisted legacy note",
		Body:         "Synthetic durable note.",
		Imported:     &yes,
		OriginalDate: "2020-11-03",
		SourceAuthor: "Legacy Paralegal",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Editing body preserves original import provenance in Postgres.
	if _, err := svc.UpdateNote(ctx, staff, note.ID, NoteInput{Title: "Persisted legacy note", Body: "Edited body."}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reloaded.Note(ctx, note.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Imported || got.OriginalDate != "2020-11-03" || got.SourceAuthor != "Legacy Paralegal" ||
		got.AuthorID != domain.SystemUserID || got.CreatedBy != staff.UserID || !got.CreatedAt.Equal(importTime) {
		t.Fatalf("reloaded note lost provenance: %+v", got)
	}
}
