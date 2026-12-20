package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PortableHistoryVersion is one verified source original in source order.
// Number 1 is the first version. The last entry is the archive's current version.
type PortableHistoryVersion struct {
	MediaType           string
	Size                int64
	SHA256              string
	SourceVersionID     string
	SourceVersionNumber int64
}

// PortableHistory is a new matter file and every verified original in its
// contiguous source history. The caller has already checked the archive. This
// method rechecks each original while storing it, publishes the file only
// after every original is stored, and does not update a file that already exists.
type PortableHistory struct {
	Name           string
	MatterID       domain.ID
	FolderID       domain.ID
	InstallationID string
	SourceSystem   string
	DatasetID      string
	SourceFileID   string
	ArchiveSHA256  string
	Versions       []PortableHistoryVersion
	// AnyUpload is PortableOriginal.AnyUpload for a history: a replay may come
	// from another verified upload of the same source when everything but the
	// archive digest matches. The stored archive digest is kept.
	AnyUpload bool
}

// ImportedHistoryVersion is one stored original, in source order.
type ImportedHistoryVersion struct {
	VersionID       domain.ID
	SourceVersionID string
	Number          int
	MediaType       string
	SHA256          string
	SizeBytes       int64
}

// PortableHistoryImported is the destination file for one source history.
type PortableHistoryImported struct {
	File     FileView
	Versions []ImportedHistoryVersion
	Repeated bool
}

// ImportPortableHistory stores one new matter file and every original in in,
// or returns the file already stored for the same source identity.
//
// It uses the caller's authorization, the default storage backend, and the
// file transaction and audit path. Each original is read and verified on its
// own, then the file, versions, provenance, and audits commit together. A
// failure after an earlier original removes the staged bytes and leaves no
// file. It grants no client, module, or public access, does not invent a
// user, does not write a link or a rendition, and does not change an existing
// file. There is no HTTP route. A one-version import stays on ImportPortableOriginal.
func (s *Service) ImportPortableHistory(ctx context.Context, p domain.Principal, in PortableHistory, open func(sourceVersionID string) (io.ReadCloser, error)) (PortableHistoryImported, error) {
	if err := ctx.Err(); err != nil {
		return PortableHistoryImported{}, err
	}
	if err := portableActor(p); err != nil {
		return PortableHistoryImported{}, err
	}
	if err := validName(in.Name); err != nil {
		return PortableHistoryImported{}, err
	}
	if err := validPortableHistory(in); err != nil {
		return PortableHistoryImported{}, err
	}
	if err := s.canWriteTo(ctx, p, in.MatterID, "", false); err != nil {
		return PortableHistoryImported{}, err
	}
	if err := s.checkFolder(ctx, in.FolderID, in.MatterID); err != nil {
		return PortableHistoryImported{}, err
	}
	existing, found, err := s.loadPortableHistory(ctx, in)
	if err != nil {
		return PortableHistoryImported{}, err
	}
	if found {
		if !samePortableHistory(existing, in) {
			return PortableHistoryImported{}, ErrPortableConflict
		}
		view, versions, err := s.replayPortableHistory(ctx, p, existing)
		if err != nil {
			return PortableHistoryImported{}, err
		}
		return PortableHistoryImported{File: view, Versions: versions, Repeated: true}, nil
	}
	if open == nil {
		return PortableHistoryImported{}, domain.Invalid("body", "the original is required")
	}
	by := actor(p, domain.SystemUserID)
	fm, err := s.meta(by)
	if err != nil {
		return PortableHistoryImported{}, err
	}
	staged := make([]stagedOriginal, 0, len(in.Versions))
	success := false
	defer func() {
		if success {
			return
		}
		// Cancellation must not skip the delete. adapter reads the backend with
		// this context, and a canceled context fails that read before Delete.
		clean := context.WithoutCancel(ctx)
		for _, item := range staged {
			s.dropObject(clean, item.loc)
		}
	}()
	for _, version := range in.Versions {
		if err := ctx.Err(); err != nil {
			return PortableHistoryImported{}, err
		}
		vm, err := s.meta(by)
		if err != nil {
			return PortableHistoryImported{}, err
		}
		body, err := open(version.SourceVersionID)
		if err != nil {
			return PortableHistoryImported{}, err
		}
		loc, sum, err := s.stageOriginal(ctx, vm.ID, body, version.Size, version.SHA256)
		if err != nil {
			return PortableHistoryImported{}, err
		}
		staged = append(staged, stagedOriginal{meta: vm, loc: loc, sum: sum, version: version})
	}
	var warnings []string
	if warnings, err = s.duplicateWarnings(ctx, p, in.MatterID, staged[0].sum); err != nil {
		return PortableHistoryImported{}, err
	}
	last := staged[len(staged)-1]
	f := fileRow{File: domain.File{
		Meta: fm, Name: in.Name, Extension: extensionOf(in.Name), MatterID: in.MatterID,
		Folder: string(in.FolderID), Origin: "firm", Source: "importer", ArrivedName: in.Name,
		LockedFields: "[]", CurrentVersionID: last.meta.ID,
	}, FinancialClass: string(domain.FileGeneral)}
	rows := make([]domain.FileVersion, len(staged))
	// As in create, only a certain rollback deletes the staged originals. A
	// COMMIT whose reply was lost is reconciled against every version first.
	var sent bool
	sent, err = s.txCommit(ctx, func(ctx context.Context) error {
		if err := s.st.insertFile(ctx, f); err != nil {
			return err
		}
		for i, item := range staged {
			rows[i] = domain.FileVersion{
				Meta: item.meta, FileID: f.ID, Number: int(item.version.SourceVersionNumber),
				StorageBackendID: item.loc.Backend, StorageKey: string(item.meta.ID), SizeBytes: item.version.Size,
				SHA256: item.sum, MediaType: item.version.MediaType, SavedBy: by, SavedAt: us(item.meta.CreatedAt), How: "upload",
			}
			if rows[i].Number != i+int(zero)+1 || rows[i].SHA256 != item.version.SHA256 || rows[i].SizeBytes != item.version.Size {
				return ErrPortableConflict
			}
			if err := s.st.appendVersion(ctx, rows[i]); err != nil {
				return err
			}
			if err := s.st.setLocation(ctx, rows[i].ID, "version", item.loc, us(item.meta.CreatedAt)); err != nil {
				return err
			}
			if i == int(zero) {
				if err := s.record(ctx, p, "file", f.ID, "name", "", f.Name); err != nil {
					return err
				}
			}
			if err := s.record(ctx, p, "file", f.ID, "version", "", versionNote(rows[i])); err != nil {
				return err
			}
			summary := "Added " + f.Name
			if i != int(zero) {
				summary = fmt.Sprintf("Saved version %d of %s", rows[i].Number, f.Name)
			}
			if err := s.event(ctx, p, f, "file.version_created", summary); err != nil {
				return err
			}
		}
		if f.AttorneyOnly || f.SharedWithClient || f.Library || f.ContactID != "" || f.Source != "importer" || f.CurrentVersionID != last.meta.ID {
			return ErrPortableConflict
		}
		if err := s.st.insertHistoryProvenance(ctx, in, f, rows); err != nil {
			return err
		}
		if portableImportFault != nil {
			return portableImportFault()
		}
		return nil
	})
	if sent && commitReplyFault != nil {
		err = commitReplyFault(err)
	}
	if err != nil && sent {
		switch s.settleHistory(ctx, err, rows, staged) {
		case outcomeCommitted:
			// Durable; only the reply was lost. Keep the originals and finish
			// as a stored history.
			err = nil
		case outcomeUnknown:
			// The history may be stored: keep every original.
			success = true
			return PortableHistoryImported{}, fmt.Errorf("%w: %w", ErrCommitUnknown, err)
		}
	}
	if err != nil {
		if portableUnique(err) {
			again, found, loadErr := s.loadPortableHistory(ctx, in)
			if loadErr != nil {
				return PortableHistoryImported{}, loadErr
			}
			if found && samePortableHistory(again, in) {
				view, versions, replayErr := s.replayPortableHistory(ctx, p, again)
				if replayErr != nil {
					return PortableHistoryImported{}, replayErr
				}
				return PortableHistoryImported{File: view, Versions: versions, Repeated: true}, nil
			}
			return PortableHistoryImported{}, ErrPortableConflict
		}
		return PortableHistoryImported{}, err
	}
	success = true
	// The file arrives with its current version. Earlier versions remain history.
	current := rows[len(rows)-1]
	if b := batchOf(ctx); b != nil {
		for _, item := range staged {
			loc := item.loc
			b.rollback = append(b.rollback, func(after context.Context) { s.dropObject(context.WithoutCancel(after), loc) })
		}
		b.commit = append(b.commit, func(after context.Context) { s.versionCreated(after, f, current) })
	} else {
		s.versionCreated(ctx, f, current)
	}
	return PortableHistoryImported{File: view(f, warnings), Versions: historyViews(rows, in.Versions)}, nil
}

// settleHistory is settle for a history whose own COMMIT was sent and
// returned err. A rollback PostgreSQL answered is certain. Otherwise the
// history is committed only when every version and its location are stored,
// and any other answer leaves the outcome unknown.
func (s *Service) settleHistory(ctx context.Context, err error, rows []domain.FileVersion, staged []stagedOriginal) commitOutcome {
	if commitRolledBack(err) {
		return outcomeRolledBack
	}
	if len(rows) != len(staged) {
		return outcomeUnknown
	}
	for i, row := range rows {
		stored, lookupErr := s.versionStored(ctx, row, staged[i].loc)
		if lookupErr != nil || !stored {
			return outcomeUnknown
		}
	}
	return outcomeCommitted
}

type stagedOriginal struct {
	meta    domain.Meta
	loc     location
	sum     string
	version PortableHistoryVersion
}

func (s *Service) stageOriginal(ctx context.Context, key domain.ID, body io.ReadCloser, size int64, want string) (location, string, error) {
	if body == nil {
		return location{}, "", domain.Invalid("body", "the original is required")
	}
	loc, sum, err := s.storeBytes(ctx, key, body, size, want, true)
	cerr := body.Close()
	if err != nil {
		return location{}, "", err
	}
	if cerr != nil {
		s.dropObject(context.WithoutCancel(ctx), loc)
		return location{}, "", cerr
	}
	return loc, sum, nil
}

func validPortableHistory(in PortableHistory) error {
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
	if !validSHA(in.ArchiveSHA256) {
		return domain.Invalid("sha256", "the original size and digest are required")
	}
	for _, part := range []string{in.InstallationID, in.SourceFileID} {
		if !portableToken(part) {
			return domain.Invalid("source", "the source identity is required")
		}
	}
	if !domain.PortableSourceLabel(in.SourceSystem) || !domain.PortableSourceLabel(in.DatasetID) {
		return domain.Invalid("source", "the source identity is required")
	}
	if len(in.Versions) < int(zero)+2 {
		return domain.Invalid("version", "a portable history needs each original")
	}
	seen := map[string]struct{}{}
	for i, version := range in.Versions {
		if version.Size < zero || !validSHA(version.SHA256) || !validMediaType(version.MediaType) || !portableToken(version.SourceVersionID) {
			return domain.Invalid("sha256", "the original size and digest are required")
		}
		if _, dup := seen[version.SourceVersionID]; dup || version.SourceVersionNumber != int64(i)+int64(zero)+1 || version.SourceVersionNumber > int64(math.MaxInt32) {
			return domain.Invalid("version", "the source history must be contiguous")
		}
		seen[version.SourceVersionID] = struct{}{}
	}
	return nil
}

type storedHistory struct {
	fileID, versionID, sha, media, matter, folder, name, archive, sourceVersion, createdBy string
	size, number                                                                           int64
	versions                                                                               []storedHistoryVersion
}

type storedHistoryVersion struct {
	SourceVersionID string
	Number          int64
	VersionID       string
	SHA             string
	Size            int64
	Media           string
	FileID          string
}

func samePortableHistory(row storedHistory, in PortableHistory) bool {
	last := in.Versions[len(in.Versions)-1]
	if row.sha != last.SHA256 || row.size != last.Size || row.media != last.MediaType || row.number != last.SourceVersionNumber ||
		row.matter != string(in.MatterID) || row.folder != string(in.FolderID) || row.name != in.Name ||
		(row.archive != in.ArchiveSHA256 && !in.AnyUpload) || row.sourceVersion != last.SourceVersionID || row.fileID == "" || row.versionID == "" {
		return false
	}
	if len(row.versions) != len(in.Versions) {
		return false
	}
	for i, version := range in.Versions {
		got := row.versions[i]
		if got.FileID != row.fileID || got.SourceVersionID != version.SourceVersionID || got.Number != version.SourceVersionNumber ||
			got.SHA != version.SHA256 || got.Size != version.Size || got.Media != version.MediaType || got.VersionID == "" {
			return false
		}
	}
	return row.versions[len(row.versions)-1].VersionID == row.versionID
}

func (s *Service) loadPortableHistory(ctx context.Context, in PortableHistory) (storedHistory, bool, error) {
	if err := s.requirePortableDocumentReservations(ctx); err != nil {
		return storedHistory{}, false, err
	}
	var row storedHistory
	var installationID string
	err := s.st.row(ctx, `SELECT file_id, version_id, sha256, size_bytes, media_type, matter_id, folder_id, display_name, archive_sha256, source_version_id, source_version_number, created_by, installation_id
		FROM portable_document_provenance
		WHERE source_system = ? AND dataset_id = ? AND source_file_id = ?`,
		in.SourceSystem, in.DatasetID, in.SourceFileID,
	).Scan(&row.fileID, &row.versionID, &row.sha, &row.size, &row.media, &row.matter, &row.folder, &row.name, &row.archive, &row.sourceVersion, &row.number, &row.createdBy, &installationID)
	if errors.Is(err, sql.ErrNoRows) {
		return storedHistory{}, false, nil
	}
	if err != nil {
		return storedHistory{}, false, err
	}
	listed, err := s.st.query(ctx, `SELECT source_version_id, source_version_number, version_id, sha256, size_bytes, media_type, file_id
		FROM portable_document_version_provenance
		WHERE installation_id = ? AND source_system = ? AND dataset_id = ? AND source_file_id = ?
		ORDER BY source_version_number`,
		installationID, in.SourceSystem, in.DatasetID, in.SourceFileID)
	if err != nil {
		return storedHistory{}, false, err
	}
	defer listed.Close()
	for listed.Next() {
		var version storedHistoryVersion
		if err := listed.Scan(&version.SourceVersionID, &version.Number, &version.VersionID, &version.SHA, &version.Size, &version.Media, &version.FileID); err != nil {
			return storedHistory{}, false, err
		}
		row.versions = append(row.versions, version)
	}
	if err := listed.Err(); err != nil {
		return storedHistory{}, false, err
	}
	return row, true, nil
}

func (s *Service) replayPortableHistory(ctx context.Context, p domain.Principal, row storedHistory) (FileView, []ImportedHistoryVersion, error) {
	f, err := s.loadFile(ctx, domain.ID(row.fileID))
	if err != nil {
		return FileView{}, nil, ErrPortableConflict
	}
	if err := s.visible(ctx, p, f); err != nil {
		return FileView{}, nil, err
	}
	if !matchesPortableFiling(f, row.name, row.folder) || f.MatterID != domain.ID(row.matter) || f.ContactID != "" ||
		f.AttorneyOnly || f.SharedWithClient || f.Library || f.Source != "importer" || f.CurrentVersionID != domain.ID(row.versionID) ||
		f.TrashedAt != zero || f.PurgedAt != zero || f.CreatedBy.IsZero() || f.CreatedBy == domain.SystemUserID || string(f.CreatedBy) != row.createdBy {
		return FileView{}, nil, ErrPortableConflict
	}
	versions, err := s.st.listVersions(ctx, f.ID)
	if err != nil || len(versions) != len(row.versions) {
		return FileView{}, nil, ErrPortableConflict
	}
	out := make([]ImportedHistoryVersion, len(versions))
	for i, version := range versions {
		got := row.versions[i]
		if version.ID != domain.ID(got.VersionID) || int64(version.Number) != got.Number || version.SHA256 != got.SHA || version.SizeBytes != got.Size || version.MediaType != got.Media || version.SavedBy != f.CreatedBy {
			return FileView{}, nil, ErrPortableConflict
		}
		body, err := s.open(ctx, versionObject(version))
		if err != nil {
			return FileView{}, nil, ErrPortableConflict
		}
		sum := sha256.New()
		n, err := io.Copy(sum, body)
		closeErr := body.Close()
		if err != nil || closeErr != nil || n != got.Size || hex.EncodeToString(sum.Sum(nil)) != got.SHA {
			return FileView{}, nil, ErrPortableConflict
		}
		out[i] = ImportedHistoryVersion{
			VersionID: version.ID, SourceVersionID: got.SourceVersionID, Number: version.Number,
			MediaType: version.MediaType, SHA256: version.SHA256, SizeBytes: version.SizeBytes,
		}
	}
	return view(f, nil), out, nil
}

func (s *store) insertHistoryProvenance(ctx context.Context, in PortableHistory, f fileRow, versions []domain.FileVersion) error {
	lastIn := in.Versions[len(in.Versions)-1]
	current := versions[len(versions)-1]
	if err := s.exec(ctx, `INSERT INTO portable_document_provenance (
		installation_id, source_system, dataset_id, source_file_id, source_version_id, source_version_number,
		file_id, version_id, size_bytes, sha256, media_type, matter_id, folder_id, display_name, archive_sha256, created_at, created_by
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.InstallationID, in.SourceSystem, in.DatasetID, in.SourceFileID, lastIn.SourceVersionID, lastIn.SourceVersionNumber,
		f.ID, current.ID, current.SizeBytes, current.SHA256, current.MediaType, f.MatterID, f.Folder, f.Name, in.ArchiveSHA256, us(f.CreatedAt), f.CreatedBy); err != nil {
		return err
	}
	for i, version := range versions {
		src := in.Versions[i]
		if err := s.exec(ctx, `INSERT INTO portable_document_version_provenance (
			installation_id, source_system, dataset_id, source_file_id, source_version_id, source_version_number,
			file_id, version_id, size_bytes, sha256, media_type
		) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			in.InstallationID, in.SourceSystem, in.DatasetID, in.SourceFileID, src.SourceVersionID, src.SourceVersionNumber,
			f.ID, version.ID, version.SizeBytes, version.SHA256, version.MediaType); err != nil {
			return err
		}
	}
	return nil
}

func historyViews(versions []domain.FileVersion, source []PortableHistoryVersion) []ImportedHistoryVersion {
	out := make([]ImportedHistoryVersion, len(versions))
	for i, version := range versions {
		out[i] = ImportedHistoryVersion{
			VersionID: version.ID, SourceVersionID: source[i].SourceVersionID, Number: version.Number,
			MediaType: version.MediaType, SHA256: version.SHA256, SizeBytes: version.SizeBytes,
		}
	}
	return out
}
