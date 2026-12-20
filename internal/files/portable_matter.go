package files

import (
	"context"
	"database/sql"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PortableSource is the verified identity of one migrated source dataset.
type PortableSource struct {
	InstallationID string
	SourceSystem   string
	DatasetID      string
}

// PortableMatterMapping is the stored mapping from one archived source matter
// id to the Togavsu matter that received it.
type PortableMatterMapping struct {
	SourceMatterID string
	MatterID       domain.ID
}

// ValidPortableSourceMatterID reports whether id can key a stored
// source-matter mapping.
func ValidPortableSourceMatterID(id string) bool {
	return portableToken(id)
}

func validPortableSource(src PortableSource) bool {
	return portableToken(src.InstallationID) && domain.PortableSourceLabel(src.SourceSystem) && domain.PortableSourceLabel(src.DatasetID)
}

// PortableMatterMappings returns every stored source-matter mapping for one
// source dataset, ordered by source matter id. It reads only the mapping
// table. It does not match a matter by number, name, or title.
func (s *Service) PortableMatterMappings(ctx context.Context, src PortableSource) ([]PortableMatterMapping, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || !validPortableSource(src) {
		return nil, domain.Invalid("source", "a portable source needs an installation, a source system, and a dataset")
	}
	rows, err := s.st.query(ctx, `SELECT source_matter_id, matter_id FROM portable_matter_mapping
		WHERE installation_id = ? AND source_system = ? AND dataset_id = ?
		ORDER BY source_matter_id`, src.InstallationID, src.SourceSystem, src.DatasetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PortableMatterMapping{}
	for rows.Next() {
		var row PortableMatterMapping
		var matter string
		if err := rows.Scan(&row.SourceMatterID, &matter); err != nil {
			return nil, err
		}
		row.MatterID = domain.ID(matter)
		out = append(out, row)
	}
	return out, rows.Err()
}

// RecordPortableMatterMapping stores the mapping from sourceMatterID to
// matter once. Recording the same pair again is a no-op. A different matter
// for that source matter, or a second source matter for the same Togavsu
// matter, returns ErrPortableConflict and leaves the stored row unchanged.
//
// The caller must be allowed to add files to matter, under the same matter
// walls ImportPortableOriginal uses. The matter import that creates or
// confirms the destination matter is the expected caller.
func (s *Service) RecordPortableMatterMapping(ctx context.Context, p domain.Principal, src PortableSource, sourceMatterID string, matter domain.ID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if err := portableActor(p); err != nil {
		return err
	}
	if !validPortableSource(src) || !portableToken(sourceMatterID) {
		return domain.Invalid("source", "a portable source matter needs a stable source id")
	}
	if _, err := domain.ParseID(string(matter)); err != nil {
		return domain.Invalid("matter_id", "a portable source matter maps to one matter")
	}
	if err := s.canWriteTo(ctx, p, matter, "", false); err != nil {
		return err
	}
	err := s.st.exec(ctx, `INSERT INTO portable_matter_mapping (
		installation_id, source_system, dataset_id, source_matter_id, matter_id, created_at, created_by
	) VALUES (?,?,?,?,?,?,?)
	ON CONFLICT (installation_id, source_system, dataset_id, source_matter_id) DO NOTHING`,
		src.InstallationID, src.SourceSystem, src.DatasetID, sourceMatterID, string(matter), us(s.now()), string(p.UserID))
	if err != nil {
		if portableUnique(err) {
			return ErrPortableConflict
		}
		return err
	}
	var stored string
	err = s.st.row(ctx, `SELECT matter_id FROM portable_matter_mapping
		WHERE installation_id = ? AND source_system = ? AND dataset_id = ? AND source_matter_id = ?`,
		src.InstallationID, src.SourceSystem, src.DatasetID, sourceMatterID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPortableConflict
	}
	if err != nil {
		return err
	}
	if stored != string(matter) {
		return ErrPortableConflict
	}
	return nil
}

// ErrPortableNoTransaction means LinkNewPortableMatter was called outside a
// transaction on this service's database.
var ErrPortableNoTransaction = errors.New("files: portable matter link needs the creating transaction")

// LinkNewPortableMatter stores the mapping from sourceMatterID to a matter the
// caller created in the transaction open on ctx. It runs only inside that
// transaction, on this service's database, after the matter row is written
// (practice.AfterRows), so the matter and its mapping commit or roll back
// together. It never replaces a stored row: a source matter that is already
// mapped, or a matter that already receives another source matter of the
// dataset, returns ErrPortableConflict and the caller's transaction rolls back.
//
// The matter is new and the acting administrator created it, so this does not
// repeat the file-write wall check RecordPortableMatterMapping makes for an
// existing matter. It grants no access and writes no file.
func (s *Service) LinkNewPortableMatter(ctx context.Context, p domain.Principal, src PortableSource, sourceMatterID string, matter domain.ID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil {
		return domain.Forbidden("a portable import keeps the acting user and grants no client, module, or public access")
	}
	if err := portableActor(p); err != nil {
		return err
	}
	if !validPortableSource(src) || !portableToken(sourceMatterID) {
		return domain.Invalid("source", "a portable source matter needs a stable source id")
	}
	if _, err := domain.ParseID(string(matter)); err != nil {
		return domain.Invalid("matter_id", "a portable source matter maps to one matter")
	}
	if audit.Tx(ctx, s.st.pool) == nil {
		return ErrPortableNoTransaction
	}
	err := s.st.exec(ctx, `INSERT INTO portable_matter_mapping (
		installation_id, source_system, dataset_id, source_matter_id, matter_id, created_at, created_by
	) VALUES (?,?,?,?,?,?,?)`,
		src.InstallationID, src.SourceSystem, src.DatasetID, sourceMatterID, string(matter), us(s.now()), string(p.UserID))
	if err != nil && portableUnique(err) {
		return ErrPortableConflict
	}
	return err
}
