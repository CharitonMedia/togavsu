package core

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestMyCaseMatterBackupRestore(t *testing.T) {
	tool := func(env, fallback string) string {
		if configured := os.Getenv(env); configured != "" {
			return configured
		}
		bin, err := exec.LookPath(fallback)
		if err != nil {
			t.Skipf("%s is unavailable", fallback)
		}
		return bin
	}
	psql, dump := tool("TOGAVSU_PSQL", "psql"), tool("TOGAVSU_PG_DUMP", "pg_dump")
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := t.Context()
	const dataset = "synthetic-mycase-restore"
	const original = "synthetic archived letter"
	entries := [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Example Estate,Probate\n"},
		{"people.csv", "MyCase ID,First Name,Last Name,Case Link IDs\n901,Avery,Example,7001\n"},
		{"Mycase-docs-backup/Cases/E/Example Estate/Correspondence/2026/Letter.txt", original},
	}
	response := postMyCaseBundle(t, d, dataset, entries)
	if response.code != http.StatusOK || !strings.Contains(response.body, "Documents filed: 1.") {
		t.Fatalf("MyCase import = %d %s", response.code, response.body)
	}
	dsn := d.cfg.DatabaseURL
	const pass = "synthetic-mycase-backup-passphrase"
	backup := &supervisor.Store{
		Dir: t.TempDir(), Passphrase: pass, Dump: supervisor.DumpCommand(dump, dsn),
		FieldKey: supervisor.DatabaseFieldKey(psql, dsn, d.cfg.Key),
		FileBytes: func(ctx context.Context, w io.Writer) error {
			_, err := d.app.Files.ExportBytes(ctx, d.adminP(), w, nil)
			return err
		},
	}
	meta, err := backup.Create(ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.app.Close(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(d.cfg.DataDir, "files")
	if err := os.Rename(root, filepath.Join(d.cfg.DataDir, "files-before-restore")); err != nil {
		t.Fatal(err)
	}
	err = backup.Restore(ctx, meta.ID, pass, func(ctx context.Context, payload supervisor.RestorePayload) error {
		if err := supervisor.ApplyProductRestore(ctx, psql, testkit.AdminURL(t), dsn, d.cfg.Key, payload); err != nil {
			return err
		}
		app, err := Open(ctx, d.cfg)
		if err != nil {
			return err
		}
		d.app = app
		handler := app.Handler()
		d.handler.Store(&handler)
		stream, err := os.Open(payload.FileBytes)
		if err != nil {
			return err
		}
		defer stream.Close()
		report, err := app.Files.RestoreBytes(ctx, d.adminP(), stream)
		if err == nil && report.Restored == 0 {
			return errors.New("restore did not recover any missing file bytes")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var matter, file, version string
	if err := d.app.Pool.QueryRow(`SELECT m.matter_id, p.file_id, p.version_id
		FROM core.mycase_matter_mapping m JOIN core.portable_document_provenance p ON p.matter_id = m.matter_id
		JOIN core.folders f ON f.id = p.folder_id
		WHERE m.dataset_id = $1 AND m.case_id = '7001' AND f.name = 'Correspondence › 2026'`, dataset).Scan(&matter, &file, &version); err != nil {
		t.Fatal(err)
	}
	parties, err := d.app.Practice.ListParties(ctx, d.adminP(), domain.ID(matter))
	if err != nil || len(parties) != 1 || parties[0].Role != "client" {
		t.Fatalf("restored client relationship = %+v, %v", parties, err)
	}
	if code, got := d.download(d.admin, file, version); code != http.StatusOK || string(got) != original {
		t.Fatalf("restored download = %d %q", code, got)
	}
	response = postMyCaseBundle(t, d, dataset, entries)
	if response.code != http.StatusOK || !strings.Contains(response.body, "Documents filed: 0. Already filed: 1.") {
		t.Fatalf("replay after restore = %d %s", response.code, response.body)
	}
}

func TestDirectMyCaseImportContinuesAfterMatterValidation(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	area, err := d.app.Practice.CreateArea(t.Context(), d.adminP(), "Required fields", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.app.Practice.CreateField(t.Context(), d.adminP(), practice.FieldDef{
		RecordType: practice.RecordMatter, Key: "required_example", Label: "Required example",
		FieldType: practice.FieldText, Required: true, PracticeAreaIDs: []domain.ID{area.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	const dataset = "synthetic-mycase-invalid-case"
	response := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,First Estate,Probate\n7002,Needs Review,Required fields\n7003,Second Estate,Probate\n"},
		{"7001/First.txt", "first original"},
		{"7003/Second.txt", "second original"},
	})
	if response.code != http.StatusOK || !strings.Contains(response.body, "Matters created: 3. Existing matters reused: 0. Documents filed: 2.") || !strings.Contains(response.body, "7002") {
		t.Fatalf("partially valid import = %d %s", response.code, response.body)
	}
}

func TestDirectMyCaseImportFilesIntoMatchingMatter(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-mycase"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Correspondence/Letter.txt", "first synthetic original"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1. Existing matters reused: 0. Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter, file, version string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	if err := d.app.Pool.QueryRow(`SELECT p.file_id, p.version_id FROM core.portable_document_provenance p
		JOIN core.folders f ON f.id = p.folder_id
		WHERE p.matter_id = $1 AND f.name = 'Correspondence' AND p.display_name = 'Letter.txt'`, matter).Scan(&file, &version); err != nil {
		t.Fatal(err)
	}
	if code, got := d.download(d.admin, file, version); code != http.StatusOK || string(got) != "first synthetic original" {
		t.Fatalf("download: %d %q", code, got)
	}
	const opaque = "\xff\x00\x80\x89raw\x1f"
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Correspondence/Letter.txt", "first synthetic original"},
		{"7001/Raw.bin", opaque},
		{"7001/Empty", ""},
		{"7001/Second.txt", "second synthetic original"},
		{"7002/NoMapping.txt", "unmatched synthetic original"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 4. Already filed: 1. Skipped: 0.") {
		t.Fatalf("split import: %d %s %s", again.code, again.loc, again.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+2 ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 4 {
		t.Fatal("the split import must reuse the matter and add only the new matched files")
	}

	for name, want := range map[string]string{"Raw.bin": opaque, "Empty": ""} {
		if err := d.app.Pool.QueryRow(`SELECT file_id, version_id FROM core.portable_document_provenance
			WHERE matter_id = $1 AND folder_id = '' AND display_name = $2`, matter, name).Scan(&file, &version); err != nil {
			t.Fatal(err)
		}
		if code, got := d.download(d.admin, file, version); code != http.StatusOK || string(got) != want {
			t.Fatalf("download %s: %d %q", name, code, got)
		}
	}

	// Updated case metadata does not prevent copying files to the saved matter.
	changed := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Open Date,Closed Date\n7001,Renamed Case,Unknown Area,TRUE,bad date,also bad\n"},
		{"7001/Third.txt", "filed using the saved case ID"},
		{"7001/Correspondence/Letter.txt", "another original at the same path"},
	})
	if changed.code != http.StatusOK || !strings.Contains(changed.body, "Existing matters reused: 1. Documents filed: 2.") ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 6 {
		t.Fatalf("matching ID with different metadata: %d %s %s", changed.code, changed.loc, changed.body)
	}
	var name, state string
	if err := d.app.Pool.QueryRow(`SELECT name, status FROM core.matters WHERE id = $1`, matter).Scan(&name, &state); err != nil {
		t.Fatal(err)
	}
	if name != "Synthetic Estate" || state != "open" {
		t.Fatalf("filing changed the local matter: name %q, state %q", name, state)
	}
}

func TestDirectMyCaseImportLinksClientAndExportsMatter(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-mycase-client"
	entries := [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Example Estate,Probate\n"},
		{"people.csv", "MyCase ID,First Name,Last Name,Case Link IDs,Billing Case Link IDs,Case Link IDs\n901,Avery,Example,,7001,7001\n902,Blair,Example,,7001,\n"},
		{"companies.csv", "MyCase ID,Company,Case Link IDs,Billing Case Link IDs\n901,Example Organization,7001,\n"},
		{"7001/Letter.txt", "original letter"},
		{"7001/Letter.txt", "different letter with the same name"},
	}
	for range 2 {
		response := postMyCaseBundle(t, d, dataset, entries)
		if response.code != http.StatusOK || strings.Contains(response.body, "A client could not be linked") {
			t.Fatalf("MyCase import = %d %s", response.code, response.body)
		}
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	parties, err := d.app.Practice.ListParties(t.Context(), d.adminP(), domain.ID(matter))
	if err != nil || len(parties) != 2 || parties[0].Role != "client" || parties[1].Role != "client" ||
		parties[0].Primary || parties[1].Primary || parties[0].ContactID == parties[1].ContactID {
		t.Fatalf("client relationships = %+v, %v", parties, err)
	}
	if got := d.count(`SELECT count(*) FROM core.mycase_contact_mapping WHERE dataset_id = $1`, dataset); got != 2 {
		t.Fatalf("contact mappings = %d, want one person and one company", got)
	}
	response := d.admin.must(http.StatusOK, "GET", "/practice/matters/"+matter+"/files/download.zip", nil)
	archive, err := zip.NewReader(strings.NewReader(response.body), int64(len(response.body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 3 || archive.File[0].Name != "matter.json" ||
		!strings.HasSuffix(archive.File[1].Name, "/Letter.txt") || !strings.HasSuffix(archive.File[2].Name, "/Letter.txt") {
		t.Fatalf("unexpected matter ZIP entries: %v", archive.File)
	}
	bodies := map[string]bool{}
	for _, member := range archive.File[1:] {
		file, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		bodies[string(body)] = true
	}
	if !bodies["original letter"] || !bodies["different letter with the same name"] {
		t.Fatal("the ZIP did not preserve both original documents")
	}
}

// The native Open Date cell the bundle reader kept reaches the matter
// unchanged through the normal create input.
func TestDirectMyCaseImportKeepsPlainOpenDate(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-opendate"
	r := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7001,Synthetic Estate,Probate,2026-01-02\n"},
	})
	if r.code != http.StatusOK || !strings.Contains(r.body, "Matters created: 1. Existing matters reused: 0.") {
		t.Fatalf("import: %d %s %s", r.code, r.loc, r.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var opened string
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: the native open date was not preserved", opened)
	}
}

// Until the installation identity is settled the direct import refuses at
// entry: a provisional identity can still be replaced, and a registration
// recovery still pending has not confirmed the provenance namespace the
// matter link and file records keep.
func TestDirectMyCaseImportRefusesUnsettledIdentity(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-unsettled"
	settled := func(provisional, recovery bool) {
		t.Helper()
		res, err := d.app.Pool.Exec(`UPDATE core.portable_installation_identity
			SET provisional = $1, registration_recovery = $2 WHERE singleton`, provisional, recovery)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("identity rows affected %d: %v", n, err)
		}
	}
	before := d.count(`SELECT count(*) FROM matters`)
	for _, flags := range [2][2]bool{{true, false}, {false, true}} {
		settled(flags[0], flags[1])
		r := postMyCaseBundle(t, d, dataset, [][2]string{
			{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
			{"7001/Letter.txt", "synthetic original"},
		})
		if r.code != http.StatusNotFound {
			t.Fatalf("provisional=%t recovery=%t: %d %s %s", flags[0], flags[1], r.code, r.loc, r.body)
		}
	}
	if d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM core.mycase_matter_mapping WHERE dataset_id = $1`, dataset) != 0 {
		t.Fatal("the refused import must not create matters or mappings")
	}
	settled(false, false)
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "synthetic original"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Matters created: 1. Existing matters reused: 0. Documents filed: 1.") {
		t.Fatalf("settled import: %d %s %s", again.code, again.loc, again.body)
	}
}

// Two originals with the same content: both are filed, and the duplicate-
// content warning is an issue on the result, not a skip or an error. A
// warning does not change the counts.
func TestDirectMyCaseImportSurfacesDuplicateContentWarnings(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-duplicate-content"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "shared synthetic content"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var firstFile string
	if err := d.app.Pool.QueryRow(`SELECT file_id FROM core.portable_document_provenance
		WHERE matter_id = $1 AND display_name = 'Letter.txt'`, matter).Scan(&firstFile); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Copy.txt", "shared synthetic content"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 1.") ||
		strings.Contains(again.body, "Skipped: 1.") || !strings.Contains(again.body, "Copy.txt") ||
		!strings.Contains(again.body, firstFile) {
		t.Fatalf("duplicate import: %d %s %s", again.code, again.loc, again.body)
	}
	if d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 2 {
		t.Fatal("the duplicate-content copy must be filed, not skipped")
	}
}

func TestDirectMyCaseImportFilesDocumentsDespiteRejectedOpenDate(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-rejected-opendate"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n" +
			"7001,Synthetic Estate,Probate,01/02/2026\n" +
			"7002,Synthetic Trust,Probate,2026-01-02\n"},
		{"7001/Rejected.txt", "filed despite an unreadable opening date"},
		{"7002/Deed.txt", "filed into the dated matter"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 2.") ||
		!strings.Contains(first.body, "Documents filed: 2.") || !strings.Contains(first.body, "Skipped: 0.") ||
		!strings.Contains(first.body, "not a YYYY-MM-DD date") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+2 {
		t.Fatal("both cases must be created, including the case with an unreadable date")
	}
	var unknownOpened string
	if err := d.app.Pool.QueryRow(`SELECT m.opened_on FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7001'`, dataset).Scan(&unknownOpened); err != nil {
		t.Fatal(err)
	}
	if unknownOpened != "" {
		t.Fatalf("the import invented an opening date: %q", unknownOpened)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7002'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var opened string
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: the dated matter lost its source date", opened)
	}

	// The already-mapped matter keeps its opening date and accepts its files.
	second := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7002,Synthetic Trust,Probate,02/01/2026\n"},
		{"7002/Second.txt", "filed despite the rejected opening date"},
	})
	if second.code != http.StatusOK || !strings.Contains(second.body, "Existing matters reused: 1.") ||
		!strings.Contains(second.body, "Documents filed: 1.") || !strings.Contains(second.body, "Skipped: 0.") {
		t.Fatalf("re-import with a rejected date: %d %s %s", second.code, second.loc, second.body)
	}
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: a rejected date must not replace the matter's date", opened)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+2 {
		t.Fatal("the re-import must not create another matter")
	}

	// The date warning leaves no persisted conflict behind: a later row
	// with a verifiable date still reuses the matter and files its documents.
	third := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7002,Synthetic Trust,Probate,2026-01-02\n"},
		{"7002/Third.txt", "filed once the row states a verifiable date"},
	})
	if third.code != http.StatusOK || !strings.Contains(third.body, "Existing matters reused: 1.") ||
		!strings.Contains(third.body, "Documents filed: 1.") {
		t.Fatalf("re-import with a verifiable date: %d %s %s", third.code, third.loc, third.body)
	}
}

// N identical originals under distinct paths on one matter: every file is
// filed and counted, but each file adds at most one duplicate diagnostic
// instead of one per visible existing match.
func TestDirectMyCaseImportBoundsDuplicateContentIssues(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-duplicate-bound"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "shared synthetic content"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Copy-A.txt", "shared synthetic content"},
		{"7001/Copy-B.txt", "shared synthetic content"},
		{"7001/Copy-C.txt", "shared synthetic content"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 3.") ||
		!strings.Contains(again.body, "already filed on this matter as file") {
		t.Fatalf("duplicate import: %d %s %s", again.code, again.loc, again.body)
	}
	if got := strings.Count(again.body, "<tr><td>7001</td>"); got != 3 {
		t.Fatalf("the import reported %d issue rows for 3 files, want one per file: %s", got, again.body)
	}
	if d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 4 {
		t.Fatal("every identical original must be filed")
	}
}

func TestDirectMyCaseImportFilesClosedCasesWithoutReopening(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-closed-rows"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02,2025-01-02\n" +
			"7002,Synthetic Appeal,Probate,MAYBE,,\n" +
			"7003,Synthetic Trust,Probate,FALSE,02/01/2026,\n" +
			"7004,Synthetic Deed,Probate,FALSE,2026-01-02,\n" +
			"7005,Synthetic Open,Probate,FALSE,,\n" +
			"7006,Synthetic No Close Date,Probate,TRUE,,\n"},
		{"7001/Closed.txt", "filed into the closed matter"},
		{"7005/Open.txt", "filed into the created matter"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 6.") ||
		!strings.Contains(first.body, "Documents filed: 2.") || !strings.Contains(first.body, "Skipped: 0.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	for _, want := range []string{
		"has no closing date",
		"Review the MyCase closed status",
		"Closed Date is not a YYYY-MM-DD date",
		"has a Closed Date without a closed status",
	} {
		if !strings.Contains(first.body, want) {
			t.Fatalf("import did not report %q: %d %s %s", want, first.code, first.loc, first.body)
		}
	}
	if d.count(`SELECT count(*) FROM matters`) != before+6 {
		t.Fatal("all cases should be created")
	}
	if d.count(`SELECT count(*) FROM core.mycase_matter_mapping link
		JOIN core.matters m ON m.id = link.matter_id
		JOIN core.mycase_needs_review review ON review.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7002'
		  AND m.status = 'on_hold' AND review.field = 'status' AND review.source_value = 'MAYBE' `, dataset) != 1 {
		t.Fatal("expected the case with unknown closed status to be saved on hold and flagged")
	}

	var status, closedOn string
	if err := d.app.Pool.QueryRow(`SELECT m.status, m.closed_on FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7001'`, dataset).Scan(&status, &closedOn); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || closedOn != "2026-01-02" {
		t.Fatalf("imported lifecycle: status %q, closed on %q", status, closedOn)
	}

	// A later ZIP can add a file to that closed matter without reopening it.
	second := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Second.txt", "filed into the existing closed matter"},
	})
	if second.code != http.StatusOK || !strings.Contains(second.body, "Documents filed: 1.") {
		t.Fatalf("linked closed matter: %d %s %s", second.code, second.loc, second.body)
	}
	if got := d.count(`SELECT count(*) FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7001' AND m.status = 'closed'`, dataset); got != 1 {
		t.Fatal("the file import reopened the linked matter")
	}
}

func TestDirectMyCaseImportPreservesBillingTypes(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-billing"
	result := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Billing Type\n" +
			"7001,Synthetic Fixed,Probate,Flat Fee\n" +
			"7002,Synthetic Contingent,Probate,Contingency\n" +
			"7003,Synthetic Volunteer,Probate,Pro Bono\n" +
			"7004,Synthetic Unknown,Probate,Unrecognized\n" +
			"7005,Synthetic Blank,Probate,\n"},
	})
	if result.code != http.StatusOK || !strings.Contains(result.body, "Matters created: 5.") ||
		!strings.Contains(result.body, "blank or unsupported Billing Type") {
		t.Fatalf("billing import: %d %s", result.code, result.body)
	}
	review := d.admin.do("GET", dashboard.MyCaseImportPath, nil)
	if review.code != http.StatusOK || !strings.Contains(review.body, "Needs review") || !strings.Contains(review.body, "Unrecognized") {
		t.Fatal("expected the saved billing review on a separate request")
	}
	for id, want := range map[string]string{"7001": "flat", "7002": "contingency", "7003": "pro_bono", "7004": "", "7005": ""} {
		var got string
		err := d.app.Pool.QueryRow(`SELECT m.billing_type FROM core.matters m
			JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
			WHERE link.dataset_id = $1 AND link.case_id = $2`, dataset, id).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("case %s billing type %q, error %v, want %q", id, got, err, want)
		}
	}
}

func TestDirectMyCaseImportFilesClosedMattersWithIncompleteDates(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-closed-timeline"
	before := d.count(`SELECT count(*) FROM matters`)
	r := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02,\n" +
			"7002,Synthetic Appeal,Probate,TRUE,2020-01-02,2021-01-02\n" +
			"7003,Synthetic Trust,Probate,FALSE,,2026-01-02\n"},
		{"7001/Closed.txt", "filed into the closed matter"},
		{"7002/Closed.txt", "filed into the closed matter"},
		{"7003/Open.txt", "filed into the open matter"},
	})
	if r.code != http.StatusOK || !strings.Contains(r.body, "Matters created: 3.") ||
		!strings.Contains(r.body, "Documents filed: 3.") || !strings.Contains(r.body, "Skipped: 0.") {
		t.Fatalf("import: %d %s %s", r.code, r.loc, r.body)
	}
	if !strings.Contains(r.body, "before its Open Date") {
		t.Fatalf("import did not report the reversed date: %s", r.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+3 {
		t.Fatal("all cases must be created regardless of dates")
	}
	for _, want := range []struct{ id, opened, closed string }{
		{"7001", "", "2026-01-02"},
		{"7002", "2021-01-02", ""},
	} {
		var state, opened, closed string
		if err := d.app.Pool.QueryRow(`SELECT m.status, m.opened_on, m.closed_on FROM core.matters m
			JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
			WHERE link.dataset_id = $1 AND link.case_id = $2`, dataset, want.id).Scan(&state, &opened, &closed); err != nil {
			t.Fatal(err)
		}
		if state != "closed" || opened != want.opened || closed != want.closed {
			t.Fatalf("case %s: status %q, opening date %q, closing date %q", want.id, state, opened, closed)
		}
	}
	var status string
	if err := d.app.Pool.QueryRow(`SELECT m.status FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7003'`, dataset).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("sibling matter status %q", status)
	}
}

func TestDirectMyCaseImportRechecksAdministratorBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, update string
	}{
		{"deactivated", `UPDATE core.users SET active = 0 WHERE id = $1`},
		{"demoted", `UPDATE core.users SET roles = '["staff"]' WHERE id = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDocs(t, func(c *Config) { c.NoBackground = true })
			principal := d.adminCaller().Principal
			before := d.count(`SELECT count(*) FROM matters`)
			if _, err := d.app.Pool.Exec(tc.update, principal.UserID); err != nil {
				t.Fatal(err)
			}
			body, contentType := myCaseBundleForm(t, d.admin.csrf, "synthetic-admin-recheck", [][2]string{
				{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
				{"7001/Letter.txt", "synthetic original"},
			})
			req := httptest.NewRequest(http.MethodPost, dashboard.MyCaseImportPath, bytes.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			_, err := d.app.importMyCase(req, principal)
			var apiErr *domain.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != domain.CodeForbidden {
				t.Fatalf("stale administrator was not refused: %v", err)
			}
			if d.count(`SELECT count(*) FROM matters`) != before ||
				d.count(`SELECT count(*) FROM core.mycase_matter_mapping WHERE dataset_id = 'synthetic-admin-recheck'`) != 0 {
				t.Fatal("stale administrator left a matter or source mapping")
			}
		})
	}
}

func postMyCaseBundle(t *testing.T, d *docs, dataset string, members [][2]string) resp {
	t.Helper()
	body, contentType := myCaseBundleForm(t, d.admin.csrf, dataset, members)
	return d.admin.raw("POST", dashboard.MyCaseImportPath, body, "Content-Type", contentType, "X-CSRF-Token", "")
}

func myCaseBundleForm(t *testing.T, csrf, dataset string, members [][2]string) ([]byte, string) {
	t.Helper()
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for _, member := range members {
		part, err := z.Create(member[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(member[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("csrf", csrf); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("source_dataset_id", dataset); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("archive", "mycase.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), form.FormDataContentType()
}
