package portabledocuments

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

func TestPlacementBlockReasons(t *testing.T) {
	matter := destID(t, 1)
	ready := DocumentPlan{
		SourceID: "file-1", Disposition: DispositionInserted, CurrentVersion: "ver-1",
		Matter: Anchor{SourceID: "matter-1", DestinationID: matter},
		Versions: []VersionPlan{{
			SourceID: "ver-1", Number: 1, MediaType: "application/pdf", SizeBytes: 1,
			SHA256: "0000000000000000000000000000000000000000000000000000000000000000", Original: OriginalVerified,
		}},
	}
	with := func(change func(*DocumentPlan)) DocumentPlan {
		doc := ready
		doc.Versions = append([]VersionPlan(nil), ready.Versions...)
		change(&doc)
		return doc
	}
	cases := []struct {
		name string
		doc  DocumentPlan
		file string
		want string
	}{
		{"ready", ready, "Letter.pdf", ""},
		{"unmapped", with(func(d *DocumentPlan) { d.Matter = Anchor{SourceID: "matter-9", Code: codeUnresolved} }), "Letter.pdf", PlaceUnmappedMatter},
		{"contradictory mapping", with(func(d *DocumentPlan) { d.Matter = Anchor{SourceID: "matter-1", Code: codeContradictory} }), "Letter.pdf", PlaceMappingConflict},
		{"no matter", with(func(d *DocumentPlan) { d.Matter = Anchor{} }), "Letter.pdf", PlaceNoMatter},
		{"withheld matter", with(func(d *DocumentPlan) { d.Matter = Anchor{Withheld: "not_requested", Code: codeWithheld} }), "Letter.pdf", PlaceHeld},
		{"unknown matter", with(func(d *DocumentPlan) { d.Matter = Anchor{Withheld: WithheldSourceUnknown, Code: codeWithheld} }), "Letter.pdf", PlaceUnknownMatter},
		{"contact", with(func(d *DocumentPlan) { d.Contact = Anchor{SourceID: "contact-1", Code: codeUnresolved} }), "Letter.pdf", PlaceContact},
		{"held original", with(func(d *DocumentPlan) { d.Disposition = DispositionHeld; d.Code = codeWithheld }), "Letter.pdf", PlaceHeld},
		{"excluded version", with(func(d *DocumentPlan) { d.Versions[0].Original = OriginalExcluded }), "Letter.pdf", PlaceHeld},
		{"missing name", ready, "", PlaceName},
		{"path name", ready, "a/b.pdf", PlaceName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := placementBlock(tc.doc, tc.file); got != tc.want {
				t.Fatalf("reason %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWriteReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{files.ErrPortableConflict, PlaceConflict},
		{domain.NotFound("matter"), PlaceForbidden},
		{domain.Forbidden("no"), PlaceForbidden},
		{errors.New("storage offline"), PlaceFailed},
	} {
		if got := writeReason(tc.err); got != tc.want {
			t.Fatalf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestPlaceMatterFilesRefusesUnsafeCallers(t *testing.T) {
	ctx := context.Background()
	id := Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "dataset-1"}
	staff := domain.Principal{UserID: domain.ID(destID(t, 9)), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	system := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}
	if _, err := PlaceMatterFiles(ctx, nil, system, MatterFilesRequest{Identity: id}); !isForbidden(err) {
		t.Fatalf("system caller: %v", err)
	}
	if _, err := PlaceMatterFiles(ctx, nil, staff, MatterFilesRequest{Identity: Identity{InstallationID: "install-1", SourceSystem: "my\tcase", DatasetID: "dataset-1"}}); !errors.Is(err, ErrRejected) {
		t.Fatalf("unsafe identity: %v", err)
	}
	if _, err := PlaceMatterFiles(ctx, nil, staff, MatterFilesRequest{Identity: id}); !errors.Is(err, ErrRejected) {
		t.Fatalf("missing service or archive: %v", err)
	}
}

// A MyCase matter id is "matters:<MyCase ID>". It names no archive path, so
// the validator, Plan, and the stored mapping all accept it, while file and
// version ids stay strict path tokens.
func TestPlacementAcceptsCanonicalMyCaseMatterIDs(t *testing.T) {
	matter := destID(t, 1)
	body := archiveCase{completeness: "complete", streams: map[string]string{
		"matters": `{"id":"matters:1001"}` + "\n" + `{"id":"matters:case with spaces"}`,
		"folders": `{"id":"folder-1"}`,
		"files": strings.Join([]string{
			planFile("file-1", "ver-1", "matters:1001", "", ""),
			planFile("file-2", "ver-2", "matters:1001", "", "folder-1"),
			planFile("file-3", "ver-3", "matters:case with spaces", "", ""),
		}, "\n"),
		"file_versions": strings.Join([]string{
			versionLine("ver-1", "file-1", 1, originalBody, false, false),
			versionLine("ver-2", "file-2", 1, secondBody, false, false),
			versionLine("ver-3", "file-3", 1, originalBody, false, false),
		}, "\n"),
		"file_links": `{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"photo_of"}`,
	}, blobs: map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-2/ver-2/original": secondBody,
		"documents/file-3/ver-3/original": originalBody,
	}}.build(t)
	ctx := context.Background()
	sources, err := SourceMatters(ctx, bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sources, []string{"matters:1001", "matters:case with spaces"}) {
		t.Fatalf("source matters %v", sources)
	}
	prep, handoff, err := placementPlan(ctx, bytes.NewReader(body), int64(len(body)), []Mapping{{"matters:1001", matter}})
	if err != nil {
		t.Fatalf("an unsupported link kind or a colon matter id blocked placement: %v", err)
	}
	if len(handoff.HeldLinks) != 1 {
		t.Fatalf("links %+v", handoff.HeldLinks)
	}
	got := map[string]DocumentPlan{}
	for _, document := range handoff.Documents {
		got[document.SourceID] = document
	}
	for _, id := range []string{"file-1", "file-2"} {
		document := got[id]
		if placementBlock(document, "Letter.pdf") != "" || document.Matter.DestinationID != matter || document.Folder != (Anchor{}) {
			t.Fatalf("%s not ready at the matter root: %+v", id, document)
		}
	}
	if placementBlock(got["file-3"], "Letter.pdf") != PlaceSourceIDUnusable {
		t.Fatalf("unusable matter ID: %+v", got["file-3"])
	}
	for _, file := range prep.Files {
		if file.ID == "file-2" && file.Folder.ID != "folder-1" {
			t.Fatalf("the byte preparation lost its source folder: %+v", file)
		}
	}
	if string(readOriginal(t, prep, "ver-2")) != secondBody {
		t.Fatal("placed bytes differ from the archive")
	}
	// A mapping id that could not be stored is ignored, never matched loosely.
	_, slashed, err := placementPlan(ctx, bytes.NewReader(body), int64(len(body)), []Mapping{{"matters/1001", matter}})
	if err != nil {
		t.Fatal(err)
	}
	if placementBlock(slashed.Documents[0], "Letter.pdf") != PlaceUnmappedMatter {
		t.Fatalf("slashed mapping %+v", slashed.Documents[0])
	}
}

func TestPlacementKeepsFileIDsStrict(t *testing.T) {
	body := archiveCase{completeness: "complete", streams: map[string]string{
		"matters":       `{"id":"matters:1001"}`,
		"files":         planFile("files:1", "ver-1", "matters:1001", "", ""),
		"file_versions": versionLine("ver-1", "files:1", 1, originalBody, false, false),
	}, blobs: map[string]string{}}.build(t)
	if _, err := SourceMatters(context.Background(), bytes.NewReader(body), int64(len(body))); err == nil {
		t.Fatal("a file id with a colon was accepted as a path segment")
	}
}

// Placement takes the dataset rule staging and evidence intake use
// (domain.PortableSourceLabel): a dataset ID with inner spaces, such as
// "Firm Export", is the ID the administrator confirmed and is accepted. The
// installation stays a token, and a label with outer space or a control
// character is refused.
func TestPlacementIdentityFollowsTheSourceLabelRule(t *testing.T) {
	for _, tc := range []struct {
		identity Identity
		ok       bool
	}{
		{Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "Firm Export"}, true},
		{Identity{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: "Smith/2019"}, true},
		{Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: strings.Repeat("d", 1<<8)}, true},
		{Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: strings.Repeat("d", 1<<8+1)}, false},
		{Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: " Firm Export"}, false},
		{Identity{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "Firm\tExport"}, false},
		{Identity{InstallationID: "install 1", SourceSystem: "mycase", DatasetID: "Firm Export"}, false},
	} {
		if got := validIdentity(tc.identity); got != tc.ok {
			t.Errorf("%+v: %t, want %t", tc.identity, got, tc.ok)
		}
		if got := readyReview(Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: destID(t, 1)}, tc.identity) == nil; got != tc.ok {
			t.Errorf("single-document import %+v: %t, want %t", tc.identity, got, tc.ok)
		}
	}
}

// The matter and file step runs CheckMatterFiles before it writes a matter
// or a mapping. It refuses what PlaceMatterFiles would refuse before placing
// anything: a checksum inventory that does not match a member, and a file
// version whose declared digest does not match its original while every
// checksum is consistent, which staging keeps as a held finding. A sound
// archive passes. Synthetic bytes only.
func TestCheckMatterFilesRefusesAnIntegrityFailureBeforeWrites(t *testing.T) {
	ctx := context.Background()
	sound := readyPair(t)
	if err := CheckMatterFiles(ctx, bytes.NewReader(sound), int64(len(sound))); err != nil {
		t.Fatalf("a sound archive was refused: %v", err)
	}
	inventory := mutate(positiveCase(), func(c *archiveCase) {
		c.badDigest = map[string]string{"documents/file-1/ver-1/original": strings.Repeat("ab", 32)}
	}).build(t)
	declared := planCase(t, planFile("file-1", "ver-1", "matter-1", "", ""),
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		"", map[string]string{"documents/file-1/ver-1/original": secondBody})
	for name, body := range map[string][]byte{"checksum inventory": inventory, "declared digest": declared} {
		err := CheckMatterFiles(ctx, bytes.NewReader(body), int64(len(body)))
		if err == nil {
			t.Fatalf("%s: an integrity failure passed the preflight", name)
		}
		if _, placeErr := SourceMatters(ctx, bytes.NewReader(body), int64(len(body))); placeErr == nil {
			t.Fatalf("%s: the preflight refused what placement accepts", name)
		}
		if strings.Contains(err.Error(), "documents/") {
			t.Fatalf("%s: the refusal leaked an archive path: %v", name, err)
		}
	}
	if err := CheckMatterFiles(ctx, nil, 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("no archive: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := CheckMatterFiles(cancelled, bytes.NewReader(sound), int64(len(sound))); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}
