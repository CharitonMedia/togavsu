package practice

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// matterScoped are the practice entities whose rows belong to a matter or a contact.
// A ledger row of one of these kinds that practice did not record cannot be placed
// behind its matter, so AuditLog drops it rather than guess.
var matterScoped = map[string]bool{
	"matter": true, "matter_party": true, "note": true, "contact": true, "contact_phone": true,
	"contact_email": true, "contact_address": true, "contact_tag": true, "conflict_record": true,
	"conflict_check": true,
}

// SetAuditMatter connects the audit log to another service's matter-bound records: check
// names the matter of an audit row's entity, and scoped is false for an entity it does not
// know. Billing uses it for invoice autopay, its charges and processor initializations.
func (s *Service) SetAuditMatter(check func(ctx context.Context, entity string, id domain.ID) (matter domain.ID, scoped bool)) {
	s.recordMatter = check
}

// SetPasuAudit connects Pasu rows and their opaque attachment values to
// current native authorization. Missing resolvers deny rows or redact values.
func (s *Service) SetPasuAudit(row func(context.Context, domain.Principal, string, domain.ID) bool, artifact func(context.Context, domain.Principal, domain.ID, string) bool) {
	s.pasuAudit, s.pasuArtifactAudit = row, artifact
}

func (s *Service) SetPasuNoticeAudit(check func(context.Context, domain.Principal, domain.ID) bool) {
	s.pasuNoticeAudit = check
}

func (s *Service) auditRecordAllows(ctx context.Context, p domain.Principal, row domain.AuditEntry) bool {
	switch row.Entity {
	case "notification":
		// Native Pasu records write a boolean lifecycle marker, unlike
		// ordinary notification title auditing. Guard old rows too.
		if row.NewValue == "true" && (row.Field == "created" || row.Field == "read" || row.Field == "removed") {
			return s.pasuNoticeAudit != nil && s.pasuNoticeAudit(ctx, p, row.EntityID)
		}
		return true
	case "pasu_task", "pasu_task_comment", domain.PasuInboxEventRecord:
		return s.pasuAudit != nil && s.pasuAudit(ctx, p, row.Entity, row.EntityID)
	case "file":
		if s.fileEventCheck != nil {
			ok, err := s.fileEventCheck(ctx, p, row.EntityID)
			return err == nil && ok
		}
		return true
	case "pasu_project":
		if row.Field == "source" || row.Field == "draft_promoted" {
			for _, ref := range []string{row.OldValue, row.NewValue} {
				rawFile, _, hasAt := strings.Cut(ref, "@")
				if !hasAt || rawFile == "" {
					continue
				}
				fileID, err := domain.ParseID(rawFile)
				if err != nil {
					continue
				}
				if s.fileEventCheck != nil {
					ok, fErr := s.fileEventCheck(ctx, p, fileID)
					if fErr != nil || !ok {
						return false
					}
				}
			}
		}
		return true
	default:
		return true
	}
}

// AuditLog applies the practice read scope to shared ledger rows, in the given order.
// A row about a matter the caller cannot read (role, client scope) is dropped, as is a row about
// a contact who exists only on such matters. A row SetAuditMatter places on a matter keeps
// that matter's access check, and is dropped when its matter can't be found. Attorney-only values
// are redacted exactly as History redacts them. Other rows from other services (settings,
// users, tokens) pass through.
func (s *Service) AuditLog(ctx context.Context, p domain.Principal, entries []domain.AuditEntry) []HistoryRow {
	ids := make([]domain.ID, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	stored := s.db.AuditsByID(ids)
	matters := map[domain.ID]bool{}
	contacts := map[domain.ID]bool{}
	canMatter := func(id domain.ID) bool {
		ok, seen := matters[id]
		if !seen {
			ok = s.visibleMatter(ctx, p, id)
			matters[id] = ok
		}
		return ok
	}
	canContact := func(id domain.ID) bool {
		ok, seen := contacts[id]
		if !seen {
			ok = s.readableContact(ctx, p, id) == nil
			contacts[id] = ok
		}
		return ok
	}
	out := make([]HistoryRow, 0, len(entries))
	for _, e := range entries {
		if !s.auditRecordAllows(ctx, p, e) {
			continue
		}
		row, ok := stored[e.ID]
		if !ok {
			switch {
			case e.Entity == "matter":
				row.MatterID = e.EntityID
			case e.Entity == "contact":
				row.ContactID = e.EntityID
			case matterScoped[e.Entity]:
				continue
			case s.recordMatter != nil:
				m, scoped := s.recordMatter(ctx, e.Entity, e.EntityID)
				if scoped && m.IsZero() {
					continue
				}
				row.MatterID = m
			}
		}
		// The ledger row is authoritative for the values; practice supplies only the scope.
		row.Entry = e
		if !row.MatterID.IsZero() && !canMatter(row.MatterID) {
			continue
		}
		if !row.ContactID.IsZero() && !canContact(row.ContactID) {
			continue
		}
		out = append(out, s.historyRow(ctx, p, row))
	}
	return out
}

// HistoryItem is the published AuditEntry shape of one history or audit-log row.
func HistoryItem(row HistoryRow) map[string]any {
	return map[string]any{
		"id": row.ID, "at": row.At.UTC().Format(timeRFC3339), "actor_id": row.ActorID,
		"actor_kind": historyActorKind(row.Source, row.Role), "role": row.Role, "source": row.Source,
		"entity_type": row.Entity, "entity_id": row.EntityID, "field": row.Field,
		"old_value": historyValue(row, row.Old), "new_value": historyValue(row, row.New),
		"reason": historyValue(row, row.Reason), "kind": row.Kind,
	}
}
