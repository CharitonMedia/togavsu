package portabledocuments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// ErrRejected means the archive, mapping, or review cannot be imported.
// Nothing was written.
var ErrRejected = errors.New("document import rejected")

const (
	// none and one are the only counts this slice accepts. They are fixed
	// shape checks, expressed without a bare numeric literal.
	none = iota
	one
)

// nameLimit matches the file service's common file-name length.
const nameLimit = 1<<8 - 1

// Identity is the stable source of one archive. A later call with the same
// identity and the same original replays the destination file.
type Identity struct {
	InstallationID string
	SourceSystem   string
	DatasetID      string
}

// Review is the destination a person has already checked. Import does not
// treat a plan as permission to write.
type Review struct {
	Confirmed   bool
	DisplayName string
	MatterID    string
	FolderID    string
}

// ImportRequest is one immutable archive and the reviewed destination for its
// originals. BeforeCommit is supported for a single original and runs inside
// the file transaction after the provenance row is staged. A returned error
// rolls the file, provenance, and audit back. NotifyArrival is supported for
// a single original: the file service runs the after-commit version
// subscriber once, after a new original has durably committed. A request
// with either one must not run inside a transaction on the file service's
// pool; the file service refuses it with files.ErrPortableTransaction.
type ImportRequest struct {
	Archive       io.ReaderAt
	Size          int64
	Mappings      Mappings
	Identity      Identity
	Review        Review
	BeforeCommit  func(context.Context) error
	NotifyArrival bool
}

// ImportedVersion is one stored original in source order.
type ImportedVersion struct {
	VersionID       domain.ID
	SourceVersionID string
	Number          uint64
	MediaType       string
	SHA256          string
	SizeBytes       int64
}

// Imported is the new matter file, or the same file when the call is a replay.
// VersionID is the archive's current version. Versions lists every original
// when the file has a history. A one-version import leaves Versions nil.
type Imported struct {
	FileID          domain.ID
	VersionID       domain.ID
	SourceFileID    string
	SourceVersionID string
	SHA256          string
	SizeBytes       int64
	Repeated        bool
	Versions        []ImportedVersion
}

// Import writes one reviewed document through the file service.
//
// The archive must stay unchanged for the call. Plan selects the originals.
// Prepare opens that same archive again, and the file service hashes each
// original once more as it stores it. A one-version document uses the
// original write. A longer contiguous history is stored and published
// together, so a later failure leaves no file. A held document, a gap, a
// current version that is not last, a link, a rendition, a missing name, or
// a destination that does not match the review is refused. An existing file
// is not modified.
func Import(ctx context.Context, svc *files.Service, p domain.Principal, req ImportRequest) (Imported, error) {
	if err := ctx.Err(); err != nil {
		return Imported{}, err
	}
	if err := actingUser(p); err != nil {
		return Imported{}, err
	}
	if (req.BeforeCommit != nil || req.NotifyArrival) && svc != nil && svc.TransactionOpen(ctx) {
		return Imported{}, files.ErrPortableTransaction
	}
	if err := readyReview(req.Review, req.Identity); err != nil {
		return Imported{}, err
	}
	if req.Archive == nil || req.Size < none {
		return Imported{}, ErrRejected
	}
	handoff, err := Plan(ctx, req.Archive, req.Size, req.Mappings)
	if err != nil {
		return Imported{}, err
	}
	document, versions, err := selectedOriginals(handoff, req.Review)
	if err != nil {
		return Imported{}, err
	}
	prep, err := Prepare(ctx, req.Archive, req.Size)
	if err != nil {
		return Imported{}, err
	}
	if err := sameHistory(prep, document, versions); err != nil {
		return Imported{}, err
	}
	if svc == nil {
		return Imported{}, ErrRejected
	}
	sum, err := archiveDigest(req.Archive, req.Size)
	if err != nil {
		return Imported{}, err
	}
	if len(versions) == one {
		version := versions[0]
		size, ok := fitSize(version.SizeBytes)
		if !ok {
			return Imported{}, ErrRejected
		}
		stored, err := svc.ImportPortableOriginal(ctx, p, files.PortableOriginal{
			Name: req.Review.DisplayName, MatterID: domain.ID(document.Matter.DestinationID), FolderID: domain.ID(document.Folder.DestinationID),
			MediaType: version.MediaType, Size: size, SHA256: version.SHA256,
			InstallationID: req.Identity.InstallationID, SourceSystem: req.Identity.SourceSystem, DatasetID: req.Identity.DatasetID,
			SourceFileID: document.SourceID, SourceVersionID: version.SourceID, ArchiveSHA256: sum,
			BeforeCommit: req.BeforeCommit, NotifyArrival: req.NotifyArrival,
		}, &originalStream{open: func() (io.ReadCloser, error) {
			return prep.OpenOriginal(ctx, version.SourceID)
		}})
		if err != nil {
			return Imported{}, err
		}
		if stored.File.ID == "" || stored.File.CurrentVersionID == nil {
			return Imported{}, ErrRejected
		}
		return Imported{
			FileID: stored.File.ID, VersionID: *stored.File.CurrentVersionID,
			SourceFileID: document.SourceID, SourceVersionID: version.SourceID,
			SHA256: version.SHA256, SizeBytes: size, Repeated: stored.Repeated,
		}, nil
	}
	if req.BeforeCommit != nil || req.NotifyArrival {
		return Imported{}, ErrRejected
	}
	history, err := historyInput(document, versions, req, sum)
	if err != nil {
		return Imported{}, err
	}
	stored, err := svc.ImportPortableHistory(ctx, p, history, func(id string) (io.ReadCloser, error) {
		return prep.OpenOriginal(ctx, id)
	})
	if err != nil {
		return Imported{}, err
	}
	return importedHistory(document.SourceID, stored)
}

func actingUser(p domain.Principal) error {
	if p.UserID.IsZero() || p.UserID == domain.SystemUserID || p.ModuleID != "" || p.PublicWorkflowID != "" {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	switch p.Source {
	case domain.SourceUI, domain.SourceAPIToken:
	default:
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if p.HasRole(domain.RoleClient) && !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	return nil
}

func readyReview(review Review, identity Identity) error {
	if !review.Confirmed || !displayName(review.DisplayName) {
		return ErrRejected
	}
	matter, err := destinationID(review.MatterID, true)
	if err != nil || matter == "" {
		return ErrRejected
	}
	if _, err := destinationID(review.FolderID, false); err != nil {
		return ErrRejected
	}
	if !identityToken(identity.InstallationID) || !sourceLabel(identity.SourceSystem) || !sourceLabel(identity.DatasetID) {
		return ErrRejected
	}
	return nil
}

func displayName(name string) bool {
	if strings.TrimSpace(name) == "" || len(name) > nameLimit {
		return false
	}
	return utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

func declaredMedia(value string) bool {
	if value == "" || len(value) > nameLimit || controls(value) {
		return false
	}
	parsed, _, err := mime.ParseMediaType(value)
	return err == nil && mediaPair(parsed)
}

func mediaPair(parsed string) bool {
	parts := strings.Split(parsed, "/")
	var count int
	for _, part := range parts {
		if part == "" {
			return false
		}
		count++
	}
	return count == one+one
}

func controls(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func destinationID(value string, required bool) (string, error) {
	if value == "" {
		if required {
			return "", ErrRejected
		}
		return "", nil
	}
	id, err := domain.ParseID(value)
	if err != nil {
		return "", ErrRejected
	}
	return string(id), nil
}

func identityToken(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > nameLimit || strings.ContainsAny(value, "/\\") || controls(value) || spaces(value) {
		return false
	}
	return true
}

// maxSourceLabel is the longest source system or dataset name that source
// registration accepts.
const maxSourceLabel = nameLimit + 1

// sourceLabel reports whether value can be the approved source system or
// dataset name. Registration, staging, and approval accept a name with inner
// spaces, such as "Legacy DMS", so the import accepts it too and passes it on
// unchanged. An empty name, "." or "..", leading or trailing space, a path
// separator, a control character, or a name longer than registration allows is
// still refused.
func sourceLabel(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > maxSourceLabel || strings.TrimSpace(value) != value || strings.ContainsAny(value, "/\\") || controls(value) {
		return false
	}
	return true
}

func spaces(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// SupportedOriginal reports the single verified source version 1 original
// this slice can approve. It does not write a file, a row, or a byte.
func SupportedOriginal(handoff *Handoff, review Review) (DocumentPlan, VersionPlan, error) {
	document, versions, err := selectedOriginals(handoff, review)
	if err != nil || len(versions) != one {
		return DocumentPlan{}, VersionPlan{}, ErrRejected
	}
	return document, versions[0], nil
}

func selectedOriginals(handoff *Handoff, review Review) (DocumentPlan, []VersionPlan, error) {
	if handoff == nil || handoff.CommitAllowed || !handoff.ReviewBlocked || handoff.DomainWrites != none {
		return DocumentPlan{}, nil, ErrRejected
	}
	if len(handoff.Documents) != one || len(handoff.LinkIntents) != none || len(handoff.HeldLinks) != none || handoff.Renditions != none || len(handoff.Findings) != none {
		return DocumentPlan{}, nil, ErrRejected
	}
	document := handoff.Documents[0]
	if document.Disposition != DispositionInserted || document.Code != "" || !contiguousOriginals(document) {
		return DocumentPlan{}, nil, ErrRejected
	}
	if document.Matter.DestinationID == "" || document.Matter.Code != "" || document.Contact.SourceID != "" || document.Contact.DestinationID != "" || document.Contact.Code != "" || document.Contact.Withheld != "" {
		return DocumentPlan{}, nil, ErrRejected
	}
	if document.Folder.Code != "" || document.Folder.Withheld != "" {
		return DocumentPlan{}, nil, ErrRejected
	}
	if document.Folder.SourceID == "" && document.Folder.DestinationID != "" {
		return DocumentPlan{}, nil, ErrRejected
	}
	if document.Folder.SourceID != "" && document.Folder.DestinationID == "" {
		return DocumentPlan{}, nil, ErrRejected
	}
	matter, err := destinationID(review.MatterID, true)
	if err != nil || matter != document.Matter.DestinationID {
		return DocumentPlan{}, nil, ErrRejected
	}
	folder, err := destinationID(review.FolderID, false)
	if err != nil || folder != document.Folder.DestinationID {
		return DocumentPlan{}, nil, ErrRejected
	}
	return document, append([]VersionPlan(nil), document.Versions...), nil
}

func contiguousOriginals(document DocumentPlan) bool {
	versions := document.Versions
	if len(versions) < one || document.CurrentVersion == "" || versions[len(versions)-1].SourceID != document.CurrentVersion {
		return false
	}
	seen := map[string]struct{}{}
	for i, version := range versions {
		if version.Number != uint64(i)+uint64(one) || version.SourceID == "" || version.Original != OriginalVerified {
			return false
		}
		if _, dup := seen[version.SourceID]; dup {
			return false
		}
		seen[version.SourceID] = struct{}{}
		if version.SHA256 == "" || !declaredMedia(version.MediaType) {
			return false
		}
		if _, ok := fitSize(version.SizeBytes); !ok {
			return false
		}
		if _, ok := fitNumber(version.Number); !ok {
			return false
		}
	}
	return true
}

func sameHistory(prep *Preparation, document DocumentPlan, versions []VersionPlan) error {
	if prep == nil {
		return ErrRejected
	}
	var file *File
	for i := range prep.Files {
		if prep.Files[i].ID == document.SourceID {
			file = &prep.Files[i]
			break
		}
	}
	if file == nil || !file.Approved || file.CurrentVersion != document.CurrentVersion || len(file.Versions) != len(versions) {
		return ErrRejected
	}
	for i, version := range versions {
		got := file.Versions[i]
		if got.ID != version.SourceID || got.Number != version.Number || got.Original != OriginalVerified || got.SHA256 != version.SHA256 || got.SizeBytes != version.SizeBytes || got.MediaType != version.MediaType {
			return ErrRejected
		}
	}
	return nil
}

func historyInput(document DocumentPlan, versions []VersionPlan, req ImportRequest, sum string) (files.PortableHistory, error) {
	parts := make([]files.PortableHistoryVersion, len(versions))
	for i, version := range versions {
		size, ok := fitSize(version.SizeBytes)
		number, numbered := fitNumber(version.Number)
		if !ok || !numbered {
			return files.PortableHistory{}, ErrRejected
		}
		parts[i] = files.PortableHistoryVersion{
			MediaType: version.MediaType, Size: size, SHA256: version.SHA256,
			SourceVersionID: version.SourceID, SourceVersionNumber: number,
		}
	}
	return files.PortableHistory{
		Name: req.Review.DisplayName, MatterID: domain.ID(document.Matter.DestinationID), FolderID: domain.ID(document.Folder.DestinationID),
		InstallationID: req.Identity.InstallationID, SourceSystem: req.Identity.SourceSystem, DatasetID: req.Identity.DatasetID,
		SourceFileID: document.SourceID, ArchiveSHA256: sum, Versions: parts,
	}, nil
}

func importedHistory(sourceFile string, stored files.PortableHistoryImported) (Imported, error) {
	if stored.File.ID == "" || stored.File.CurrentVersionID == nil || len(stored.Versions) < one+one {
		return Imported{}, ErrRejected
	}
	last := stored.Versions[len(stored.Versions)-1]
	if last.VersionID != *stored.File.CurrentVersionID || last.VersionID == "" {
		return Imported{}, ErrRejected
	}
	versions := make([]ImportedVersion, len(stored.Versions))
	for i, version := range stored.Versions {
		if version.VersionID == "" || version.SourceVersionID == "" || version.Number != i+one || version.SHA256 == "" {
			return Imported{}, ErrRejected
		}
		versions[i] = ImportedVersion{
			VersionID: version.VersionID, SourceVersionID: version.SourceVersionID, Number: uint64(version.Number),
			MediaType: version.MediaType, SHA256: version.SHA256, SizeBytes: version.SizeBytes,
		}
	}
	return Imported{
		FileID: stored.File.ID, VersionID: last.VersionID, SourceFileID: sourceFile, SourceVersionID: last.SourceVersionID,
		SHA256: last.SHA256, SizeBytes: last.SizeBytes, Repeated: stored.Repeated, Versions: versions,
	}, nil
}

func fitSize(n uint64) (int64, bool) {
	if n > uint64(math.MaxInt64) {
		return none, false
	}
	return int64(n), true
}

func fitNumber(n uint64) (int64, bool) {
	if n == uint64(none) || n > uint64(math.MaxInt32) {
		return none, false
	}
	return int64(n), true
}

func archiveDigest(input io.ReaderAt, size int64) (string, error) {
	h := sha256.New()
	buf := make([]byte, 32<<10)
	var off int64
	for off < size {
		n, err := input.ReadAt(buf, off)
		if n > none {
			if off+int64(n) > size {
				n = int(size - off)
			}
			if _, werr := h.Write(buf[:n]); werr != nil {
				return "", werr
			}
			off += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if n == none {
			return "", ErrRejected
		}
	}
	if off != size {
		return "", ErrRejected
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type originalStream struct {
	open func() (io.ReadCloser, error)
	rc   io.ReadCloser
}

func (s *originalStream) Read(p []byte) (int, error) {
	if s.rc == nil {
		rc, err := s.open()
		if err != nil {
			return 0, err
		}
		s.rc = rc
	}
	return s.rc.Read(p)
}

func (s *originalStream) Close() error {
	if s.rc == nil {
		return nil
	}
	err := s.rc.Close()
	s.rc = nil
	return err
}
