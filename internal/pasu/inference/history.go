package inference

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Policy history has deliberate projections rather than persisting the
// private registry. Never copy URLs, accounts, evidence references or keys.
type auditConnection struct {
	ID       string   `json:"id"`
	Revision uint64   `json:"revision"`
	Provider Provider `json:"provider"`
	Enabled  bool     `json:"enabled"`
}

type auditApproval struct {
	Route            Key              `json:"route"`
	Revision         uint64           `json:"revision"`
	Approved         bool             `json:"approved"`
	AllowGeneral     bool             `json:"allow_general"`
	AllowProtected   bool             `json:"allow_protected"`
	EvidenceRevision uint64           `json:"evidence_revision,omitempty"`
	ModelRecord      auditModelRecord `json:"model_record,omitzero"`
}

// Only the administrator's nonsecret model record is projected into the firm
// event log. Connection/account identifiers and source references stay sealed.
type auditModelRecord struct {
	Conditions  Conditions `json:"conditions"`
	EffectiveAt time.Time  `json:"effective_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
}

func auditApprovalFor(a Approval) auditApproval {
	out := auditApproval{Route: a.Route, Revision: a.Revision, Approved: a.Approved, AllowGeneral: a.AllowGeneral, AllowProtected: a.AllowProtected}
	if a.Evidence != nil {
		out.EvidenceRevision = a.Evidence.Revision
		out.ModelRecord = auditModelRecord{
			Conditions: a.Evidence.Conditions, EffectiveAt: a.Evidence.EffectiveAt.UTC(), ExpiresAt: a.Evidence.ExpiresAt.UTC(),
		}
	}
	return out
}

func (r Registry) deltaFrom(other Registry) map[string]any {
	connections := make(map[string]Connection, len(other.Connections))
	approvals := make(map[Key]auditApproval, len(other.Approvals))
	for _, c := range other.Connections {
		connections[c.ID] = c
	}
	for _, a := range other.Approvals {
		approvals[a.Route] = auditApprovalFor(a)
	}
	changedConnections := make([]auditConnection, 0)
	changedApprovals := make([]auditApproval, 0)
	for _, c := range r.Connections {
		if opposite := connections[c.ID]; opposite != c {
			changedConnections = append(changedConnections, auditConnection{ID: c.ID, Revision: c.Revision, Provider: c.Provider, Enabled: c.Enabled})
		}
	}
	for _, a := range r.Approvals {
		safe := auditApprovalFor(a)
		if opposite, exists := approvals[a.Route]; !exists || opposite != safe {
			changedApprovals = append(changedApprovals, safe)
		}
	}
	out := map[string]any{"revision": r.Revision, "connections": changedConnections, "routes": changedApprovals}
	if !maps.Equal(r.Jobs, other.Jobs) {
		out["jobs"] = r.Jobs
	}
	return out
}

func logPolicyChange(ctx context.Context, logger settings.ChangeLogger, change settings.Change, old, next Registry) error {
	before, err := json.Marshal(old.deltaFrom(next))
	if err != nil {
		return ErrConfig
	}
	after, err := json.Marshal(next.deltaFrom(old))
	if err != nil {
		return ErrConfig
	}
	change.Old, change.New = string(before), string(after)
	return logger.LogChange(ctx, change)
}
