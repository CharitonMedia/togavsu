package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrPortableConflict means this source document was already imported with
// different bytes, versions, placement, or name. The existing file is left unchanged.
var ErrPortableConflict = errors.New("files: portable original conflict")

// ErrPortableAuthorization means the file transaction is not open, so the
// authorization rows cannot be held until commit.
var ErrPortableAuthorization = errors.New("files: portable authorization requires the file transaction")

// ErrPortableTransaction means a portable import that carries BeforeCommit or
// NotifyArrival was called inside a transaction on this service's pool, or
// inside a bulk or AfterCommit batch. Such an import must begin and commit its
// own transaction: its authorization locks, its held storage alerts, and its
// after-commit notice all depend on knowing when that transaction really
// ends. Nothing is stored or locked.
var ErrPortableTransaction = errors.New("files: a portable import with a commit callback or arrival notice must own its transaction")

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
	// BeforeCommit runs inside the file transaction after the provenance row
	// is inserted and before commit. A nil function does nothing. A returned
	// error rolls the file, version, provenance, and audit back and deletes
	// the stored bytes.
	BeforeCommit func(context.Context) error
	// NotifyArrival makes the new file owe its arrival notice: the after-commit
	// version subscriber (Doc Tender's arrival processing,
	// file.version_created). The import transaction records the debt with the
	// file. The notice is sent after this call's own transaction commits, or by
	// a later replay of the same original when that commit's outcome was not
	// known, and is not sent again once delivered. A rollback or a refusal
	// never notifies. Only the approved single-original commit sets it; a
	// lower-level import stays silent.
	NotifyArrival bool
}

// PortableImported is the destination file for one source original.
type PortableImported struct {
	File     FileView
	Repeated bool
}

// AuthorizePortableDestination checks that p may add a file at matterID and
// folderID. It uses the same actor, matter-wall, and folder checks as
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
	// A bulk or AfterCommit batch would also take over the after-commit work
	// and the cleanup of the bytes, so it counts as an enclosing owner too.
	if (in.BeforeCommit != nil || in.NotifyArrival) && (s.TransactionOpen(ctx) || batchOf(ctx) != nil) {
		return PortableImported{}, ErrPortableTransaction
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
		return s.finishReplay(ctx, p, in, existing)
	}
	if r == nil {
		return PortableImported{}, domain.Invalid("body", "the original is required")
	}
	defer func() {
		if c, ok := r.(io.Closer); ok {
			_ = c.Close()
		}
	}()
	var newVersion domain.FileVersion
	view, err := s.create(ctx, p, NewFile{
		Name: in.Name, MatterID: in.MatterID, FolderID: in.FolderID,
		MediaType: in.MediaType, Source: "importer", How: "upload", Origin: "firm",
		// The arrival notice is sent from the recorded debt below, so a replay
		// can finish a notice that a lost commit reply left unsent.
		skipSubscriber: true,
	}, r, in.Size, in.SHA256, func(ctx context.Context, f fileRow, v domain.FileVersion) error {
		if v.Number != int(zero)+1 || v.SHA256 != in.SHA256 || v.SizeBytes != in.Size || f.MatterID != in.MatterID || f.Name != in.Name {
			return ErrPortableConflict
		}
		if f.AttorneyOnly || f.SharedWithClient || f.Library || f.ContactID != "" || f.Source != "importer" {
			return ErrPortableConflict
		}
		if err := s.st.insertDocumentProvenance(ctx, in, f, v); err != nil {
			return err
		}
		if in.NotifyArrival {
			if err := s.st.owePortableArrival(ctx, f, v); err != nil {
				return err
			}
		}
		newVersion = v
		if portableImportFault != nil {
			if err := portableImportFault(); err != nil {
				return err
			}
		}
		if in.BeforeCommit != nil {
			return in.BeforeCommit(ctx)
		}
		return nil
	})
	if err != nil {
		if portableUnique(err) {
			// The competing import has committed and this transaction is over.
			// A replay has to authorize again in a new transaction. The principal
			// and the checks from before the wait are not reused.
			again, found, loadErr := s.loadPortableOriginal(ctx, in)
			if loadErr != nil {
				return PortableImported{}, loadErr
			}
			if !found {
				return PortableImported{}, ErrPortableConflict
			}
			return s.finishReplay(ctx, p, in, again)
		}
		return PortableImported{}, err
	}
	if in.NotifyArrival {
		s.deliverPortableArrival(ctx, newVersion.FileID, newVersion.ID)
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
		row.Archive == in.ArchiveSHA256 && row.SourceVersion == in.SourceVersionID && row.FileID != "" && row.VersionID != ""
}

func (s *Service) loadPortableOriginal(ctx context.Context, in PortableOriginal) (storedOriginal, bool, error) {
	var row storedOriginal
	err := s.st.row(ctx, `SELECT file_id, version_id, sha256, size_bytes, media_type, matter_id, folder_id, display_name, archive_sha256, source_version_id, created_by
		FROM portable_document_provenance
		WHERE installation_id = ? AND source_system = ? AND dataset_id = ? AND source_file_id = ?`,
		in.InstallationID, in.SourceSystem, in.DatasetID, in.SourceFileID,
	).Scan(&row.FileID, &row.VersionID, &row.SHA, &row.Size, &row.Media, &row.Matter, &row.Folder, &row.Name, &row.Archive, &row.SourceVersion, &row.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return storedOriginal{}, false, nil
	}
	if err != nil {
		return storedOriginal{}, false, err
	}
	return row, true, nil
}

// finishReplay returns the stored original after a current authorization
// decision when this import carries one. Both replay exits use it, including
// the unique-conflict fallback. With no callback, the stored file is returned
// as before.
func (s *Service) finishReplay(ctx context.Context, p domain.Principal, in PortableOriginal, row storedOriginal) (PortableImported, error) {
	if in.BeforeCommit == nil {
		if !samePortableOriginal(row, in) {
			return PortableImported{}, ErrPortableConflict
		}
		view, err := s.replayPortableOriginal(ctx, p, row)
		if err != nil {
			return PortableImported{}, err
		}
		s.finishArrival(ctx, in, row)
		return PortableImported{File: view, Repeated: true}, nil
	}
	// The authorization lock runs before either a conflict or a stored file is
	// returned. A storage alert raised while that transaction holds the
	// connection waits until the connection and the lock are released.
	// ImportPortableOriginal refused an enclosing transaction, so s.tx below
	// begins and ends its own, and send runs after it has released both.
	if s.TransactionOpen(ctx) {
		return PortableImported{}, ErrPortableTransaction
	}
	held, send := HoldAlerts(ctx)
	var view FileView
	err := s.tx(held, func(ctx context.Context) error {
		if err := in.BeforeCommit(ctx); err != nil {
			return err
		}
		if !samePortableOriginal(row, in) {
			return ErrPortableConflict
		}
		var err error
		view, err = s.replayPortableOriginal(ctx, p, row)
		return err
	})
	send()
	if err != nil {
		return PortableImported{}, err
	}
	s.finishArrival(ctx, in, row)
	return PortableImported{File: view, Repeated: true}, nil
}

// finishArrival sends an arrival notice the stored original still owes, after
// a replay that authorized and verified it. That happens when the first
// import's commit landed but its outcome was not known to that call, or when
// the call ended before it sent the notice. A notice already delivered is not
// sent again.
func (s *Service) finishArrival(ctx context.Context, in PortableOriginal, row storedOriginal) {
	if in.NotifyArrival {
		s.deliverPortableArrival(ctx, domain.ID(row.FileID), domain.ID(row.VersionID))
	}
}

func (s *Service) replayPortableOriginal(ctx context.Context, p domain.Principal, row storedOriginal) (FileView, error) {
	f, err := s.loadFile(ctx, domain.ID(row.FileID))
	if err != nil {
		return FileView{}, ErrPortableConflict
	}
	if err := s.visible(ctx, p, f); err != nil {
		return FileView{}, err
	}
	// The arrival name is the name this original was stored under. The current
	// name may since have been set by Doc Tender's arrival processing or by a
	// person, which changes neither the original nor its provenance.
	if f.ArrivedName != row.Name || f.MatterID != domain.ID(row.Matter) || f.Folder != row.Folder || f.ContactID != "" ||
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

// PortableAuthorization is the administrator and destination decision read
// while the user and folder rows are locked. The open file transaction holds
// those locks until it commits or rolls back, so a user update or a folder
// change waits for that decision or is already visible in it.
type PortableAuthorization struct {
	CallerAllowed   bool
	ApproverAllowed bool
	DestinationOK   bool
}

// LockPortableAuthorization reads the caller, the original approver, and the
// destination folder under row locks. The caller must already be inside this
// service's file transaction. The locks stay until that transaction ends.
// User ids are locked in id order, then the folder.
//
// The lock is FOR NO KEY UPDATE. The file and provenance inserts earlier in
// this transaction already hold FOR KEY SHARE on the administrator through
// saved_by and created_by. FOR UPDATE conflicts with another transaction's
// key-share lock, so two valid commits would deadlock. FOR NO KEY UPDATE does
// not. It still conflicts with UPDATE and DELETE, so a revocation or a folder
// move waits until this transaction ends, or it has already committed and
// this read sees it. An empty folder is a matter-root original and has no
// folder row to hold.
func (s *Service) LockPortableAuthorization(ctx context.Context, callerID, approverID, matterID, folderID domain.ID) (PortableAuthorization, error) {
	if s == nil || s.st == nil || audit.Tx(ctx, s.st.pool) == nil {
		return PortableAuthorization{}, ErrPortableAuthorization
	}
	if callerID == "" || approverID == "" || matterID == "" {
		return PortableAuthorization{}, ErrPortableAuthorization
	}
	ids := []domain.ID{callerID}
	if approverID != callerID {
		if string(approverID) < string(callerID) {
			ids = []domain.ID{approverID, callerID}
		} else {
			ids = []domain.ID{callerID, approverID}
		}
	}
	allowed := map[domain.ID]bool{}
	for _, id := range ids {
		ok, err := s.lockedAdministrator(ctx, id)
		if err != nil {
			return PortableAuthorization{}, err
		}
		allowed[id] = ok
	}
	destinationOK := true
	if folderID != "" {
		var err error
		destinationOK, err = s.lockedFolder(ctx, folderID, matterID)
		if err != nil {
			return PortableAuthorization{}, err
		}
	}
	return PortableAuthorization{
		CallerAllowed: allowed[callerID], ApproverAllowed: allowed[approverID], DestinationOK: destinationOK,
	}, nil
}

func (s *Service) lockedAdministrator(ctx context.Context, id domain.ID) (bool, error) {
	var roles string
	var active, mustChange int64
	err := s.st.row(ctx, `SELECT roles, active, must_change_password FROM users AS portable_auth_user WHERE id = ? FOR NO KEY UPDATE`, string(id)).Scan(&roles, &active, &mustChange)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	parsed, err := domain.ParseRoles(roles)
	if err != nil {
		return false, nil
	}
	return active == zero+1 && mustChange == zero && domain.Principal{UserID: id, Roles: parsed}.HasRole(domain.RoleAdmin), nil
}

func (s *Service) lockedFolder(ctx context.Context, id, matter domain.ID) (bool, error) {
	var got string
	err := s.st.row(ctx, `SELECT matter_id FROM folders AS portable_auth_folder WHERE id = ? FOR NO KEY UPDATE`, string(id)).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return domain.ID(got) == matter, nil
}
