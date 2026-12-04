package practice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCheckpoint8IntakeReplayShapesAndPrecision(t *testing.T) {
	const raw = `{"Matter":{"ID":"purged","IntakeDOB":"1974-08-19","OpposingParty":"secret","SituationBrief":"brief","IntakeFlags":["flag"],"FlatFeeCents":9007199254740993},"data":[{"id":"purged","intake_dob":"1974-08-19","opposing_party":"secret","situation_brief":"brief","intake_flags":["flag"]},{"id":"retained","situation_brief":"keep"}]}`
	out, err := purgeIntakeDocument([]byte(raw), func(id string) bool { return id == "purged" })
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"1974-08-19", "secret", `"brief"`, "\"flag\""} {
		if strings.Contains(string(out), secret) {
			t.Fatal("leaked value", string(out))
		}
	}
	if !strings.Contains(string(out), "9007199254740993") || !strings.Contains(string(out), `"situation_brief":"keep"`) {
		t.Fatal("changed unrelated data", string(out))
	}
	untouched, err := purgeIntakeDocument([]byte(raw), func(string) bool { return false })
	if err != nil || string(untouched) != raw {
		t.Fatal("unrelated snapshot changed", err)
	}
}

func TestCheckpoint8LegacyIntakeAuditReadsAreRedacted(t *testing.T) {
	mem := NewMemory()
	svc, err := NewWithSettings(mem)
	if err != nil {
		t.Fatal(err)
	}
	p := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, mem, p, "Synthetic attorney")
	area := makeArea(t, svc, p, "Synthetic area")
	m := makeMatter(t, svc, p, area, "Legacy privacy", "")
	for i, field := range []string{"intake_dob", "opposing_party", "situation_brief", "intake_flags"} {
		row := storedAudit{MatterID: m.ID, Entry: domain.AuditEntry{Meta: domain.Meta{ID: tid(uint64(100 + i))}, Entity: "matter", EntityID: m.ID, Field: field, OldValue: "legacy-private-old", NewValue: "legacy-private-new"}}
		if err = mem.AppendAudit(context.Background(), []storedAudit{row}, nil); err != nil {
			t.Fatal(err)
		}
		for _, principal := range []domain.Principal{p, person(tid(2), domain.RoleStaff)} {
			view := svc.historyRow(context.Background(), principal, row)
			raw, _ := json.Marshal(view)
			if strings.Contains(string(raw), "legacy-private") || view.Old != Redacted || view.New != Redacted {
				t.Fatal(string(raw))
			}
		}
	}
	// Read protection must leave the ledger intact.
	for _, row := range mem.Audits() {
		if strings.HasPrefix(row.Entry.OldValue, "legacy-private") && row.Entry.NewValue != "legacy-private-new" {
			t.Fatal("mutated ledger")
		}
	}
}
