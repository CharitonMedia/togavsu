package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var (
	b04MatterPath  = regexp.MustCompile(`^/practice/matters/([^/?]+)`)
	b04ContactPath = regexp.MustCompile(`^/practice/contacts/([^/?]+)`)
	b04OptionValue = regexp.MustCompile(`<option value="([^"]+)"[^>]*>Family</option>`)
)

// TestPGB04FirstMatterAndTrustThroughUI creates the first practice area, client, matter,
// primary link and trust account from an empty install using UI forms only, then posts a
// $1,000.25 ACH deposit once after naming the missing primary client.
func TestPGB04FirstMatterAndTrustThroughUI(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := app.Pool.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM core.practice_areas`); n != 0 {
		t.Fatalf("fresh install already has %d practice areas", n)
	}

	fresh := admin.must(http.StatusOK, "GET", "/practice/matters/new", nil)
	if !strings.Contains(strings.ToLower(fresh.body), "practice area") {
		t.Fatalf("empty install new matter page does not name the practice area:\n%s", fresh.body)
	}

	csrf := csrfFrom(t, admin)
	created := admin.do("POST", "/practice/areas", url.Values{"csrf": {csrf}, "name": {"Family"}, "stages": {"Intake"}}, "X-CSRF-Token", "")
	if created.code != http.StatusSeeOther {
		t.Fatalf("UI create practice area: %d %s", created.code, created.body)
	}
	if n := count(`SELECT count(*) FROM core.practice_areas WHERE name = $1`, "Family"); n != 1 {
		t.Fatalf("practice area Family persisted %d rows", n)
	}

	contact := admin.do("POST", "/practice/contacts", url.Values{
		"csrf": {csrfFrom(t, admin)}, "kind": {"person"}, "given_name": {"Casey"}, "family_name": {"Sample"},
	}, "X-CSRF-Token", "")
	if contact.code != http.StatusSeeOther {
		t.Fatalf("UI create client: %d %s", contact.code, contact.body)
	}
	contactID := b04ContactPath.FindStringSubmatch(contact.loc)
	if contactID == nil {
		t.Fatalf("client create went to %s", contact.loc)
	}
	if n := count(`SELECT count(*) FROM practice_records WHERE kind = 'contact' AND id = $1`, contactID[1]); n != 1 {
		t.Fatalf("client %s was not persisted", contactID[1])
	}

	matterPage := admin.must(http.StatusOK, "GET", "/practice/matters/new", nil)
	area := b04OptionValue.FindStringSubmatch(matterPage.body)
	if area == nil {
		t.Fatalf("new matter page lacks the Family practice area:\n%s", matterPage.body)
	}
	matter := admin.do("POST", "/practice/matters", url.Values{
		"csrf": {csrfFrom(t, admin)}, "name": {"Estate of Sample"}, "practice_area_id": {area[1]}, "billing_type": {"hourly"},
	}, "X-CSRF-Token", "")
	if matter.code != http.StatusSeeOther {
		t.Fatalf("UI create matter: %d %s", matter.code, matter.body)
	}
	matterID := b04MatterPath.FindStringSubmatch(matter.loc)
	if matterID == nil {
		t.Fatalf("matter create went to %s", matter.loc)
	}

	account := admin.do("POST", "/trust/accounts", url.Values{
		"csrf": {csrfFrom(t, admin)}, "bank": {"Synthetic Bank"}, "name": {"IOLTA"}, "last_four": {"4242"}, "iolta": {"1"},
		"idempotency_key": {"b04-account"},
	}, "X-CSRF-Token", "")
	if account.code != http.StatusSeeOther {
		t.Fatalf("UI create trust account: %d %s", account.code, account.body)
	}
	var accountID string
	if err := app.Pool.QueryRow(`SELECT id FROM trust_accounts WHERE last_four = $1`, "4242").Scan(&accountID); err != nil {
		t.Fatal(err)
	}

	ledgerBefore := count(`SELECT count(*) FROM trust_ledger`)
	draft := url.Values{
		"csrf":             {csrfFrom(t, admin)},
		"trust_account_id": {accountID},
		"matter_id":        {matterID[1]},
		"client_id":        {""},
		"entry_type":       {"deposit"},
		"amount":           {"1000.25"},
		"method":           {"ach"},
		"description":      {"Synthetic ACH retainer"},
		"effective_on":     {"2026-12-26"},
		"return":           {"matter"},
		"idempotency_key":  {"b04-ach-once"},
	}
	refused := admin.do("POST", "/trust/ledger", draft, "X-CSRF-Token", "")
	shown := refused.body
	if refused.code == http.StatusSeeOther {
		if strings.Contains(strings.ToLower(refused.loc), "uuid") {
			t.Fatalf("missing primary client produced a UUID error: %s", refused.loc)
		}
		shown = admin.must(http.StatusOK, "GET", refused.loc, nil).body
	}
	if strings.Contains(strings.ToLower(shown), "uuid") {
		t.Fatalf("missing primary client produced a UUID error:\n%s", shown)
	}
	if !strings.Contains(strings.ToLower(shown), "primary client") {
		t.Fatalf("missing primary client was not named:\n%s", shown)
	}
	if !strings.Contains(shown, "1000.25") || !strings.Contains(shown, "Synthetic ACH retainer") {
		t.Fatalf("ACH draft was discarded:\n%s", shown)
	}
	if n := count(`SELECT count(*) FROM trust_ledger`); n != ledgerBefore {
		t.Fatalf("refused ACH persisted %d ledger rows", n-ledgerBefore)
	}

	linked := admin.do("POST", "/practice/matters/"+matterID[1]+"/parties", url.Values{
		"csrf": {csrfFrom(t, admin)}, "party_contact": {contactID[1]}, "role": {"client"}, "primary": {"1"},
	}, "X-CSRF-Token", "")
	if linked.code != http.StatusSeeOther {
		t.Fatalf("UI primary link: %d %s", linked.code, linked.body)
	}

	posted := admin.do("POST", "/trust/ledger", draft, "X-CSRF-Token", "")
	if posted.code != http.StatusSeeOther || strings.Contains(posted.loc, "error=") {
		t.Fatalf("corrected ACH post: %d %s %s", posted.code, posted.loc, posted.body)
	}
	if n := count(`SELECT count(*) FROM trust_ledger WHERE matter_id = $1 AND amount_cents = $2 AND method = $3`, matterID[1], 100025, "ach"); n != 1 {
		t.Fatalf("ACH deposit persisted %d rows", n)
	}
	replay := admin.do("POST", "/trust/ledger", draft, "X-CSRF-Token", "")
	if replay.code != http.StatusSeeOther {
		t.Fatalf("ACH replay: %d %s", replay.code, replay.body)
	}
	if n := count(`SELECT count(*) FROM trust_ledger WHERE matter_id = $1`, matterID[1]); n != 1 {
		t.Fatalf("ACH replay left %d ledger rows", n)
	}

	reloaded := admin.must(http.StatusOK, "GET", "/trust/matters/"+matterID[1], nil)
	if !strings.Contains(reloaded.body, "Synthetic ACH retainer") {
		t.Fatalf("reloaded matter ledger lacks the ACH deposit:\n%s", reloaded.body)
	}
	var amount int64
	var method, desc string
	if err := app.Pool.QueryRow(`SELECT amount_cents, method, description FROM trust_ledger WHERE matter_id = $1`, matterID[1]).Scan(&amount, &method, &desc); err != nil {
		t.Fatal(err)
	}
	if amount != 100025 || method != "ach" || desc != "Synthetic ACH retainer" {
		t.Fatalf("persisted ledger %d %s %s", amount, method, desc)
	}
}
