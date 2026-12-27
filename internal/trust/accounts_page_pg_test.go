package trust

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// An admin adds and edits trust accounts on the Bank statements screen. Everyone else sees
// no form, and their post is refused.
func TestPGTrustAccountForms(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	admin, staff := e.as(t, srv, "admin"), e.as(t, srv, "staff")
	post := func(c caller, path string, v url.Values) string {
		t.Helper()
		code, body, h := c.do("POST", path, v)
		if code != http.StatusSeeOther {
			t.Fatalf("post %s: %d %s", path, code, body)
		}
		u, err := url.Parse(h.Get("Location"))
		if err != nil || u.Path != "/trust/bank" {
			t.Fatalf("post %s went to %s", path, h.Get("Location"))
		}
		return u.Query().Get("error")
	}
	screen := func(c caller) string {
		t.Helper()
		code, body, _ := c.do("GET", "/trust/bank", nil)
		if code != http.StatusOK {
			t.Fatalf("bank screen %d %s", code, body)
		}
		return string(body)
	}

	edit := "/trust/accounts/" + string(e.account)
	page := screen(admin)
	if len(pageForms(t, []byte(page))["/trust/accounts"]) != 1 || len(pageForms(t, []byte(page))[edit]) != 1 ||
		!strings.Contains(page, `maxlength="4"`) || !strings.Contains(page, "Togavsu never stores the full number.") {
		t.Fatalf("admin forms:\n%s", page)
	}
	if page = screen(staff); strings.Contains(page, "/trust/accounts") {
		t.Fatalf("staff see an account form:\n%s", page)
	}

	add := url.Values{"bank": {"Second Synthetic Bank"}, "name": {"Escrow"}, "last_four": {"7788"}, "iolta": {"1"}, "idempotency_key": {"synthetic-add"}}
	n := e.count("trust_accounts")
	if post(staff, "/trust/accounts", add) == "" || post(staff, edit, add) == "" || e.count("trust_accounts") != n {
		t.Fatal("staff changed trust accounts")
	}
	five := url.Values{"bank": {"B"}, "name": {"N"}, "last_four": {"12345"}}
	if post(admin, "/trust/accounts", five) == "" || post(admin, edit, five) == "" || e.count("trust_accounts") != n {
		t.Fatal("five digits must be refused")
	}
	// Pressing Add twice makes one account.
	for range 2 {
		if msg := post(admin, "/trust/accounts", add); msg != "" {
			t.Fatal(msg)
		}
	}
	if got := e.count("trust_accounts"); got != n+1 {
		t.Fatalf("%d accounts after one add", got)
	}
	_, ledger, _ := staff.do("GET", "/trust/ledger", nil)
	if !strings.Contains(string(ledger), "Escrow ****7788</option>") {
		t.Fatalf("the deposit form lacks the new account:\n%s", ledger)
	}

	if msg := post(admin, edit, url.Values{"bank": {"Renamed Bank"}, "name": {"Client trust"}, "last_four": {"4343"}, "active": {"1"}}); msg != "" {
		t.Fatal(msg)
	}
	a, err := e.svc.Account(e.ctx, e.admin, e.account)
	if err != nil || a.Bank != "Renamed Bank" || a.Name != "Client trust" || a.LastFour != "4343" || a.IOLTA || !a.Active {
		t.Fatalf("edited account %+v %v", a, err)
	}
}

// An account can't be turned off while its ledger balance isn't zero, on the screen or the
// API. At zero it can.
func TestPGTrustAccountInactiveNeedsZero(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	admin := e.as(t, srv, "admin")
	api, edit := "/api/v1/trust-accounts/"+string(e.account), "/trust/accounts/"+string(e.account)
	off := url.Values{"bank": {"Synthetic Bank"}, "name": {"IOLTA"}, "last_four": {"4242"}, "iolta": {"1"}}
	refused := func(amount string) {
		t.Helper()
		want := "This account still holds " + amount + "."
		if code, body, _ := admin.do("PATCH", api, map[string]any{"active": false}); code != http.StatusConflict || !strings.Contains(string(body), want) {
			t.Fatalf("API: %d %s", code, body)
		}
		_, _, h := admin.do("POST", edit, off)
		if u, err := url.Parse(h.Get("Location")); err != nil || u.Query().Get("error") != want {
			t.Fatalf("screen: %s", h.Get("Location"))
		}
		if a, err := e.svc.Account(e.ctx, e.admin, e.account); err != nil || !a.Active {
			t.Fatalf("account %+v %v", a, err)
		}
	}
	e.post(e.staff, e.in(TypeDeposit, 640_00))
	refused("640.00")
	e.post(e.attorney, e.in(TypeWithdrawal, 640_00))
	e.restoreBelowZero(e.matter.ID, -60_00)
	refused("-60.00")
	// Its other fields still change.
	if code, body, _ := admin.do("PATCH", api, map[string]any{"name": "IOLTA main", "active": true}); code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, body)
	}
	e.post(e.staff, e.in(TypeDeposit, 60_00))
	if code, body, _ := admin.do("PATCH", api, map[string]any{"active": false}); code != http.StatusOK {
		t.Fatalf("an empty account: %d %s", code, body)
	}
	if _, err := e.svc.Post(e.ctx, e.staff, e.in(TypeDeposit, 1), ""); code(err) != domain.CodeValidation {
		t.Fatalf("a post to an inactive account: %v", err)
	}
}

// With no accounts, an admin gets the Add form open and everyone else is told who to ask.
func TestTrustBankEmptyState(t *testing.T) {
	h := templatesForTest(t)
	for _, manage := range []bool{true, false} {
		v := sampleView()
		bankSample(v)
		v.Bank.Rows, v.Bank.CanManage = nil, manage
		var b strings.Builder
		if err := h.Templates.ExecuteTemplate(&b, "panel-bank-accounts", v); err != nil {
			t.Fatal(err)
		}
		body := b.String()
		if !strings.Contains(body, "No trust accounts yet.") || strings.Contains(body, "Ask an admin to add one.") == manage ||
			strings.Contains(body, `<details class="new" id="new-account" open>`) != manage {
			t.Fatalf("manage=%v:\n%s", manage, body)
		}
	}
}
