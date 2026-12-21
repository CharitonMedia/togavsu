package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrPortableConflict means this source document was already imported with
// different bytes, versions, placement, or name. The existing file is left unchanged.
var ErrPortableConflict = errors.New("files: portable original conflict")

// ErrPortableSourceBytesChanged identifies a new original at the same MyCase path.
var ErrPortableSourceBytesChanged = fmt.Errorf("%w: source bytes changed", ErrPortableConflict)

// portableImportFault runs inside the import transaction after the provenance
// row is inserted. A non-nil error rolls the file, version, audit, and
// provenance back and deletes the stored bytes.
var portableImportFault func() error

// PortableOriginal is one verified source original to store as a new matter
// file. The caller has already checked the archive. This method rechecks the
// size and digest while the bytes are stored, and it does not update a file
// that already exists.
type PortableOriginal struct {
	Name            string
	MatterID        domain.ID
	FolderID        domain.ID
	MediaType       string
	Size            int64
	SHA256          string
	InstallationID  string
	SourceSystem    string
	DatasetID       string
	SourceFileID    string
	SourceVersionID string
	ArchiveSHA256   string
	SourceSavedAt   time.Time
	// MyCaseBundle reuses an original from the same case folder across
	// split uploads.
	MyCaseBundle bool
	// AuthorizeCommit optionally rechecks the initiating actor inside the
	// file transaction after storage. An error rolls back the new original.
	AuthorizeCommit func(context.Context) error
}

// PortableImported is the destination file for one source original.
type PortableImported struct {
	File     FileView
	Repeated bool
}

// AuthorizePortableDestination checks that p may add a file at matterID and
// folderID. It uses the same actor, matter, and folder checks as
// ImportPortableOriginal and does not store a file or a byte.
func (s *Service) AuthorizePortableDestination(ctx context.Context, p domain.Principal, matterID, folderID domain.ID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if err := portableActor(p); err != nil {
		return err
	}
	if matterID == "" {
		return domain.Invalid("matter_id", "a portable original needs a matter")
	}
	if _, err := domain.ParseID(string(matterID)); err != nil {
		return domain.Invalid("matter_id", "a portable original needs a matter")
	}
	if folderID != "" {
		if _, err := domain.ParseID(string(folderID)); err != nil {
			return domain.Invalid("folder_id", "the folder is not one of this file's matter folders")
		}
	}
	if err := s.canWriteTo(ctx, p, matterID, "", false); err != nil {
		return err
	}
	return s.checkFolder(ctx, folderID, matterID)
}

// ImportPortableOriginal stores one new matter file from r, or returns the
// file already stored for the same source identity. It uses the caller's
// authorization, the default storage backend, and the file transaction and
// audit path. It grants no client, module, or public access, does not invent
// a user, does not write a link or a rendition, and does not change an
// existing file. There is no HTTP route.
func (s *Service) ImportPortableOriginal(ctx context.Context, p domain.Principal, in PortableOriginal, r io.Reader) (PortableImported, error) {
	if err := ctx.Err(); err != nil {
		return PortableImported{}, err
	}
	if err := portableActor(p); err != nil {
		return PortableImported{}, err
	}
	if err := validName(in.Name); err != nil {
		return PortableImported{}, err
	}
	if err := validPortableOriginal(in); err != nil {
		return PortableImported{}, err
	}
	if err := s.canWriteTo(ctx, p, in.MatterID, "", false); err != nil {
		return PortableImported{}, err
	}
	if err := s.checkFolder(ctx, in.FolderID, in.MatterID); err != nil {
		return PortableImported{}, err
	}
	existing, found, err := s.loadPortableOriginal(ctx, in)
	if err != nil {
		return PortableImported{}, err
	}
	if found {
		if !samePortableOriginal(existing, in) {
			return PortableImported{}, portableOriginalConflict(existing, in)
		}
		view, err := s.replayPortableOriginal(ctx, p, existing)
		if err != nil {
			return PortableImported{}, err
		}
		return PortableImported{File: view, Repeated: true}, nil
	}
	if r == nil {
		return PortableImported{}, domain.Invalid("body", "the original is required")
	}
	defer func() {
		if c, ok := r.(io.Closer); ok {
			_ = c.Close()
		}
	}()
	view, err := s.create(ctx, p, NewFile{
		Name: in.Name, MatterID: in.MatterID, FolderID: in.FolderID,
		MediaType: in.MediaType, Source: "importer", How: "upload", Origin: "firm", seal: true,
		sourceSavedAt: in.SourceSavedAt,
	}, r, in.Size, in.SHA256, func(ctx context.Context, f fileRow, v domain.FileVersion) error {
		if in.AuthorizeCommit != nil {
			if err := in.AuthorizeCommit(ctx); err != nil {
				return err
			}
		}
		if v.Number != int(zero)+1 || v.SHA256 != in.SHA256 || v.SizeBytes != in.Size || f.MatterID != in.MatterID || f.Name != in.Name {
			return ErrPortableConflict
		}
		if f.AttorneyOnly || f.SharedWithClient || f.Library || f.ContactID != "" || f.Source != "importer" {
			return ErrPortableConflict
		}
		if err := s.st.insertDocumentProvenance(ctx, in, f, v); err != nil {
			return err
		}
		if portableImportFault != nil {
			return portableImportFault()
		}
		return nil
	})
	if err != nil {
		if portableUnique(err) {
			again, found, loadErr := s.loadPortableOriginal(ctx, in)
			if loadErr != nil {
				return PortableImported{}, loadErr
			}
			if found && samePortableOriginal(again, in) {
				replay, replayErr := s.replayPortableOriginal(ctx, p, again)
				if replayErr != nil {
					return PortableImported{}, replayErr
				}
				return PortableImported{File: replay, Repeated: true}, nil
			}
			if found {
				return PortableImported{}, portableOriginalConflict(again, in)
			}
			return PortableImported{}, ErrPortableConflict
		}
		return PortableImported{}, err
	}
	return PortableImported{File: view}, nil
}

func portableActor(p domain.Principal) error {
	if p.UserID.IsZero() || p.UserID == domain.SystemUserID || p.ModuleID != "" || p.PublicWorkflowID != "" {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	switch p.Source {
	case domain.SourceUI, domain.SourceAPIToken:
	default:
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if clientOnly(p) || (!p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff)) {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	return nil
}

func validPortableOriginal(in PortableOriginal) error {
	if in.MyCaseBundle && in.SourceSystem != "mycase" {
		return domain.Invalid("source", "the bundle must be a MyCase export")
	}
	if in.MatterID == "" {
		return domain.Invalid("matter_id", "a portable original needs a matter")
	}
	if _, err := domain.ParseID(string(in.MatterID)); err != nil {
		return domain.Invalid("matter_id", "a portable original needs a matter")
	}
	if in.FolderID != "" {
		if _, err := domain.ParseID(string(in.FolderID)); err != nil {
			return domain.Invalid("folder_id", "the folder is not one of this file's matter folders")
		}
	}
	if in.Size < zero || !validSHA(in.SHA256) || !validSHA(in.ArchiveSHA256) || !validMediaType(in.MediaType) {
		return domain.Invalid("sha256", "the original size and digest are required")
	}
	for _, part := range []string{in.InstallationID, in.SourceSystem, in.DatasetID, in.SourceFileID, in.SourceVersionID} {
		if !portableToken(part) {
			return domain.Invalid("source", "the source identity is required")
		}
	}
	return nil
}

func validSHA(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, c := range value {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

func validMediaType(value string) bool {
	if value == "" || len(value) > maxName || controls(value) {
		return false
	}
	// ParseMediaType accepts parameter whitespace, such as "charset=utf-8", and
	// also Content-Disposition values that have no subtype. The declared text
	// is what provenance stores; parsing does not rewrite it.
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
	return count == int(zero)+1+1
}

func portableToken(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > maxName || strings.ContainsAny(value, "/\\") || controls(value) || spaces(value) {
		return false
	}
	return true
}

func controls(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func spaces(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

type storedOriginal struct {
	FileID, VersionID, SHA, Media, Matter, Folder, Name, Archive, SourceVersion, CreatedBy string
	Size                                                                                   int64
}

func samePortableOriginal(row storedOriginal, in PortableOriginal) bool {
	return row.SHA == in.SHA256 && row.Size == in.Size && row.Media == in.MediaType &&
		row.Matter == string(in.MatterID) && row.Folder == string(in.FolderID) && row.Name == in.Name &&
		(row.Archive == in.ArchiveSHA256 || in.MyCaseBundle) && row.SourceVersion == in.SourceVersionID && row.FileID != "" && row.VersionID != ""
}

func portableOriginalConflict(row storedOriginal, in PortableOriginal) error {
	if in.MyCaseBundle && row.Matter == string(in.MatterID) && row.SHA != in.SHA256 {
		return ErrPortableSourceBytesChanged
	}
	return ErrPortableConflict
}

func (s *Service) loadPortableOriginal(ctx context.Context, in PortableOriginal) (storedOriginal, bool, error) {
	if err := s.requirePortableDocumentReservations(ctx); err != nil {
		return storedOriginal{}, false, err
	}
	var row storedOriginal
	err := s.st.row(ctx, `SELECT file_id, version_id, sha256, size_bytes, media_type, matter_id, folder_id, display_name, archive_sha256, source_version_id, created_by
		FROM portable_document_provenance
		WHERE source_system = ? AND dataset_id = ? AND source_file_id = ?`,
		in.SourceSystem, in.DatasetID, in.SourceFileID,
	).Scan(&row.FileID, &row.VersionID, &row.SHA, &row.Size, &row.Media, &row.Matter, &row.Folder, &row.Name, &row.Archive, &row.SourceVersion, &row.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return storedOriginal{}, false, nil
	}
	if err != nil {
		return storedOriginal{}, false, err
	}
	return row, true, nil
}

// An upgrade can retain conflicting legacy reservations without installing the
// unique index. Neither a replay nor a new import can use that ledger safely.
func (s *Service) requirePortableDocumentReservations(ctx context.Context) error {
	var unique bool
	if err := s.st.row(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index
		WHERE indexrelid = to_regclass('core.portable_document_provenance_dataset_source')
		AND indrelid = to_regclass('core.portable_document_provenance') AND indisunique AND indisvalid)`).Scan(&unique); err != nil {
		return err
	}
	if !unique {
		return ErrPortableConflict
	}
	return nil
}

// Doc Tender can change an unlocked name. The reviewed name stays in
// ArrivedName and provenance, and the request still has to match provenance.
func matchesPortableFiling(f fileRow, name, folder string) bool {
	return f.ArrivedName == name && f.Folder == folder &&
		(f.Name == name || !isLocked(f, "name"))
}

func (s *Service) replayPortableOriginal(ctx context.Context, p domain.Principal, row storedOriginal) (FileView, error) {
	f, err := s.loadFile(ctx, domain.ID(row.FileID))
	if err != nil {
		return FileView{}, ErrPortableConflict
	}
	if err := s.visible(ctx, p, f); err != nil {
		return FileView{}, err
	}
	if !matchesPortableFiling(f, row.Name, row.Folder) || f.MatterID != domain.ID(row.Matter) || f.ContactID != "" ||
		f.AttorneyOnly || f.SharedWithClient || f.Library || f.Source != "importer" || f.CurrentVersionID != domain.ID(row.VersionID) ||
		f.TrashedAt != zero || f.PurgedAt != zero || f.CreatedBy.IsZero() || f.CreatedBy == domain.SystemUserID || string(f.CreatedBy) != row.CreatedBy {
		return FileView{}, ErrPortableConflict
	}
	versions, err := s.st.listVersions(ctx, f.ID)
	if err != nil || len(versions) != int(zero)+1 {
		return FileView{}, ErrPortableConflict
	}
	v := versions[0]
	if v.ID != domain.ID(row.VersionID) || v.Number != int(zero)+1 || v.SHA256 != row.SHA || v.SizeBytes != row.Size || v.MediaType != row.Media || v.SavedBy != f.CreatedBy {
		return FileView{}, ErrPortableConflict
	}
	body, err := s.open(ctx, versionObject(v))
	if err != nil {
		return FileView{}, ErrPortableConflict
	}
	defer body.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, body)
	if err != nil || n != row.Size || hex.EncodeToString(sum.Sum(nil)) != row.SHA {
		return FileView{}, ErrPortableConflict
	}
	return view(f, nil), nil
}

func (s *store) insertDocumentProvenance(ctx context.Context, in PortableOriginal, f fileRow, v domain.FileVersion) error {
	return s.exec(ctx, `INSERT INTO portable_document_provenance (
		installation_id, source_system, dataset_id, source_file_id, source_version_id, source_version_number,
		file_id, version_id, size_bytes, sha256, media_type, matter_id, folder_id, display_name, archive_sha256, created_at, created_by
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.InstallationID, in.SourceSystem, in.DatasetID, in.SourceFileID, in.SourceVersionID, int(zero)+1,
		f.ID, v.ID, v.SizeBytes, v.SHA256, v.MediaType, f.MatterID, f.Folder, f.Name, in.ArchiveSHA256, us(f.CreatedAt), f.CreatedBy)
}

func portableUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}
