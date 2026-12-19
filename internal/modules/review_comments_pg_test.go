package modules_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// TestPGContactViewFollowsContactAccess: a contact-keyed published view shows a contact's
// rows when the core contact rule lets the viewer see that contact. Every firm user sees
// contacts on every matter.
func TestPGContactViewFollowsContactAccess(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		man := string(f[modules.ManifestFile])
		man = strings.Replace(man, "  views:\n", `  views:
    - name: contact_notes
      record: contact
      key: contact_id
      columns:
        - name: body
`, 1)
		f[modules.ManifestFile] = []byte(man)
		f["migrations/0002_contact_notes.sql"] = []byte(`CREATE TABLE contact_note_rows (
  contact_id TEXT PRIMARY KEY,
  body TEXT NOT NULL
);

CREATE VIEW contact_notes AS
  SELECT n.contact_id, n.body FROM contact_note_rows n;
`)
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	contact := func(name string) domain.Contact {
		c, err := e.app.Practice.CreateContact(e.ctx, e.attorney, practice.ContactInput{Kind: practice.KindPerson, FullName: name})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	loose, onOpen, otherOnly := contact("Loose Contact"), contact("Open Party"), contact("Other Party")
	for m, c := range map[domain.ID]domain.ID{e.open.ID: onOpen.ID, e.other.ID: otherOnly.ID} {
		if _, err := e.app.Practice.AddParty(e.ctx, e.attorney, m, practice.PartyInput{ContactID: c, Role: "client", Primary: true}); err != nil {
			t.Fatal(err)
		}
	}
	dep := e.rt.Last("matter-clock")
	mdb := e.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	for _, c := range []domain.ID{loose.ID, onOpen.ID, otherOnly.ID} {
		if _, err := mdb.ExecContext(e.ctx, `INSERT INTO contact_note_rows (contact_id, body) VALUES ($1, $2)`, string(c), "note on "+string(c)); err != nil {
			t.Fatal(err)
		}
	}
	ids := []domain.ID{loose.ID, onOpen.ID, otherOnly.ID}
	seen := func(p domain.Principal) map[string]bool {
		rows, err := e.svc.ReadView(e.ctx, p, nil, false, "matter-clock", "contact_notes", ids)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, r := range rows {
			out[r["contact_id"].(string)] = true
		}
		return out
	}
	if staff := seen(e.staff); len(staff) != len(ids) {
		t.Fatalf("staff: %v", staff)
	}
	if att := seen(e.attorney); len(att) != len(ids) {
		t.Fatalf("attorney: %v", att)
	}
}

// TestPGSampleTargetWriteNeedsRole: the sample module saves a target for firm staff but
// only an attorney or admin writes its attorney-only note; staff saves keep the note.
func TestPGSampleTargetWriteNeedsRole(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	base := e.rt.BaseURL("matter-clock")
	post := func(who string, form url.Values) int {
		res, err := http.PostForm(base+"/targets?context="+url.QueryEscape(e.contextFor(who, "matter-clock", e.open.ID)), form)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := post("attorney", url.Values{"monthly_target_tenths": {"30"}, "note": {"attorney-only note"}}); code != http.StatusNoContent {
		t.Fatalf("attorney save: %d", code)
	}
	if code := post("staff", url.Values{"monthly_target_tenths": {"40"}, "note": {"staff note"}}); code != http.StatusForbidden {
		t.Fatalf("staff writing the note: %d", code)
	}
	if code := post("staff", url.Values{"monthly_target_tenths": {"50"}}); code != http.StatusNoContent {
		t.Fatalf("staff target save: %d", code)
	}
	dep := e.rt.Last("matter-clock")
	mdb := e.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	var tenths int
	var note string
	if err := mdb.QueryRowContext(e.ctx, `SELECT monthly_target_tenths, note FROM matter_targets WHERE matter_id = $1`, string(e.open.ID)).Scan(&tenths, &note); err != nil {
		t.Fatal(err)
	}
	if tenths != 50 || note != "attorney-only note" {
		t.Fatalf("after the staff save: %d %q", tenths, note)
	}
}

// TestPGUpdateDropsOmittedPermission: a new version that no longer asks for a scope loses
// its approval, and the module gets a new token, issued from the approvals that remain.
func TestPGUpdateDropsOmittedPermission(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	before := e.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	next := e.build(func(f map[string][]byte) {
		man := string(f[modules.ManifestFile])
		man = strings.Replace(man, `version: "1.0.0"`, `version: "1.0.1"`, 1)
		man = strings.Replace(man, "  - scope: time:read\n    reason: Add up the hours worked on each matter this month.\n", "", 1)
		f[modules.ManifestFile] = []byte(man)
	})
	res, err := e.svc.Update(e.ctx, e.admin, "matter-clock", next)
	if err != nil || res.Module.Version != "1.0.1" {
		t.Fatalf("update: %+v %v", res, err)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range v.Permissions {
		if p.Scope == "time:read" {
			t.Fatalf("time:read survived an update that dropped it: %+v", v.Permissions)
		}
	}
	// The running module gets a token issued from what stays approved.
	if after := e.rt.Last("matter-clock").Secrets["togavsu_api_token"]; after == "" || after == before {
		t.Fatal("the update did not reissue the module token")
	}
}

func TestPGClientModuleViewsFollowParentSharing(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		man := string(f[modules.ManifestFile])
		f[modules.ManifestFile] = []byte(strings.Replace(man, "  views:\n", `  views:
    - name: trust_entry_status
      record: trust_entry
      key: entry_id
      columns:
        - name: body
    - name: note_status
      record: note
      key: note_id
      columns:
        - name: body
    - name: invoice_status
      record: invoice
      key: invoice_id
      columns:
        - name: body
`, 1))
		f["migrations/0002_parent_views.sql"] = []byte(`CREATE TABLE note_status_rows (note_id TEXT PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE invoice_status_rows (invoice_id TEXT PRIMARY KEY, body TEXT NOT NULL);
CREATE VIEW note_status AS SELECT note_id, body FROM note_status_rows;
CREATE VIEW invoice_status AS SELECT invoice_id, body FROM invoice_status_rows;
CREATE TABLE trust_entry_status_rows (entry_id TEXT PRIMARY KEY, body TEXT NOT NULL);
CREATE VIEW trust_entry_status AS SELECT entry_id, body FROM trust_entry_status_rows;
`)
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	contact, err := e.app.Practice.CreateContact(e.ctx, e.attorney, practice.ContactInput{Kind: practice.KindPerson, FullName: "Client Party"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Practice.AddParty(e.ctx, e.attorney, e.open.ID, practice.PartyInput{ContactID: contact.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	user, err := e.app.Identity.CreateUser(e.ctx, identity.Caller{Principal: e.admin}, identity.NewUser{
		Name: "Client Party", Email: "party@example.test", Password: "synthetic-test-password", ContactID: contact.ID, Roles: []domain.Role{domain.RoleClient},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := domain.Principal{UserID: user.ID, Source: domain.SourceUI, Roles: []domain.Role{domain.RoleClient}}
	if _, err := e.app.Practice.GetMatter(e.ctx, client, e.open.ID); err != nil {
		t.Fatalf("client must be able to read the matter: %v", err)
	}
	note, err := e.app.Practice.CreateNote(e.ctx, e.attorney, practice.NoteInput{MatterID: e.open.ID, Title: "Private note", Body: "Firm notes"})
	if err != nil {
		t.Fatal(err)
	}
	worked, desc, increments, rate := time.Now().UTC().Format(time.DateOnly), "Matter preparation", 5, domain.Cents(25000)
	if _, err := e.app.Billing.CreateTime(e.ctx, e.admin, billing.TimeInput{MatterID: &e.open.ID, UserID: &e.attorney.UserID, WorkedOn: &worked, Description: &desc, Increments: &increments, ActivityTypeID: &e.activity, RateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	invoices, err := e.app.Billing.DraftInvoices(e.ctx, e.attorney, billing.DraftRequest{MatterID: e.open.ID})
	if err != nil || len(invoices) != 1 {
		t.Fatalf("draft invoice: %+v %v", invoices, err)
	}
	invoice := invoices[0]
	dep := e.rt.Last("matter-clock")
	mdb := e.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	if _, err := mdb.ExecContext(e.ctx, `INSERT INTO note_status_rows VALUES ($1, 'private')`, note.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mdb.ExecContext(e.ctx, `INSERT INTO invoice_status_rows VALUES ($1, 'ready')`, invoice.ID); err != nil {
		t.Fatal(err)
	}
	check := func(p domain.Principal, record string, id domain.ID, want int) {
		t.Helper()
		view := record + "_status"
		rows, err := e.svc.ReadView(e.ctx, p, nil, false, "matter-clock", view, []domain.ID{id})
		if err != nil || len(rows) != want {
			t.Fatalf("%s view returned %d rows, want %d: %v", record, len(rows), want, err)
		}
		full := "matter-clock." + view
		includes, err := e.svc.Include(e.ctx, p, nil, record, []domain.ID{id}, []string{full})
		if err != nil || len(includes[id][full]) != want {
			t.Fatalf("%s include returned %d rows, want %d: %v", record, len(includes[id][full]), want, err)
		}
	}
	other, err := e.app.Practice.CreateContact(e.ctx, e.attorney, practice.ContactInput{Kind: practice.KindPerson, FullName: "Second Client Party"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Practice.AddParty(e.ctx, e.attorney, e.open.ID, practice.PartyInput{ContactID: other.ID, Role: "client"}); err != nil {
		t.Fatal(err)
	}
	account, err := e.app.Trust.CreateAccount(e.ctx, e.admin, trust.AccountInput{Bank: "Test Bank", Name: "IOLTA", IOLTA: true, LastFour: "4242"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range []domain.ID{contact.ID, other.ID} {
		entry, err := e.app.Trust.Post(e.ctx, e.admin, trust.PostInput{TrustAccountID: account.ID,
			ClientID: owner, MatterID: e.open.ID, EntryType: "deposit", AmountCents: 10000, Method: "check", Description: "Retainer"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mdb.ExecContext(e.ctx, `INSERT INTO trust_entry_status_rows VALUES ($1, 'posted')`, entry.Entry.ID); err != nil {
			t.Fatal(err)
		}
		check(e.staff, "trust_entry", entry.Entry.ID, 1)
		want := 0
		if owner == contact.ID {
			want = 1
		}
		check(client, "trust_entry", entry.Entry.ID, want)
	}

	check(e.staff, "note", note.ID, 1)
	check(e.staff, "invoice", invoice.ID, 1)
	check(client, "note", note.ID, 0)
	check(client, "invoice", invoice.ID, 0)
	if _, err := e.app.Billing.ApproveInvoice(e.ctx, e.attorney, invoice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Billing.SendInvoice(e.ctx, e.attorney, invoice.ID, "file"); err != nil {
		t.Fatal(err)
	}
	check(client, "invoice", invoice.ID, 1)
	stored, err := e.app.Billing.Invoice(e.ctx, e.attorney, invoice.ID)
	if err != nil || stored.Status != billing.StatusSent {
		t.Fatalf("viewing extensions changed the invoice status: %+v %v", stored, err)
	}
}
