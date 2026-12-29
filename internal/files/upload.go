package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// UploadRequest starts a resumable upload (createFileUpload).
type UploadRequest struct {
	FileName  string    `json:"file_name"`
	MatterID  domain.ID `json:"matter_id"`
	ContactID domain.ID `json:"contact_id"`
	MediaType string    `json:"media_type"`
	SizeBytes int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"`
	Library   bool      `json:"library"`
}

// Upload is the FileUpload contract shape.
type Upload struct {
	ID         domain.ID      `json:"id"`
	Owner      map[string]any `json:"owner"`
	ChunkBytes int64          `json:"chunk_size_bytes"`
	NextOffset int64          `json:"next_offset"`
	SizeBytes  int64          `json:"size_bytes"`
	ExpiresAt  string         `json:"expires_at"`
	Status     string         `json:"status"`
	SHA256     string         `json:"sha256,omitempty"`
	FileID     domain.ID      `json:"file_id,omitempty"`
	Warnings   []string       `json:"warnings,omitempty"`
}

// noExpiry is reported as expires_at. Staged uploads are kept until published.
// ponytail: ceiling: an abandoned upload's staged bytes stay on the core volume.
// Upgrade path: a files.upload_expiry setting and a sweep that removes expired staging.
// trigger: the staging directory passes 10% of the core volume or the setting is added.
var noExpiry = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func uploadView(u uploadRow, warnings []string) Upload {
	owner := map[string]any{"owner_kind": "user", "owner_user_id": u.OwnerUserID}
	if u.OwnerModuleID != "" {
		owner = map[string]any{"owner_kind": "module", "owner_module_id": u.OwnerModuleID}
	}
	return Upload{
		ID: u.ID, Owner: owner, ChunkBytes: u.ChunkBytes, NextOffset: u.ReceivedBytes, SizeBytes: u.SizeBytes,
		ExpiresAt: domain.FormatUTC(noExpiry), Status: u.Status, SHA256: u.SHA256, FileID: u.FileID, Warnings: warnings,
	}
}

func (s *Service) stagingPath(id domain.ID) string {
	return filepath.Join(s.staging, string(id)+".part")
}

// CreateUpload checks the placement and size before any byte arrives.
func (s *Service) CreateUpload(ctx context.Context, p domain.Principal, in UploadRequest) (Upload, error) {
	if err := validName(in.FileName); err != nil {
		return Upload{}, err
	}
	if in.SizeBytes < zero {
		return Upload{}, domain.Invalid("size_bytes", "size must not be negative")
	}
	if in.SHA256 != "" && !shaPattern.MatchString(in.SHA256) {
		return Upload{}, domain.Invalid("sha256", "sha256 must be 64 lowercase hex characters")
	}
	max, err := s.intSetting(ctx, "files.max_upload_bytes")
	if err != nil {
		return Upload{}, err
	}
	if demo.Enabled && max > demo.MaxUploadBytes {
		max = demo.MaxUploadBytes
	}
	if in.SizeBytes > max {
		return Upload{}, domain.Invalid("size_bytes", fmt.Sprintf("the largest upload is %d bytes", max))
	}
	if err := libraryPlacement(in.Library, in.MatterID, in.ContactID); err != nil {
		return Upload{}, err
	}
	chunk, err := s.intSetting(ctx, "files.upload_chunk_bytes")
	if err != nil {
		return Upload{}, err
	}
	grant, err := s.uploadGrant(ctx, p, &in)
	if err != nil {
		return Upload{}, err
	}
	m, err := s.meta(actor(p, domain.SystemUserID))
	if err != nil {
		return Upload{}, err
	}
	u := uploadRow{
		Meta: m, OwnerUserID: p.UserID, OwnerModuleID: p.ModuleID, FileName: in.FileName, MatterID: in.MatterID,
		ContactID: in.ContactID, MediaType: in.MediaType, SizeBytes: in.SizeBytes, DeclaredSHA256: in.SHA256,
		ChunkBytes: chunk, Status: "receiving", ExpiresAt: us(noExpiry), GrantID: grant, Library: in.Library,
	}
	if err := os.MkdirAll(s.staging, fs.ModePerm&0o700); err != nil {
		return Upload{}, err
	}
	f, err := os.OpenFile(s.stagingPath(u.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.ModePerm&0o600)
	if err != nil {
		return Upload{}, err
	}
	if err := f.Close(); err != nil {
		return Upload{}, err
	}
	err = s.tx(ctx, func(ctx context.Context) error {
		if err := s.st.insertUpload(ctx, u); err != nil {
			return err
		}
		em, err := s.meta(actor(p, domain.SystemUserID))
		if err != nil {
			return err
		}
		return s.st.appendEvent(ctx, domain.Event{
			Meta: em, ActorKind: actorKind(p), ActorID: p.EventActor(), ModuleID: p.ModuleID, Action: "file_upload.created",
			RecordType: "file_upload", RecordID: u.ID, MatterID: u.MatterID, Summary: "Started an upload of " + u.FileName,
			ClientVisible: clientOnly(p),
		})
	})
	if err != nil {
		_ = os.Remove(s.stagingPath(u.ID))
		return Upload{}, err
	}
	var warnings []string
	if in.SHA256 != "" && in.MatterID != "" {
		if warnings, err = s.duplicateWarnings(ctx, p, in.MatterID, in.SHA256); err != nil {
			return Upload{}, err
		}
	}
	return uploadView(u, warnings), nil
}

// uploadGrant checks a new upload's placement. A module's own token needs its active
// unassigned grant to upload with no matter (the grant's contact, if any, is the only
// one it may name); onto a matter it follows the ordinary module rule, and its active
// grant for that matter, if any, is recorded on the upload.
func (s *Service) uploadGrant(ctx context.Context, p domain.Principal, in *UploadRequest) (domain.ID, error) {
	if !moduleOnly(p) || in.MatterID != "" {
		if err := s.canWriteTo(ctx, p, in.MatterID, in.ContactID, false); err != nil {
			return "", err
		}
		if !moduleOnly(p) {
			return "", nil
		}
	}
	on, err := s.moduleEnabled(ctx, p.ModuleID)
	if err != nil {
		return "", err
	}
	if !on {
		return "", domain.Forbidden("the module is not installed and enabled")
	}
	g, found, err := s.activeGrant(ctx, p.ModuleID, in.MatterID)
	if err != nil || !found {
		if err == nil && in.MatterID == "" {
			err = domain.Forbidden("an upload with no matter needs an active background publication grant")
		}
		return "", err
	}
	if in.MatterID == "" {
		switch {
		case in.ContactID == "":
			in.ContactID = g.ContactID
		case in.ContactID != g.ContactID:
			return "", &domain.APIError{Code: domain.CodeForbidden, Field: "contact_id", Message: "the grant names another contact"}
		}
	}
	return g.ID, nil
}

// ownUpload loads an upload only for the principal that started it.
func (s *Service) ownUpload(ctx context.Context, p domain.Principal, id domain.ID, lock bool) (uploadRow, error) {
	if _, err := domain.ParseID(string(id)); err != nil {
		return uploadRow{}, domain.NotFound("upload")
	}
	u, err := s.st.getUpload(ctx, id, lock)
	if errors.Is(err, repository.ErrNotFound) {
		return uploadRow{}, domain.NotFound("upload")
	}
	if err != nil {
		return uploadRow{}, err
	}
	if u.OwnerUserID != p.UserID || u.OwnerModuleID != p.ModuleID || (p.UserID.IsZero() && p.ModuleID == "") {
		return uploadRow{}, domain.NotFound("upload")
	}
	return u, nil
}

// GetUpload reports where a dropped upload resumes.
func (s *Service) GetUpload(ctx context.Context, p domain.Principal, id domain.ID) (Upload, error) {
	u, err := s.ownUpload(ctx, p, id, false)
	if err != nil {
		return Upload{}, err
	}
	return uploadView(u, nil), nil
}

var contentRange = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+)$`)

// ParseContentRange reads "bytes start-end/total".
func ParseContentRange(h string) (start, end, total int64, err error) {
	if !contentRange.MatchString(h) {
		return zero, zero, zero, domain.Invalid("Content-Range", "Content-Range must be bytes start-end/total")
	}
	if _, err := fmt.Sscanf(h, "bytes %d-%d/%d", &start, &end, &total); err != nil {
		return zero, zero, zero, domain.Invalid("Content-Range", "Content-Range numbers are too large")
	}
	if end < start {
		return zero, zero, zero, domain.Invalid("Content-Range", "range end is before its start")
	}
	return start, end, total, nil
}

// PutChunk writes one chunk at the upload's next offset. The offset advances only
// after the whole chunk is on disk, so a dropped connection resumes at that chunk.
// ponytail: ceiling: each chunk in flight holds one Postgres connection (the upload row
// is locked FOR UPDATE while its body arrives). Upgrade path: write the chunk under a
// per-upload file lock and advance the offset in a short transaction. trigger:
// concurrent uploads wait on the connection pool or a chunk takes over 30 seconds.
func (s *Service) PutChunk(ctx context.Context, p domain.Principal, id domain.ID, start, end, total int64, body io.Reader) (Upload, error) {
	// A chunk sent with an Idempotency-Key writes the staged file outside the row
	// lock (receiveChunk), so both kinds take the upload's hold.
	defer s.holdUpload(id)()
	var out Upload
	err := s.tx(ctx, func(ctx context.Context) error {
		u, err := s.ownUpload(ctx, p, id, true)
		if err != nil {
			return err
		}
		if u.Status != "receiving" {
			return domain.Conflict("this upload is " + u.Status)
		}
		n := end - start + 1
		if err := checkChunk(u, start, end, total); err != nil {
			return err
		}
		f, err := os.OpenFile(s.stagingPath(u.ID), os.O_WRONLY, fs.ModePerm&0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return err
		}
		got, err := io.Copy(f, io.LimitReader(body, n+1))
		if err != nil {
			return domain.Invalid("body", fmt.Sprintf("the chunk did not arrive whole; send it again from byte %d", start))
		}
		if got != n {
			return domain.Invalid("body", fmt.Sprintf("Content-Range says %d bytes, the body has %d", n, got))
		}
		if err := f.Sync(); err != nil {
			return err
		}
		u.ReceivedBytes = end + 1
		u.UpdatedAt = s.now().UTC()
		if err := s.st.updateUpload(ctx, u); err != nil {
			return err
		}
		out = uploadView(u, nil)
		return nil
	})
	return out, err
}

// CompleteUpload hashes the staged bytes. A declared SHA-256 that does not match
// discards the bytes and the upload starts again at byte 0.
func (s *Service) CompleteUpload(ctx context.Context, p domain.Principal, id domain.ID) (Upload, error) {
	return s.completeUpload(ctx, p, id, true)
}

// completeUpload is CompleteUpload. With discard false, bytes that do not match the
// declared SHA-256 are left as they are and the answer is errSHAMismatch, for a caller
// whose transaction would not outlive the refusal.
func (s *Service) completeUpload(ctx context.Context, p domain.Principal, id domain.ID, discard bool) (Upload, error) {
	var out Upload
	var mismatch error
	err := s.tx(ctx, func(ctx context.Context) error {
		u, err := s.ownUpload(ctx, p, id, true)
		if err != nil {
			return err
		}
		if u.Status == "staged" || u.Status == "published" {
			out = uploadView(u, nil)
			return nil
		}
		if u.ReceivedBytes != u.SizeBytes {
			return domain.Conflict(fmt.Sprintf("received %d of %d bytes", u.ReceivedBytes, u.SizeBytes))
		}
		f, err := os.Open(s.stagingPath(u.ID))
		if err != nil {
			return err
		}
		h := storage.NewHashingReader(io.LimitReader(f, u.SizeBytes))
		_, err = io.Copy(io.Discard, h)
		_ = f.Close()
		if err != nil {
			return err
		}
		u.UpdatedAt = s.now().UTC()
		if u.DeclaredSHA256 != "" && h.Sum() != u.DeclaredSHA256 {
			if !discard {
				return errSHAMismatch
			}
			u.ReceivedBytes = zero
			if err := os.Truncate(s.stagingPath(u.ID), zero); err != nil {
				return err
			}
			mismatch = domain.Conflict("the bytes received hash to " + h.Sum() + ", not the declared sha256; send them again from byte 0")
		} else {
			u.SHA256, u.Status = h.Sum(), "staged"
		}
		if err := s.st.updateUpload(ctx, u); err != nil {
			return err
		}
		out = uploadView(u, nil)
		return nil
	})
	if err == nil && mismatch != nil {
		return out, mismatch
	}
	return out, err
}

// Publish is publishFile: it creates the file and its first version from a staged
// upload. A repeated publish of the same upload replays the file it made.
type Publish struct {
	Status           string     `json:"status,omitempty"`
	OnBehalfOfUserID domain.ID  `json:"on_behalf_of_user_id,omitempty"`
	UploadID         domain.ID  `json:"upload_id"`
	MatterID         *domain.ID `json:"matter_id"`
	ContactID        *domain.ID `json:"contact_id"`
	Name             string     `json:"name"`
	AttorneyOnly     bool       `json:"attorney_only"`
	SharedWithClient bool       `json:"shared_with_client"`
	Library          bool       `json:"library"`
	FolderID         domain.ID  `json:"folder_id"`
	// Origin is firm or received. Only a module token may set it (CORE-16).
	Origin string `json:"origin,omitempty"`
	// Record keeps the new file as a record (REC-01). Only this publish can set it.
	Record bool `json:"record,omitempty"`
	// Historical import metadata (IMPORT-06).
	CategoryID              *string `json:"category_id,omitempty"`
	Imported                *bool   `json:"imported,omitempty"`
	SourceDate              string  `json:"source_date,omitempty"`
	DocumentType            string  `json:"document_type,omitempty"`
	Summary                 string  `json:"summary,omitempty"`
	SourceStatus            string  `json:"source_status,omitempty"`
	SourceUnavailableReason string  `json:"source_unavailable_reason,omitempty"`
	// ForPasuChat keeps a library file to the audience of one Pasu conversation. The chat
	// sets it and binds the file in the same transaction; no request can.
	ForPasuChat bool `json:"-"`
}

// AddVersion is addFileVersion: it attaches a finished upload as a new version on an
// existing file without accepting file-creation import metadata fields.
type AddVersion struct {
	Status           string     `json:"status,omitempty"`
	OnBehalfOfUserID domain.ID  `json:"on_behalf_of_user_id,omitempty"`
	UploadID         domain.ID  `json:"upload_id"`
	MatterID         *domain.ID `json:"matter_id"`
	ContactID        *domain.ID `json:"contact_id"`
	Name             string     `json:"name"`
	AttorneyOnly     bool       `json:"attorney_only"`
	SharedWithClient bool       `json:"shared_with_client"`
	Library          bool       `json:"library"`
	FolderID         domain.ID  `json:"folder_id"`
	Origin           string     `json:"origin,omitempty"`
	Record           bool       `json:"record,omitempty"`
}

// PublishUpload creates a file from a staged upload.
func (s *Service) PublishUpload(ctx context.Context, p domain.Principal, in Publish) (FileView, error) {
	if in.UploadID == "" {
		return FileView{}, domain.Invalid("upload_id", "upload_id is required; stage the file upload before publishing")
	}
	// Inside a caller's transaction the upload row is locked before its status is read
	// (inTx), so a publish that lost the race never gets as far as writing rows.
	u, err := s.ownUpload(ctx, p, in.UploadID, s.inTx(ctx))
	if err != nil {
		return FileView{}, err
	}
	if u.Status == "published" && u.FileID != "" {
		return s.Get(ctx, p, u.FileID)
	}
	if u.Status != "staged" {
		return FileView{}, domain.Conflict("complete the upload before publishing it")
	}
	origin, err := modulePublishOrigin(p, in.Origin)
	if err != nil {
		return FileView{}, err
	}
	var grant grantRow
	if u.GrantID != "" {
		if grant, err = s.checkGrant(ctx, u.GrantID); err != nil {
			return FileView{}, err
		}
		if err := grantPlacement(grant, &in); err != nil {
			return FileView{}, err
		}
	}
	matter, contact, name := u.MatterID, u.ContactID, u.FileName
	if in.MatterID != nil {
		matter = *in.MatterID
	}
	if in.ContactID != nil {
		contact = *in.ContactID
	}
	if in.Name != "" {
		name = in.Name
	}
	library := in.Library || u.Library
	unassigned := grant.Assignment == "unassigned" && !library
	// The caller must independently reach the target before any author lookup.
	// Unassigned grants already check placement; they do not confer attorney access.
	if unassigned {
		if matter != "" || in.AttorneyOnly {
			return FileView{}, domain.Forbidden("an unassigned module file has no matter and is not attorney-only")
		}
		if contact != "" {
			if err := s.contactReachable(ctx, p, contact); err != nil {
				return FileView{}, err
			}
		}
	} else if err := s.canWriteTo(ctx, p, matter, contact, in.AttorneyOnly); err != nil {
		return FileView{}, err
	}
	// A record can never be removed by the firm, so only the firm's side may create one.
	if in.Record && clientOnly(p) {
		return FileView{}, domain.Forbidden(ClientRecordRefusal)
	}
	imeta, err := validateImportMeta(p, in)
	if err != nil {
		return FileView{}, err
	}
	author, err := s.publicationAuthor(ctx, p, in.OnBehalfOfUserID, matter, contact, in.AttorneyOnly)
	if err != nil {
		return FileView{}, err
	}
	if err := publicationStatus(in.Status); err != nil {
		return FileView{}, err
	}
	if err := libraryPlacement(library, matter, contact); err != nil {
		return FileView{}, err
	}
	nf := NewFile{
		Name: name, MatterID: matter, ContactID: contact, FolderID: in.FolderID, AttorneyOnly: in.AttorneyOnly,
		SharedWithClient: in.SharedWithClient, Library: library, MediaType: u.MediaType, Source: sourceFor(p), How: "upload",
		Origin: origin, author: author, status: in.Status, created: true, unassigned: unassigned, Record: in.Record,
		Category: imeta.category, Imported: imeta.imported, SourceDate: imeta.sourceDate,
		DocumentType: imeta.documentType, ImportSummary: imeta.summary,
		SourceStatus: imeta.sourceStatus, SourceUnavailableReason: imeta.sourceUnavailableReason,
	}
	if in.ForPasuChat && library {
		nf.Source = "pasu"
	}
	if origin == "" && grant.ID != "" && grant.Source != "importer" {
		nf.Origin = "received"
	}
	staged, err := os.Open(s.stagingPath(u.ID))
	if errors.Is(err, os.ErrNotExist) {
		// A concurrent publish finished and removed the staged bytes.
		return s.replayPublish(ctx, p, in.UploadID, err)
	}
	if err != nil {
		return FileView{}, err
	}
	defer staged.Close()
	view, err := s.create(ctx, p, nf, staged, u.SizeBytes, u.SHA256, func(ctx context.Context, f fileRow, v domain.FileVersion) error {
		u.FileID, u.VersionID, u.UpdatedAt = f.ID, v.ID, s.now().UTC()
		return s.claimUpload(ctx, u)
	})
	if errors.Is(err, errUploadTaken) {
		// create rolled back this file and dropped its stored copy.
		return s.replayPublish(ctx, p, in.UploadID, err)
	}
	if err != nil {
		return FileView{}, err
	}
	s.removeStaged(ctx, u.ID)
	return view, nil
}

// AddUploadedVersion is addFileVersion: a staged upload becomes the next version.
func (s *Service) AddUploadedVersion(ctx context.Context, p domain.Principal, fileID, uploadID domain.ID) (VersionView, error) {
	locked := s.inTx(ctx)
	if locked {
		// saveVersion locks the file and then claims the upload. Taking the two rows in
		// that order here keeps this from deadlocking with a save outside a transaction.
		if _, err := s.st.lockFile(ctx, fileID); err != nil && !errors.Is(err, repository.ErrNotFound) {
			return VersionView{}, err
		}
	}
	u, err := s.ownUpload(ctx, p, uploadID, locked)
	if err != nil {
		return VersionView{}, err
	}
	if u.Status == "published" && u.VersionID != "" {
		return s.Version(ctx, p, fileID, u.VersionID)
	}
	if u.Status != "staged" {
		return VersionView{}, domain.Conflict("complete the upload before adding it as a version")
	}
	staged, err := os.Open(s.stagingPath(u.ID))
	if errors.Is(err, os.ErrNotExist) {
		return s.replayVersion(ctx, p, fileID, uploadID, err)
	}
	if err != nil {
		return VersionView{}, err
	}
	defer staged.Close()
	v, err := s.saveVersion(ctx, p, fileID, staged, u.SizeBytes, u.SHA256, SaveOptions{How: "upload", MediaType: u.MediaType},
		func(ctx context.Context, v domain.FileVersion) error {
			u.FileID, u.VersionID, u.UpdatedAt = fileID, v.ID, s.now().UTC()
			return s.claimUpload(ctx, u)
		})
	if errors.Is(err, errUploadTaken) {
		return s.replayVersion(ctx, p, fileID, uploadID, err)
	}
	if err != nil {
		return VersionView{}, err
	}
	s.removeStaged(ctx, u.ID)
	return v, nil
}

// inTx reports whether ctx already carries a transaction that this call would join.
// There, a lost claim (errUploadTaken) cannot undo the file and version rows written
// before it: they would commit with the caller's transaction, pointing at bytes that
// create has already dropped. So a publish inside a transaction locks the upload row
// first, as PublishBatch does, and waits for the other publish to finish.
func (s *Service) inTx(ctx context.Context) bool {
	return audit.Tx(ctx, s.st.pool) != nil
}

// errUploadTaken aborts a publish whose upload another publish already took.
var errUploadTaken = errors.New("files: upload already published")

// claimUpload marks the upload published inside the file's transaction, or aborts it
// when a concurrent publish won, so one upload never makes two files or versions.
func (s *Service) claimUpload(ctx context.Context, u uploadRow) error {
	ok, err := s.st.publishUpload(ctx, u)
	if err == nil && !ok {
		err = errUploadTaken
	}
	return err
}

// replayPublish answers a publish that lost the race with the file the winner made.
func (s *Service) replayPublish(ctx context.Context, p domain.Principal, id domain.ID, cause error) (FileView, error) {
	u, err := s.ownUpload(ctx, p, id, false)
	if err != nil {
		return FileView{}, err
	}
	if u.Status != "published" || u.FileID == "" {
		return FileView{}, cause
	}
	return s.Get(ctx, p, u.FileID)
}

func (s *Service) replayVersion(ctx context.Context, p domain.Principal, fileID, id domain.ID, cause error) (VersionView, error) {
	u, err := s.ownUpload(ctx, p, id, false)
	if err != nil {
		return VersionView{}, err
	}
	if u.Status != "published" || u.VersionID == "" {
		return VersionView{}, cause
	}
	return s.Version(ctx, p, fileID, u.VersionID)
}

// sourceFor is the file's source: a client's upload (directly, or through a module's
// delegated client-only viewer, CORE-16 / PRD 8.19) is client_upload even when the
// caller's channel is the module; a module's own write (SourceModule or CORE-01
// SourceService) is the module id; staff is upload.
func sourceFor(p domain.Principal) string {
	switch {
	case clientOnly(p):
		return "client_upload"
	case p.ModuleID != "" && (p.Source == domain.SourceModule || p.Source == domain.SourceService):
		return p.ModuleID
	default:
		return "upload"
	}
}

// modulePublishOrigin accepts optional origin on publishFile and bulkFile. Only a
// module principal may set it. A client-only delegated viewer may not set firm.
func modulePublishOrigin(p domain.Principal, origin string) (string, error) {
	if origin == "" {
		return "", nil
	}
	if p.ModuleID == "" || (p.Source != domain.SourceModule && p.Source != domain.SourceService) {
		return "", domain.Invalid("origin", "origin is only accepted from a module token")
	}
	if origin != "firm" && origin != "received" {
		return "", domain.Invalid("origin", "origin is firm or received")
	}
	if origin == "firm" && clientOnly(p) {
		return "", domain.Invalid("origin", "a client viewer cannot publish with origin firm")
	}
	return origin, nil
}

func (s *Service) duplicateWarnings(ctx context.Context, p domain.Principal, matter domain.ID, sha string) ([]string, error) {
	ids, err := s.st.sameSHA(ctx, matter, sha)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		f, err := s.st.getFile(ctx, id)
		if err != nil {
			return nil, err
		}
		if s.visible(ctx, p, f) == nil {
			out = append(out, "duplicate_sha256:"+string(id))
		}
	}
	return out, nil
}
