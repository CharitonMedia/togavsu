package portabledocuments

import (
	"context"
	"errors"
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
		{"contact", with(func(d *DocumentPlan) { d.Contact = Anchor{SourceID: "contact-1", Code: codeUnresolved} }), "Letter.pdf", PlaceContact},
		{"folder", with(func(d *DocumentPlan) { d.Folder = Anchor{SourceID: "folder-1", Code: codeUnresolved} }), "Letter.pdf", PlaceFolder},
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
	if _, err := PlaceMatterFiles(ctx, nil, staff, MatterFilesRequest{Identity: Identity{InstallationID: "install-1", SourceSystem: "my case", DatasetID: "dataset-1"}}); !errors.Is(err, ErrRejected) {
		t.Fatalf("unsafe identity: %v", err)
	}
	if _, err := PlaceMatterFiles(ctx, nil, staff, MatterFilesRequest{Identity: id}); !errors.Is(err, ErrRejected) {
		t.Fatalf("missing service or archive: %v", err)
	}
}
