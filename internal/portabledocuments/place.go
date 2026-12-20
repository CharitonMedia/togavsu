package portabledocuments

import (
	"context"
	"errors"
	"io"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// Reasons a migration file was not placed. Each is reported per source file;
// the other files in the archive are still placed.
const (
	// PlaceUnmappedMatter means the file names a source matter with no stored
	// mapping to a Togavsu matter. No matter is guessed.
	PlaceUnmappedMatter = "unmapped_matter"
	// PlaceSourceIDUnusable means the source matter ID cannot key a mapping.
	PlaceSourceIDUnusable = "source_id_unusable"
	// PlaceMappingConflict means the source matter maps to more than one
	// Togavsu matter, or to an id that is not a matter id.
	PlaceMappingConflict = "mapping_conflict"
	// PlaceNoMatter means the file names no source matter.
	PlaceNoMatter = "no_matter"
	// PlaceUnknownMatter means the source could not say which matter the file
	// belongs to: its matter reference is withheld as WithheldSourceUnknown,
	// for example a MyCase documents bundle file outside any case folder.
	PlaceUnknownMatter = "unknown_matter"
	// PlaceContact means the file is filed on a contact. Contact files are not
	// placed by a migration.
	PlaceContact = "contact_file"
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
	// mapped matter, for example because the matter does not exist or the
	// caller's role cannot add files there.
	PlaceForbidden = "forbidden"
	// PlaceFailed means the file service could not store the file. A later run
	// of the same migration retries it.
	PlaceFailed = "write_failed"
	// PlaceCommitUnknown means the store could not confirm the commit outcome.
	PlaceCommitUnknown = "commit_unknown"
	// PlaceLinkRefused means the administrator asked in this run to link the
	// file's source matter and that link was refused. The file is not placed,
	// not even in a matter an earlier link names, and a later run with an
	// accepted link places it.
	PlaceLinkRefused = "link_refused"
)

// WithheldSourceUnknown is the withheld-reference reason for a file whose
// source matter is not known. PlaceMatterFiles reports it as
// PlaceUnknownMatter.
const WithheldSourceUnknown = "source_id_unknown"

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
	// Refused lists source matters whose link the administrator asked for in
	// this run and that was refused. Their files are reported with
	// PlaceLinkRefused and never written, whatever Matters says for them.
	Refused []string
	// Staging is the verified preview for Archive. The migration entry
	// point supplies it to preserve file and version holds.
	Staging *portableimport.Preview
	// MyCaseClientHolds identifies only the supported unavailable-client
	// and ID-only matter shapes whose dependent files may still be filed.
	MyCaseClientHolds map[string]bool
}

// PlacedFile is one source file stored in its mapped matter, or found already
// stored there by an earlier run of the same migration.
type PlacedFile struct {
	SourceFileID string
	FileID       domain.ID
	MatterID     domain.ID
	Repeated     bool
	Duplicate    bool
}

// UnplacedFile is one source file left out, with a fixed reason code.
// SourceMatterID is the archived matter id the file names, if any.
type UnplacedFile struct {
	SourceFileID   string
	SourceMatterID string
	Reason         string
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
// failure places nothing; the caller runs CheckMatterFiles before any matter
// write, so that failure also leaves no matter or mapping. Each eligible file
// then goes through the same write Import uses: the file service authorizes
// the destination with the caller's role and matter checks, stores and encrypts the
// bytes, rehashes every original, runs the normal save path, and records
// provenance under the source identity. A repeated run, or a later verified
// upload of the same source, replays files already stored and stores the
// rest; a replay must match the source identity, the original, the name, and
// the destination, and the first upload's archive digest stays the stored
// provenance. A file that cannot be placed is reported with its reason, and
// the run continues. Cancellation stops the run and returns what was placed
// so far.
func PlaceMatterFiles(ctx context.Context, svc *files.Service, p domain.Principal, req MatterFilesRequest) (MatterFiles, error) {
	if err := ctx.Err(); err != nil {
		return MatterFiles{}, err
	}
	if err := actingUser(p); err != nil {
		return MatterFiles{}, err
	}
	if !validIdentity(req.Identity) {
		return MatterFiles{}, ErrRejected
	}
	if svc == nil || req.Archive == nil || req.Size < none {
		return MatterFiles{}, ErrRejected
	}
	refused := make(map[string]struct{}, len(req.Refused))
	for _, id := range req.Refused {
		refused[id] = struct{}{}
	}
	matters := make([]Mapping, 0, len(req.Matters))
	for _, mapping := range req.Matters {
		if _, skip := refused[mapping.SourceID]; !skip {
			matters = append(matters, mapping)
		}
	}
	prep, handoff, err := placementPlan(ctx, req.Archive, req.Size, matters)
	if err != nil {
		return MatterFiles{}, err
	}
	sum, err := archiveDigest(req.Archive, req.Size)
	if err != nil {
		return MatterFiles{}, err
	}
	byID := make(map[string]File, len(prep.Files))
	for _, file := range prep.Files {
		byID[file.ID] = file
	}
	staging := indexPlacementStaging(req.Staging)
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
		file := byID[document.SourceID]
		name := file.name
		unplaced := UnplacedFile{SourceFileID: document.SourceID, SourceMatterID: document.Matter.SourceID}
		if _, skip := refused[document.Matter.SourceID]; skip && document.Matter.SourceID != "" {
			unplaced.Reason = PlaceLinkRefused
			out.NotPlaced = append(out.NotPlaced, unplaced)
			continue
		}
		if reason := placementBlock(document, name); reason != "" {
			unplaced.Reason = reason
			out.NotPlaced = append(out.NotPlaced, unplaced)
			continue
		}
		versions := append([]VersionPlan(nil), document.Versions...)
		if !staging.accepts(file, req.MyCaseClientHolds[file.Matter.ID]) {
			unplaced.Reason = PlaceHeld
			out.NotPlaced = append(out.NotPlaced, unplaced)
			continue
		}
		if err := sameHistory(prep, document, versions); err != nil {
			unplaced.Reason = PlaceHeld
			out.NotPlaced = append(out.NotPlaced, unplaced)
			continue
		}
		imported, err := writeDocument(ctx, svc, p, prep, document, versions, name, req.Identity, sum, true)
		if err != nil {
			unplaced.Reason = writeReason(err)
			if unplaced.Reason != PlaceCommitUnknown && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				return out, err
			}
			out.NotPlaced = append(out.NotPlaced, unplaced)
			continue
		}
		out.Placed = append(out.Placed, PlacedFile{
			SourceFileID: document.SourceID, FileID: imported.FileID,
			MatterID: domain.ID(document.Matter.DestinationID), Repeated: imported.Repeated, Duplicate: imported.Duplicate,
		})
	}
	return out, nil
}

// CheckMatterFiles is the integrity preflight of the matter and file step.
// It reads and checks the archive exactly as PlaceMatterFiles does, with no
// mapping, and returns the error PlaceMatterFiles would return before it
// places anything: a checksum, schema, or document integrity failure, such as
// an original whose bytes do not match the digest its file version declares.
// The step runs it before it writes any matter or matter mapping, so a
// refused archive leaves no record behind. Nothing is written.
func CheckMatterFiles(ctx context.Context, input io.ReaderAt, size int64) error {
	if input == nil || size < none {
		return ErrRejected
	}
	_, _, err := placementPlan(ctx, input, size, nil)
	return err
}

// placementPlan reads the archive once and plans every file for its mapped
// matter. It accepts what Plan accepts: an integrity failure returns nothing,
// and a link kind the file service cannot store is counted, not fatal, since
// this step writes no link.
//
// The destination is the mapped matter's own files. A source folder is not a
// reason to leave a file out and is not recreated: the planned copy drops the
// folder reference, so the file is filed at the matter root. The preparation
// returned for reading bytes is unchanged.
func placementPlan(ctx context.Context, input io.ReaderAt, size int64, matters []Mapping) (*Preparation, *Handoff, error) {
	check, err := evaluate(ctx, input, size)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	result := check.result()
	if err := blockFindings(result); err != nil {
		return nil, nil, err
	}
	prep, err := check.preparation(result)
	if err != nil {
		return nil, nil, sanitize(err)
	}
	rooted := *prep
	rooted.Files = make([]File, len(prep.Files))
	for i, file := range prep.Files {
		file.Folder = Reference{}
		rooted.Files[i] = file
	}
	handoff, err := planPreparation(ctx, &rooted, Mappings{Matters: matters})
	if err != nil {
		return nil, nil, err
	}
	return prep, handoff, nil
}

// SourceMatters lists, once each and in archive order, the source matter ids
// that the archive's matter documents name. These are the ids an
// administrator links to Togavsu matters before the file step. The archive is
// checked the same way PlaceMatterFiles checks it. Nothing is written.
func SourceMatters(ctx context.Context, input io.ReaderAt, size int64) ([]string, error) {
	if input == nil || size < none {
		return nil, ErrRejected
	}
	_, handoff, err := placementPlan(ctx, input, size, nil)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	out := []string{}
	for _, document := range handoff.Documents {
		id := document.Matter.SourceID
		if id == "" || document.Matter.Withheld != "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

// placementStaging classifies only file and version decisions. A dependency
// hold can be excused only when the checked document shape proves that its
// only external dependency is a MyCase matter with the supported hold.
type placementStaging map[portableimport.Identity]string

func indexPlacementStaging(preview *portableimport.Preview) placementStaging {
	if preview == nil {
		return nil
	}
	records := make(placementStaging)
	for _, row := range preview.Records {
		if row.Identity.Entity == "files" || row.Identity.Entity == "file_versions" {
			records[row.Identity] = row.Disposition
		}
	}
	for _, finding := range preview.Findings {
		key := portableimport.Identity{Entity: finding.Entity, SourceID: finding.SourceID}
		state, exists := records[key]
		if !exists || state == "blocked" {
			continue
		}
		if finding.Code == "missing_dependency" && (state == "held" || state == "dependency") {
			records[key] = "dependency"
		} else {
			records[key] = "blocked"
		}
	}
	return records
}

func (s placementStaging) accepts(file File, myCaseClientHold bool) bool {
	if s == nil {
		return true
	}
	// The original preparation keeps the source folder and contact, even
	// though placement itself saves at the destination matter root.
	dependency := myCaseClientHold && file.Contact == (Reference{}) && file.Folder == (Reference{})
	if !s.acceptsRecord("files", file.ID, dependency) {
		return false
	}
	for _, version := range file.Versions {
		if !s.acceptsRecord("file_versions", version.ID, dependency && version.Original == OriginalVerified) {
			return false
		}
	}
	return true
}

func (s placementStaging) acceptsRecord(entity, id string, dependency bool) bool {
	state := s[portableimport.Identity{Entity: entity, SourceID: id}]
	return state == "inserted" || state == "unchanged" || (dependency && state == "dependency")
}

// placementBlock returns the reason a planned document is not placed, or ""
// when its matter is mapped and its originals are a verified history. A
// source folder is not a block; placementPlan files it at the matter root.
func placementBlock(document DocumentPlan, name string) string {
	matter := document.Matter
	switch {
	case matter.Withheld == WithheldSourceUnknown && matter.SourceID == "":
		return PlaceUnknownMatter
	case matter.Withheld != "":
		return PlaceHeld
	case matter.SourceID == "":
		return PlaceNoMatter
	case !files.ValidPortableSourceMatterID(matter.SourceID):
		return PlaceSourceIDUnusable
	case matter.Code == codeUnresolved:
		return PlaceUnmappedMatter
	case matter.Code != "" || matter.DestinationID == "":
		return PlaceMappingConflict
	case document.Contact.SourceID != "" || document.Contact.Withheld != "":
		return PlaceContact
	case document.Disposition != DispositionInserted || document.Code != "" || !contiguousOriginals(document):
		return PlaceHeld
	case !displayName(name):
		return PlaceName
	}
	return ""
}

func writeReason(err error) string {
	if errors.Is(err, files.ErrCommitUnknown) {
		return PlaceCommitUnknown
	}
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
