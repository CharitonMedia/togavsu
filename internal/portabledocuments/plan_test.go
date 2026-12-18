package portabledocuments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPlanPreservesSourceVersionOrder(t *testing.T) {
	matter := destID(t, 1)
	body := planCase(t, planFile("file-1", "ver-3", "matter-1", "", ""), strings.Join([]string{
		versionLine("ver-3", "file-1", 3, secondBody, false, false),
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
	}, "\n"), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-1/ver-3/original": secondBody,
	})
	handoff := mustPlan(t, body, Mappings{Matters: []Mapping{{"matter-1", matter}}})
	if len(handoff.Documents) != 1 || handoff.Documents[0].Disposition != DispositionInserted {
		t.Fatalf("document %+v", handoff.Documents)
	}
	versions := handoff.Documents[0].Versions
	if len(versions) != 2 || versions[0].SourceID != "ver-1" || versions[1].SourceID != "ver-3" {
		t.Fatalf("versions %+v", versions)
	}
	if versions[0].Number != 1 || versions[1].Number != 3 || versions[0].SHA256 != digest(originalBody) || versions[1].SHA256 != digest(secondBody) {
		t.Fatalf("order %+v", versions)
	}
	if versions[0].MediaType != "application/pdf" || versions[0].SavedAt != createdAt || versions[0].SizeBytes != uint64(len(originalBody)) {
		t.Fatalf("metadata %+v", versions[0])
	}
	for _, version := range versions {
		if version.Number == 2 {
			t.Fatalf("invented version %+v", versions)
		}
	}
	if handoff.Documents[0].CurrentVersion != "ver-3" || handoff.Documents[0].Matter.DestinationID != matter {
		t.Fatalf("current %+v", handoff.Documents[0])
	}
	if handoff.DomainWrites != 0 || handoff.CommitAllowed || !handoff.ReviewBlocked {
		t.Fatalf("write flags %+v", handoff)
	}
	assertHandoffClean(t, handoff, FormatHandoff(handoff))
}

func TestPlanHoldsCurrentThatIsNotLast(t *testing.T) {
	body := planCase(t, planFile("file-1", "ver-1", "matter-1", "", ""), strings.Join([]string{
		versionLine("ver-2", "file-1", 2, secondBody, false, false),
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
	}, "\n"), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-1/ver-2/original": secondBody,
	})
	handoff := mustPlan(t, body, Mappings{Matters: []Mapping{{"matter-1", destID(t, 1)}}})
	document := handoff.Documents[0]
	if document.Disposition != DispositionHeld || document.Code != codeContradictory {
		t.Fatalf("document %+v", document)
	}
	if len(document.Versions) != 2 || document.Versions[0].SourceID != "ver-1" || document.Versions[1].SourceID != "ver-2" {
		t.Fatalf("versions %+v", document.Versions)
	}
	if document.Matter.DestinationID == "" || document.CurrentVersion != "ver-1" {
		t.Fatalf("mapping dropped %+v", document)
	}
}

func TestPlanUnresolvedMappingStaysOnTheFile(t *testing.T) {
	body := readyPair(t)
	handoff := mustPlan(t, body, Mappings{})
	if len(handoff.Documents) != 2 {
		t.Fatalf("documents %+v", handoff.Documents)
	}
	for _, document := range handoff.Documents {
		if document.Disposition != DispositionHeld || document.Code != codeUnresolved {
			t.Fatalf("document %+v", document)
		}
		if document.Matter.SourceID != "matter-1" || document.Matter.DestinationID != "" {
			t.Fatalf("matter reference %+v", document.Matter)
		}
	}
	if len(handoff.LinkIntents) != 0 || len(handoff.HeldLinks) != 1 || handoff.HeldLinks[0].Code != codeUnresolved {
		t.Fatalf("links intent=%+v held=%+v", handoff.LinkIntents, handoff.HeldLinks)
	}
	if !hasPlanFinding(handoff, codeUnresolved, entityFiles, "file-1") {
		t.Fatalf("findings %+v", handoff.Findings)
	}
}

func TestPlanAmbiguousMappingDoesNotChooseOne(t *testing.T) {
	body := readyPair(t)
	handoff := mustPlan(t, body, Mappings{Matters: []Mapping{
		{"matter-1", destID(t, 1)},
		{"matter-1", destID(t, 2)},
	}})
	document := handoff.Documents[0]
	if document.Disposition != DispositionHeld || document.Matter.Code != codeContradictory || document.Matter.DestinationID != "" {
		t.Fatalf("matter %+v", document.Matter)
	}
	if document.Matter.SourceID != "matter-1" {
		t.Fatalf("source dropped %+v", document.Matter)
	}
	if len(handoff.LinkIntents) != 0 {
		t.Fatalf("intent %+v", handoff.LinkIntents)
	}
	invalid := mustPlan(t, body, Mappings{Matters: []Mapping{{"matter-1", "not-a-destination"}}})
	if invalid.Documents[0].Matter.Code != codeContradictory || invalid.Documents[0].Matter.DestinationID != "" || invalid.Documents[0].Matter.SourceID != "matter-1" {
		t.Fatalf("invalid destination %+v", invalid.Documents[0].Matter)
	}
}

func TestPlanWithheldReferenceIsNotFilled(t *testing.T) {
	matter := destID(t, 1)
	folder := destID(t, 2)
	body := planCase(t, fileLine("file-1", "ver-1"), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	})
	handoff := mustPlan(t, body, Mappings{
		Matters: []Mapping{{"matter-1", matter}},
		Folders: []Mapping{{"outside_scope", folder}, {"folder-1", folder}},
	})
	document := handoff.Documents[0]
	if document.Disposition != DispositionHeld || document.Folder.Code != codeWithheld || document.Folder.Withheld != "outside_scope" {
		t.Fatalf("folder %+v", document.Folder)
	}
	if document.Folder.DestinationID != "" || document.Matter.DestinationID != matter {
		t.Fatalf("document %+v", document)
	}
	if strings.Contains(document.Folder.Withheld, folder) {
		t.Fatalf("withheld folder was mapped %+v", document.Folder)
	}
}

func TestPlanUnsupportedRelationshipHasNoIntent(t *testing.T) {
	body := planCase(t, strings.Join([]string{
		planFile("file-1", "ver-1", "matter-1", "", ""),
		planFile("file-2", "ver-2", "matter-1", "", ""),
	}, "\n"), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-2", 1, secondBody, false, false),
	}, "\n"), `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"photo_of"}`, map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
	})
	validated, vErr := Validate(context.Background(), bytes.NewReader(body), int64(len(body)))
	if vErr == nil || !strings.Contains(vErr.Error(), codeUnsupported) {
		t.Fatalf("validate %v %+v", vErr, validated)
	}
	handoff := mustPlan(t, body, Mappings{Matters: []Mapping{{"matter-1", destID(t, 1)}}})
	if len(handoff.LinkIntents) != 0 || len(handoff.HeldLinks) != 1 {
		t.Fatalf("links %+v %+v", handoff.LinkIntents, handoff.HeldLinks)
	}
	held := handoff.HeldLinks[0]
	if held.Code != codeUnsupported || held.ArchiveKind != "photo_of" || held.FromSource != "file-2" || held.ToSource != "file-1" {
		t.Fatalf("held %+v", held)
	}
	if handoff.Documents[0].Disposition != DispositionInserted || handoff.Documents[1].Disposition != DispositionInserted {
		t.Fatalf("documents %+v", handoff.Documents)
	}
}

func TestPlanLinkIntentRequiresVerifiedKindAndSharedMatter(t *testing.T) {
	matter := destID(t, 1)
	other := destID(t, 2)
	shared := readyPair(t)
	handoff := mustPlan(t, shared, Mappings{Matters: []Mapping{{"matter-1", matter}}})
	if len(handoff.LinkIntents) != 1 || len(handoff.HeldLinks) != 0 {
		t.Fatalf("links %+v %+v", handoff.LinkIntents, handoff.HeldLinks)
	}
	intent := handoff.LinkIntents[0]
	if intent.Relationship != "attachment" || intent.ArchiveKind != linkAttachment || intent.DestinationMatter != matter {
		t.Fatalf("intent %+v", intent)
	}
	if intent.FromSource != "file-2" || intent.ToSource != "file-1" {
		t.Fatalf("endpoints %+v", intent)
	}
	photos := planCase(t, strings.Join([]string{
		planFile("file-1", "ver-1", "matter-1", "", ""),
		planFile("file-2", "ver-2", "matter-1", "", ""),
	}, "\n"), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-2", 1, secondBody, false, false),
	}, "\n"), `{"id":"link-1","from_file":{"entity":"files","id":"file-1"},"to_file":{"entity":"files","id":"file-2"},"kind":"photos_of"}`, map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
	})
	grouped := mustPlan(t, photos, Mappings{Matters: []Mapping{{"matter-1", matter}}})
	if len(grouped.LinkIntents) != 1 || grouped.LinkIntents[0].Relationship != "grouped_photo_source" || grouped.LinkIntents[0].ArchiveKind != linkPhotos {
		t.Fatalf("photos %+v", grouped.LinkIntents)
	}

	split := planCase(t, strings.Join([]string{
		planFile("file-1", "ver-1", "matter-1", "", ""),
		planFile("file-2", "ver-2", "matter-2", "", ""),
	}, "\n"), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-2", 1, secondBody, false, false),
	}, "\n"), `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"email_attachment"}`, map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
	}, "matter-2")
	cross := mustPlan(t, split, Mappings{Matters: []Mapping{{"matter-1", matter}, {"matter-2", other}}})
	if len(cross.LinkIntents) != 0 || len(cross.HeldLinks) != 1 || cross.HeldLinks[0].Code != codeContradictory {
		t.Fatalf("cross %+v %+v", cross.LinkIntents, cross.HeldLinks)
	}
	if cross.Documents[0].Disposition != DispositionInserted || cross.Documents[1].Disposition != DispositionInserted {
		t.Fatalf("split documents %+v", cross.Documents)
	}
}

func TestPlanContactFilesDoNotShareAnEmptyMatter(t *testing.T) {
	contactA := destID(t, 3)
	contactB := destID(t, 4)
	body := planCase(t, strings.Join([]string{
		planFile("file-1", "ver-1", "", "contact-1", ""),
		planFile("file-2", "ver-2", "", "contact-2", ""),
	}, "\n"), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-2", 1, secondBody, false, false),
	}, "\n"), `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"conversion_of"}`, map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
	}, "contact-1", "contact-2")
	handoff := mustPlan(t, body, Mappings{Contacts: []Mapping{{"contact-1", contactA}, {"contact-2", contactB}}})
	if handoff.Documents[0].Disposition != DispositionInserted || handoff.Documents[0].Contact.DestinationID != contactA {
		t.Fatalf("contact file %+v", handoff.Documents[0])
	}
	if len(handoff.LinkIntents) != 0 || handoff.HeldLinks[0].Code != codeContradictory || handoff.HeldLinks[0].ArchiveKind != linkConversion {
		t.Fatalf("link %+v", handoff.HeldLinks)
	}
}

func TestPlanIntegrityFailureReturnsNoHandoff(t *testing.T) {
	body := mutate(positiveCase(), func(c *archiveCase) {
		c.badDigest = map[string]string{"documents/file-1/ver-1/original": strings.Repeat("ab", 32)}
	}).build(t)
	handoff, err := Plan(context.Background(), bytes.NewReader(body), int64(len(body)), Mappings{
		Matters: []Mapping{{"matter-1", destID(t, 1)}},
	})
	if handoff != nil || err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("handoff %+v err %v", handoff, err)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "documents/") {
		t.Fatalf("integrity error leaked archive detail: %v", err)
	}
}

func TestPlanCancellation(t *testing.T) {
	body := readyPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	handoff, err := Plan(ctx, bytes.NewReader(body), int64(len(body)), Mappings{})
	if handoff != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("handoff %+v err %v", handoff, err)
	}
}

func TestPlanExcludesFieldsTheSourceContractDoesNotEstablish(t *testing.T) {
	body := readyPair(t)
	handoff := mustPlan(t, body, Mappings{Matters: []Mapping{{"matter-1", destID(t, 1)}}})
	encoded, err := json.Marshal(handoff)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"attorney_only":true`, `"shared_with_client":true`, "protected-name-sentinel", "Synthetic document"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("handoff contains %s", forbidden)
		}
	}
	for _, reason := range []string{"display_name_unavailable", "arrived_name_unavailable", "attorney_only_unavailable", "shared_with_client_unavailable", "service_assigns_version_number", "service_rejects_declared_digest", "rendition_bytes_closed"} {
		if !hasExclusion(handoff, reason) {
			t.Fatalf("missing exclusion %s in %+v", reason, handoff.Exclusions)
		}
	}
	text := FormatHandoff(handoff)
	if strings.Contains(text, "file-1") || strings.Contains(text, digest(originalBody)) || !strings.Contains(text, "Domain writes: 0.") {
		t.Fatalf("summary %s", text)
	}
}

func TestPlanMapsAFolderWithItsMatter(t *testing.T) {
	matter := destID(t, 1)
	folder := destID(t, 2)
	contact := destID(t, 3)
	placed := planCase(t, planFile("file-1", "ver-1", "matter-1", "", "folder-1"), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	}, "folder-1")
	handoff := mustPlan(t, placed, Mappings{
		Matters: []Mapping{{"matter-1", matter}},
		Folders: []Mapping{{"folder-1", folder}},
	})
	document := handoff.Documents[0]
	if document.Disposition != DispositionInserted || document.Matter.DestinationID != matter || document.Folder.DestinationID != folder {
		t.Fatalf("placed %+v", document)
	}
	loose := planCase(t, planFile("file-1", "ver-1", "", "contact-1", "folder-1"), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	}, "contact-1", "folder-1")
	held := mustPlan(t, loose, Mappings{
		Contacts: []Mapping{{"contact-1", contact}},
		Folders:  []Mapping{{"folder-1", folder}},
	})
	looseDoc := held.Documents[0]
	if looseDoc.Disposition != DispositionHeld || looseDoc.Code != codeUnresolved {
		t.Fatalf("loose %+v", looseDoc)
	}
	if looseDoc.Folder.SourceID != "folder-1" || looseDoc.Folder.DestinationID != folder || looseDoc.Contact.DestinationID != contact {
		t.Fatalf("loose references dropped %+v", looseDoc)
	}
}

func TestPlanSameDestinationTwiceIsOneMapping(t *testing.T) {
	matter := destID(t, 1)
	upper := strings.ToUpper(matter)
	handoff := mustPlan(t, readyPair(t), Mappings{Matters: []Mapping{{"matter-1", matter}, {"matter-1", upper}}})
	if handoff.Documents[0].Disposition != DispositionInserted || handoff.Documents[0].Matter.DestinationID != matter {
		t.Fatalf("document %+v", handoff.Documents[0])
	}
}

func mustPlan(t *testing.T, body []byte, mappings Mappings) *Handoff {
	t.Helper()
	handoff, err := Plan(context.Background(), bytes.NewReader(body), int64(len(body)), mappings)
	if err != nil {
		t.Fatal(err)
	}
	return handoff
}

func readyPair(t *testing.T) []byte {
	t.Helper()
	return planCase(t, strings.Join([]string{
		planFile("file-1", "ver-1", "matter-1", "", ""),
		planFile("file-2", "ver-2", "matter-1", "", ""),
	}, "\n"), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-2", 1, secondBody, false, false),
	}, "\n"), `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"email_attachment"}`, map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
	})
}

func planCase(t *testing.T, files, versions, links string, blobs map[string]string, extra ...string) []byte {
	t.Helper()
	streams := map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"files":         files,
		"file_versions": versions,
	}
	for _, id := range extra {
		switch {
		case strings.HasPrefix(id, "matter-"):
			streams["matters"] += "\n" + `{"id":"` + id + `"}`
		case strings.HasPrefix(id, "contact-"), strings.HasPrefix(id, "folder-"):
			entity := "contacts"
			if strings.HasPrefix(id, "folder-") {
				entity = "folders"
			}
			if streams[entity] == "" {
				streams[entity] = `{"id":"` + id + `"}`
			} else {
				streams[entity] += "\n" + `{"id":"` + id + `"}`
			}
		}
	}
	if links != "" {
		streams["file_links"] = links
	}
	return archiveCase{completeness: "complete", streams: streams, blobs: blobs}.build(t)
}

func planFile(id, current, matter, contact, folder string) string {
	return `{"id":"` + id + `","current_version":{"entity":"file_versions","id":"` + current + `"},"matter":` + refJSON("matters", matter) + `,"contact":` + refJSON("contacts", contact) + `,"folder":` + refJSON("folders", folder) + `}`
}

func refJSON(entity, id string) string {
	if id == "" {
		return "null"
	}
	return `{"entity":"` + entity + `","id":"` + id + `"}`
}

func destID(t *testing.T, n uint64) string {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, 1, n)
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

func hasPlanFinding(handoff *Handoff, code, entity, id string) bool {
	for _, finding := range handoff.Findings {
		if finding.Code == code && finding.Entity == entity && finding.ID == id {
			return true
		}
	}
	return false
}

func hasExclusion(handoff *Handoff, reason string) bool {
	for _, exclusion := range handoff.Exclusions {
		if exclusion.Reason == reason {
			return true
		}
	}
	return false
}

func assertHandoffClean(t *testing.T, handoff *Handoff, extra string) {
	t.Helper()
	encoded, err := json.Marshal(handoff)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(extra, sentinel) || strings.Contains(extra, "file-1") || strings.Contains(extra, digest(originalBody)) {
		t.Fatalf("summary identified a record: %s", extra)
	}
	if strings.Contains(string(encoded), sentinel) || strings.Contains(string(encoded), "documents/") || strings.Contains(string(encoded), "Synthetic document") {
		t.Fatalf("handoff retained protected contents: %s", encoded)
	}
}
