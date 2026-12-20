package supervisor

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"
)

// carryPracticeAudit is the practice store's copy of an audit entry about record of, on
// matter m1, as a core.practice_records row in carryPR's columns.
func carryPracticeAudit(id, of string) string {
	return "audit\t" + id + `	{"Entry":{"ID":"` + id + `","Entity":"time","EntityID":"` + of + `","Field":"Minutes"},"MatterID":"m1","ContactID":"","AttorneyOnly":false}` + "\t\\N"
}

func TestCarryDiffStoreHistoryGoesWithItsRecord(t *testing.T) {
	pr := []string{"kind", "id", "body", "matter_id"}
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, pr,
			`time	r1	{"MatterID":"m1","Minutes":6}	m1`,
			carryPracticeAudit("a1", "r1"),
			`event	e1	{"ID":"e1","RecordType":"time","RecordID":"r1","MatterID":"m1"}	\N`,
			`close	c1	{"ID":"c1","MatterID":"m1"}	\N`),
		"core.billing_records": carryTable("core.billing_records", []string{"kind", "id"}, pr,
			`event	e2	{"ID":"e2","RecordType":"invoice","RecordID":"i1","MatterID":"m1"}	m1`,
			`invoice	i1	{"ID":"i1","MatterID":"m1"}	m1`),
	}
	got := map[string]CarryItem{}
	var listed []string
	for _, it := range CarryDiff(saved, CarryData{}) {
		got[it.Key] = it
		if !it.History {
			listed = append(listed, it.Key)
		}
	}
	key := func(table, kind, id string) string { return CarryKey(table, []string{kind, id}) }
	audit := got[key("core.practice_records", "audit", "a1")]
	if !audit.History || audit.Mirror || audit.RecordID != "r1" || audit.MatterID != "m1" || audit.Kind != "audit" {
		t.Fatalf("audit copy = %+v", audit)
	}
	if ev := got[key("core.practice_records", "event", "e1")]; !ev.History || ev.RecordID != "r1" || ev.MatterID != "m1" {
		t.Fatalf("practice event copy = %+v", ev)
	}
	if ev := got[key("core.billing_records", "event", "e2")]; !ev.History || ev.RecordID != "i1" || ev.MatterID != "m1" {
		t.Fatalf("billing event copy = %+v", ev)
	}
	want := []string{
		key("core.billing_records", "invoice", "i1"),
		key("core.practice_records", "close", "c1"),
		key("core.practice_records", "time", "r1"),
	}
	slices.Sort(listed)
	slices.Sort(want)
	if !slices.Equal(listed, want) {
		t.Fatalf("listed %v, want %v", listed, want)
	}
	if rec := got[key("core.practice_records", "time", "r1")]; rec.RecordID != audit.RecordID {
		t.Fatalf("record %q and its history %q differ", rec.RecordID, audit.RecordID)
	}
}

func TestCarryBringBackRecordWritesItsStoreHistory(t *testing.T) {
	var auditKey string
	c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, _ *fakeCarryDB) {
		saved := CarryData{"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, carryPR,
			carryPracticeAudit("a1", "r1"))}
		items := CarryDiff(saved, CarryData{})
		if len(items) != 1 {
			t.Fatalf("items = %+v", items)
		}
		auditKey = items[0].Key
		set.Items = append(set.Items, items...)
	})
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	if _, ok := st[auditKey]; ok {
		t.Fatal("the audit copy is listed on its own")
	}
	if st["pending"].HistoryCount != 3 {
		t.Fatalf("history count = %d", st["pending"].HistoryCount)
	}
	job, err := c.BringBack(ctx, carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "completed" {
		t.Fatalf("%+v %v", got, err)
	}
	if !slices.Contains(got.Items, auditKey) || !slices.Contains(got.Items, "h1") || !slices.Contains(got.Items, "h2") {
		t.Fatalf("job items %v", got.Items)
	}
	if _, ok := db.rows[auditKey]; !ok {
		t.Fatal("the audit copy was not written")
	}
}

func TestCarryPortableReservationsWithTheirContacts(t *testing.T) {
	const receiptTable = "core.portable_contact_duplicate"
	const provenanceTable = "core.portable_contact_provenance"
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, carryPR,
			`contact	copy-1	{"ID":"copy-1"}	m1`,
			`contact	original-1	{"ID":"original-1"}	m1`,
			`contact	other-1	{"ID":"other-1"}	m1`,
			`email	email-1	{"ID":"email-1","ContactID":"original-1"}	m1`,
			`phone	phone-1	{"ID":"phone-1","ContactID":"original-1"}	m1`,
			`address	address-1	{"ID":"address-1","ContactID":"copy-1"}	m1`,
			`tag	tag-1	{"ID":"tag-1","ContactID":"copy-1","Label":"said \\"yes\\""}	m1`,
			`email	email-2	{"ID":"email-2","ContactID":"other-1"}	m1`),
		receiptTable: carryTable(receiptTable, []string{"job_id", "source_id"}, []string{"job_id", "source_id", "contact_id", "original_contact_id"},
			"job-1\tsource-1\tcopy-1\toriginal-1"),
		provenanceTable: carryTable(provenanceTable, []string{"source_id"}, []string{"source_id", "contact_id"},
			"source-1\toriginal-1"),
	}
	items := CarryDiff(saved, CarryData{})
	evals := make([]carryEval, len(items))
	contacts := make(map[string]*carryEval)
	for i, item := range items {
		evals[i] = carryEval{item: item, status: CarryPending}
		if !item.History {
			contacts[item.RecordID] = &evals[i]
		}
	}
	copyContact := contacts["copy-1"]
	originalContact := contacts["original-1"]
	if copyContact == nil || originalContact == nil {
		t.Fatal("the selective carry-over set lost the original or copied contact")
	}
	needs := carryNeeds(evals)
	if !slices.Contains(needs[copyContact], originalContact) {
		t.Fatal("the copied contact can be selected without its original contact")
	}
	for id, details := range map[string][]string{"original-1": {"email-1", "phone-1"}, "copy-1": {"address-1", "tag-1"}} {
		for _, detailID := range details {
			if !slices.Contains(needs[contacts[id]], contacts[detailID]) {
				t.Fatalf("imported contact %s can be selected without %s", id, detailID)
			}
		}
	}
	if !slices.Contains(needs[contacts["tag-1"]], copyContact) {
		t.Fatal("an escaped contact tag could be brought back without its parent")
	}
	if slices.Contains(needs[contacts["other-1"]], contacts["email-2"]) {
		t.Fatal("an unrelated contact requires its email")
	}
	for id, table := range map[string]string{"copy-1": receiptTable, "original-1": provenanceTable, "other-1": ""} {
		contact := contacts[id]
		if contact == nil {
			t.Fatalf("the selective carry-over set lost contact %s", id)
		}
		broughtBack := carryHistoryWith(evals, []*carryEval{contact}, nil, map[string]bool{contact.item.Key: true}, nil, nil, false, false)
		if table == "" {
			if len(broughtBack) != 0 {
				t.Fatal("bringing back an unrelated contact selected an import receipt")
			}
		} else if len(broughtBack) != 1 || broughtBack[0].item.Table != table {
			t.Fatalf("contact %s did not bring back its receipt in %s: %+v", id, table, broughtBack)
		}
	}
}

func TestCarryModuleExtensionDoesNotBringBackAnUnselectedContact(t *testing.T) {
	const contactID = "shared-id"
	const extensionTable = "mod_notes.contact_details"
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, carryPR,
			`contact	shared-id	{"ID":"shared-id"}	\N`),
		extensionTable:  carryTable(extensionTable, []string{"id"}, []string{"id"}, contactID),
		"core.contacts": carryTable("core.contacts", []string{"id"}, []string{"id"}, contactID),
		"core.portable_contact_provenance": carryTable("core.portable_contact_provenance",
			[]string{"source_id"}, []string{"source_id", "contact_id"}, "source-1\t"+contactID),
	}
	items := CarryDiff(saved, CarryData{})
	evals := make([]carryEval, len(items))
	var extension, contact *carryEval
	for i, item := range items {
		e := &evals[i]
		*e = carryEval{item: item, base: CarryPending, status: CarryPending}
		switch item.Table {
		case extensionTable:
			extension = e
		case "core.practice_records":
			contact = e
		}
	}
	if extension == nil || contact == nil {
		t.Fatal("fixture did not list the extension and its contact")
	}
	for _, all := range []bool{false, true} {
		seen := map[string]bool{extension.item.Key: true}
		if history := carryHistoryWith(evals, []*carryEval{extension}, nil, seen, nil, nil, all, false); len(history) != 0 {
			t.Fatalf("extension selected the contact mirror or receipt: %+v", history)
		}
	}
	seen := map[string]bool{contact.item.Key: true}
	if history := carryHistoryWith(evals, []*carryEval{contact}, nil, seen, nil, nil, false, false); len(history) != 2 {
		t.Fatalf("selecting the actual contact did not include its mirror and receipt: %+v", history)
	}
}

func TestCarryContactReservationConflictCannotBeForced(t *testing.T) {
	for _, table := range []string{"core.portable_contact_provenance", "core.portable_contact_duplicate"} {
		items := []carryEval{
			{item: CarryItem{Table: "core.practice_records", Kind: "contact", RecordID: "saved-contact"}, base: CarryPending, status: CarryPending},
			{item: CarryItem{Table: "core.practice_records", Kind: "contact", RecordID: "restored-contact", Op: CarryDeleted}, base: CarryPending, status: CarryPending},
			{item: CarryItem{Table: "core.practice_records", Kind: "email", Op: CarryDeleted,
				RestoredColumns: []string{"body"}, Restored: []string{`{"ContactID":"restored-contact"}`}}, base: CarryPending, status: CarryPending},
			{item: CarryItem{Table: "core.practice_records", Kind: "tag", Op: CarryAdded,
				SavedColumns: []string{"body"}, Saved: []string{`{"ContactID":"saved-contact","Label":"said \\"yes\\""}`}}, base: CarryPending, status: CarryPending},
			{item: CarryItem{Table: table, Op: CarryChanged, History: true, Mirror: true,
				SavedColumns: []string{"contact_id"}, Saved: []string{"saved-contact"},
				RestoredColumns: []string{"contact_id"}, Restored: []string{"restored-contact"}}, base: CarryPending, status: CarryPending},
		}
		protectPortableImportReservations(items)
		for i := range items {
			if items[i].status != CarryRefused || carryReady(&items[i], true) {
				t.Fatalf("force could carry %s across a conflicting %s reservation", items[i].item.Table, table)
			}
		}
	}
}

func TestCarryMyCaseMappingConflictChangeStaysPendingAndKeepsOwner(t *testing.T) {
	const table = "core.mycase_matter_mapping"
	cols := []string{"dataset_id", "case_id", "matter_id", "source_title", "source_practice_area", "source_opened_on", "case_conflict"}
	mapping := func(savedConflict, restoredConflict string) carryEval {
		return carryEval{item: CarryItem{Key: "map", Table: table, RecordID: "m1", Op: CarryChanged,
			KeyColumns: []string{"dataset_id", "case_id"}, Fields: []string{"case_conflict"},
			SavedColumns: cols, Saved: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02", savedConflict},
			RestoredColumns: cols, Restored: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02", restoredConflict}},
			base: CarryPending, status: CarryPending}
	}
	matter := carryEval{item: CarryItem{Key: "matter", Table: "core.practice_records", Kind: "matter", RecordID: "m1"},
		base: CarryPending, status: CarryPending}
	evals := []carryEval{mapping("t", "f"), matter}
	protectPortableImportReservations(evals)
	if evals[0].status != CarryPending || evals[1].status != CarryPending || !carryReady(&evals[0], true) {
		t.Fatalf("a conflict-only mapping change was refused or blocked its matter: %+v", evals)
	}
}

func TestCarryMyCaseMappingConflictChangeWaitingOrLeftOutIsNotBlocked(t *testing.T) {
	const table = "core.mycase_matter_mapping"
	cols := []string{"dataset_id", "case_id", "matter_id", "source_title", "source_practice_area", "source_opened_on", "case_conflict"}
	for _, tc := range []struct{ name, status string }{{"waiting", CarryWaiting}, {"left_out", CarryLeftOut}} {
		t.Run(tc.name, func(t *testing.T) {
			evals := []carryEval{
				{item: CarryItem{Key: "map", Table: table, RecordID: "m1", Op: CarryChanged,
					KeyColumns: []string{"dataset_id", "case_id"}, Fields: []string{"case_conflict"},
					SavedColumns: cols, Saved: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02", "t"},
					RestoredColumns: cols[:6], Restored: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02"}},
					base: tc.status, status: tc.status, reason: "waiting"},
				{item: CarryItem{Key: "matter", Table: "core.practice_records", Kind: "matter", RecordID: "m1"},
					base: CarryPending, status: CarryPending},
			}
			protectPortableImportReservations(evals)
			if evals[0].status != tc.status || evals[1].status != CarryPending {
				t.Fatalf("a %s conflict-only change was refused or blocked its matter: %+v", tc.name, evals)
			}
		})
	}
}

func TestCarryMyCaseMappingImmutableChangeAndPostRestoreConflictAreRefused(t *testing.T) {
	const table = "core.mycase_matter_mapping"
	cols := []string{"dataset_id", "case_id", "matter_id", "source_title", "source_practice_area", "source_opened_on", "case_conflict"}
	row := func(title, conflict string) []string {
		return []string{"dataset", "case-1", "m1", title, "Area", "2026-01-02", conflict}
	}
	for _, tc := range []struct {
		name   string
		item   CarryItem
		base   string
		fields []string
	}{
		{"immutable fact", CarryItem{Table: table, Op: CarryChanged, KeyColumns: []string{"dataset_id", "case_id"},
			SavedColumns: cols, Saved: row("New", "t"), RestoredColumns: cols, Restored: row("Old", "f")}, CarryPending, []string{"source_title", "case_conflict"}},
		{"post-restore conflict", CarryItem{Table: table, Op: CarryChanged, KeyColumns: []string{"dataset_id", "case_id"},
			SavedColumns: cols, Saved: row("Title", "t"), RestoredColumns: cols, Restored: row("Title", "f")}, CarryConflict, []string{"case_conflict"}},
		{"delete", CarryItem{Table: table, Op: CarryDeleted, KeyColumns: []string{"dataset_id", "case_id"},
			RestoredColumns: cols, Restored: row("Title", "f")}, CarryPending, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := tc.item
			it.Key, it.RecordID, it.Fields = "map", "m1", tc.fields
			evals := []carryEval{
				{item: it, base: tc.base, status: tc.base},
				{item: CarryItem{Key: "matter", Table: "core.practice_records", Kind: "matter", RecordID: "m1"},
					base: CarryPending, status: CarryPending},
			}
			protectPortableImportReservations(evals)
			if evals[0].status != CarryRefused || carryReady(&evals[0], true) || evals[1].status != CarryRefused {
				t.Fatalf("%s was not refused with its matter: %+v", tc.name, evals)
			}
		})
	}
}

func carryBlockedMapping(key, dataset string) CarryItem {
	return CarryItem{Key: key, Table: "core.mycase_matter_mapping", RecordID: dataset + "|case-1",
		History: true, Mirror: true, Op: CarryChanged, KeyColumns: []string{"dataset_id", "case_id"},
		Fields:          []string{"case_conflict"},
		SavedColumns:    []string{"dataset_id", "case_id", "matter_id", "case_conflict"},
		Saved:           []string{dataset, "case-1", "m1", "t"},
		RestoredColumns: []string{"dataset_id", "case_id", "matter_id", "case_conflict"},
		Restored:        []string{dataset, "case-1", "m1", "f"}}
}

func TestCarryConflictRestoreComesBackWithItsMatter(t *testing.T) {
	matter := CarryItem{Key: "matter", Table: "core.practice_records", Kind: "matter", RecordID: "m1", Op: CarryChanged}
	mapping := carryBlockedMapping("mapping", "dataset")
	evals := []carryEval{
		{item: matter, base: CarryPending, status: CarryPending},
		{item: mapping, base: CarryPending, status: CarryPending},
	}
	protectPortableImportReservations(evals)
	if evals[0].status != CarryPending || evals[1].status != CarryPending {
		t.Fatalf("the saved blocked state must come back with its matter: %s (%s), %s (%s)",
			evals[0].status, evals[0].reason, evals[1].status, evals[1].reason)
	}
	seen := map[string]bool{matter.Key: true}
	with := carryHistoryWith(evals, []*carryEval{&evals[0]}, nil, seen, nil, nil, false, false)
	if len(with) != 1 || with[0].item.Key != mapping.Key || !seen[mapping.Key] {
		t.Fatalf("selecting the matter did not bring back its blocked mapping: %+v", with)
	}
}

func TestCarryConflictRestoreComesBackWithItsFile(t *testing.T) {
	const dataset = "synthetic mycase dataset"
	sum := sha256.Sum256([]byte(dataset))
	digest := hex.EncodeToString(sum[:])
	evals := []carryEval{
		{item: CarryItem{Key: "file", Table: "core.files", RecordID: "file-1", Op: CarryAdded}, base: CarryPending, status: CarryPending},
		{item: CarryItem{Key: "file-receipt", Table: "core.portable_document_provenance", History: true, Mirror: true,
			Op: CarryAdded, SavedColumns: []string{"file_id", "source_system", "dataset_id", "matter_id"},
			Saved: []string{"file-1", "mycase", digest, "m1"}}, base: CarryPending, status: CarryPending},
		{item: carryBlockedMapping("mapping", dataset), base: CarryPending, status: CarryPending},
	}
	protectPortableImportReservations(evals)
	if evals[2].status != CarryPending {
		t.Fatalf("the saved blocked state was refused: %s (%s)", evals[2].status, evals[2].reason)
	}
	seen := map[string]bool{"file": true}
	with := carryHistoryWith(evals, []*carryEval{&evals[0]}, nil, seen, nil, nil, false, false)
	if len(with) != 2 || !seen["file-receipt"] || !seen["mapping"] {
		t.Fatalf("selecting the file did not bring back its receipt and blocked mapping: %+v", with)
	}
}

func TestCarryImportedMatterIncludesItsMappingAndRefusesAConflictingReservation(t *testing.T) {
	const table = "core.mycase_matter_mapping"
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, carryPR,
			"matter\tm1\t{\"ID\":\"m1\"}\t\\N", "matter\tm2\t{\"ID\":\"m2\"}\t\\N"),
		"core.matters": carryTable("core.matters", []string{"id"}, []string{"id"}, "m1", "m2"),
		table: carryTable(table, []string{"dataset_id", "case_id"},
			[]string{"dataset_id", "case_id", "matter_id"},
			"dataset\tcase-1\tm1", "dataset\tcase-2\tm2"),
	}
	items := CarryDiff(saved, CarryData{})
	evals := make([]carryEval, len(items))
	var matter, mapping *carryEval
	for i, item := range items {
		e := &evals[i]
		*e = carryEval{item: item, base: CarryPending, status: CarryPending}
		if item.Table == "core.practice_records" && item.RecordID == "m1" {
			matter = e
		}
		if item.Table == table && carryHistoryOf(item) == "m1" {
			mapping = e
		}
	}
	if matter == nil || mapping == nil || !mapping.item.History || !mapping.item.Mirror {
		t.Fatal("fixture did not pair the matter with a mapping mirror")
	}
	seen := map[string]bool{matter.item.Key: true}
	with := carryHistoryWith(evals, []*carryEval{matter}, nil, seen, nil, nil, false, false)
	if len(with) != 2 || !seen[mapping.item.Key] {
		t.Fatalf("selecting the matter must include its projection and mapping only: %+v", with)
	}
	mapping.base, mapping.status = CarryConflict, CarryConflict
	protectPortableImportReservations(evals)
	if carryReady(mapping, true) || carryReady(matter, true) {
		t.Fatal("force could bring back a matter with a conflicting source reservation")
	}
}

func TestCarryImportedMyCaseFileIncludesItsDatasetMapping(t *testing.T) {
	const dataset = "synthetic mycase dataset"
	sum := sha256.Sum256([]byte(dataset))
	digest := hex.EncodeToString(sum[:])
	mapping := func(key, datasetLabel, caseID, matterID string) carryEval {
		return carryEval{item: CarryItem{Key: key, Table: "core.mycase_matter_mapping", History: true, Mirror: true,
			Op: CarryAdded, KeyColumns: []string{"dataset_id", "case_id"},
			SavedColumns: []string{"dataset_id", "case_id", "matter_id"},
			Saved:        []string{datasetLabel, caseID, matterID}}, base: CarryPending, status: CarryPending}
	}
	for _, tc := range []struct {
		name, system string
		wantMapping  bool
	}{
		{"mycase", "mycase", true},
		{"other system", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evals := []carryEval{
				{item: CarryItem{Key: "file", Table: "core.files", RecordID: "file-1", Op: CarryAdded}, base: CarryPending, status: CarryPending},
				{item: CarryItem{Key: "file-receipt", Table: "core.portable_document_provenance", History: true, Mirror: true,
					Op: CarryAdded, SavedColumns: []string{"file_id", "source_system", "dataset_id", "matter_id"},
					Saved: []string{"file-1", tc.system, digest, "m1"}}, base: CarryPending, status: CarryPending},
				mapping("matter-link", dataset, "case-1", "m1"),
				mapping("other-dataset", "unrelated mycase dataset", "case-2", "m1"),
			}
			seen := map[string]bool{"file": true}
			with := carryHistoryWith(evals, []*carryEval{&evals[0]}, nil, seen, nil, nil, false, false)
			if !seen["file-receipt"] || seen["other-dataset"] {
				t.Fatalf("the file must carry only its own dataset's matter link: %+v", with)
			}
			if tc.wantMapping {
				if len(with) != 2 || !seen["matter-link"] {
					t.Fatalf("the file must carry its original dataset's matter link: %+v", with)
				}
			} else if seen["matter-link"] || len(with) != 1 {
				t.Fatalf("another source system must not select a MyCase matter mapping: %+v", with)
			}
		})
	}
}

func TestCarryDocumentReservationConflictBlocksItsFileAndVersion(t *testing.T) {
	evals := []carryEval{
		{item: CarryItem{Table: "core.files", RecordID: "file-1"}, base: CarryPending, status: CarryPending},
		{item: CarryItem{Table: "core.file_versions", RecordID: "version-1"}, base: CarryPending, status: CarryPending},
		{item: CarryItem{Table: "core.portable_document_version_provenance", Op: CarryAdded, History: true, Mirror: true,
			SavedColumns: []string{"file_id", "version_id"}, Saved: []string{"file-1", "version-1"}}, base: CarryConflict, status: CarryConflict},
	}
	protectPortableImportReservations(evals)
	for i := range evals {
		if evals[i].status != CarryRefused || carryReady(&evals[i], true) {
			t.Fatalf("force could bring back %s without its verified import record", evals[i].item.Table)
		}
	}
}

func TestCarryMovedImportedFileRequiresEarlierVersionAndOriginalMatter(t *testing.T) {
	evals := []carryEval{
		{item: CarryItem{Key: "file", Table: "core.files", RecordID: "file-1", Op: CarryAdded,
			SavedColumns: []string{"matter_id"}, Saved: []string{"existing-matter"}}, status: CarryPending},
		{item: CarryItem{Key: "version-1", Table: "core.file_versions", RecordID: "version-1", Op: CarryAdded}, status: CarryPending},
		{item: CarryItem{Key: "version-2", Table: "core.file_versions", RecordID: "version-2", Op: CarryAdded}, status: CarryPending},
		{item: CarryItem{Table: "core.portable_document_provenance", History: true, Op: CarryAdded,
			SavedColumns: []string{"file_id", "version_id", "matter_id"}, Saved: []string{"file-1", "version-2", "original-matter"}}},
		{item: CarryItem{Table: "core.portable_document_version_provenance", History: true, Op: CarryAdded,
			SavedColumns: []string{"file_id", "version_id"}, Saved: []string{"file-1", "version-1"}}},
		{item: CarryItem{Key: "original-matter", Table: "core.practice_records", Kind: "matter", RecordID: "original-matter", Op: CarryAdded}, status: CarryPending},
	}
	selected := []*carryEval{&evals[0], &evals[2]}
	seen := map[string]bool{"file": true, "version-2": true}
	missing := carryNeedsMissing(selected, carryNeeds(evals), seen)
	if !slices.Equal(missing, []string{"original-matter", "version-1"}) {
		t.Fatalf("selecting the moved file must require the earlier version and original matter: %v", missing)
	}
}
