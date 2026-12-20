package core

import (
	"context"
	"database/sql"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// openPortableSource wires the association service to the encrypted staging
// repository, the audit log, and the user directory.
// A missing dependency fails startup. This does not add an HTTP route or a
// schema migration.
func openPortableSource(repo *portableimport.Repository, aud portablesource.Recorder, users interface {
	Get(context.Context, domain.ID) (domain.User, error)
}) (*portablesource.Service, error) {
	if repo == nil || aud == nil || users == nil {
		return nil, errors.New("portable source association requires staging, audit, and user access")
	}
	installID := repo.InstallationID()
	gate, err := portablesource.NewInstallGate(users, installID)
	if err != nil {
		return nil, err
	}
	return portablesource.New(repo, gate, aud)
}

// portableAuditRecorder keeps recovered history out of source and approval
// decisions. Explicit registration or review can attest to the same immutable
// content again. Passive binding and approval recovery cannot do that.
type portableAuditRecorder struct {
	*audit.Service
	pool    *sql.DB
	restore *backups
}

func (a *App) portableAudit() portableAuditRecorder {
	return portableAuditRecorder{Service: a.Audit, pool: a.Pool, restore: a.backups}
}

func (a portableAuditRecorder) ready() error {
	if a.restore != nil && !a.restore.portableAuditReady.Load() {
		return reviewUnavailable()
	}
	return nil
}

func (a portableAuditRecorder) Historical(ctx context.Context, id domain.ID) (bool, error) {
	if err := a.ready(); err != nil {
		return false, err
	}
	var recovered bool
	err := audit.Conn(ctx, a.pool).QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = $1
	)`, id).Scan(&recovered)
	return recovered, err
}

func (a portableAuditRecorder) Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error) {
	if err := a.ready(); err != nil {
		return domain.AuditEntry{}, err
	}
	row, err := a.Service.Get(ctx, id)
	if err != nil {
		return domain.AuditEntry{}, err
	}
	recovered, err := a.Historical(ctx, id)
	if err != nil {
		return domain.AuditEntry{}, err
	}
	if recovered {
		return domain.AuditEntry{}, repository.ErrNotFound
	}
	return row, nil
}

func (a portableAuditRecorder) Rows(ctx context.Context, query audit.RowQuery) ([]domain.AuditEntry, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	rows, err := a.Service.Rows(ctx, query)
	if err != nil {
		return nil, err
	}
	active := rows[:0]
	for _, row := range rows {
		recovered, err := a.Historical(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		if !recovered {
			active = append(active, row)
		}
	}
	return active, nil
}

func (a portableAuditRecorder) Record(ctx context.Context, p domain.Principal, change audit.Change) (domain.AuditEntry, error) {
	if err := a.ready(); err != nil {
		return domain.AuditEntry{}, err
	}
	switch change.Entity {
	case "portable_import_profile", "portable_import_evidence", "portable_import_evidence_review":
	default:
		return a.Service.Record(ctx, p, change)
	}
	recovered, err := a.Historical(ctx, change.ID)
	if err != nil {
		return domain.AuditEntry{}, err
	}
	if !recovered {
		return a.Service.Record(ctx, p, change)
	}
	var row domain.AuditEntry
	err = audit.WithTx(ctx, a.pool, func(ctx context.Context) error {
		current, err := a.Service.Get(ctx, change.ID)
		if err != nil {
			return err
		}
		if current.Entity != change.Entity || current.EntityID != change.EntityID || current.Field != change.Field ||
			current.OldValue != change.Old || current.NewValue != change.New {
			return errors.New("portable audit history differs from the new attestation")
		}
		var reactivated string
		err = audit.Tx(ctx, a.pool).QueryRowContext(ctx, `DELETE FROM core.portable_recovered_audit
			WHERE audit_id = $1 RETURNING audit_id`, change.ID).Scan(&reactivated)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if _, err := a.Service.Record(ctx, p, audit.Change{
				Entity: "portable_import_audit", EntityID: change.ID, Field: "revalidated", New: change.Field,
			}); err != nil {
				return err
			}
		}
		row = current
		return nil
	})
	return row, err
}

// PortableSource returns the association service. The administrator review
// screen is its caller. Commit stays closed, and this method adds no route.
func (a *App) PortableSource() *portablesource.Service {
	if a == nil {
		return nil
	}
	return a.portableSource
}
