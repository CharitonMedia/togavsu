package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestCORE02BooksReads covers the books reader (CORE-02): module-only books:read,
// service money reads on every matter, books profile/matter/contact, writes refused, and
// ordinary API tokens refused books:read.
func TestCORE02BooksReads(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte("permissions:\n"),
			[]byte("permissions:\n  - scope: books:read\n    reason: Read the books.\n"+
				"  - scope: invoices:read\n    reason: List invoices.\n"+
				"  - scope: payments:read\n    reason: List payments.\n"+
				"  - scope: expenses:read\n    reason: List expenses.\n"+
				"  - scope: trust:read\n    reason: Read trust.\n"+
				"  - scope: events:write\n    reason: Append.\n"), 1)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")

	open, openClient := x.matter("Open Books Estate", "open.books@client.example", nil)
	second, secondClient := x.matter("Second Books Estate", "second.books@client.example", nil)

	x.timeEntry(open, 2, 200_00)
	x.timeEntry(second, 4, 200_00)
	openInv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": open}))[0]["id"].(string)
	secondInv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": second}))[0]["id"].(string)

	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]

	prof := bot.must(http.StatusOK, "GET", "/api/v1/books/profile", nil)
	if str(t, prof.json, "currency") != "USD" || str(t, prof.json, "firm_name") == "" || str(t, prof.json, "time_zone") == "" {
		t.Fatalf("profile: %s", prof.body)
	}

	bm := bot.must(http.StatusOK, "GET", "/api/v1/books/matters/"+open, nil)
	if str(t, bm.json, "id") != open || str(t, bm.json, "client_contact_id") != openClient {
		t.Fatalf("books matter: %s", bm.body)
	}
	if r := bot.must(http.StatusOK, "GET", "/api/v1/books/matters/"+second, nil); str(t, r.json, "client_contact_id") != secondClient {
		t.Fatalf("second books matter: %s", r.body)
	}

	bc := bot.must(http.StatusOK, "GET", "/api/v1/books/contacts/"+openClient, nil)
	if str(t, bc.json, "id") != openClient || str(t, bc.json, "email") != "open.books@client.example" {
		t.Fatalf("books contact: %s", bc.body)
	}
	if strings.Contains(bc.body, "date_of_birth") || strings.Contains(bc.body, "identifier") {
		t.Fatalf("books contact leaked fields: %s", bc.body)
	}
	bot.must(http.StatusOK, "GET", "/api/v1/books/contacts/"+secondClient, nil)

	listed := bot.must(http.StatusOK, "GET", "/api/v1/invoices", nil)
	if !strings.Contains(listed.body, secondInv) || !strings.Contains(listed.body, openInv) {
		t.Fatalf("invoice list: %s", listed.body)
	}
	bot.must(http.StatusOK, "GET", "/api/v1/invoices/"+openInv, nil)
	bot.must(http.StatusOK, "GET", "/api/v1/invoices/"+secondInv, nil)

	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+openInv+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+secondInv+"/approve", nil)
	openSent := x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+openInv+"/send", map[string]any{"deliver": "file"})
	secondSent := x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+secondInv+"/send", map[string]any{"deliver": "file"})
	openPay := x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": openClient, "matter_id": open, "amount_cents": int64(openSent.json["total_cents"].(float64)),
		"destination": "operating", "method": "check", "invoice_id": openInv,
	})
	secondPay := x.atty.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": secondClient, "matter_id": second, "amount_cents": int64(secondSent.json["total_cents"].(float64)),
		"destination": "operating", "method": "check", "invoice_id": secondInv,
	})
	pays := bot.must(http.StatusOK, "GET", "/api/v1/payments", nil)
	if !strings.Contains(pays.body, str(t, secondPay.json, "id")) || !strings.Contains(pays.body, str(t, openPay.json, "id")) {
		t.Fatalf("payment list: %s", pays.body)
	}
	bot.must(http.StatusOK, "GET", "/api/v1/payments/"+str(t, secondPay.json, "id"), nil)

	expType := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Books copy fee"}).json, "id")
	openExp := x.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": open, "amount_cents": 12_00, "description": "Open copy fee", "incurred_on": "2026-06-01", "expense_type_id": expType,
	})
	secondExp := x.atty.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": second, "amount_cents": 14_00, "description": "Second copy fee", "incurred_on": "2026-06-01", "expense_type_id": expType,
	})
	exps := bot.must(http.StatusOK, "GET", "/api/v1/expenses", nil)
	if !strings.Contains(exps.body, str(t, secondExp.json, "id")) || !strings.Contains(exps.body, str(t, openExp.json, "id")) {
		t.Fatalf("expense list: %s", exps.body)
	}
	bot.must(http.StatusOK, "GET", "/api/v1/expenses/"+str(t, secondExp.json, "id"), nil)

	x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": openClient, "matter_id": open, "amount_cents": 50_00,
		"destination": "trust", "trust_account_id": x.account, "method": "ach",
	})
	x.atty.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": secondClient, "matter_id": second, "amount_cents": 50_00,
		"destination": "trust", "trust_account_id": x.account, "method": "ach",
	})
	ledger := bot.must(http.StatusOK, "GET", "/api/v1/trust-ledger", nil)
	if !strings.Contains(ledger.body, second) || !strings.Contains(ledger.body, open) {
		t.Fatalf("trust ledger: %s", ledger.body)
	}
	bals := bot.must(http.StatusOK, "GET", "/api/v1/trust/balances", nil)
	if !strings.Contains(bals.body, second) || !strings.Contains(bals.body, open) {
		t.Fatalf("trust balances: %s", bals.body)
	}

	if r := bot.do("POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": open}); r.code != http.StatusForbidden {
		t.Fatalf("books reader write: %d %s", r.code, r.body)
	}

	if r := x.admin.do("POST", "/api/v1/api-tokens", map[string]any{
		"name": "human-books", "user_id": x.adminID, "scopes": []string{"books:read"},
	}); r.code == http.StatusCreated || (!strings.Contains(r.body, "scope_denied") && r.json["code"] != "scope_denied") {
		t.Fatalf("human token books:read: %d %s", r.code, r.body)
	}

	pkg2 := x.build(func(f map[string][]byte) {
		m := string(f[modules.ManifestFile])
		m = strings.Replace(m, "id: matter-clock", "id: no-books", 1)
		m = strings.Replace(m, "name: Matter Clock", "name: No Books", 1)
		m = strings.Replace(m, "permissions:\n",
			"permissions:\n  - scope: invoices:read\n    reason: List invoices.\n", 1)
		f[modules.ManifestFile] = []byte(m)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg2); problem != "" {
		t.Fatalf("install no-books: %s", problem)
	}
	x.approveOnTab("no-books")
	nobooks := newClient(t, x.srv.URL)
	nobooks.bearer = x.rt.Last("no-books").Secrets["togavsu_api_token"]
	if r := nobooks.do("GET", "/api/v1/invoices", nil); r.code != http.StatusForbidden || (r.json["code"] != "scope_denied" && r.json["code"] != "forbidden") {
		t.Fatalf("money read without books:read: %d %s", r.code, r.body)
	}
	if r := nobooks.do("GET", "/api/v1/books/profile", nil); r.code != http.StatusForbidden {
		t.Fatalf("books profile without books:read: %d %s", r.code, r.body)
	}

	// One invoice reads as its notice: what a reminder needs and no more.
	whole := x.admin.must(http.StatusOK, "GET", "/api/v1/invoices/"+openInv, nil)
	notice := nobooks.must(http.StatusOK, "GET", "/api/v1/invoices/"+openInv, nil)
	noticeFields := []string{"id", "matter_id", "number", "status", "due_on", "balance_due_cents"}
	if len(notice.json) != len(noticeFields) {
		t.Fatalf("invoice notice has other fields: %s", notice.body)
	}
	for _, k := range noticeFields {
		if v, ok := notice.json[k]; !ok || v != whole.json[k] {
			t.Fatalf("invoice notice %s = %v, the invoice has %v", k, v, whole.json[k])
		}
	}
	if full := bot.must(http.StatusOK, "GET", "/api/v1/invoices/"+openInv, nil); len(full.json) <= len(noticeFields) {
		t.Fatalf("books reader got the notice instead of the invoice: %s", full.body)
	}
	for _, path := range []string{"/api/v1/invoices/" + openInv + "/history", "/api/v1/payments", "/api/v1/expenses", "/api/v1/trust-ledger"} {
		if r := nobooks.do("GET", path, nil); r.code != http.StatusForbidden {
			t.Fatalf("%s without books:read: %d %s", path, r.code, r.body)
		}
	}
	if r := nobooks.do("GET", "/api/v1/invoices/00000000-0000-4000-8000-000000000000", nil); r.code != http.StatusNotFound {
		t.Fatalf("missing invoice: %d %s", r.code, r.body)
	}

	// Staff session, client session and viewer-context calls must not read books PII.
	for _, c := range []*client{x.staff, x.admin} {
		if r := c.do("GET", "/api/v1/books/matters/"+open, nil); r.code != http.StatusForbidden {
			t.Fatalf("session books matter: %d %s", r.code, r.body)
		}
		if r := c.do("GET", "/api/v1/books/contacts/"+openClient, nil); r.code != http.StatusForbidden {
			t.Fatalf("session books contact: %d %s", r.code, r.body)
		}
		if r := c.do("GET", "/api/v1/books/profile", nil); r.code != http.StatusForbidden {
			t.Fatalf("session books profile: %d %s", r.code, r.body)
		}
	}
	cli, _ := enrollUser(t, x.app, x.srv.URL, x.admin, "Books Client", "books.client@example.com", domain.RoleClient)
	if r := cli.do("GET", "/api/v1/books/contacts/"+openClient, nil); r.code != http.StatusForbidden {
		t.Fatalf("client books contact: %d %s", r.code, r.body)
	}
	ct := x.staff.must(http.StatusCreated, "POST", "/api/v1/modules/matter-clock/context-tokens", map[string]any{})
	tok := str(t, ct.json, "token")
	if r := bot.do("GET", "/api/v1/books/contacts/"+openClient, nil, modules.ContextHeader, tok); r.code != http.StatusForbidden {
		t.Fatalf("viewer-context books contact: %d %s", r.code, r.body)
	}
	if r := bot.do("GET", "/api/v1/books/matters/"+open, nil, modules.ContextHeader, tok); r.code != http.StatusForbidden {
		t.Fatalf("viewer-context books matter: %d %s", r.code, r.body)
	}
}

// TestCORE02BooksContactUpdatedPump: a books:read module subscribed to contact.updated
// must not stall the pump when the contact is not a client. Editing a
// non-client contact and a payment-only contact both leave the cursor advancing
// (Codex finding: empty ModuleID made payment/trust lookups unauthenticated).
func TestCORE02BooksContactUpdatedPump(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		m := string(f[modules.ManifestFile])
		m = strings.Replace(m, "id: matter-clock", "id: books-sync", 1)
		m = strings.Replace(m, "name: Matter Clock", "name: Books Sync", 1)
		m = strings.Replace(m, "permissions:\n",
			"permissions:\n  - scope: books:read\n    reason: Filter books contact events.\n"+
				"  - scope: payments:read\n    reason: See payer contacts.\n"+
				"  - scope: contacts:read\n    reason: Receive contact updates.\n", 1)
		m = strings.Replace(m, "events:\n  - time_entry.*\n  - matter.created\n",
			"events:\n  - contact.updated\n  - matter.created\n", 1)
		f[modules.ManifestFile] = []byte(m)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("books-sync")

	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatalf("drain setup events: %v", err)
	}

	matter, clientID := x.matter("Books Event Estate", "books.event.client@example.com", nil)
	orphan := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Orphan", "family_name": "Witness",
	}).json, "id")
	payer := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Payer", "family_name": "Only",
	}).json, "id")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": matter, "contact_id": payer, "role": "opposing party",
	})
	x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": payer, "matter_id": matter, "amount_cents": 25_00,
		"destination": "operating", "method": "check",
	})

	x.admin.must(http.StatusOK, "PATCH", "/api/v1/contacts/"+orphan, map[string]any{"preferred_name": "Orphaned"})
	orphanEv := x.count(`SELECT COUNT(*) FROM core.events WHERE action = 'contact.updated' AND record_id = $1`, orphan)
	if orphanEv == 0 {
		t.Fatal("expected contact.updated for the non-client orphan")
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatalf("pump after non-client contact.updated: %v", err)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'books-sync' AND action = 'contact.updated' AND payload::text LIKE $1`, "%"+orphan+"%"); n != 0 {
		t.Fatalf("books module should drop orphan contact.updated, got %d deliveries", n)
	}

	x.admin.must(http.StatusOK, "PATCH", "/api/v1/contacts/"+payer, map[string]any{"preferred_name": "Paid"})
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatalf("pump after payment-only contact.updated: %v", err)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'books-sync' AND action = 'contact.updated' AND payload::text LIKE $1`, "%"+payer+"%"); n != 1 {
		t.Fatalf("payment-only contact.updated deliveries=%d want 1", n)
	}

	// Cursor kept advancing: a later matter.created still queues after the contact rows.
	later, _ := x.matter("Books Event Later", "books.event.later@example.com", nil)
	if n, err := x.app.Modules.Pump(ctx); err != nil || n == 0 {
		t.Fatalf("pump after later matter: queued=%d err=%v (proves cursor advanced past contact.updated)", n, err)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'books-sync' AND action = 'matter.created' AND payload::text LIKE $1`, "%"+later+"%"); n != 1 {
		t.Fatalf("later matter.created deliveries=%d want 1", n)
	}
	_ = clientID
}
