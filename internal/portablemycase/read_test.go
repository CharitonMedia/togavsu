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

func TestNativeBackupMapsVerifiedContactFields(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"people.csv":         readTestdata(t, "people.csv"),
		"companies.csv":      readTestdata(t, "companies.csv"),
		"cases.csv":          readTestdata(t, "cases.csv"),
		"documents.csv":      readTestdata(t, "documents.csv"),
		"Trust activity.csv": readTestdata(t, "trust_activity.csv"),
		"credentials.csv":    "token\nnot-a-secret\n",
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if result.Completeness != completenessPartial {
		t.Fatalf("completeness %q", result.Completeness)
	}
	if len(result.Contacts) != 1 || len(result.Companies) != 1 || len(result.Matters) != 1 {
		t.Fatalf("contacts %d companies %d matters %d", len(result.Contacts), len(result.Companies), len(result.Matters))
	}
	contact := result.Contacts[0]
	if contact.SourceID != "MC-1001" || *contact.GivenName != "Rowan" || *contact.MiddleName != "Quill" || *contact.FamilyName != "Example" {
		t.Fatalf("contact %+v", contact)
	}
	if *contact.WorkPhone != "555-0101" || *contact.HomePhone != "555-0102" || *contact.MobilePhone != "555-0103" || *contact.Archived != "no" {
		t.Fatalf("contact fields %+v", contact)
	}
	if result.Companies[0].SourceID != "MC-3001" || *result.Companies[0].Name != "Example Workshop" || *result.Companies[0].Archived != "no" {
		t.Fatalf("company %+v", result.Companies[0])
	}
	if result.Matters[0].SourceID != "MC-2001" {
		t.Fatalf("matter %+v", result.Matters[0])
	}
	if !hasUnresolved(result, areaContacts, kindRelationship, 5) {
		t.Fatal("person company position was dropped")
	}
	if !hasUnresolved(result, areaMatters, kindUnresolvedCol, 2) || !hasUnresolved(result, areaMatters, kindUnresolvedCol, 3) {
		t.Fatal("case column positions were dropped")
	}
	if !hasUnresolved(result, areaMatters, kindHeaderRepeated, 4) || !hasUnresolved(result, areaMatters, kindHeaderRepeated, 7) {
		t.Fatal("repeated attorney positions were dropped")
	}
	assertFinding(t, result, kindHeaderRepeated, areaMatters, 0, 4)
	assertFinding(t, result, kindHeaderRepeated, areaMatters, 0, 5)
	assertFinding(t, result, kindBytesAbsent, areaDocuments, 0, 0)
	assertFinding(t, result, kindLedgerUnposted, areaTrustActivity, 0, 0)
	if finding(result, kindMemberUnknown, "") == nil {
		t.Fatal("unrecognized member was not reported")
	}
	assertFinding(t, result, kindAreaAbsent, areaAccountActivity, 0, 0)
	assertFinding(t, result, kindWritesNone, "", 0, 0)
	encoded := mustJSON(t, result)
	for _, leaked := range []string{"Unverified Shop", "2026-01-02", "Example Area", "North", "South", "East", "West", "synthetic.pdf", "deposit", "12.50", "not-a-secret", "credentials", "Lead Attorney", "First Name", "people.csv"} {
		if strings.Contains(encoded, leaked) {
			t.Fatalf("result leaked %q", leaked)
		}
	}
	if !strings.Contains(encoded, "MC-1001") || !strings.Contains(encoded, "Example Workshop") {
		t.Fatal("mapped source text missing")
	}
}

func TestPublicVariantAndAmbiguousHeaders(t *testing.T) {
	clients, err := ReadContactsExport(context.Background(), strings.NewReader("\uFEFF"+readTestdata(t, "people.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(clients.Contacts) != 1 || clients.Contacts[0].SourceID != "MC-1001" {
		t.Fatalf("public contacts %+v", clients.Contacts)
	}
	ambiguous, err := ReadContactsExport(context.Background(), strings.NewReader(readTestdata(t, "people_ambiguous.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(ambiguous.Contacts) != 1 {
		t.Fatalf("contacts %+v", ambiguous.Contacts)
	}
	contact := ambiguous.Contacts[0]
	if contact.SourceID != "MC-1002" || contact.GivenName != nil || *contact.FamilyName != "Example" {
		t.Fatalf("ambiguous contact %+v", contact)
	}
	if !hasUnresolved(ambiguous, areaContacts, kindHeaderAmbiguous, 2) || !hasUnresolved(ambiguous, areaContacts, kindHeaderAmbiguous, 3) {
		t.Fatal("ambiguous name positions were dropped")
	}
	assertFinding(t, ambiguous, kindHeaderAmbiguous, areaContacts, 0, 2)
	assertFinding(t, ambiguous, kindHeaderAmbiguous, areaContacts, 0, 3)
	encoded := mustJSON(t, ambiguous)
	for _, leaked := range []string{"First Name", "Left", "Right"} {
		if strings.Contains(encoded, leaked) {
			t.Fatalf("result leaked %q", leaked)
		}
	}
	if !strings.Contains(encoded, "MC-1002") {
		t.Fatal("mapped source id missing")
	}
}

func TestRepeatedAndMissingIDsAreNotReplaced(t *testing.T) {
	result, err := ReadCasesExport(context.Background(), strings.NewReader(readTestdata(t, "cases_repeated_id.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matters) != 0 {
		t.Fatalf("matters %+v", result.Matters)
	}
	assertFinding(t, result, kindIDRepeated, areaMatters, 1, 0)
	assertFinding(t, result, kindIDRepeated, areaMatters, 2, 0)
	assertFinding(t, result, kindIDMissing, areaMatters, 3, 0)
	if strings.Contains(mustJSON(t, result), "MC-2002") {
		t.Fatal("repeated source id was kept")
	}
	blank, err := ReadContactsExport(context.Background(), strings.NewReader("First Name,Last Name\nRowan,Example\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(blank.Contacts) != 0 {
		t.Fatalf("invented contact %+v", blank.Contacts)
	}
	assertFinding(t, blank, kindIDColumnMissing, areaContacts, 0, 0)
}

func TestMalformedRowsAndUnsafeMembers(t *testing.T) {
	broken, err := ReadContactsExport(context.Background(), strings.NewReader(readTestdata(t, "broken_clients.csv")))
	if err != nil {
		t.Fatal(err)
	}
	if len(broken.Contacts) != 0 {
		t.Fatalf("contacts %+v", broken.Contacts)
	}
	assertFinding(t, broken, kindParseStopped, areaContacts, 1, 0)
	if strings.Contains(mustJSON(t, broken.Findings), "Ada") {
		t.Fatal("parse error echoed a cell")
	}

	short, err := ReadCasesExport(context.Background(), strings.NewReader("MyCase ID,Open Date\nMC-1\nMC-2,2026-01-02\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(short.Matters) != 1 || short.Matters[0].SourceID != "MC-2" || short.Matters[0].Row != 2 {
		t.Fatalf("matters %+v", short.Matters)
	}
	assertFinding(t, short, kindRowWidth, areaMatters, 1, 0)

	empty, err := ReadContactsExport(context.Background(), strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	assertFinding(t, empty, kindNoHeader, areaContacts, 0, 0)

	mixed, err := ReadContactsExport(context.Background(), strings.NewReader("MyCase ID,First Name\nMC-9,\xff\nMC-8,Quinn\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(mixed.Contacts) != 2 {
		t.Fatalf("contacts %+v", mixed.Contacts)
	}
	assertFinding(t, mixed, kindCellNotUTF8, areaContacts, 1, 2)

	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	writeZip(t, archive, "cases.csv", "MyCase ID\nMC-1\n", 0)
	writeZip(t, archive, "Cases.csv", "MyCase ID\nMC-2\n", 0)
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	reader := bytes.NewReader(buffer.Bytes())
	_, err = ReadBackup(context.Background(), reader, reader.Size())
	if err == nil || err.Error() != "duplicate mycase backup area matters" {
		t.Fatalf("got %v", err)
	}

	nested := zipMembers(t, map[string]string{"export/cases.csv": "MyCase ID\nMC-1\n"})
	_, err = ReadBackup(context.Background(), nested, int64(nested.Len()))
	if err == nil || strings.Contains(err.Error(), "export") || !strings.Contains(err.Error(), "invalid mycase backup member") {
		t.Fatalf("got %v", err)
	}
}

func TestBackupRejectsUnsafeMembers(t *testing.T) {
	cases := []struct {
		name string
		file string
		mode os.FileMode
		want string
	}{
		{name: "parent segment", file: "../cases.csv", want: "invalid mycase backup member"},
		{name: "duplicate path", file: "cases.csv", want: "duplicate mycase backup member"},
		{name: "symbolic link", file: "notes.csv", mode: os.ModeSymlink, want: "invalid mycase backup member"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buffer bytes.Buffer
			archive := zip.NewWriter(&buffer)
			writeZip(t, archive, "cases.csv", "MyCase ID\nMC-1\n", 0)
			writeZip(t, archive, tc.file, "MyCase ID\nMC-1\n", tc.mode)
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(buffer.Bytes())
			_, err := ReadBackup(context.Background(), reader, reader.Size())
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDocumentedAreaWithWrongTypeIsNotParsed(t *testing.T) {
	archive := zipMembers(t, map[string]string{"cases.txt": "\"broken"})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matters) != 0 {
		t.Fatal("parsed a non-csv case file")
	}
	assertFinding(t, result, kindMemberNotCSV, areaMatters, 0, 1)
	if finding(result, kindMalformed, areaMatters) != nil || finding(result, kindParseStopped, areaMatters) != nil {
		t.Fatal("non-csv member was parsed")
	}
	if strings.Contains(mustJSON(t, result.Findings), "cases.txt") {
		t.Fatal("finding echoed the member name")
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
	assertFinding(t, result, kindLedgerUnposted, areaAccountActivity, 0, 0)
	if finding(result, kindAreaAbsent, areaAccountActivity) != nil {
		t.Fatal("normalized member was also reported absent")
	}
	if strings.Contains(mustJSON(t, result.Findings), "Amount") {
		t.Fatal("finding echoed a header")
	}
}

func TestAggregateBudgetAndCancellation(t *testing.T) {
	one, err := ReadContactsExport(context.Background(), strings.NewReader(readTestdata(t, "people.csv")))
	if err != nil {
		t.Fatal(err)
	}
	previous := maxRetained
	t.Cleanup(func() { maxRetained = previous })
	maxRetained = retained(&one)
	archive := zipMembers(t, map[string]string{
		"people.csv":    readTestdata(t, "people.csv"),
		"companies.csv": readTestdata(t, "companies.csv"),
	})
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if !errors.Is(err, errRetainedLimit) {
		t.Fatalf("got %v, want retained limit", err)
	}
	if len(result.Contacts) != 0 || len(result.Companies) != 0 || len(result.Unresolved) != 0 || len(result.Findings) != 0 {
		t.Fatal("budget failure returned a partial result")
	}
	if strings.Contains(err.Error(), "Unverified Shop") || strings.Contains(err.Error(), "MC-1001") {
		t.Fatal("budget error echoed source text")
	}

	ctx, cancel := context.WithCancel(context.Background())
	result, err = ReadContactsExport(ctx, &cancelReader{reader: strings.NewReader(readTestdata(t, "people.csv")), cancel: cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	if len(result.Contacts) != 0 || len(result.Findings) != 0 || len(result.Unresolved) != 0 {
		t.Fatal("canceled read returned a partial result")
	}
	empty := bytes.NewReader(nil)
	canceled, cancelBackup := context.WithCancel(context.Background())
	cancelBackup()
	result, err = ReadBackup(canceled, empty, empty.Size())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	if len(result.Findings) != 0 {
		t.Fatal("canceled backup returned diagnostics")
	}
}

type cancelReader struct {
	reader io.Reader
	cancel context.CancelFunc
}

func (r *cancelReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.cancel()
	return n, err
}

func TestWideMalformedMemberAndSeveralValidMembers(t *testing.T) {
	previousRetained, previousDecoded := maxRetained, maxDecoded
	t.Cleanup(func() {
		maxRetained = previousRetained
		maxDecoded = previousDecoded
	})
	maxRetained = 4
	var wide strings.Builder
	for column := 0; column < 30; column++ {
		if column > 0 {
			wide.WriteByte(',')
		}
		wide.WriteString("X")
	}
	wide.WriteString("\nonly\n")
	result, err := ReadContactsExport(context.Background(), strings.NewReader(wide.String()))
	if !errors.Is(err, errRetainedLimit) {
		t.Fatalf("got %v, want retained limit", err)
	}
	if len(result.Contacts) != 0 || len(result.Unresolved) != 0 || len(result.Findings) != 0 {
		t.Fatal("wide member returned a partial result")
	}
	if strings.Contains(err.Error(), "only") || strings.Contains(err.Error(), "X") {
		t.Fatal("wide member error echoed input")
	}
	maxRetained = 3
	var malformed strings.Builder
	malformed.WriteString("MyCase ID\n")
	for row := 0; row < 8; row++ {
		malformed.WriteString("a,b\n")
	}
	result, err = ReadContactsExport(context.Background(), strings.NewReader(malformed.String()))
	if !errors.Is(err, errRetainedLimit) {
		t.Fatalf("got %v, want retained limit", err)
	}
	if len(result.Findings) != 0 || len(result.Contacts) != 0 {
		t.Fatal("malformed member returned a partial result")
	}

	maxRetained = previousRetained
	people := readTestdata(t, "people.csv")
	companies := readTestdata(t, "companies.csv")
	maxDecoded = int64(len(people))
	one, err := ReadContactsExport(context.Background(), strings.NewReader(people))
	if err != nil || len(one.Contacts) != 1 {
		t.Fatalf("first member: %v %+v", err, one.Contacts)
	}
	archive := zipMembers(t, map[string]string{"people.csv": people, "companies.csv": companies})
	result, err = ReadBackup(context.Background(), archive, int64(archive.Len()))
	if !errors.Is(err, errDecodedLimit) {
		t.Fatalf("got %v, want decoded limit", err)
	}
	if len(result.Contacts) != 0 || len(result.Companies) != 0 || len(result.Findings) != 0 {
		t.Fatal("decoded limit returned a partial result")
	}
	if strings.Contains(err.Error(), "Unverified Shop") || strings.Contains(err.Error(), "Example Workshop") {
		t.Fatal("decoded limit echoed input")
	}

	maxDecoded = previousDecoded
	archive = zipMembers(t, map[string]string{"people.csv": people, "companies.csv": companies})
	result, err = ReadBackup(context.Background(), archive, int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Contacts) != 1 || len(result.Companies) != 1 {
		t.Fatalf("contacts %d companies %d", len(result.Contacts), len(result.Companies))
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
	_, err = ReadContactsExport(context.Background(), strings.NewReader("MyCase ID\nMC-1\nMC-2\n"))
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
	_, err = ReadCasesExport(ctx, strings.NewReader("MyCase ID\nMC-1\n"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}

func TestQuoteErrorDoesNotHideReadFailure(t *testing.T) {
	result, err := ReadCasesExport(context.Background(), &oneShot{data: "MyCase ID\nMC-1\nx\"", err: io.ErrUnexpectedEOF})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v, want truncated read", err)
	}
	if len(result.Matters) != 0 || len(result.Findings) != 0 || len(result.Unresolved) != 0 {
		t.Fatal("quote error published rows from a failed read")
	}
	if strings.Contains(err.Error(), "MC-1") {
		t.Fatal("truncated read echoed a source id")
	}
}

type oneShot struct {
	data string
	err  error
	sent bool
}

func (o *oneShot) Read(p []byte) (int, error) {
	if o.sent {
		return 0, io.EOF
	}
	o.sent = true
	return copy(p, o.data), o.err
}

func TestReadErrorAfterRowsReturnsNoRows(t *testing.T) {
	const text = "MyCase ID\nMC-5501\nMC-5502\n"
	stop := strings.Index(text, "\n")
	stop = stop + 1 + strings.Index(text[stop+1:], "\n") + 1
	result, err := ReadContactsExport(context.Background(), &stopAfter{data: text, stop: stop})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v, want truncated read", err)
	}
	if len(result.Contacts) != 0 || len(result.Findings) != 0 {
		t.Fatal("truncated read returned a partial result")
	}
	if strings.Contains(err.Error(), "MC-5501") {
		t.Fatal("truncated read echoed a source id")
	}
}

type stopAfter struct {
	data string
	stop int
	n    int
}

func (s *stopAfter) Read(p []byte) (int, error) {
	if s.n >= s.stop {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, s.data[s.n:s.stop])
	s.n += n
	if s.n >= s.stop {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func TestSyntaxStopStillChecksZipChecksum(t *testing.T) {
	const body = "MyCase ID\nMC-7701\n\"broken\nunread-tail,still,present\n"
	archive := zipWithBadCRC(t, "cases.csv", body)
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("got %v, want checksum error", err)
	}
	if len(result.Matters) != 0 || len(result.Findings) != 0 {
		t.Fatal("syntax stop hid a checksum failure")
	}
	if strings.Contains(err.Error(), "MC-7701") || strings.Contains(err.Error(), "unread-tail") {
		t.Fatal("checksum error echoed unread source text")
	}
	header := zipWithBadCRC(t, "cases.csv", "\"broken\nunread-tail,still,present\n")
	result, err = ReadBackup(context.Background(), header, int64(header.Len()))
	if !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("got %v, want checksum error after a bad header", err)
	}
	if len(result.Matters) != 0 || len(result.Findings) != 0 {
		t.Fatal("bad header hid a checksum failure")
	}

	good := zipMembers(t, map[string]string{"cases.csv": "MyCase ID\nMC-7702\n\"broken\n"})
	kept, err := ReadBackup(context.Background(), good, int64(good.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(kept.Matters) != 1 || kept.Matters[0].SourceID != "MC-7702" {
		t.Fatalf("syntax with a valid checksum dropped the mapped row: %+v", kept.Matters)
	}
	assertFinding(t, kept, kindParseStopped, areaMatters, 2, 0)
}

func TestEarlierMemberDroppedWhenLaterChecksumFails(t *testing.T) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	writeZip(t, archive, "people.csv", readTestdata(t, "people.csv"), 0)
	writeZip(t, archive, "trust activity.csv", "Date\n2026-01-02\n", 0)
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buffer.Bytes()
	if !corruptNamedCRC(t, raw, "trust activity.csv") {
		t.Fatal("later member header not found")
	}
	reader := bytes.NewReader(raw)
	result, err := ReadBackup(context.Background(), reader, reader.Size())
	if !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("got %v, want checksum error", err)
	}
	if len(result.Contacts) != 0 || len(result.Findings) != 0 || len(result.Unresolved) != 0 {
		t.Fatal("later checksum failure kept an earlier member")
	}
	if strings.Contains(err.Error(), "Rowan") || strings.Contains(err.Error(), "trust activity.csv") {
		t.Fatal("checksum error echoed source text")
	}
}

func corruptNamedCRC(t *testing.T, raw []byte, name string) bool {
	t.Helper()
	sig := []byte{0x50, 0x4b, 0x01, 0x02}
	for search := 0; search < len(raw); {
		i := bytes.Index(raw[search:], sig)
		if i < 0 {
			return false
		}
		i += search
		if i+46 > len(raw) {
			return false
		}
		nameLen := int(raw[i+28]) | int(raw[i+29])<<8
		if i+46+nameLen <= len(raw) && string(raw[i+46:i+46+nameLen]) == name {
			raw[i+16] ^= 0xff
			return true
		}
		search = i + 4
	}
	return false
}

func TestBadZipChecksumReturnsNoRows(t *testing.T) {
	const body = "MyCase ID,Open Date\nMC-4401,2026-01-02\n"
	archive := zipWithBadCRC(t, "cases.csv", body)
	result, err := ReadBackup(context.Background(), archive, int64(archive.Len()))
	if !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("got %v, want checksum error", err)
	}
	if len(result.Matters) != 0 || len(result.Findings) != 0 || len(result.Unresolved) != 0 {
		t.Fatal("checksum failure returned a partial result")
	}
	if strings.Contains(err.Error(), "MC-4401") || strings.Contains(err.Error(), "cases.csv") {
		t.Fatal("checksum error echoed source text")
	}
}

func zipWithBadCRC(t *testing.T, name, body string) *bytes.Reader {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	writer, err := archive.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, body); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buffer.Bytes()
	index := bytes.LastIndex(raw, []byte{0x50, 0x4b, 0x01, 0x02})
	if index < 0 || index+20 > len(raw) {
		t.Fatal("central directory header not found")
	}
	raw[index+16] ^= 0xff
	return bytes.NewReader(raw)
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

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func assertFinding(t *testing.T, result Result, kind, area string, row, column int) {
	t.Helper()
	for _, item := range result.Findings {
		if item.Kind == kind && item.Area == area && item.Row == row && item.Column == column {
			return
		}
	}
	t.Fatalf("missing %s area %s row %d column %d in %+v", kind, area, row, column, result.Findings)
}

func finding(result Result, kind, area string) *Finding {
	for i := range result.Findings {
		item := &result.Findings[i]
		if item.Kind == kind && item.Area == area {
			return item
		}
	}
	return nil
}

func hasUnresolved(result Result, area, reason string, column int) bool {
	for _, item := range result.Unresolved {
		if item.Area == area && item.Reason == reason && item.Column == column {
			return true
		}
	}
	return false
}

func TestStagedCSVRecordLimits(t *testing.T) {
	ctx := context.Background()
	header := "MyCase ID,First Name,Last Name\r\n"
	// Commas, escaped quotes, and newlines inside a quoted name can span reads.
	name := strings.Repeat("a", 5000) + strings.Repeat(",", maxCaseCSVFields) + "\r\n\"A\""
	valid := header + "1,\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\",Smith\r\n"
	result, err := ReadContactsExport(ctx, strings.NewReader(valid))
	if err != nil || len(result.Contacts) != 1 || result.Contacts[0].GivenName == nil ||
		*result.Contacts[0].GivenName != strings.ReplaceAll(name, "\r\n", "\n") {
		t.Fatalf("quoted record was not preserved: %v", err)
	}

	for _, tc := range []struct {
		name string
		csv  string
		want error
	}{
		{"wide header", strings.Repeat(",", maxCaseCSVFields), errCSVFieldCount},
		{"wide row", valid + "2" + strings.Repeat(",", maxCaseCSVFields), errCSVFieldCount},
		{"large quoted row", valid + "2,\"" + strings.Repeat("a\n", maxCaseCSVRecord/2) + "\"", errCSVRecordSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ReadContactsExport(ctx, strings.NewReader(tc.csv))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if len(result.Contacts) != 0 {
				t.Fatal("CSV limit returned a partial import")
			}
		})
	}
}
