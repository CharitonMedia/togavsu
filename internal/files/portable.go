package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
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

// ErrPortableSessionEnded means a signed-in caller's browser session passed
// its absolute or idle expiry while a replay with a commit callback verified
// the stored original, after the callback had decided. The stored file is not
// returned. Nothing was written.
var ErrPortableSessionEnded = errors.New("files: the signed-in session expired before the stored original was returned")

// portableImportFault runs inside the import transaction after the provenance
// row is inserted. A non-nil error rolls the file, version, audit, and
// provenance back and deletes the stored bytes.
var portableImportFault func() error

// portableReplayVerified runs inside a replay's transaction after the stored
// original has been checked, whether the check passed or failed or the
// provenance did not match, and before the caller's session is measured
// again. Tests move the clock from it. Production leaves it nil.
var portableReplayVerified func()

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
	// NotifyArrival runs the after-commit version subscriber (Doc Tender's
	// arrival processing, file.version_created) once, after this call's own
	// transaction has durably committed a new file. A replay, a rollback, or a
	// refusal never notifies. Only the approved single-original commit sets
	// it; a lower-level import stays silent.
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
	view, err := s.create(ctx, p, NewFile{
		Name: in.Name, MatterID: in.MatterID, FolderID: in.FolderID,
		MediaType: in.MediaType, Source: "importer", How: "upload", Origin: "firm",
		skipSubscriber: !in.NotifyArrival,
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
	if !portableToken(in.InstallationID) || !domain.PortableSourceID(in.SourceFileID) || !domain.PortableSourceID(in.SourceVersionID) {
		return domain.Invalid("source", "the source identity is required")
	}
	if !domain.PortableSourceLabel(in.SourceSystem) || !domain.PortableSourceLabel(in.DatasetID) {
		return domain.Invalid("source", "the source identity is required")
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

// validMediaType is domain.PortableMediaType, the rule approval and the
// importer also apply. ParseMediaType accepts parameter whitespace, such as
// "charset=utf-8", and also Content-Disposition values that have no subtype,
// which the rule refuses. The declared text is what provenance stores;
// parsing does not rewrite it.
func validMediaType(value string) bool {
	return domain.PortableMediaType(value)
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
		replayErr := ErrPortableConflict
		if samePortableOriginal(row, in) {
			view, replayErr = s.replayPortableOriginal(ctx, p, row)
		}
		// Verifying the stored original reads it back from storage, which can
		// take a while after the callback decided, and a missing or corrupt
		// original takes as long to find as a good one. Only time can end a
		// signed-in session the callback holds, so its expiry is measured again
		// at a fresh clock before any answer leaves this decision: the file, a
		// conflict, or a failed check. An ended session gets the same refusal
		// whatever the check found. Any storage alert the check raised is held
		// by HoldAlerts and still sent after the transaction ends.
		if portableReplayVerified != nil {
			portableReplayVerified()
		}
		sessionErr := s.portableSessionCurrent(ctx, p)
		if errors.Is(sessionErr, ErrPortableSessionEnded) {
			return sessionErr
		}
		if replayErr != nil {
			// The check's own answer: a failed read of the session row here can
			// follow from the same broken connection, so it does not replace it.
			return replayErr
		}
		return sessionErr
	})
	send()
	if err != nil {
		return PortableImported{}, err
	}
	return PortableImported{File: view, Repeated: true}, nil
}

// portableSessionCurrent refuses a signed-in caller whose browser session is
// no longer live at this service's clock, read after the session row. Other
// callers pass: a token has no expiry. The read is plain, on the open
// transaction's connection, so it does not wait on a row the transaction
// already holds.
func (s *Service) portableSessionCurrent(ctx context.Context, p domain.Principal) error {
	if p.Source != domain.SourceUI {
		return nil
	}
	session, err := s.st.portableSessionRow(ctx, p, false)
	if err != nil {
		return err
	}
	if !session.liveAt(s.now()) {
		return ErrPortableSessionEnded
	}
	return nil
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
// while the token or session, user, and folder rows are locked. The open file
// transaction holds those locks until it commits or rolls back, so a token or
// session revocation, a user update, or a folder change waits for that decision or is
// already visible in it.
type PortableAuthorization struct {
	CallerAllowed   bool
	ApproverAllowed bool
	DestinationOK   bool
	// CallerScopes are the scopes stored on the caller's API token when the
	// row was locked, not the scopes it held when the request authenticated.
	// They are empty for a signed-in session, which is authorized by role.
	CallerScopes []string
}

// LockPortableAuthorization reads the caller's credential (API token or
// browser session), the caller, the original approver, and the destination
// folder under row locks. The caller must already be inside this service's
// file transaction. The locks stay until that transaction ends. The
// credential is locked first, then user ids in id order, then the folder.
//
// A signed-in caller is allowed only while the browser session named by
// caller.SessionID is live under the identity service's rule for a signed-in
// request: the row exists, is a browser session, still belongs to
// caller.UserID, is not revoked, and has not passed its absolute or idle
// expiry. Expiry is measured at this service's clock read after the session,
// user and folder rows are all held, so a session that expired while this
// call waited on any of those locks is refused. A signed-in caller without a
// session id is refused. Sign-out, session deletion and a password change all
// revoke by an UPDATE of that row; the FOR SHARE lock below makes such a
// revocation wait until this transaction ends, or this read already sees it.
// The identity service never holds a user row while it revokes a session, so
// locking the session before the users cannot cycle with it. A request that
// slides the session's idle time waits the same way.
//
// A bearer caller is allowed only while the token named by caller.TokenID is
// live under the identity token store's rule: the row exists, is not revoked,
// still belongs to caller.UserID, is not a module token, and holds at least
// one scope. Its stored scopes are returned. Tokens have no expiry column;
// revocation is how a token ends. A bearer caller without a token id is
// refused.
//
// The token lock is FOR SHARE. Revocation is an UPDATE of that row, so it
// waits until this transaction ends, or it has already committed and this
// read sees the revoked row. Two commits with one token do not wait on each
// other. Revocation changes only the token row and writes its audit row, so it
// never waits on a lock this transaction holds, and the order cannot cycle.
//
// The user and folder locks are FOR NO KEY UPDATE. The file and provenance
// inserts earlier in this transaction already hold FOR KEY SHARE on the
// administrator through saved_by and created_by. FOR UPDATE conflicts with
// another transaction's key-share lock, so two valid commits would deadlock.
// FOR NO KEY UPDATE does not. It still conflicts with UPDATE and DELETE, so a
// revocation or a folder move waits until this transaction ends, or it has
// already committed and this read sees it. An empty folder is a matter-root
// original and has no folder row to hold.
//
// Every read runs on the transaction's own connection. The locking clauses
// are PostgreSQL's; on any other store dialect nothing is read and the
// decision fails closed.
func (s *Service) LockPortableAuthorization(ctx context.Context, caller domain.Principal, approverID, matterID, folderID domain.ID) (PortableAuthorization, error) {
	if s == nil || s.st == nil || !s.st.rowLocks() || audit.Tx(ctx, s.st.pool) == nil {
		return PortableAuthorization{}, ErrPortableAuthorization
	}
	if caller.UserID == "" || approverID == "" || matterID == "" {
		return PortableAuthorization{}, ErrPortableAuthorization
	}
	callerOK := true
	var scopes []string
	var session portableSession
	switch caller.Source {
	case domain.SourceUI:
		var err error
		session, err = s.st.portableSessionRow(ctx, caller, true)
		if err != nil {
			return PortableAuthorization{}, err
		}
	case domain.SourceAPIToken:
		var err error
		callerOK, scopes, err = s.st.portableTokenScopes(ctx, caller, true)
		if err != nil {
			return PortableAuthorization{}, err
		}
	default:
		callerOK = false
	}
	ids := []domain.ID{caller.UserID}
	if approverID != caller.UserID {
		if string(approverID) < string(caller.UserID) {
			ids = []domain.ID{approverID, caller.UserID}
		} else {
			ids = []domain.ID{caller.UserID, approverID}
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
	if caller.Source == domain.SourceUI {
		// Every lock this decision needs is held now, and the waits for them
		// are over. The clock is read here, not before the session lock, so
		// a session that expired during any of those waits is refused.
		callerOK = session.liveAt(s.now())
	}
	if !callerOK {
		scopes = nil
	}
	return PortableAuthorization{
		CallerAllowed: callerOK && allowed[caller.UserID], ApproverAllowed: allowed[approverID], DestinationOK: destinationOK, CallerScopes: scopes,
	}, nil
}

// PortableTokenScopes reads, without a lock, whether caller's credential is
// live under the same rule LockPortableAuthorization applies, and returns the
// stored scopes of an API token. A live signed-in session reports true with no
// scopes; a revoked, expired, foreign or missing session reports false. It lets
// a commit refuse a revoked token or session before it reads staged data or
// writes bytes; the locked read inside the file transaction still decides.
func (s *Service) PortableTokenScopes(ctx context.Context, caller domain.Principal) (bool, []string, error) {
	if s == nil || s.st == nil {
		return false, nil, ErrPortableAuthorization
	}
	switch caller.Source {
	case domain.SourceUI:
		session, err := s.st.portableSessionRow(ctx, caller, false)
		if err != nil {
			return false, nil, err
		}
		return session.liveAt(s.now()), nil, nil
	case domain.SourceAPIToken:
		return s.st.portableTokenScopes(ctx, caller, false)
	default:
		return false, nil, nil
	}
}

func (s *Service) lockedAdministrator(ctx context.Context, id domain.ID) (bool, error) {
	var roles string
	var active, mustChange int64
	err := s.st.row(ctx, s.st.lockFor(`SELECT roles, active, must_change_password FROM users AS portable_auth_user WHERE id = ?`, lockNoKeyUpdate), string(id)).Scan(&roles, &active, &mustChange)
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
	err := s.st.row(ctx, s.st.lockFor(`SELECT matter_id FROM folders AS portable_auth_folder WHERE id = ?`, lockNoKeyUpdate), string(id)).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return domain.ID(got) == matter, nil
}
