package core

import (
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestA07ClientStaffScreenPolicy is the A07 regression: a client-only user sees the
// portal and the items shared with them, and no staff screen, staff control or mail
// queue. Staff, attorneys, accountants and admins keep the staff screens.
func TestA07ClientStaffScreenPolicy(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]),
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n",
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n"+
				"  - id: unfiled\n    title: Unfiled email\n    placement: home\n    path: /tab\n", 1))
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")

	matter, contact := x.matter("A07 Estate of Hale", "hale.client@example.test", nil)
	other, otherContact := x.matter("A07 Other Estate", "other.hale@example.test", nil)
	x.timeEntry(matter, 10, 300_00)
	x.timeEntry(other, 4, 200_00)
	inv := sendInvoice(t, x.fin, matter)
	otherInv := sendInvoice(t, x.fin, other)
	shared := x.upload(x.staff, matter, "hale-shared.txt", "text/plain", []byte("Synthetic shared letter"), map[string]any{"shared_with_client": true})
	sharedID := str(t, shared, "id")
	secret := x.upload(x.staff, matter, "hale-firm-only.txt", "text/plain", []byte("Synthetic firm-only note"), nil)
	secretID := str(t, secret, "id")

	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Hale Client", "hale.client@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)
	otherKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Other Hale", "other.hale@example.test", domain.ID(otherContact), domain.RoleClient)
	otherCli := wrapClient(otherKit)

	staffScreens := []string{
		"/practice/matters",
		"/practice/matters/" + matter,
		"/practice/contacts",
		"/practice/contacts/new",
		"/practice/notes",
		"/practice/search?q=Hale",
		"/billing",
		"/billing/invoices",
		"/billing/time",
		"/billing/payments",
		"/calendar",
		"/trust/ledger",
		"/files/admin/storage",
		"/modules/matter-clock/tabs/hours",
		"/modules/matter-clock/tabs/unfiled",
		"/admin",
		"/search",
	}
	for _, path := range staffScreens {
		r := cli.do("GET", path, nil)
		if r.code != http.StatusNotFound {
			t.Errorf("client GET %s: %d, want 404; body %.240s", path, r.code, r.body)
		}
		for _, leak := range []string{"A07 Estate of Hale", "A07 Other Estate", "Unfiled email", "New person", `class="sidebar"`, "hale-firm-only"} {
			if strings.Contains(r.body, leak) {
				t.Errorf("client GET %s leaked %q", path, leak)
			}
		}
	}

	home := cli.do("GET", "/home", nil)
	if home.code != http.StatusSeeOther || !strings.Contains(home.loc, "/portal") {
		t.Fatalf("client /home: %d loc=%q", home.code, home.loc)
	}

	portal := cli.do("GET", "/portal", nil)
	if portal.code != http.StatusOK && portal.code != http.StatusSeeOther {
		t.Fatalf("client portal: %d %s", portal.code, portal.body)
	}
	if strings.Contains(portal.body, `class="sidebar"`) || strings.Contains(portal.body, "Unfiled email") {
		t.Fatalf("portal showed staff chrome or mail: %s", portal.body)
	}

	page := cli.must(http.StatusOK, "GET", "/billing/invoices/"+inv, nil)
	if !strings.Contains(page.body, "Invoice") {
		t.Fatalf("client invoice page: %s", page.body)
	}
	for _, staffOnly := range []string{"Edit history", "Void this invoice", "Internal notes"} {
		if strings.Contains(page.body, staffOnly) {
			t.Errorf("client invoice page leaked %q", staffOnly)
		}
	}
	if r := cli.do("GET", "/billing/invoices/"+otherInv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client opened another client's invoice: %d %s", r.code, r.body)
	}
	if r := otherCli.do("GET", "/billing/invoices/"+inv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("other client opened Hale invoice: %d %s", r.code, r.body)
	}
	cli.must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil)
	if r := cli.do("GET", "/api/v1/invoices/"+otherInv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client API read another invoice: %d %s", r.code, r.body)
	}

	files := cli.must(http.StatusOK, "GET", "/practice/matters/"+matter+"/files", nil)
	if !strings.Contains(files.body, "hale-shared.txt") {
		t.Fatalf("client files tab missing shared file: %s", files.body)
	}
	if strings.Contains(files.body, "hale-firm-only.txt") {
		t.Fatal("client files tab showed a firm-only file")
	}
	sharedPage := cli.must(http.StatusOK, "GET", "/files/"+sharedID, nil)
	if !strings.Contains(sharedPage.body, "hale-shared.txt") {
		t.Fatalf("client shared file page: %s", sharedPage.body)
	}
	if r := cli.do("GET", "/files/"+secretID, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client opened firm-only file: %d %s", r.code, r.body)
	}
	cli.must(http.StatusForbidden, "GET", "/files/"+sharedID+"/edit", nil)
	cli.must(http.StatusForbidden, "GET", "/pasu/notices", nil)

	list := cli.must(http.StatusOK, "GET", "/api/v1/matters", nil)
	if !strings.Contains(list.body, matter) || strings.Contains(list.body, other) {
		t.Fatalf("client matter API scope: %s", list.body)
	}

	for _, who := range []*client{x.admin, x.atty, x.staff} {
		who.must(http.StatusOK, "GET", "/practice/matters", nil)
		who.must(http.StatusOK, "GET", "/practice/contacts/new", nil)
		who.must(http.StatusOK, "GET", "/billing/invoices", nil)
		who.must(http.StatusOK, "GET", "/modules/matter-clock/tabs/unfiled", nil)
		who.must(http.StatusOK, "GET", "/practice/matters/"+matter, nil)
	}
	x.acct.must(http.StatusOK, "GET", "/billing/invoices", nil)
	x.admin.must(http.StatusOK, "GET", "/files/admin/storage", nil)
	x.admin.must(http.StatusOK, "GET", "/admin", nil)

	staffInv := x.staff.must(http.StatusOK, "GET", "/billing/invoices/"+inv, nil)
	if !strings.Contains(staffInv.body, "Edit history") {
		t.Fatalf("staff invoice page lost history: %s", staffInv.body)
	}
	unfiled := x.staff.must(http.StatusOK, "GET", "/modules/matter-clock/tabs/unfiled", nil)
	if !strings.Contains(unfiled.body, "/m/matter-clock/") {
		t.Fatalf("staff unfiled tab: %s", unfiled.body)
	}
}

func sendInvoice(t *testing.T, f *fin, matter string) string {
	t.Helper()
	drafts := items(t, f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))
	id := drafts[0]["id"].(string)
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	return id
}
