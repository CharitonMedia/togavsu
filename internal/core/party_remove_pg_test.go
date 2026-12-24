package core

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// matterParty links a new person to matter in role and returns the party and contact ids.
func matterParty(t *testing.T, f *fin, matter, family, role string, extra map[string]any) (party, contact string) {
	t.Helper()
	contact = str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Pat", "family_name": family}).json, "id")
	body := map[string]any{"matter_id": matter, "contact_id": contact, "role": role}
	for k, v := range extra {
		body[k] = v
	}
	return str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/matter-parties", body).json, "id"), contact
}

func partyIDs(t *testing.T, f *fin, matter string) string {
	t.Helper()
	var ids []string
	for _, row := range items(t, f.staff.must(http.StatusOK, "GET", "/api/v1/matter-parties?matter_id="+matter, nil)) {
		ids = append(ids, row["id"].(string))
	}
	return strings.Join(ids, " ")
}

// refusedParty checks that removing party is a conflict whose message has every word, and
// that the party and the event count stay.
func refusedParty(t *testing.T, f *fin, matter, party string, words ...string) {
	t.Helper()
	r := f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil)
	if r.code != http.StatusConflict {
		t.Fatalf("remove: %d %s", r.code, r.body)
	}
	for _, word := range words {
		if !strings.Contains(r.body, word) {
			t.Fatalf("the refusal lacks %q: %s", word, r.body)
		}
	}
	if !strings.Contains(partyIDs(t, f, matter), party) || f.count(`SELECT COUNT(*) FROM core.events WHERE action = 'matter.party_removed' AND record_id = $1`, party) != 0 {
		t.Fatal("a refused removal changed the matter")
	}
}

// TestRemoveParty takes an opposing party and a client off a matter.
func TestRemoveParty(t *testing.T) {
	f := newFin(t)
	matter, clientID := f.matter("Estate of Removal", "", nil)
	address := string(mustID(t))
	party, contact := matterParty(t, f, matter, "Opposed", "opposing party", map[string]any{"notes": "Synthetic note", "service_address_id": address,
		"role_attributes": map[string]any{"bar_number": "SYN-1"}})

	// Editing the role on the page keeps what the form doesn't show.
	f.staff.must(http.StatusOK, "GET", "/practice/matters/"+matter+"?tab=people", nil)
	post := func(path string, form url.Values) resp {
		form.Set("csrf", csrfFrom(t, f.staff))
		return f.staff.do("POST", "/practice/matters/"+matter+"/parties/"+path, form, "X-CSRF-Token", "")
	}
	if r := post(party, url.Values{"role": {"witness"}, "primary": {"1"}, "tab": {"people"}}); r.code != http.StatusSeeOther || strings.Contains(r.loc, "field_error") {
		t.Fatalf("edit: %d %s", r.code, r.loc)
	}
	got := f.staff.must(http.StatusOK, "GET", "/api/v1/matter-parties/"+party, nil).json
	wantFields(t, "edited party", got, map[string]any{"role": "witness", "primary": true, "notes": "Synthetic note", "service_address_id": address,
		"role_attributes": map[string]any{"bar_number": "SYN-1"}})

	// Someone who can't edit the matter gets the same refusal for both.
	edit, remove := f.acct.do("PATCH", "/api/v1/matter-parties/"+party, map[string]any{"role": "witness"}), f.acct.do("DELETE", "/api/v1/matter-parties/"+party, nil)
	if edit.code != remove.code || edit.json["code"] != remove.json["code"] || remove.code < http.StatusBadRequest {
		t.Fatalf("accountant edit %d %s, remove %d %s", edit.code, edit.body, remove.code, remove.body)
	}

	if r := f.staff.do("DELETE", "/api/v1/matter-parties/"+party+"?reason="+url.QueryEscape("Linked by mistake"), nil); r.code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", r.code, r.body)
	}
	if r := f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil); r.code != http.StatusNotFound {
		t.Fatalf("second remove: %d %s", r.code, r.body)
	}
	f.staff.must(http.StatusOK, "GET", "/api/v1/contacts/"+contact, nil)
	if n := f.count(`SELECT COUNT(*) FROM core.events WHERE action = 'matter.party_removed' AND record_id = $1 AND matter_id = $2`, party, matter); n != 1 {
		t.Fatalf("%d removal events", n)
	}
	history := f.staff.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/history", nil).body
	for _, want := range []string{"Linked by mistake", "witness", contact} {
		if !strings.Contains(history, want) {
			t.Fatalf("the history lacks %q", want)
		}
	}
	f.restart()
	if strings.Contains(partyIDs(t, f, matter), party) {
		t.Fatal("the party came back after a restart")
	}

	// A client with no money on the matter loses the matter and its shared files.
	portal := pmsClient(t, f, clientID, "removal.client@example.test")
	data := []byte("%PDF-1.4 shared")
	up := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{
		"file_name": "shared.pdf", "matter_id": matter, "size_bytes": len(data), "media_type": "application/pdf"}).json, "id")
	if put := f.staff.raw("PUT", "/api/v1/file-uploads/"+up, data, "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data))); put.code != http.StatusOK {
		t.Fatalf("chunk: %d %s", put.code, put.body)
	}
	f.staff.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+up+"/complete", map[string]any{})
	file := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/files", map[string]any{"upload_id": up}).json, "id")
	f.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+file, map[string]any{"shared_with_client": true})
	portal.must(http.StatusOK, "GET", "/api/v1/matters/"+matter, nil)
	portal.must(http.StatusOK, "GET", "/api/v1/files/"+file, nil)
	page := f.staff.must(http.StatusOK, "GET", "/practice/matters/"+matter+"?tab=people", nil).body
	if want := "This takes Client Removal off the matter. The contact stays. If Client Removal is a client, their portal access to this matter ends."; !strings.Contains(page, want) {
		t.Fatalf("the People tab lacks %q", want)
	}
	link := partyIDs(t, f, matter)
	if r := post(link+"/remove", url.Values{"tab": {"people"}}); r.code != http.StatusSeeOther || strings.Contains(r.loc, "field_error") {
		t.Fatalf("remove on the page: %d %s", r.code, r.loc)
	}
	for _, path := range []string{"/api/v1/matters/" + matter, "/api/v1/files/" + file} {
		if r := portal.do("GET", path, nil); r.code != http.StatusNotFound {
			t.Fatalf("removed client still reads %s: %d", path, r.code)
		}
	}
}

// TestRemovePartyProtectsMoney refuses each money reason and leaves the matter as it was.
func TestRemovePartyProtectsMoney(t *testing.T) {
	f, _ := pmsCore(t)
	admin := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}

	matter, clientID := f.matter("Estate of Trusted", "", nil)
	first := partyIDs(t, f, matter)
	f.post(f.atty, matter, clientID, "deposit", 500_00)
	refusedParty(t, f, matter, first, "Client Trusted", "a trust balance of $500.00")
	f.staff.must(http.StatusOK, "GET", "/practice/matters/"+matter+"?tab=people", nil)
	r := f.staff.do("POST", "/practice/matters/"+matter+"/parties/"+first+"/remove", url.Values{"csrf": {csrfFrom(t, f.staff)}, "tab": {"people"}}, "X-CSRF-Token", "")
	if r.code != http.StatusSeeOther || !strings.Contains(f.staff.must(http.StatusOK, "GET", strings.Split(r.loc, "#")[0], nil).body, "a trust balance of $500.00") {
		t.Fatalf("the page doesn't show the refusal: %d %s", r.code, r.loc)
	}
	// Changing the client to another role is refused for the same reason, and changes nothing.
	toWitness := func(party string, words ...string) {
		t.Helper()
		r := f.staff.do("PATCH", "/api/v1/matter-parties/"+party, map[string]any{"role": "witness"})
		if r.code != http.StatusConflict {
			t.Fatalf("client to witness: %d %s", r.code, r.body)
		}
		for _, word := range append(words, "can't stop being a client on this matter") {
			if !strings.Contains(r.body, word) {
				t.Fatalf("the refusal lacks %q: %s", word, r.body)
			}
		}
		if got := f.staff.must(http.StatusOK, "GET", "/api/v1/matter-parties/"+party, nil).json; got["role"] != "client" {
			t.Fatalf("a refused role change changed the party: %v", got)
		}
	}
	toWitness(first, "Client Trusted", "a trust balance of $500.00")
	// A witness link doesn't hold trust money, so the client link still can't go. A second
	// client link does.
	f.staff.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matter, "contact_id": clientID, "role": "witness"})
	refusedParty(t, f, matter, first, "a trust balance of $500.00")
	second := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matter, "contact_id": clientID, "role": "client"}).json, "id")
	f.staff.must(http.StatusNoContent, "DELETE", "/api/v1/matter-parties/"+first, nil)
	refusedParty(t, f, matter, second, "a trust balance of $500.00")

	pending, payer := f.matter("Estate of Pending", "", nil)
	if _, err := f.app.Billing.CreatePayment(t.Context(), admin, billing.PaymentInput{ContactID: domain.ID(payer), MatterID: domain.ID(pending), AmountCents: 200_00,
		Destination: billing.DestOperating, Method: "card", Status: billing.PayPending}); err != nil {
		t.Fatal(err)
	}
	refusedParty(t, f, pending, partyIDs(t, f, pending), "a pending payment of $200.00")

	planned, contact := f.matter("Estate of Planned", "planned@example.test", nil)
	authorized(t, f, pmsClient(t, f, contact, "planned@example.test"), planned, nil)
	refusedParty(t, f, planned, partyIDs(t, f, planned), "payment plan for Client Planned (active)")

	// An offered plan holds no one until the client is setting it up with a payment module,
	// which can start it at any moment.
	offered, payer2 := f.matter("Estate of Offered", "offered@example.test", nil)
	plan := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": offered, "payer_contact_id": payer2, "total_cents": 90000,
		"installment_count": 3, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	holds := func() string {
		t.Helper()
		out, err := f.app.Billing.PartyHolds(t.Context(), domain.ID(offered), domain.ID(payer2))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(out, "; ")
	}
	if got := holds(); got != "" {
		t.Fatalf("an offered plan holds its payer: %s", got)
	}
	if _, err := f.app.Pool.Exec(`UPDATE core.payment_plans SET processor = 'synthetic-plans', authorized_at = now() WHERE id = $1`, plan); err != nil {
		t.Fatal(err)
	}
	if got := holds(); !strings.Contains(got, "payment plan for Client Offered") {
		t.Fatalf("a plan being set up with a module holds no one: %q", got)
	}

	billed, _ := f.matter("Estate of Billed", "", nil)
	only := partyIDs(t, f, billed)
	f.sentInvoice(billed, 2)
	refusedParty(t, f, billed, only, "an unpaid invoice on this matter, which has no other client")
	toWitness(only, "an unpaid invoice on this matter, which has no other client")
	matterParty(t, f, billed, "Cocounsel", "client", nil)
	f.staff.must(http.StatusNoContent, "DELETE", "/api/v1/matter-parties/"+only, nil)
}

// TestPartyHeldByScheduledAutopay: an invoice charge scheduled on the client's autopay
// keeps them on the matter and in the client role, and the refusal says to stop the
// autopay. Once it is stopped, the charge no longer holds them.
func TestPartyHeldByScheduledAutopay(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	party := partyIDs(t, f, r.matter)
	_, due := r.invoice(t, r.matter, 25, 300_00) // 2.5 hours at $300 is $750
	hold := "an autopay charge of $750.00 scheduled for " + due + " (stop the autopay first)"
	refusedParty(t, f, r.matter, party, hold)
	if res := f.staff.do("PATCH", "/api/v1/matter-parties/"+party, map[string]any{"role": "witness"}); res.code != http.StatusConflict || !strings.Contains(res.body, hold) {
		t.Fatalf("client to witness with a scheduled charge: %d %s", res.code, res.body)
	}
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+r.autopayID+"/stop", nil)
	// The rig's trust deposit and the unpaid invoice still hold the client; the autopay doesn't.
	for _, res := range []resp{f.staff.do("DELETE", "/api/v1/matter-parties/"+party, nil),
		f.staff.do("PATCH", "/api/v1/matter-parties/"+party, map[string]any{"role": "witness"})} {
		if res.code != http.StatusConflict || strings.Contains(res.body, "autopay") || !strings.Contains(res.body, "a trust balance of $100.00") {
			t.Fatalf("after the autopay is stopped: %d %s", res.code, res.body)
		}
	}
}
