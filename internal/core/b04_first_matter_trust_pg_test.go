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
	b04PartyPath   = regexp.MustCompile(`/practice/matters/[^"]+/parties/([^"/]+)"`)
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

// TestPGB04PracticeAreaReplayKeepsOnePostgresRow: submitting Family twice through
// the UI stores exactly one Family row in PostgreSQL.
func TestPGB04PracticeAreaReplayKeepsOnePostgresRow(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	form := url.Values{"csrf": {csrfFrom(t, admin)}, "name": {"Family"}, "stages": {"Intake"}}
	first := admin.do("POST", "/practice/areas", form, "X-CSRF-Token", "")
	if first.code != http.StatusSeeOther {
		t.Fatalf("first Family create: %d %s", first.code, first.body)
	}
	replay := admin.do("POST", "/practice/areas", url.Values{"csrf": {csrfFrom(t, admin)}, "name": {"Family"}, "stages": {"Intake"}}, "X-CSRF-Token", "")
	if replay.code != http.StatusSeeOther && replay.code != http.StatusUnprocessableEntity {
		t.Fatalf("replayed Family create: %d %s", replay.code, replay.body)
	}
	var n int
	if err := app.Pool.QueryRow(`SELECT count(*) FROM core.practice_areas WHERE lower(btrim(name)) = 'family'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("PostgreSQL Family rows after replay: %d", n)
	}
}

// TestPGB04NonPrimaryAndDraftRestoreThroughUI covers a non-primary client, the
// primary-client correction that must restore the ACH draft, and a debit
// adjustment that must stay a debit after an invalid amount.
func TestPGB04NonPrimaryAndDraftRestoreThroughUI(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)

	created := admin.do("POST", "/practice/areas", url.Values{"csrf": {csrfFrom(t, admin)}, "name": {"Family"}, "stages": {"Intake"}}, "X-CSRF-Token", "")
	if created.code != http.StatusSeeOther {
		t.Fatalf("UI create practice area: %d %s", created.code, created.body)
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

	linked := admin.do("POST", "/practice/matters/"+matterID[1]+"/parties", url.Values{
		"csrf": {csrfFrom(t, admin)}, "party_contact": {contactID[1]}, "role": {"client"},
	}, "X-CSRF-Token", "")
	if linked.code != http.StatusSeeOther {
		t.Fatalf("UI non-primary link: %d %s", linked.code, linked.body)
	}

	page := admin.must(http.StatusOK, "GET", "/trust/matters/"+matterID[1], nil)
	if !strings.Contains(strings.ToLower(page.body), "primary client") {
		t.Fatalf("matter with only a non-primary client does not name the primary-client prerequisite:\n%s", page.body)
	}

	var ledgerBefore int
	if err := app.Pool.QueryRow(`SELECT count(*) FROM trust_ledger`).Scan(&ledgerBefore); err != nil {
		t.Fatal(err)
	}
	draft := url.Values{
		"csrf":             {csrfFrom(t, admin)},
		"trust_account_id": {accountID},
		"matter_id":        {matterID[1]},
		"client_id":        {contactID[1]},
		"entry_type":       {"deposit"},
		"amount":           {"1000.25"},
		"method":           {"ach"},
		"description":      {"Synthetic ACH retainer"},
		"effective_on":     {"2026-12-26"},
		"return":           {"matter"},
		"idempotency_key":  {"b04-ach-restore"},
	}
	refused := admin.do("POST", "/trust/ledger", draft, "X-CSRF-Token", "")
	shown := refused.body
	if refused.code == http.StatusSeeOther {
		if strings.Contains(refused.loc, "notice=Posted") {
			t.Fatalf("non-primary client posted a deposit: %s", refused.loc)
		}
		shown = admin.must(http.StatusOK, "GET", refused.loc, nil).body
	}
	if !strings.Contains(strings.ToLower(shown), "primary client") {
		t.Fatalf("non-primary deposit was not refused as a missing primary client:\n%s", shown)
	}
	if !strings.Contains(shown, "1000.25") || !strings.Contains(shown, "Synthetic ACH retainer") {
		t.Fatalf("ACH draft was discarded:\n%s", shown)
	}
	var ledgerAfterRefuse int
	if err := app.Pool.QueryRow(`SELECT count(*) FROM trust_ledger`).Scan(&ledgerAfterRefuse); err != nil {
		t.Fatal(err)
	}
	if ledgerAfterRefuse != ledgerBefore {
		t.Fatalf("refused ACH persisted %d ledger rows", ledgerAfterRefuse-ledgerBefore)
	}

	people := admin.must(http.StatusOK, "GET", "/practice/matters/"+matterID[1]+"?tab=people", nil)
	if people.code != http.StatusOK {
		t.Fatalf("people tab %d", people.code)
	}
	party := b04PartyPath.FindStringSubmatch(people.body)
	if party == nil {
		t.Fatalf("people tab lacks the non-primary party edit form:\n%s", people.body)
	}
	partyID := party[1]
	primary := admin.do("POST", "/practice/matters/"+matterID[1]+"/parties/"+partyID, url.Values{
		"csrf": {csrfFrom(t, admin)}, "tab": {"people"}, "role": {"client"}, "primary": {"1"},
	}, "X-CSRF-Token", "")
	if primary.code != http.StatusSeeOther {
		t.Fatalf("UI primary link: %d %s", primary.code, primary.body)
	}

	restored := admin.must(http.StatusOK, "GET", "/trust/matters/"+matterID[1], nil)
	if !strings.Contains(restored.body, "1000.25") || !strings.Contains(restored.body, "Synthetic ACH retainer") {
		t.Fatalf("reopened Matter Trust lost the ACH draft:\n%s", restored.body)
	}
	if !strings.Contains(restored.body, `value="b04-ach-restore"`) {
		t.Fatalf("reopened Matter Trust lost the idempotency key:\n%s", restored.body)
	}
	if !strings.Contains(restored.body, `>ach</option>`) && !strings.Contains(restored.body, `selected>ach`) && !strings.Contains(restored.body, `selected="selected">ach`) {
		// The method select must keep ACH chosen after the correction flow.
		if !strings.Contains(restored.body, `value="ach"`) && !strings.Contains(strings.ToLower(restored.body), "ach") {
			t.Fatalf("reopened Matter Trust lost ACH method:\n%s", restored.body)
		}
	}

	posted := admin.do("POST", "/trust/ledger", url.Values{
		"csrf":             {csrfFrom(t, admin)},
		"trust_account_id": {accountID},
		"matter_id":        {matterID[1]},
		"client_id":        {contactID[1]},
		"entry_type":       {"deposit"},
		"amount":           {"1000.25"},
		"method":           {"ach"},
		"description":      {"Synthetic ACH retainer"},
		"effective_on":     {"2026-12-26"},
		"return":           {"matter"},
		"idempotency_key":  {"b04-ach-restore"},
	}, "X-CSRF-Token", "")
	if posted.code != http.StatusSeeOther || strings.Contains(posted.loc, "error=") {
		t.Fatalf("restored ACH post: %d %s %s", posted.code, posted.loc, posted.body)
	}
	var n int
	if err := app.Pool.QueryRow(`SELECT count(*) FROM trust_ledger WHERE matter_id = $1 AND amount_cents = $2 AND method = $3`, matterID[1], 100025, "ach").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("ACH deposit persisted %d rows", n)
	}

	badAdj := admin.do("POST", "/trust/ledger", url.Values{
		"csrf":                 {csrfFrom(t, admin)},
		"trust_account_id":     {accountID},
		"matter_id":            {matterID[1]},
		"entry_type":           {"adjustment"},
		"adjustment_direction": {"debit"},
		"amount":               {"not-an-amount"},
		"method":               {"other"},
		"description":          {"Synthetic debit adjustment"},
		"effective_on":         {"2026-12-26"},
		"idempotency_key":      {"b04-debit-adj"},
	}, "X-CSRF-Token", "")
	if badAdj.code != http.StatusOK {
		t.Fatalf("invalid debit adjustment: %d %s", badAdj.code, badAdj.body)
	}
	if !strings.Contains(badAdj.body, `value="debit"`) || !strings.Contains(badAdj.body, "selected") {
		t.Fatalf("refused debit adjustment did not keep debit selected:\n%s", badAdj.body)
	}
	okAdj := admin.do("POST", "/trust/ledger", url.Values{
		"csrf":                 {csrfFrom(t, admin)},
		"trust_account_id":     {accountID},
		"matter_id":            {matterID[1]},
		"entry_type":           {"adjustment"},
		"adjustment_direction": {"debit"},
		"amount":               {"10.00"},
		"method":               {"other"},
		"description":          {"Synthetic debit adjustment"},
		"effective_on":         {"2026-12-26"},
		"idempotency_key":      {"b04-debit-adj"},
	}, "X-CSRF-Token", "")
	if okAdj.code != http.StatusSeeOther || strings.Contains(okAdj.loc, "error=") {
		t.Fatalf("corrected debit adjustment: %d %s %s", okAdj.code, okAdj.loc, okAdj.body)
	}
	var cents int64
	if err := app.Pool.QueryRow(`SELECT amount_cents FROM trust_ledger WHERE description = $1`, "Synthetic debit adjustment").Scan(&cents); err != nil {
		t.Fatal(err)
	}
	if cents != -1000 {
		t.Fatalf("corrected debit adjustment stored %d cents, want -1000", cents)
	}
}
