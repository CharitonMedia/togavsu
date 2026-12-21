package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

func TestPreviewMarksUnmappedContactFields(t *testing.T) {
	for _, tc := range []struct {
		name, csv, field string
	}{
		{"repeated phones", "MyCase ID,First Name,Work Phone,Work Phone\nMC-1,Ada,555-0101,555-0102\n", "phones"},
		{"invalid archived cell", "MyCase ID,First Name,Archived\nMC-1,Ada,\xff\n", "archived"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive, _, err := PreviewContactsExport(context.Background(), strings.NewReader(tc.csv), previewMeta())
			if err != nil {
				t.Fatal(err)
			}
			fields, ok := contactLine(t, archive, "contacts:MC-1")["unresolved_source_fields"].([]any)
			if !ok || len(fields) != 1 || fields[0] != tc.field {
				t.Fatalf("unresolved fields: %v", fields)
			}
		})
	}
}

func TestPreviewIgnoresBlankUnmappedContactFields(t *testing.T) {
	const csv = "MyCase ID,First Name,Work Phone,Home Phone,Archived\nMC-1,Ada,, ,\n"
	archive, report, err := PreviewContactsExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if fields, ok := contactLine(t, archive, "contacts:MC-1")["unresolved_source_fields"]; ok {
		t.Fatalf("blank source cells marked unresolved: %v", fields)
	}
	if hasGap(report, "phone_not_staged", "MC-1") || hasGap(report, "archived_not_staged", "MC-1") {
		t.Fatalf("blank source cells reported as gaps: %+v", report.Gaps)
	}
}

func TestPreviewContactsExportStagesAcceptedRowsAndReplays(t *testing.T) {
	const csv = "MyCase ID,First Name,Last Name,Work Phone,Archived\n" +
		"MC-7301,Ida,Kept,555-0177,no\n"
	archive, report, err := PreviewContactsExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := portabledata.VerifyCoreSchemas(context.Background(), bytes.NewReader(archive), int64(len(archive))); err != nil {
		t.Fatal(err)
	}
	again, _, err := PreviewContactsExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(archive, again) {
		t.Fatal("preview archive bytes changed between builds")
	}
	assertAcceptedContact(t, archive, "contacts:MC-7301", "person", "Ida Kept", map[string]string{
		"given_name": "Ida", "family_name": "Kept",
	})
	fields, ok := contactLine(t, archive, "contacts:MC-7301")["unresolved_source_fields"].([]any)
	if !ok || len(fields) != 2 || fields[0] != "archived" || fields[1] != "phones" {
		t.Fatalf("unresolved fields: %v", fields)
	}
	assertArchiveHides(t, archive, "555-0177", "Harbor Link", "togavsu")
	assertManifestSource(t, archive, "mycase", "synthetic-mycase-preview-1")
	if !hasGap(report, "phone_not_staged", "MC-7301") || !hasGap(report, "archived_not_staged", "MC-7301") {
		t.Fatalf("gaps %+v", report.Gaps)
	}

	store := portableimport.NewStore()
	first := mustStagePreview(t, store, archive)
	assertCleanPreview(t, first, "inserted", "contacts:MC-7301")
	second := mustStagePreview(t, store, archive)
	assertCleanPreview(t, second, "unchanged", "contacts:MC-7301")
	if second.ContentDigest != first.ContentDigest || len(first.ContentDigest) != 64 {
		t.Fatalf("digest %q then %q", first.ContentDigest, second.ContentDigest)
	}

	other, _, err := PreviewContactsExport(context.Background(), strings.NewReader(
		"MyCase ID,First Name,Last Name\nMC-7309,Other,Person\n",
	), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(other, archive) {
		t.Fatal("second export matched the staged archive")
	}
	refused, err := stagePreview(store, other)
	if err == nil || !strings.Contains(err.Error(), "unverified staging job already has an archive") {
		t.Fatalf("second archive: %v preview %+v", err, refused)
	}
	kept := mustStagePreview(t, store, archive)
	if kept.ContentDigest != first.ContentDigest {
		t.Fatal("refused archive replaced the staged preview")
	}
	for _, record := range kept.Records {
		if strings.Contains(record.Identity.SourceID, "MC-7309") {
			t.Fatal("refused archive was merged")
		}
	}
}

func TestPreviewBackupKeepsSameIDAcrossEntityTypes(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"people.csv": "MyCase ID,First Name,Middle Name,Last Name,Company,Work Phone,Home Phone,Mobile Phone,Archived\n" +
			"MC-7101,Marigold,Quill,Keene,Harbor Link,555-0142,555-0143,+15555501942,no\n" +
			"MC-7104,Reed,,Osprey,,555-0199,,,\n",
		"companies.csv": "MyCase ID,Company,Archived\n" +
			"MC-7101,Quill Harbor Cooperative,no\n" +
			"MC-7105,North Pier Press,\n",
		"cases.csv":          "MyCase ID,Open Date,Practice Area\nMC-8801,2024-02-02,Synthetic Area\n",
		"documents.csv":      "MyCase ID,Filename\ndoc-1,synthetic-retainer.pdf\n",
		"credentials.csv":    "token\nnot-a-real-token\n",
		"trust activity.csv": "MyCase ID,Amount\nTR-1,12.50\n",
	})
	raw, err := io.ReadAll(archive)
	if err != nil {
		t.Fatal(err)
	}
	preview, report, err := PreviewBackup(context.Background(), bytes.NewReader(raw), int64(len(raw)), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := portabledata.VerifyCoreSchemas(context.Background(), bytes.NewReader(preview), int64(len(preview))); err != nil {
		t.Fatal(err)
	}
	assertAcceptedContact(t, preview, "contacts:MC-7101", "person", "Marigold Quill Keene", map[string]string{
		"given_name": "Marigold", "middle_name": "Quill", "family_name": "Keene",
	})
	assertAcceptedContact(t, preview, "contacts:MC-7104", "person", "Reed Osprey", map[string]string{
		"given_name": "Reed", "middle_name": "", "family_name": "Osprey",
	})
	assertAcceptedContact(t, preview, "companies:MC-7101", "organization", "Quill Harbor Cooperative", nil)
	assertAcceptedContact(t, preview, "companies:MC-7105", "organization", "North Pier Press", nil)
	assertArchiveHides(t, preview,
		"Harbor Link", "555-0142", "555-0143", "+15555501942", "555-0199",
		"Synthetic Area", "2024-02-02", "synthetic-retainer.pdf", "not-a-real-token",
		"credentials.csv", "12.50",
	)
	assertMatterIDOnly(t, preview, "matters:MC-8801")
	assertNoArchiveMember(t, preview, "data/matter_parties.jsonl")
	if !hasGap(report, gapParty, "MC-8801") || hasGap(report, gapUnsupported, "MC-8801") {
		t.Fatalf("matter gaps %+v", report.Gaps)
	}
	if finding(reportResult(report), kindMemberUnknown, "") == nil {
		t.Fatal("unrecognized member was not reported")
	}
	if finding(reportResult(report), kindLedgerUnposted, areaTrustActivity) == nil {
		t.Fatal("trust activity was not reported")
	}
	if finding(reportResult(report), kindBytesAbsent, areaDocuments) == nil {
		t.Fatal("documents were not reported")
	}

	store := portableimport.NewStore()
	staged := mustStagePreview(t, store, preview)
	assertNoDomainWrite(t, staged)
	if staged.Completeness != completenessPartial || staged.SourceBinding != "unverified" || staged.ClaimedSourceSystem != "mycase" {
		t.Fatalf("preview %+v", staged)
	}
	if staged.ClaimedSourceSystem == "togavsu" || staged.CommitAllowed || staged.Authorization != "not_evaluated" {
		t.Fatalf("source or approval %+v", staged)
	}
	want := []string{"companies:MC-7101", "companies:MC-7105", "contacts:MC-7101", "contacts:MC-7104"}
	if len(staged.Records) != len(want)+1 {
		t.Fatalf("records %+v", staged.Records)
	}
	for i, id := range want {
		record := staged.Records[i]
		if record.Identity.Entity != "contacts" || record.Identity.SourceID != id || record.Disposition != "inserted" || record.Posting != "not_applicable" {
			t.Fatalf("record %+v", record)
		}
	}
	matter := findStagedEntity(t, staged, "matters", "matters:MC-8801")
	if matter.Disposition != "held" || matter.Posting != "not_applicable" || matter.PostingReason != "" {
		t.Fatalf("matter %+v", matter)
	}
	if !hasStagedFinding(staged, "malformed_record", "matters", "matters:MC-8801") || !staged.ReviewBlocked || staged.RecordShapeCheck != "findings" {
		t.Fatalf("matter was not held for required fields: %+v", staged.Findings)
	}
	for _, record := range staged.Records {
		if record.Identity.Entity == "contacts" && strings.Contains(record.Identity.SourceID, "MC-8801") {
			t.Fatal("matter was staged as a contact")
		}
		if record.Identity.Entity == "matter_parties" {
			t.Fatal("party link was invented")
		}
	}
	encoded, err := json.Marshal(staged)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"Harbor Link", "555-0142", "+15555501942", "Synthetic Area", "not-a-real-token", "synthetic-retainer.pdf", "Marigold"} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("preview published %q", hidden)
		}
	}
}

func TestPreviewMalformedAndCollidingIdentitiesDoNotWrite(t *testing.T) {
	const csv = "MyCase ID,First Name,Last Name\n" +
		"MC-7201,Ada,One\n" +
		"MC-7201,Grace,Two\n" +
		"MC-7202,Ida,Kept\n" +
		",No,Identity\n" +
		"  MC-7203,Padded,Held\n" +
		"\"MC-7204\nX\",Line,Break\n" +
		"enc:v1:hidden,Sealed,Name\n"
	archive, report, err := PreviewContactsExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	assertArchiveHides(t, archive, "Ada", "Grace", "One", "Two")
	if !hasFindingKind(report, kindIDRepeated) || !hasFindingKind(report, kindIDMissing) {
		t.Fatalf("findings %+v", report.Findings)
	}
	if strings.Contains(mustJSON(t, report.Findings), "MC-7201") {
		t.Fatal("repeated source id was kept in findings")
	}
	store := portableimport.NewStore()
	preview := mustStagePreview(t, store, archive)
	assertNoDomainWrite(t, preview)
	if preview.CommitAllowed || preview.DomainWrites != 0 {
		t.Fatalf("writes %+v", preview)
	}
	kept := findStaged(t, preview, "contacts:MC-7202")
	if kept.Disposition != "inserted" {
		t.Fatalf("kept %+v", kept)
	}
	padded := findStaged(t, preview, "contacts:  MC-7203")
	if padded.Disposition != "held" {
		t.Fatalf("padded %+v", padded)
	}
	broken := findStaged(t, preview, "contacts:MC-7204\nX")
	if broken.Disposition != "held" {
		t.Fatalf("broken %+v", broken)
	}
	sealed := findStaged(t, preview, "contacts:enc:v1:hidden")
	if sealed.Disposition != "held" {
		t.Fatalf("sealed %+v", sealed)
	}
	for _, record := range preview.Records {
		if strings.Contains(record.Identity.SourceID, "MC-7201") {
			t.Fatal("colliding identity was staged")
		}
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"Ada", "Grace", "Padded", "Break", "Sealed"} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("preview published %q", hidden)
		}
	}
	if preview.ReviewBlocked != true || preview.RecordShapeCheck != "findings" {
		t.Fatalf("shape %+v", preview)
	}
}

func TestPreviewTrimsFullNames(t *testing.T) {
	backup := zipMembers(t, map[string]string{
		"people.csv":    "MyCase ID,First Name,Last Name\nMC-1, Ada,Lovelace \n",
		"companies.csv": "MyCase ID,Company\nMC-2, Example Ltd \n",
	})
	raw, err := io.ReadAll(backup)
	if err != nil {
		t.Fatal(err)
	}
	archive, report, err := PreviewBackup(context.Background(), bytes.NewReader(raw), int64(len(raw)), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if problem := report.UploadProblem(); problem != "" {
		t.Fatalf("padded names blocked upload: %s", problem)
	}
	assertAcceptedContact(t, archive, "contacts:MC-1", "person", "Ada Lovelace", nil)
	assertAcceptedContact(t, archive, "companies:MC-2", "organization", "Example Ltd", nil)
}

func TestPreviewOmitsUnmappedNameAndRefusesInventedMetadata(t *testing.T) {
	archive, report, err := PreviewContactsExport(context.Background(), strings.NewReader("MyCase ID\nMC-7401\n"), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if !hasGap(report, "name_unmapped", "MC-7401") {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	line := contactLine(t, archive, "contacts:MC-7401")
	if _, ok := line["full_name"]; ok {
		t.Fatal("unmapped name was invented")
	}
	store := portableimport.NewStore()
	preview := mustStagePreview(t, store, archive)
	record := findStaged(t, preview, "contacts:MC-7401")
	if record.Disposition != "held" || preview.CommitAllowed || preview.DomainWrites != 0 {
		t.Fatalf("record %+v preview %+v", record, preview)
	}

	if _, _, err := PreviewContactsExport(context.Background(), strings.NewReader("MyCase ID,First Name\nMC-1,Ada\n"), PreviewMeta{}); err == nil {
		t.Fatal("missing metadata was invented")
	}
	bare := previewMeta()
	bare.System = ""
	bare.DatasetID = ""
	built, _, err := PreviewContactsExport(context.Background(), strings.NewReader("MyCase ID,First Name,Last Name\nMC-1,Ada,Lovelace\n"), bare)
	if err != nil {
		t.Fatal(err)
	}
	assertManifestSource(t, built, "", "")
	assertArchiveHides(t, built, `"source_system"`)
}

func TestBuildPreviewRejectsCanonicalIDByteLimit(t *testing.T) {
	sourceLen := maxPreviewID - len(canonicalID(areaContacts, ""))
	given := "A"
	var rows []Contact
	var accepted, idBytes int
	for {
		id := fixedWidthID(len(rows), sourceLen)
		next := len(canonicalID(areaContacts, id))
		row := Contact{SourceID: id, GivenName: &given, Row: len(rows) + 1}
		if !portabledata.StreamAcceptsID(accepted, idBytes, next) {
			rows = append(rows, row)
			break
		}
		rows = append(rows, row)
		accepted++
		idBytes += next
	}
	archive, report, err := BuildPreview(context.Background(), Result{Completeness: completenessPartial, Contacts: rows}, previewMeta())
	if err == nil || archive != nil || len(report.Records) != 0 || len(report.Gaps) != 0 || len(report.Findings) != 0 {
		t.Fatalf("oversized preview returned %d bytes, %d records, %d gaps", len(archive), len(report.Records), len(report.Gaps))
	}
	if err.Error() != errPreviewIDLimit.Error() || strings.Contains(err.Error(), "aaaa") {
		t.Fatal(err)
	}

	staged, stagedReport, err := PreviewContactsExport(context.Background(), strings.NewReader("MyCase ID,First Name,Last Name\nMC-1,Ada,Lovelace\n"), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(stagedReport.Records) != 1 || stagedReport.Records[0].CanonicalID != "contacts:MC-1" {
		t.Fatalf("reader report %+v", stagedReport.Records)
	}
	store := portableimport.NewStore()
	preview := mustStagePreview(t, store, staged)
	assertCleanPreview(t, preview, "inserted", "contacts:MC-1")
}

func TestPreviewCasesAndContactsHoldMissingAndAmbiguousLinks(t *testing.T) {
	archive := zipMembers(t, map[string]string{
		"people.csv": "MyCase ID,First Name,Last Name,Company\n" +
			"MC-7101,Ida,Kept,Unverified Shop\n",
		"cases.csv": "MyCase ID,Open Date,Practice Area,Lead Attorney,Originating Attorney\n" +
			"MC-7101,2024-02-02,Synthetic Area,MC-7101,MC-7102\n" +
			"MC-8802,,,,\n" +
			",2024-01-01,Missing Case,Nobody,Nobody\n" +
			"MC-8803,2024-04-04,Dup Area,Left,Right\n" +
			"MC-8803,2024-04-05,Dup Area,Left,Right\n" +
			"  MC-8805,2024-05-05,Padded Area,West,West\n",
	})
	raw, err := io.ReadAll(archive)
	if err != nil {
		t.Fatal(err)
	}
	preview, report, err := PreviewBackup(context.Background(), bytes.NewReader(raw), int64(len(raw)), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := PreviewBackup(context.Background(), bytes.NewReader(raw), int64(len(raw)), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(preview, again) {
		t.Fatal("cases and contacts preview changed between builds")
	}
	assertAcceptedContact(t, preview, "contacts:MC-7101", "person", "Ida Kept", map[string]string{
		"given_name": "Ida", "family_name": "Kept",
	})
	assertMatterIDOnly(t, preview, "matters:MC-7101")
	assertMatterIDOnly(t, preview, "matters:MC-8802")
	assertArchiveHides(t, preview, "MC-8805")
	if gapCount(report, gapMalformed, "  MC-8805") != 1 {
		t.Fatalf("expected a malformed source row for the omitted case: %+v", report.Gaps)
	}
	assertNoArchiveMember(t, preview, "data/matter_parties.jsonl")
	assertArchiveHides(t, preview,
		"Unverified Shop", "Synthetic Area", "Missing Case", "Dup Area", "Padded Area",
		"2024-02-02", "2024-01-01", "2024-04-04", "2024-04-05", "2024-05-05",
		"MC-7102", "MC-8803", "Nobody", "Left", "Right", "West",
		"lead_attorney", "originating_attorney", "opened_on", "practice_area", "matter_parties",
	)
	for _, id := range []string{"MC-7101", "MC-8802"} {
		for _, code := range []string{gapTitle, gapClient, gapParty} {
			if gapCount(report, code, id) != 1 {
				t.Fatalf("gap %s for %s count %d in %+v", code, id, gapCount(report, code, id), report.Gaps)
			}
		}
	}
	if hasGap(report, gapParty, "MC-8803") || hasGap(report, gapTitle, "MC-8803") || hasGap(report, gapClient, "MC-8803") || hasGap(report, gapUnsupported, "MC-7101") {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	assertDistinctHoldWarnings(t, preview)
	if !hasFindingKind(report, kindIDMissing) || !hasFindingKind(report, kindIDRepeated) || !hasFindingKind(report, kindRelationship) {
		t.Fatalf("findings %+v", report.Findings)
	}
	if strings.Contains(mustJSON(t, report.Findings), "MC-8803") || strings.Contains(mustJSON(t, report), "Nobody") {
		t.Fatal("report kept an unresolved case cell")
	}

	store := portableimport.NewStore()
	first := mustStagePreview(t, store, preview)
	assertNoDomainWrite(t, first)
	if first.Completeness != completenessPartial || first.SourceBinding != "unverified" || first.ClaimedSourceSystem != "mycase" || first.CommitAllowed || first.Authorization != "not_evaluated" {
		t.Fatalf("preview %+v", first)
	}
	contact := findStagedEntity(t, first, "contacts", "contacts:MC-7101")
	if contact.Disposition != "inserted" || contact.Posting != "not_applicable" {
		t.Fatalf("contact %+v", contact)
	}
	for _, id := range []string{"matters:MC-7101", "matters:MC-8802"} {
		matter := findStagedEntity(t, first, "matters", id)
		if matter.Disposition != "held" || matter.Posting != "not_applicable" || !hasStagedFinding(first, "malformed_record", "matters", id) ||
			hasStagedFinding(first, "missing_dependency", "matters", id) {
			t.Fatalf("matter %s %+v findings %+v", id, matter, first.Findings)
		}
	}
	for _, record := range first.Records {
		if record.Identity.Entity == "matter_parties" || record.Identity.SourceID == "MC-8803" || record.Identity.SourceID == "MC-7102" {
			t.Fatalf("unexpected record %+v", record)
		}
	}
	if !first.ReviewBlocked || first.DomainWrites != 0 {
		t.Fatalf("review %+v", first)
	}
	second := mustStagePreview(t, store, preview)
	if second.ContentDigest != first.ContentDigest || second.Records[0].Disposition != "unchanged" {
		t.Fatalf("rerun digest %q then %q disposition %s", first.ContentDigest, second.ContentDigest, second.Records[0].Disposition)
	}
	if len(second.Records) != len(first.Records) {
		t.Fatalf("rerun records %d then %d", len(first.Records), len(second.Records))
	}

	other, _, err := PreviewCasesExport(context.Background(), strings.NewReader("MyCase ID\nMC-9999\n"), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	refused, err := stagePreview(store, other)
	if err == nil || !strings.Contains(err.Error(), "unverified staging job already has an archive") {
		t.Fatalf("second archive: %v preview %+v", err, refused)
	}
	kept := mustStagePreview(t, store, preview)
	if kept.ContentDigest != first.ContentDigest {
		t.Fatal("refused archive replaced the staged preview")
	}
}

func TestPreviewCasesExportHoldsAmbiguousAttorneyHeaders(t *testing.T) {
	const csv = "MyCase ID,Lead Attorney,Lead Attorney\n" +
		"MC-9004,North,South\n" +
		",Nobody,Else\n" +
		"MC-9005,Left,Right\n" +
		"MC-9005,Left,Right\n"
	archive, report, err := PreviewCasesExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := PreviewCasesExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(archive, again) {
		t.Fatal("cases preview changed between builds")
	}
	assertMatterIDOnly(t, archive, "matters:MC-9004")
	assertNoArchiveMember(t, archive, "data/matter_parties.jsonl")
	assertArchiveHides(t, archive, "North", "South", "Nobody", "Else", "Left", "Right", "MC-9005")
	if !hasGap(report, gapParty, "MC-9004") || hasGap(report, gapParty, "MC-9005") {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	if !hasFindingKind(report, kindHeaderRepeated) || !hasFindingKind(report, kindIDMissing) || !hasFindingKind(report, kindIDRepeated) {
		t.Fatalf("findings %+v", report.Findings)
	}
	if len(report.Records) != 1 || report.Records[0].CanonicalID != "matters:MC-9004" || report.Records[0].Kind != "matter" {
		t.Fatalf("records %+v", report.Records)
	}

	store := portableimport.NewStore()
	first := mustStagePreview(t, store, archive)
	assertNoDomainWrite(t, first)
	matter := findStagedEntity(t, first, "matters", "matters:MC-9004")
	if matter.Disposition != "held" || !first.ReviewBlocked {
		t.Fatalf("matter %+v blocked %v", matter, first.ReviewBlocked)
	}
	coverage := coverageEntity(t, first, "matters")
	if coverage.Declared != 1 || coverage.Ready != 0 || coverage.Held != 1 || coverage.Status != "held" {
		t.Fatalf("coverage %+v", coverage)
	}
	contacts := coverageEntity(t, first, "contacts")
	if contacts.Declared != 0 || contacts.Ready != 0 || contacts.Held != 0 || contacts.Status != "ready" {
		t.Fatalf("contacts coverage %+v", contacts)
	}
	second := mustStagePreview(t, store, archive)
	rerun := findStagedEntity(t, second, "matters", "matters:MC-9004")
	if second.ContentDigest != first.ContentDigest || rerun.Disposition != "held" || len(second.Records) != len(first.Records) {
		t.Fatalf("rerun digest %q then %q record %+v", first.ContentDigest, second.ContentDigest, rerun)
	}
}

func TestBackupPreviewReportsOversizedCaseIDAlongsideValidContact(t *testing.T) {
	name := "Ada"
	oversized := strings.Repeat("x", maxPreviewID+1)
	archive, report, err := BuildPreview(context.Background(), Result{
		Completeness: completenessPartial,
		Contacts:     []Contact{{SourceID: "MC-1", GivenName: &name, Row: 2}},
		Matters:      []Matter{{SourceID: oversized, Row: 3}},
	}, previewMeta())
	if err != nil || len(archive) == 0 {
		t.Fatalf("invalid case ID prevented staging: %v", err)
	}
	if len(report.Records) != 1 || report.Records[0].CanonicalID != "contacts:MC-1" || !hasGap(report, gapMalformed, oversized) {
		t.Fatalf("expected a staged contact and a case ID anomaly: %+v", report)
	}
}

func TestBuildPreviewRejectsMatterIDByteLimit(t *testing.T) {
	sourceLen := maxPreviewID - len(canonicalID(areaMatters, ""))
	var rows []Matter
	var accepted, idBytes int
	for {
		id := fixedWidthID(len(rows), sourceLen)
		next := len(canonicalID(areaMatters, id))
		row := Matter{SourceID: id, Row: len(rows) + 1}
		if !portabledata.StreamAcceptsID(accepted, idBytes, next) {
			rows = append(rows, row)
			break
		}
		rows = append(rows, row)
		accepted++
		idBytes += next
	}
	archive, report, err := BuildPreview(context.Background(), Result{Completeness: completenessPartial, Matters: rows}, previewMeta())
	if err == nil || archive != nil || len(report.Records) != 0 || len(report.Gaps) != 0 || len(report.Findings) != 0 {
		t.Fatalf("oversized matter preview returned %d bytes, %d records, %d gaps", len(archive), len(report.Records), len(report.Gaps))
	}
	if err.Error() != errPreviewIDLimit.Error() || strings.Contains(err.Error(), "aaaa") {
		t.Fatal(err)
	}
}

func fixedWidthID(n, length int) string {
	suffix := strconv.Itoa(n)
	return strings.Repeat("a", length-len(suffix)) + suffix
}

func TestBuildPreviewDropsDuplicateCanonicalIDs(t *testing.T) {
	result := Result{
		Completeness: completenessPartial,
		Contacts: []Contact{
			{SourceID: "MC-1", GivenName: textPtr("Ada"), Row: 1},
			{SourceID: "MC-1", GivenName: textPtr("Grace"), Row: 2},
			{SourceID: "MC-2", GivenName: textPtr("Ida"), FamilyName: textPtr("Kept"), Row: 3},
		},
	}
	archive, report, err := BuildPreview(context.Background(), result, previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if !hasGap(report, "identity_collision", "MC-1") {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	assertArchiveHides(t, archive, "Ada", "Grace")
	assertAcceptedContact(t, archive, "contacts:MC-2", "person", "Ida Kept", map[string]string{
		"given_name": "Ida", "family_name": "Kept",
	})
	store := portableimport.NewStore()
	preview := mustStagePreview(t, store, archive)
	if len(preview.Records) != 1 || preview.Records[0].Identity.SourceID != "contacts:MC-2" || preview.Records[0].Disposition != "inserted" {
		t.Fatalf("records %+v", preview.Records)
	}
	assertNoDomainWrite(t, preview)
}

func previewMeta() PreviewMeta {
	return PreviewMeta{
		System: "mycase", DatasetID: "synthetic-mycase-preview-1",
		ExportID: "exp-mycase-synthetic-1", ApplicationVersion: "0.0.0-synthetic-mycase-preview",
		CreatedAt: time.Date(2026, 12, 18, 4, 15, 0, 0, time.UTC),
	}
}

func mustStagePreview(t *testing.T, store *portableimport.Store, raw []byte) portableimport.Preview {
	t.Helper()
	preview, err := stagePreview(store, raw)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func stagePreview(store *portableimport.Store, raw []byte) (portableimport.Preview, error) {
	return store.Stage(context.Background(), bytes.NewReader(raw), int64(len(raw)))
}

func assertCleanPreview(t *testing.T, preview portableimport.Preview, disposition, id string) {
	t.Helper()
	assertNoDomainWrite(t, preview)
	if preview.Completeness != completenessPartial || preview.DeclarationCheck != "passed" || preview.RecordShapeCheck != "passed" || preview.SchemaKeywords != "not_applied" {
		t.Fatalf("checks %+v", preview)
	}
	if preview.ReviewBlocked || preview.ClaimedSourceSystem != "mycase" || preview.ClaimedSourceDatasetID != "synthetic-mycase-preview-1" || preview.ExportID != "exp-mycase-synthetic-1" {
		t.Fatalf("claims %+v", preview)
	}
	if len(preview.Records) != 1 || preview.Coverage[0].Entity != "contacts" || preview.Coverage[0].Ready != 1 || preview.Coverage[0].Held != 0 || preview.Coverage[0].Status != "ready" {
		t.Fatalf("coverage %+v records %+v", preview.Coverage, preview.Records)
	}
	record := preview.Records[0]
	if record.Identity.Entity != "contacts" || record.Identity.SourceID != id || record.Disposition != disposition || record.Posting != "not_applicable" || record.PostingReason != "" {
		t.Fatalf("record %+v", record)
	}
}

func assertNoDomainWrite(t *testing.T, preview portableimport.Preview) {
	t.Helper()
	if preview.DomainWrites != 0 || preview.CommitAllowed || preview.Authorization != "not_evaluated" || preview.SourceBinding != "unverified" {
		t.Fatalf("writes %d commit %v authorization %s binding %s", preview.DomainWrites, preview.CommitAllowed, preview.Authorization, preview.SourceBinding)
	}
}

func assertAcceptedContact(t *testing.T, archive []byte, id, kind, fullName string, extra map[string]string) {
	t.Helper()
	line := contactLine(t, archive, id)
	if line["kind"] != kind || line["full_name"] != fullName {
		t.Fatalf("contact %s %+v", id, line)
	}
	for key, value := range extra {
		if line[key] != value {
			t.Fatalf("contact %s field %s = %#v", id, key, line[key])
		}
	}
	for _, forbidden := range []string{"archived", "phones", "emails", "source", "created_at", "created_by", "display_name"} {
		if _, ok := line[forbidden]; ok {
			t.Fatalf("contact %s included %s", id, forbidden)
		}
	}
}

func contactLine(t *testing.T, archive []byte, id string) map[string]any {
	t.Helper()
	return jsonLine(t, archive, previewContacts, id)
}

func assertMatterIDOnly(t *testing.T, archive []byte, id string) {
	t.Helper()
	line := jsonLine(t, archive, previewMatters, id)
	client, ok := line["client"].(map[string]any)
	if len(line) != 2 || line["id"] != id || !ok || len(client) != 3 ||
		client["entity"] != "contacts" || client["withheld"] != true || client["reason"] != gapClient {
		t.Fatalf("matter %s %+v", id, line)
	}
}

func jsonLine(t *testing.T, archive []byte, member, id string) map[string]any {
	t.Helper()
	body := archiveMember(t, archive, member)
	for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row["id"] == id {
			return row
		}
	}
	t.Fatalf("missing %s in %s", id, member)
	return nil
}

func assertNoArchiveMember(t *testing.T, archive []byte, name string) {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range reader.File {
		if member.Name == name {
			t.Fatalf("archive included %s", name)
		}
	}
}

func coverageEntity(t *testing.T, preview portableimport.Preview, entity string) portableimport.EntityCoverage {
	t.Helper()
	for _, coverage := range preview.Coverage {
		if coverage.Entity == entity {
			return coverage
		}
	}
	t.Fatalf("missing coverage %s in %+v", entity, preview.Coverage)
	return portableimport.EntityCoverage{}
}

func hasStagedFinding(preview portableimport.Preview, code, entity, id string) bool {
	for _, finding := range preview.Findings {
		if finding.Code == code && finding.Entity == entity && finding.SourceID == id {
			return true
		}
	}
	return false
}

func assertArchiveHides(t *testing.T, archive []byte, hidden ...string) {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, member := range reader.File {
		if member.Name == "README.txt" || member.Name == "manifest.json" && strings.Contains(strings.Join(hidden, "\x00"), "togavsu") {
			continue
		}
		body, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(body)
		closeErr := body.Close()
		if err != nil || closeErr != nil {
			t.Fatal(err)
		}
		text.Write(contents)
		text.WriteString(member.Name)
	}
	for _, item := range hidden {
		if item == "togavsu" {
			manifest := archiveMember(t, archive, "manifest.json")
			var doc struct {
				SourceSystem string `json:"source_system"`
			}
			if err := json.Unmarshal(manifest, &doc); err != nil {
				t.Fatal(err)
			}
			if doc.SourceSystem == "togavsu" || strings.Contains(string(manifest), `"source_system":"togavsu"`) {
				t.Fatal("source system was labeled togavsu")
			}
			continue
		}
		if strings.Contains(text.String(), item) {
			t.Fatalf("archive contained %q", item)
		}
	}
}

func assertManifestSource(t *testing.T, archive []byte, system, dataset string) {
	t.Helper()
	var doc struct {
		Format          string `json:"format"`
		Completeness    string `json:"completeness"`
		SourceSystem    string `json:"source_system"`
		SourceDatasetID string `json:"source_dataset_id"`
		ExportID        string `json:"export_id"`
	}
	if err := json.Unmarshal(archiveMember(t, archive, "manifest.json"), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != "togavsu-portable-data" || doc.Completeness != completenessPartial || doc.ExportID != "exp-mycase-synthetic-1" {
		t.Fatalf("manifest %+v", doc)
	}
	if doc.SourceSystem != system || doc.SourceDatasetID != dataset {
		t.Fatalf("source %+v", doc)
	}
}

func archiveMember(t *testing.T, archive []byte, name string) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range reader.File {
		if member.Name != name {
			continue
		}
		body, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(body)
		closeErr := body.Close()
		if err != nil || closeErr != nil {
			t.Fatal(err)
		}
		return contents
	}
	t.Fatalf("missing %s", name)
	return nil
}

func hasGap(report Report, code, sourceID string) bool {
	return gapCount(report, code, sourceID) > 0
}

func gapCount(report Report, code, sourceID string) int {
	var count int
	for _, gap := range report.Gaps {
		if gap.Code == code && gap.SourceID == sourceID {
			count++
		}
	}
	return count
}

func assertDistinctHoldWarnings(t *testing.T, archive []byte) {
	t.Helper()
	var doc struct {
		Warnings []struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal(archiveMember(t, archive, "manifest.json"), &doc); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	details := map[string]string{}
	for _, warning := range doc.Warnings {
		counts[warning.Code]++
		details[warning.Code] = warning.Detail
	}
	title, client, party := details[gapTitle], details[gapClient], details[gapParty]
	if counts[gapTitle] != 1 || counts[gapClient] != 1 || counts[gapParty] != 1 {
		t.Fatalf("warning counts title %d client %d party %d", counts[gapTitle], counts[gapClient], counts[gapParty])
	}
	if title == "" || client == "" || party == "" || title == client || title == party || client == party {
		t.Fatalf("warnings title %q client %q party %q", title, client, party)
	}
	if strings.Contains(title, "client") || strings.Contains(title, "party") || !strings.Contains(title, "title") {
		t.Fatalf("title warning %q", title)
	}
	if strings.Contains(client, "title") || strings.Contains(client, "party") || !strings.Contains(client, "client") {
		t.Fatalf("client warning %q", client)
	}
	if strings.Contains(party, "title") || strings.Contains(party, "client") || !strings.Contains(party, "party") {
		t.Fatalf("party warning %q", party)
	}
	for _, hidden := range []string{"MC-7101", "MC-7102", "Synthetic Area", "Unverified Shop", "Nobody", "2024-02-02"} {
		for _, detail := range []string{title, client, party} {
			if strings.Contains(detail, hidden) {
				t.Fatalf("warning %q repeated %q", detail, hidden)
			}
		}
	}
}

func hasFindingKind(report Report, kind string) bool {
	for _, finding := range report.Findings {
		if finding.Kind == kind {
			return true
		}
	}
	return false
}

func reportResult(report Report) Result {
	return Result{Findings: report.Findings}
}

func findStaged(t *testing.T, preview portableimport.Preview, id string) portableimport.StagedRecord {
	t.Helper()
	return findStagedEntity(t, preview, "contacts", id)
}

func findStagedEntity(t *testing.T, preview portableimport.Preview, entity, id string) portableimport.StagedRecord {
	t.Helper()
	for _, record := range preview.Records {
		if record.Identity.Entity == entity && record.Identity.SourceID == id {
			return record
		}
	}
	t.Fatalf("missing staged %s %s in %+v", entity, id, preview.Records)
	return portableimport.StagedRecord{}
}
