package files

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func ids(rows []FileView) map[domain.ID]bool {
	out := map[domain.ID]bool{}
	for _, r := range rows {
		out[r.ID] = true
	}
	return out
}

// TestPGEveryFirmUserReachesEveryMatter: matter access is open to the firm. Every staff,
// attorney and admin user lists, reads, searches, downloads and files onto every
// matter, in the service and over the API, and the Markdown copy follows the same
// rule (AC-050).
func TestPGEveryFirmUserReachesEveryMatter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	terms := e.create(e.attorney, NewFile{Name: "settlement-terms.pdf", MatterID: e.second}, "settlement bytes")
	md := "# Settlement\nThe quokka clause.\n"
	if _, err := e.svc.AddRendition(ctx, e.attorney, terms.ID, *terms.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md))); err != nil {
		t.Fatal(err)
	}
	for _, who := range []domain.Principal{e.admin, e.attorney, e.staff, e.staff2} {
		if _, err := e.svc.Get(ctx, who, terms.ID); err != nil {
			t.Fatalf("get: %v", err)
		}
		listed, _, err := e.svc.List(ctx, who, ListQuery{MatterID: e.second})
		if err != nil || !ids(listed)[terms.ID] {
			t.Fatalf("matter list = %v %v", listed, err)
		}
		found, err := e.svc.Search(ctx, who, "quokka", 10)
		if err != nil || !ids(found)[terms.ID] {
			t.Fatalf("search = %v %v", found, err)
		}
		if _, _, err := e.svc.MarkdownCopy(ctx, who, terms.ID); err != nil {
			t.Fatalf("markdown: %v", err)
		}
		d, err := e.svc.OpenVersion(ctx, who, terms.ID, *terms.CurrentVersionID, true)
		if err != nil {
			t.Fatalf("download: %v", err)
		}
		d.Close()
		if _, err := e.svc.Folders(ctx, who, e.second); err != nil {
			t.Fatalf("folders: %v", err)
		}
		if _, err := e.svc.CreateUpload(ctx, who, UploadRequest{FileName: "x.txt", MatterID: e.second, SizeBytes: 1}); err != nil {
			t.Fatalf("upload: %v", err)
		}
	}

	srv := e.server(func(r *http.Request) (domain.Principal, error) { return e.staff2, nil })
	for _, path := range []string{
		"/api/v1/files/" + string(terms.ID),
		"/api/v1/files/" + string(terms.ID) + "/versions/" + string(*terms.CurrentVersionID) + "/download?disposition=inline",
		"/api/v1/files/" + string(terms.ID) + "/renditions",
		"/api/v1/files?matter_id=" + string(e.second),
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
	}
	missing, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	absent, err := http.Get(srv.URL + "/api/v1/files?matter_id=" + string(missing))
	if err != nil {
		t.Fatal(err)
	}
	absent.Body.Close()
	if absent.StatusCode != http.StatusNotFound {
		t.Fatalf("list files for missing matter: %d", absent.StatusCode)
	}
	resp, err := http.Get(srv.URL + "/api/v1/files?q=quokka")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Data []FileView `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !ids(page.Data)[terms.ID] {
		t.Fatalf("search over HTTP = %d %v", resp.StatusCode, page.Data)
	}
}

func TestPGRolesAttorneyOnlyAccountantAndClient(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ao := e.create(e.attorney, NewFile{Name: "memo.docx", MatterID: e.open, AttorneyOnly: true}, "privileged")
	receipt := e.create(e.staff, NewFile{Name: "receipt.pdf", MatterID: e.open, FinancialClass: "receipt"}, "receipt")
	plain := e.create(e.staff, NewFile{Name: "notes.txt", MatterID: e.open}, "notes")
	shared := e.create(e.staff, NewFile{Name: "engagement.pdf", MatterID: e.open, SharedWithClient: true}, "shared")
	otherMatterShared := e.create(e.attorney, NewFile{Name: "w.pdf", MatterID: e.second, SharedWithClient: true}, "w")
	ownContact := e.create(e.staff, NewFile{Name: "id-card.jpg", ContactID: e.clientContact, SharedWithClient: true}, "id")
	otherContact := e.create(e.staff, NewFile{Name: "other.jpg", ContactID: e.otherContact, SharedWithClient: true}, "other")

	// Attorney-only means firm only: attorney and staff both read and file it; an
	// accountant and a client never see it.
	if _, err := e.svc.Get(ctx, e.staff, ao.ID); err != nil {
		t.Fatalf("staff attorney-only = %v", err)
	}
	if _, err := e.svc.Get(ctx, e.attorney, ao.ID); err != nil {
		t.Fatalf("attorney attorney-only = %v", err)
	}
	if _, err := e.svc.Get(ctx, e.accountant, ao.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("accountant attorney-only = %v", err)
	}
	if _, err := e.svc.Get(ctx, e.client, ao.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("client attorney-only = %v", err)
	}
	if _, err := e.svc.Create(ctx, e.staff, NewFile{Name: "x.txt", MatterID: e.open, AttorneyOnly: true}, strings.NewReader("x"), 1); err != nil {
		t.Fatalf("staff could not create an attorney-only file: %v", err)
	}
	if _, err := e.svc.Create(ctx, e.accountant, NewFile{Name: "y.txt", MatterID: e.open, AttorneyOnly: true}, strings.NewReader("y"), 1); err == nil {
		t.Fatal("accountant created an attorney-only file")
	}

	acct, _, err := e.svc.List(ctx, e.accountant, ListQuery{MatterID: e.open})
	if err != nil || len(acct) != 1 || acct[0].ID != receipt.ID {
		t.Fatalf("accountant list = %v %v", acct, err)
	}
	otherReceipt := e.create(e.staff, NewFile{Name: "other-receipt.pdf", MatterID: e.second, FinancialClass: "receipt"}, "receipt")
	mixed := e.client
	mixed.Roles = []domain.Role{domain.RoleClient, domain.RoleAccountant}
	listed, _, err := e.svc.List(ctx, mixed, ListQuery{MatterID: e.second})
	if err != nil || len(listed) != 1 || listed[0].ID != otherReceipt.ID {
		t.Fatalf("mixed-role accountant list = %v %v", listed, err)
	}
	if _, _, err := e.svc.List(ctx, e.client, ListQuery{MatterID: e.second}); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("client list on unrelated matter = %v", err)
	}
	if _, err := e.svc.Get(ctx, e.accountant, plain.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("accountant general file = %v", err)
	}
	if _, err := e.svc.Rename(ctx, e.accountant, receipt.ID, "r.pdf"); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("accountant rename = %v", err)
	}

	cl, _, err := e.svc.List(ctx, e.client, ListQuery{})
	got := ids(cl)
	if err != nil || !got[shared.ID] || !got[ownContact.ID] || got[plain.ID] || got[otherContact.ID] || got[otherMatterShared.ID] || got[ao.ID] {
		t.Fatalf("client list = %v %v", cl, err)
	}
	if _, err := e.svc.Trash(ctx, e.client, shared.ID); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client trash = %v", err)
	}

	// A client download is logged and marked client-visible for the highlight.
	d, err := e.svc.OpenVersion(ctx, e.client, shared.ID, *shared.CurrentVersionID, false)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, d.Body)
	d.Close()
	var actorKind, summary string
	var visible int
	err = e.pool.QueryRowContext(ctx, `SELECT actor_kind, summary, client_visible FROM events WHERE record_id = $1 AND action = 'file.downloaded'`, shared.ID).Scan(&actorKind, &summary, &visible)
	if err != nil || actorKind != "client" || visible != 1 || !strings.HasPrefix(summary, "Client downloaded") {
		t.Fatalf("client download event = %q %q %d %v", actorKind, summary, visible, err)
	}
	var audits int
	_ = e.pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'download'`, shared.ID).Scan(&audits)
	if audits != 1 {
		t.Fatalf("download audit rows = %d", audits)
	}
}

// server serves the handler with a fixed principal.
func (e *env) server(who func(*http.Request) (domain.Principal, error)) *httptest.Server {
	e.t.Helper()
	h, err := NewHandler(e.svc, nil, who)
	if err != nil {
		e.t.Fatal(err)
	}
	h.Background = func(f func()) { f() }
	srv := httptest.NewServer(h.Routes())
	e.t.Cleanup(srv.Close)
	return srv
}

// A file with only a contact follows that contact's access: when every matter the
// contact is on sits behind a wall, someone outside the wall can't read the file,
// firm-only or not, while the people on the wall still can.
func TestPGContactOnlyFileFollowsTheContactsMatters(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	contact := id(t)
	at := domain.UnixMicroUTC(e.clock.t)
	if err := e.svc.st.exec(ctx, `INSERT INTO contacts (id, created_at, updated_at, created_by, kind, given_name, middle_name, family_name, prefix, suffix, full_name,
preferred_name, also_known_as, date_of_birth, date_of_death, ssn_ein_ciphertext, entity_type, formation_state, formation_date, archived, source)
VALUES (?,?,?,?,'person','Walled','','Party','','','Walled Party','','','','','','','','',0,'test')`, contact, at, at, string(domain.SystemUserID)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.st.exec(ctx, `INSERT INTO matter_parties (id, created_at, updated_at, created_by, matter_id, contact_id, role, is_primary, role_attributes, service_address, notes)
VALUES (?,?,?,?,?,?,'client',1,'{}','','')`, id(t), at, at, string(domain.SystemUserID), e.walled, contact); err != nil {
		t.Fatal(err)
	}
	for _, firmOnly := range []bool{true, false} {
		f := e.create(e.attorney, NewFile{Name: "contact-only.pdf", ContactID: contact, AttorneyOnly: firmOnly}, "contact bytes")
		if _, err := e.svc.Get(ctx, e.outsider, f.ID); !isCode(err, domain.CodeNotFound) {
			t.Fatalf("outsider read a contact-only file (firm only %v): %v", firmOnly, err)
		}
		// A staff member who also holds a client role gets no way around the wall.
		both := e.outsider
		both.Roles = append([]domain.Role{domain.RoleClient}, e.outsider.Roles...)
		if _, err := e.svc.Get(ctx, both, f.ID); !isCode(err, domain.CodeNotFound) {
			t.Fatalf("staff with a client role read a contact-only file (firm only %v): %v", firmOnly, err)
		}
		for _, who := range []domain.Principal{e.attorney, e.staff, e.admin} {
			if _, err := e.svc.Get(ctx, who, f.ID); err != nil {
				t.Fatalf("inside the wall (firm only %v): %v", firmOnly, err)
			}
		}
		// Doc Tender reads as the system, with no role and no place on the wall.
		system := domain.Principal{Source: domain.SourceSystem, UserID: domain.SystemUserID}
		if _, err := e.svc.Get(ctx, system, f.ID); err != nil {
			t.Fatalf("the system lost a contact-only file (firm only %v): %v", firmOnly, err)
		}
	}
}

// An accountant reads a receipt filed only under a contact on an open matter: the
// contact check looks only at walls, and the file's own class decides the role rule.
func TestPGAccountantReadsAContactOnlyReceipt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	contact := id(t)
	at := domain.UnixMicroUTC(e.clock.t)
	if err := e.svc.st.exec(ctx, `INSERT INTO contacts (id, created_at, updated_at, created_by, kind, given_name, middle_name, family_name, prefix, suffix, full_name,
preferred_name, also_known_as, date_of_birth, date_of_death, ssn_ein_ciphertext, entity_type, formation_state, formation_date, archived, source)
VALUES (?,?,?,?,'person','Open','','Payer','','','Open Payer','','','','','','','','',0,'test')`, contact, at, at, string(domain.SystemUserID)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.st.exec(ctx, `INSERT INTO matter_parties (id, created_at, updated_at, created_by, matter_id, contact_id, role, is_primary, role_attributes, service_address, notes)
VALUES (?,?,?,?,?,?,'client',1,'{}','','')`, id(t), at, at, string(domain.SystemUserID), e.open, contact); err != nil {
		t.Fatal(err)
	}
	receipt := e.create(e.staff, NewFile{Name: "contact-receipt.pdf", ContactID: contact, FinancialClass: "receipt"}, "receipt")
	if _, err := e.svc.Get(ctx, e.accountant, receipt.ID); err != nil {
		t.Fatalf("accountant contact-only receipt: %v", err)
	}
	general := e.create(e.staff, NewFile{Name: "contact-note.pdf", ContactID: contact}, "note")
	if _, err := e.svc.Get(ctx, e.accountant, general.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("accountant read a general contact-only file: %v", err)
	}
}

// A file moved off a walled matter keeps its time there out of history for people
// outside that wall: the names it had there and the walled matter's id don't show.
func TestPGFileHistoryHidesItsTimeBehindAWall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "walled-draft.pdf", MatterID: e.walled}, "bytes")
	if _, err := e.svc.Rename(ctx, e.attorney, f.ID, "settlement-terms.pdf"); err != nil {
		t.Fatal(err)
	}
	open := e.open
	if _, err := e.svc.UpdateMetadata(ctx, e.admin, f.ID, Metadata{MatterID: &open}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Rename(ctx, e.attorney, f.ID, "intake.pdf"); err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.History(ctx, e.outsider, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range rows {
		for _, v := range []string{h.OldValue, h.NewValue} {
			if strings.Contains(v, "walled-draft") || v == "settlement-terms.pdf" || v == string(e.walled) {
				t.Fatalf("outsider history shows the walled stretch: %+v", h)
			}
		}
	}
	inside, err := e.svc.History(ctx, e.attorney, f.ID)
	if err != nil || len(inside) <= len(rows) {
		t.Fatalf("inside the wall history %d rows vs outsider %d: %v", len(inside), len(rows), err)
	}
}

// A file filed only under a contact whose matters are all walled keeps that stretch
// out of the history people outside the wall read once it moves to an open contact.
func TestPGContactOnlyFileHistoryHidesItsWalledContact(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	at := domain.UnixMicroUTC(e.clock.t)
	addContact := func(name string, matter domain.ID) domain.ID {
		c := id(t)
		if err := e.svc.st.exec(ctx, `INSERT INTO contacts (id, created_at, updated_at, created_by, kind, given_name, middle_name, family_name, prefix, suffix, full_name,
preferred_name, also_known_as, date_of_birth, date_of_death, ssn_ein_ciphertext, entity_type, formation_state, formation_date, archived, source)
VALUES (?,?,?,?,'person',?,'','Party','','',?,'','','','','','','','',0,'test')`, c, at, at, string(domain.SystemUserID), name, name+" Party"); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.st.exec(ctx, `INSERT INTO matter_parties (id, created_at, updated_at, created_by, matter_id, contact_id, role, is_primary, role_attributes, service_address, notes)
VALUES (?,?,?,?,?,?,'client',1,'{}','','')`, id(t), at, at, string(domain.SystemUserID), matter, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	walledContact := addContact("Walled", e.walled)
	openContact := addContact("Open", e.open)
	f := e.create(e.attorney, NewFile{Name: "walled-draft.pdf", ContactID: walledContact, AttorneyOnly: true}, "bytes")
	if _, err := e.svc.Rename(ctx, e.attorney, f.ID, "settlement-terms.pdf"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UpdateMetadata(ctx, e.admin, f.ID, Metadata{ContactID: &openContact}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Rename(ctx, e.attorney, f.ID, "intake.pdf"); err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.History(ctx, e.outsider, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range rows {
		for _, v := range []string{h.OldValue, h.NewValue} {
			if strings.Contains(v, "walled-draft") || v == "settlement-terms.pdf" || v == string(walledContact) {
				t.Fatalf("outsider history shows the walled contact's stretch: %+v", h)
			}
		}
	}
	inside, err := e.svc.History(ctx, e.attorney, f.ID)
	if err != nil || len(inside) <= len(rows) {
		t.Fatalf("inside the wall history %d rows vs outsider %d: %v", len(inside), len(rows), err)
	}
}
