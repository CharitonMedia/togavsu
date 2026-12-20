package portabledocuments

import (
	"context"
	"errors"
	"io"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// Reasons a migration file was not placed. Each is reported per source file;
// the other files in the archive are still placed.
const (
	// PlaceUnmappedMatter means the file names a source matter with no stored
	// mapping to a Togavsu matter. No matter is guessed.
	PlaceUnmappedMatter = "unmapped_matter"
	// PlaceMappingConflict means the source matter maps to more than one
	// Togavsu matter, or to an id that is not a matter id.
	PlaceMappingConflict = "mapping_conflict"
	// PlaceNoMatter means the file names no source matter.
	PlaceNoMatter = "no_matter"
	// PlaceContact means the file is filed on a contact. Contact files are not
	// placed by a migration.
	PlaceContact = "contact_file"
	// PlaceFolder means the file names a source folder. Source folders have no
	// mapping, so the file is not filed at a guessed folder or the matter root.
	PlaceFolder = "folder_unmapped"
	// PlaceHeld means the archive withholds or contradicts this file: an
	// excluded or quarantined original, a gap in its history, a current version
	// that is not last, or an access flag a plain matter file cannot keep.
	PlaceHeld = "held"
	// PlaceName means the archive carries no usable file name.
	PlaceName = "name_unavailable"
	// PlaceConflict means this source file was already placed with different
	// bytes, placement, or name. The existing file is unchanged.
	PlaceConflict = "conflict"
	// PlaceForbidden means the acting administrator may not add a file to the
	// mapped matter, for example because of a matter wall.
	PlaceForbidden = "forbidden"
	// PlaceFailed means the file service could not store the file. A later run
	// of the same migration retries it.
	PlaceFailed = "write_failed"
)

// MatterFilesRequest is one immutable migration archive, its verified source
// identity, and the stored source-matter mappings for that identity.
type MatterFilesRequest struct {
	Archive  io.ReaderAt
	Size     int64
	Identity Identity
	// Matters maps an archived matter id to the Togavsu matter that received
	// it. Only these ids are used. A file whose matter is absent here is
	// reported, never matched by name or title.
	Matters []Mapping
}

// PlacedFile is one source file stored in its mapped matter, or found already
// stored there by an earlier run of the same migration.
type PlacedFile struct {
	SourceFileID string
	FileID       domain.ID
	MatterID     domain.ID
	Repeated     bool
}

// UnplacedFile is one source file left out, with a fixed reason code.
type UnplacedFile struct {
	SourceFileID string
	Reason       string
}

// MatterFiles is the outcome of one placement run. Links and renditions are
// never written by this run; their counts are reported.
type MatterFiles struct {
	Placed           []PlacedFile
	NotPlaced        []UnplacedFile
	LinksNotWritten  int
	RenditionsClosed int
}

// PlaceMatterFiles stores every eligible matter document in the archive in
// the Togavsu matter its source matter maps to.
//
// The administrator authorized the migration before this call; there is no
// per-file approval. The whole archive is validated first, and an integrity
// failure places nothing. Each eligible file then goes through the same write
// Import uses: the file service authorizes the destination with the caller's
// matter walls, stores and encrypts the bytes, rehashes every original, runs
// the normal save path, and records provenance under the source identity. A
// repeated run replays files already stored and stores the rest. A file that
// cannot be placed is reported with its reason, and the run continues.
// Cancellation stops the run and returns what was placed so far.
func PlaceMatterFiles(ctx context.Context, svc *files.Service, p domain.Principal, req MatterFilesRequest) (MatterFiles, error) {
	if err := ctx.Err(); err != nil {
		return MatterFiles{}, err
	}
	if err := actingUser(p); err != nil {
		return MatterFiles{}, err
	}
	for _, part := range []string{req.Identity.InstallationID, req.Identity.SourceSystem, req.Identity.DatasetID} {
		if !identityToken(part) {
			return MatterFiles{}, ErrRejected
		}
	}
	if svc == nil || req.Archive == nil || req.Size < none {
		return MatterFiles{}, ErrRejected
	}
	handoff, err := Plan(ctx, req.Archive, req.Size, Mappings{Matters: req.Matters})
	if err != nil {
		return MatterFiles{}, err
	}
	prep, err := Prepare(ctx, req.Archive, req.Size)
	if err != nil {
		return MatterFiles{}, err
	}
	sum, err := archiveDigest(req.Archive, req.Size)
	if err != nil {
		return MatterFiles{}, err
	}
	names := make(map[string]string, len(prep.Files))
	for _, file := range prep.Files {
		names[file.ID] = file.name
	}
	out := MatterFiles{
		Placed:           []PlacedFile{},
		NotPlaced:        []UnplacedFile{},
		LinksNotWritten:  len(handoff.LinkIntents) + len(handoff.HeldLinks),
		RenditionsClosed: handoff.Renditions,
	}
	for _, document := range handoff.Documents {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		name := names[document.SourceID]
		if reason := placementBlock(document, name); reason != "" {
			out.NotPlaced = append(out.NotPlaced, UnplacedFile{SourceFileID: document.SourceID, Reason: reason})
			continue
		}
		versions := append([]VersionPlan(nil), document.Versions...)
		if err := sameHistory(prep, document, versions); err != nil {
			out.NotPlaced = append(out.NotPlaced, UnplacedFile{SourceFileID: document.SourceID, Reason: PlaceHeld})
			continue
		}
		imported, err := writeDocument(ctx, svc, p, prep, document, versions, name, req.Identity, sum)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return out, err
			}
			out.NotPlaced = append(out.NotPlaced, UnplacedFile{SourceFileID: document.SourceID, Reason: writeReason(err)})
			continue
		}
		out.Placed = append(out.Placed, PlacedFile{
			SourceFileID: document.SourceID, FileID: imported.FileID,
			MatterID: domain.ID(document.Matter.DestinationID), Repeated: imported.Repeated,
		})
	}
	return out, nil
}

// placementBlock returns the reason a planned document is not placed, or ""
// when its matter is mapped and its originals are a verified history.
func placementBlock(document DocumentPlan, name string) string {
	matter := document.Matter
	switch {
	case matter.Withheld != "":
		return PlaceHeld
	case matter.SourceID == "":
		return PlaceNoMatter
	case matter.Code == codeUnresolved:
		return PlaceUnmappedMatter
	case matter.Code != "" || matter.DestinationID == "":
		return PlaceMappingConflict
	case document.Contact.SourceID != "" || document.Contact.Withheld != "":
		return PlaceContact
	case document.Folder.SourceID != "" || document.Folder.Withheld != "":
		return PlaceFolder
	case document.Disposition != DispositionInserted || document.Code != "" || !contiguousOriginals(document):
		return PlaceHeld
	case !displayName(name):
		return PlaceName
	}
	return ""
}

func writeReason(err error) string {
	if errors.Is(err, files.ErrPortableConflict) {
		return PlaceConflict
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case domain.CodeForbidden, domain.CodeNotFound:
			return PlaceForbidden
		case domain.CodeConflict:
			return PlaceConflict
		}
	}
	return PlaceFailed
}
