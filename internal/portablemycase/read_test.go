package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestBackupPreservesCellsWithoutMapping(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"Clients.csv":        readTestdata(t, "clients.csv"),
		"Cases.csv":          readTestdata(t, "cases.csv"),
		"Documents.csv":      readTestdata(t, "documents.csv"),
		"Trust activity.csv": readTestdata(t, "trust_activity.csv"),
		"credentials.csv":    "token\nnot-a-secret\n",
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != "partial" {
		t.Fatalf("completeness %q", result.Completeness)
	}
	if len(result.Contacts) != 2 || len(result.Matters) != 2 || len(result.Companies) != 0 {
		t.Fatalf("contacts %d matters %d companies %d", len(result.Contacts), len(result.Matters), len(result.Companies))
	}
	contact := result.Contacts[0]
	if contact.Member != "Clients" || contact.Row != 1 || contact.Cells[0] != (Cell{Header: "First Name", Value: "Ada"}) {
		t.Fatalf("contact row %+v", contact)
	}
	if contact.Cells[1].Value != "Lovelace" || contact.Cells[2].Value != "ada@example.test" {
		t.Fatalf("contact cells %+v", contact.Cells)
	}
	blank := result.Matters[1].Cells
	if blank[0].Value != "=cmd" || blank[3].Value != "-12.50" {
		t.Fatalf("matter cells %+v", blank)
	}
	var trust Row
	var documents int
	for _, row := range result.Other {
		switch row.Member {
		case "Trust activity":
			trust = row
		case "Documents":
			documents++
		default:
			t.Fatalf("unexpected other member %q", row.Member)
		}
	}
	if trust.Cells[1] != (Cell{Header: "Amount", Value: "12.50"}) || documents != 1 {
		t.Fatalf("trust %+v documents %d", trust, documents)
	}
	encoded := mustJSON(t, result)
	for _, forbidden := range []string{`"id"`, `"given_name"`, `"minor_units"`, `"cents"`, `"ledger"`} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("result contains %s", forbidden)
		}
	}
	assertField(t, result, kindUnsupported, "Trust activity", "", "creates no ledger entries")
	assertField(t, result, kindUnsupported, "Documents", "", "original bytes are not in the backup")
	assertField(t, result, kindUnsupported, "Clients", "First Name", "does not define this column")
	assertField(t, result, kindUnsupported, "Cases", "Outstanding Balance", "does not define this column")
	assertField(t, result, kindUnsupported, "Cases", "Case/Matter Name", "formula prefix")
	assertField(t, result, kindMissing, "Clients", "", "native source id")
	assertField(t, result, kindMissing, "Account activity", "", "absent")
	assertField(t, result, kindMissing, "", "", "linked emails")
	assertField(t, result, kindUnsupported, "credentials.csv", "", "not one of the files")
	if strings.Contains(encoded, "not-a-secret") {
		t.Fatal("unrecognized member was parsed")
	}
}

func TestStandaloneExportsDoNotInventBackupGaps(t *testing.T) {
	contacts, err := ReadContactsExport(context.Background(), strings.NewReader(readTestdata(t, "clients.csv")))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := ReadCasesExport(context.Background(), strings.NewReader("\uFEFF"+readTestdata(t, "cases.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(contacts.Contacts) != 2 || len(contacts.Matters) != 0 || len(cases.Matters) != 2 || len(cases.Contacts) != 0 {
		t.Fatalf("contacts %+v cases %+v", contacts.Contacts, cases.Matters)
	}
	if cases.Matters[0].Cells[0].Header != "Case/Matter Name" {
		t.Fatalf("header %q", cases.Matters[0].Cells[0].Header)
	}
	for _, result := range []Result{contacts, cases} {
		if finding(result, kindMissing, "Trust activity") != nil {
			t.Fatal("standalone export reported a backup member missing")
		}
		assertField(t, result, kindMissing, "", "", "no column headers")
		assertField(t, result, kindUnsupported, "", "", "writes no contacts")
	}
}

func TestCompaniesStaySeparateAndBadCellsAreDropped(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"Companies.csv": "Company\nSynthetic Firm\n",
		"flat-fees.csv": "Name,Amount\nRetainer,1.00\n",
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Companies) != 1 || result.Companies[0].Cells[0].Value != "Synthetic Firm" || len(result.Contacts) != 0 {
		t.Fatalf("companies %+v contacts %+v", result.Companies, result.Contacts)
	}
	if len(result.Other) != 1 || result.Other[0].Member != "Flat fees" {
		t.Fatalf("flat fees %+v", result.Other)
	}

	blank, err := ReadContactsExport(context.Background(), strings.NewReader("Name,\nAda,Lovelace\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(blank.Contacts) != 0 {
		t.Fatal("accepted a blank header")
	}
	assertField(t, blank, kindMalformed, "Contacts", "", "blank or non-UTF-8")

	mixed, err := ReadContactsExport(context.Background(), strings.NewReader("Name\n\xff\nGrace\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(mixed.Contacts) != 1 || mixed.Contacts[0].Row != 2 || mixed.Contacts[0].Cells[0].Value != "Grace" {
		t.Fatalf("kept rows %+v", mixed.Contacts)
	}
	assertField(t, mixed, kindMalformed, "Contacts", "Name", "not UTF-8")

	var buffer bytes.Buffer
	archiveWriter := zip.NewWriter(&buffer)
	writeZip(t, archiveWriter, "Cases.csv", "Name\nOne\n", 0)
	writeZip(t, archiveWriter, "cases.CSV", "Name\nTwo\n", 0)
	if err := archiveWriter.Close(); err != nil {
		t.Fatal(err)
	}
	reader := bytes.NewReader(buffer.Bytes())
	_, err = ReadBackup(context.Background(), reader, reader.Size())
	if err == nil || !strings.Contains(err.Error(), "duplicate mycase backup area") {
		t.Fatalf("got %v", err)
	}
}

func TestMalformedCSVIsReported(t *testing.T) {
	broken, err := ReadContactsExport(context.Background(), strings.NewReader(readTestdata(t, "broken_clients.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(broken.Contacts) != 0 {
		t.Fatalf("mapped %d contacts from a broken file", len(broken.Contacts))
	}
	assertField(t, broken, kindMalformed, "Contacts", "", "parsing stopped")

	short, err := ReadCasesExport(context.Background(), strings.NewReader("Name,Number\nOnly one\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(short.Matters) != 0 {
		t.Fatalf("kept a short row: %+v", short.Matters)
	}
	assertField(t, short, kindMalformed, "Cases", "", "wrong number of fields")

	repeated, err := ReadContactsExport(context.Background(), strings.NewReader("Email,Email\nada@example.test,ada@example.test\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated.Contacts) != 0 {
		t.Fatal("accepted a repeated header")
	}
	assertField(t, repeated, kindMalformed, "Contacts", "Email", "repeats a column")

	empty, err := ReadContactsExport(context.Background(), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	assertField(t, empty, kindMalformed, "Contacts", "", "no header row")
}

func TestBackupRejectsUnsafeMembers(t *testing.T) {
	cases := []struct {
		name string
		file string
		mode os.FileMode
		want string
	}{
		{name: "parent segment", file: "../Cases.csv", want: "invalid mycase backup member"},
		{name: "nested path", file: "export/Cases.csv", want: "invalid mycase backup member"},
		{name: "duplicate path", file: "Cases.csv", want: "duplicate mycase backup member"},
		{name: "symbolic link", file: "Cases.csv", mode: os.ModeSymlink, want: "invalid mycase backup member"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buffer bytes.Buffer
			archive := zip.NewWriter(&buffer)
			writeZip(t, archive, "Cases.csv", "Name\nSynthetic\n", 0)
			writeZip(t, archive, tc.file, "Name\nSynthetic\n", tc.mode)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(buffer.Bytes())
			_, err := ReadBackup(context.Background(), reader, reader.Size())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUnderscoreMemberNameMatchesDocumentedArea(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"account_activity.csv": "Date,Amount\n2026-01-02,1.00\n",
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Other) != 1 || result.Other[0].Member != "Account activity" {
		t.Fatalf("other rows %+v", result.Other)
	}
	if hasAbsent(result, "Account activity") {
		t.Fatal("normalized member was also reported absent")
	}
	assertField(t, result, kindUnsupported, "Account activity", "", "creates no ledger entries")
}

func hasAbsent(result Result, member string) bool {
	for _, item := range result.Findings {
		if item.Kind == kindMissing && item.Member == member && strings.Contains(item.Detail, "absent") {
			return true
		}
	}
	return false
}

func TestDocumentedAreaWithWrongTypeIsNotParsed(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"Cases.txt": "\"broken",
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matters) != 0 {
		t.Fatal("parsed a non-csv case file")
	}
	assertField(t, result, kindUnsupported, "Cases", "Cases.txt", "not a .csv member")
	if finding(result, kindMalformed, "Cases") != nil {
		t.Fatal("non-csv member was parsed as csv")
	}
}

func TestReadLimitsAndCancellation(t *testing.T) {
	previousBytes, previousRows := maxMemberBytes, maxRows
	t.Cleanup(func() {
		maxMemberBytes = previousBytes
		maxRows = previousRows
	})
	maxMemberBytes = 8
	_, err := ReadContactsExport(context.Background(), strings.NewReader("Name\nSynthetic matter\n"))
	if !errors.Is(err, errMemberTooLarge) {
		t.Fatalf("got %v, want size limit", err)
	}
	maxMemberBytes = previousBytes
	maxRows = 1
	_, err = ReadContactsExport(context.Background(), strings.NewReader("Name\nOne\nTwo\n"))
	if !errors.Is(err, errTooManyRows) {
		t.Fatalf("got %v, want row limit", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	empty := bytes.NewReader(nil)
	_, err = ReadBackup(ctx, empty, empty.Size())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	_, err = ReadCasesExport(ctx, strings.NewReader("Name\nSynthetic\n"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}

func TestBackupOpenFailure(t *testing.T) {
	reader := bytes.NewReader([]byte("not a zip"))
	_, err := ReadBackup(context.Background(), reader, reader.Size())
	if err == nil || !strings.Contains(err.Error(), "open mycase backup") {
		t.Fatalf("got %v", err)
	}
}

func zipMembers(t *testing.T, members map[string]string) *bytes.Reader {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, body := range members {
		writeZip(t, archive, name, body, 0)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buffer.Bytes())
}

func writeZip(t *testing.T, archive *zip.Writer, name, body string, mode os.FileMode) {
	t.Helper()
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(mode | 0o600)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, body); err != nil {
		t.Fatal(err)
	}
}

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func mustJSON(t *testing.T, result Result) string {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func assertField(t *testing.T, result Result, kind, member, field, detail string) {
	t.Helper()
	for _, item := range result.Findings {
		if item.Kind == kind && item.Member == member && item.Field == field && strings.Contains(item.Detail, detail) {
			return
		}
	}
	t.Fatalf("missing %s finding member %q field %q detail %q in %+v", kind, member, field, detail, result.Findings)
}

func finding(result Result, kind, detail string) *Finding {
	for i := range result.Findings {
		item := &result.Findings[i]
		if item.Kind == kind && strings.Contains(item.Detail, detail) {
			return item
		}
	}
	return nil
}
