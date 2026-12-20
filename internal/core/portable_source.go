package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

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
	app     *App
}

func (a *App) portableAudit() portableAuditRecorder {
	return portableAuditRecorder{Service: a.Audit, pool: a.Pool, restore: a.backups, app: a}
}

func (a portableAuditRecorder) ContactDestinationNeedsCustomFields(ctx context.Context) (bool, error) {
	if a.app.Practice == nil {
		return false, nil
	}
	return a.app.Practice.PortableContactNeedsCustomFields(ctx)
}

// The database owns the job's lifecycle even when a restore retains the
// staging files. Repository existence is checked by the source service.
func (a portableAuditRecorder) CheckSourceUpload(ctx context.Context, job string) error {
	if a.pool == nil {
		return nil
	}
	review := &portableReviewAdmin{app: a.app}
	if _, active := review.stagedActor(ctx, job); !active {
		return portablesource.ErrUnavailable
	}
	if cancelled, err := review.stagingCancelled(ctx, job); err != nil || cancelled {
		return portablesource.ErrUnavailable
	}
	return nil
}

type portableRegistrationLockKey struct{}

func (a portableAuditRecorder) registrationLock(ctx context.Context) (func(), error) {
	if err := a.ready(); err != nil {
		return nil, portablesource.ErrUnavailable
	}
	if a.pool == nil || ctx.Value(portableRegistrationLockKey{}) == a.pool {
		return func() {}, nil
	}
	return (&portableReviewAdmin{app: a.app}).lockOverlapEvidence(ctx)
}

func (a portableAuditRecorder) HoldProfileRegistration(ctx context.Context, profile portableimport.Profile) (func(), error) {
	release, err := a.registrationLock(ctx)
	if err != nil {
		return nil, portablesource.ErrUnavailable
	}
	review := &portableReviewAdmin{app: a.app}
	if err := review.checkRegisteredProfile(ctx, profile, false); err != nil {
		release()
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeConflict {
			return nil, portablesource.ErrConflict
		}
		return nil, portablesource.ErrUnavailable
	}
	if err := review.recoverLegacyRegistration(ctx, &profile, nil); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (a portableAuditRecorder) HoldReviewedSource(ctx context.Context, profile portableimport.Profile, evidence portableimport.Evidence) (func(), error) {
	release, err := a.registrationLock(ctx)
	if err != nil {
		return nil, portablesource.ErrUnavailable
	}
	review := &portableReviewAdmin{app: a.app}
	if err := review.checkEvidencePublication(ctx, evidence, true); err != nil {
		release()
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeConflict {
			return nil, portablesource.ErrSuperseded
		}
		return nil, portablesource.ErrUnavailable
	}
	if err := review.checkRegisteredProfile(ctx, profile, true); err != nil {
		release()
		return nil, portablesource.ErrUnavailable
	}
	if err := review.restoreEvidencePointer(ctx, review.repo(), evidence); err != nil {
		release()
		return nil, portablesource.ErrUnavailable
	}
	return release, nil
}

func (a portableAuditRecorder) HoldEvidenceRegistration(ctx context.Context, p domain.Principal, evidence portableimport.Evidence, registration portablesource.EvidenceRegistrationHistory) (portablesource.EvidenceRegistrationHistory, func(), error) {
	release, err := a.registrationLock(ctx)
	if err != nil {
		return registration, nil, portablesource.ErrUnavailable
	}
	review := &portableReviewAdmin{app: a.app}
	if err := review.checkEvidencePublication(ctx, evidence, false); err != nil {
		release()
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeConflict {
			return registration, nil, portablesource.ErrSuperseded
		}
		return registration, nil, portablesource.ErrUnavailable
	}
	if a.pool == nil {
		return registration, release, nil
	}
	if err := review.recoverLegacyRegistration(ctx, nil, &evidence); err != nil {
		release()
		return registration, nil, err
	}
	history, err := review.readEvidenceHistory(ctx, evidence.Reference)
	if err != nil {
		release()
		return registration, nil, portablesource.ErrUnavailable
	}
	registration = portablesource.EvidenceRegistrationHistory{}
	if _, published := history.previous[evidence.Revision]; !published {
		registration.Predecessors = history.heads()
	}
	pending, err := review.pendingEvidencePredecessors(ctx, evidence)
	if err != nil {
		release()
		return registration, nil, err
	}
	entity := portablesource.EvidenceRegistrationAuditEntityID(evidence.FirmID, evidence.Reference)
	if previous, ok := pending[string(entity)]; ok {
		registration.RetryPrevious = &previous
		if err := review.restorePendingEvidence(ctx, review.repo(), evidence); err != nil {
			release()
			return registration, nil, err
		}
	}
	if err := review.prepareEvidenceRegistration(ctx, review.repo(), evidence); err != nil {
		release()
		return registration, nil, portablesource.ErrUnavailable
	}
	if err := review.repo().CheckEvidenceReplacement(ctx, evidence); err != nil {
		release()
		if errors.Is(err, portableimport.ErrAssociationConflict) {
			return registration, nil, portablesource.ErrConflict
		}
		return registration, nil, portablesource.ErrUnavailable
	}
	if err := review.mirrorEvidenceRegistration(ctx, p, evidence, registration.Predecessors, pending); err != nil {
		release()
		return registration, nil, err
	}
	return registration, release, nil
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

// SettleHistoricalApproval records an audit closure for an active intent
// with an outgoing outcome. The outcome itself remains historical.
func (a portableAuditRecorder) SettleHistoricalApproval(ctx context.Context, intentID, outcomeID domain.ID) (bool, error) {
	historical, err := a.Historical(ctx, outcomeID)
	if err != nil || !historical {
		return false, err
	}
	intent, err := a.Get(ctx, intentID)
	if errors.Is(err, repository.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	outcome, err := a.Service.Get(ctx, outcomeID)
	if err != nil {
		return false, err
	}
	if !matchesApprovalOutcome(intent, outcome) {
		return false, errors.New("historical approval outcome does not match the active intent")
	}
	const closureEntity, closureField = "portable_import_audit", "approval_restore_closed"
	rows, err := a.Rows(ctx, audit.RowQuery{Entity: closureEntity, EntityID: intentID, Field: closureField})
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.NewValue == string(outcomeID) {
			return true, nil
		}
	}
	_, err = a.Service.Record(ctx, domain.Principal{Source: domain.SourceSystem}, audit.Change{
		Entity: closureEntity, EntityID: intentID, Field: closureField, New: string(outcomeID),
	})
	return err == nil, err
}

func matchesApprovalOutcome(intent, outcome domain.AuditEntry) bool {
	return intent.Field == "approval_intent" && (outcome.Field == "approval_published" || outcome.Field == "approval_abandoned") &&
		outcome.Entity == intent.Entity && outcome.EntityID == intent.EntityID && outcome.ActorID == intent.ActorID &&
		(outcome.OldValue == string(intent.ID) || (outcome.OldValue == "" && approvalAuditRevision(intent.NewValue) == approvalAuditRevision(outcome.NewValue)))
}

func approvalAuditRevision(value string) string {
	if trace, ok := strings.CutPrefix(value, "revision="); ok {
		revision, _, _ := strings.Cut(trace, " ")
		return revision
	}
	var legacy struct {
		Revision string `json:"preview_revision"`
	}
	if json.Unmarshal([]byte(value), &legacy) == nil && legacy.Revision != "" {
		return legacy.Revision
	}
	return value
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

// MatchesHistoricalBindingOutcome verifies a terminal row for cleanup while
// leaving it excluded from the active audit used to authorize imports.
func (a portableAuditRecorder) MatchesHistoricalBindingOutcome(ctx context.Context, expected audit.Change) (bool, error) {
	historical, err := a.Historical(ctx, expected.ID)
	if err != nil || !historical {
		return false, err
	}
	row, err := a.Service.Get(ctx, expected.ID)
	return err == nil && row.Entity == expected.Entity && row.EntityID == expected.EntityID &&
		row.Field == expected.Field && row.NewValue == expected.New, err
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
	return a.portableOwner().portableSource
}
