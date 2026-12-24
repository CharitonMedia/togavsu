package practice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestAuditLogScopeAndRedaction is the service half of the audit-log read scope
// (AC-024): every staff, attorney and admin user gets the ledger rows of every matter,
// its party contact and its note; a client who is not a party gets none of them;
// attorney-only values stay redacted for a caller who cannot read them; rows from other
// services pass through.
func TestAuditLogScopeAndRedaction(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	first := person(tid(1), domain.RoleAdmin)
	second := person(tid(4), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	client := person(tid(5), domain.RoleClient)
	for _, u := range []struct {
		p    domain.Principal
		name string
	}{{first, "Ines First"}, {second, "Otto Second"}, {attorney, "Ada Attorney"}, {staff, "Sam Staff"}, {client, "Cy Client"}} {
		putUser(t, db, u.p, u.name)
	}
	area := makeArea(t, svc, first, "Probate")

	quist := makeMatter(t, svc, first, area, "Quist estate", "")
	if _, err := svc.UpdateMatter(ctx, first, quist.ID, MatterInput{Name: "Quist estate II", PracticeAreaID: area, BillingType: BillingHourly}); err != nil {
		t.Fatal(err)
	}
	heir, err := svc.CreateContact(ctx, first, ContactInput{Kind: KindPerson, FullName: "Heir Zebulon"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddParty(ctx, first, quist.ID, PartyInput{ContactID: heir.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateNote(ctx, first, NoteInput{MatterID: quist.ID, Title: "Quist memo title", Body: "Quist memo body"}); err != nil {
		t.Fatal(err)
	}

	open := makeMatter(t, svc, attorney, area, "Open Rivera estate", "")
	secret := "privilege-strategy-4b8c"
	if _, err := svc.CreateConflict(ctx, attorney, ConflictInput{Name: "Opposing Co", Relationship: "opposing party", MatterID: open.ID, Reason: secret}); err != nil {
		t.Fatal(err)
	}

	var ledger []domain.AuditEntry
	for _, row := range db.Audits() {
		ledger = append(ledger, row.Entry)
	}
	// Rows practice did not record: another service's setting row passes; a note row
	// with no practice scope is dropped; a matter row is scoped by its entity id.
	ledger = append(ledger,
		domain.AuditEntry{Meta: domain.Meta{ID: tid(90)}, Entity: "setting", EntityID: "practice.matter_page_size", Field: "value", NewValue: "25"},
		domain.AuditEntry{Meta: domain.Meta{ID: tid(91)}, Entity: "note", EntityID: tid(92), Field: "body", NewValue: "orphan-note-body"},
		domain.AuditEntry{Meta: domain.Meta{ID: tid(93)}, Entity: "matter", EntityID: quist.ID, Field: "name", NewValue: "ledger-only-quist-name"},
	)

	dump := func(rows []HistoryRow) string {
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for name, who := range map[string]domain.Principal{"first admin": first, "second admin": second, "attorney": attorney, "staff": staff} {
		out := dump(svc.AuditLog(ctx, who, ledger))
		for _, want := range []string{"Quist estate II", "Zebulon", "Quist memo", "ledger-only-quist-name", "Open Rivera estate", "practice.matter_page_size"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s is missing %q: %s", name, want, out)
			}
		}
		if strings.Contains(out, "orphan-note-body") {
			t.Fatalf("an unscoped note row reached %s: %s", name, out)
		}
	}
	clientOut := dump(svc.AuditLog(ctx, client, ledger))
	for _, leak := range []string{string(quist.ID), string(heir.ID), "Quist", "Zebulon", "orphan-note-body", "Open Rivera estate"} {
		if strings.Contains(clientOut, leak) {
			t.Fatalf("a client who is no party received %q: %s", leak, clientOut)
		}
	}

	in := dump(svc.AuditLog(ctx, first, ledger))
	if !strings.Contains(in, secret) || historyRedacted(svc.AuditLog(ctx, first, ledger), "reason") {
		t.Fatal("admin without attorney lost firm-only conflict reason", in)
	}

	staffRows := svc.AuditLog(ctx, staff, ledger)
	if s := dump(staffRows); !strings.Contains(s, secret) {
		t.Fatalf("staff didn't receive the conflict reason: %s", s)
	}
}

// wholeLog fails the test when something copies the whole audit list.
type wholeLog struct {
	Store
	t *testing.T
}

func (w wholeLog) Audits() []storedAudit {
	w.t.Error("a page of the audit log copied the whole list")
	return w.Store.Audits()
}

// A page of the audit log looks up its own rows and leaves the rest of the list alone.
func TestAuditLogReadsOnlyThePage(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ines First")
	area := makeArea(t, svc, admin, "Probate")
	m := makeMatter(t, svc, admin, area, "Quist estate", "")
	if _, err := svc.CreateNote(ctx, admin, NoteInput{MatterID: m.ID, Title: "Quist memo title", Body: "Quist memo body"}); err != nil {
		t.Fatal(err)
	}
	var page []domain.AuditEntry
	for _, row := range db.Audits() {
		if row.Entry.Entity == "note" {
			page = append(page, row.Entry)
		}
	}
	svc.db = wholeLog{svc.db, t}
	// A note row shows only when practice's own copy of it names the matter.
	if got := svc.AuditLog(ctx, admin, page); len(page) == 0 || len(got) != len(page) {
		t.Fatalf("%d of %d note rows", len(got), len(page))
	}
}
