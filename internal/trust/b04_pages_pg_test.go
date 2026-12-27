package trust

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGB04MissingPrimaryClientKeepsACHDraft: posting a $1,000.25 ACH deposit with no
// primary client names that prerequisite, stores no ledger row, and keeps the form.
func TestPGB04MissingPrimaryClientKeepsACHDraft(t *testing.T) {
	e := newEnv(t)
	matter := e.matterWithoutClient("2026-0099", "No Primary Yet")
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, page, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust page %d %s", code, page)
	}
	if !strings.Contains(string(page), "primary client") {
		t.Fatalf("matter trust page does not name the missing primary client:\n%s", page)
	}

	code, ledger, _ := staff.do("GET", "/trust/ledger", nil)
	if code != http.StatusOK {
		t.Fatalf("ledger page %d", code)
	}
	forms := pageForms(t, ledger)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("ledger entry forms: %d", len(forms))
	}
	if !hasField(forms[0], "idempotency_key") || formValues(forms[0]).Get("idempotency_key") == "" {
		t.Fatal("ledger form has no idempotency key")
	}

	before := e.count("trust_ledger")
	draft := url.Values{
		"trust_account_id": {string(e.account)},
		"matter_id":        {string(matter.ID)},
		"entry_type":       {"deposit"},
		"amount":           {"1000.25"},
		"method":           {"ach"},
		"description":      {"Synthetic ACH retainer"},
		"effective_on":     {e.svc.now().Format("2006-01-02")},
		"return":           {"matter"},
		"idempotency_key":  {"b04-ach-once"},
	}
	code, body, h := staff.do("POST", "/trust/ledger", draft)
	shown := string(body)
	if code == http.StatusSeeOther {
		loc := h.Get("Location")
		if strings.Contains(strings.ToLower(loc), "uuid") {
			t.Fatalf("missing primary client produced a UUID error: %s", loc)
		}
		_, followed, _ := staff.do("GET", loc, nil)
		shown = string(followed)
	}
	if strings.Contains(strings.ToLower(shown), "uuid") {
		t.Fatalf("missing primary client produced a UUID error:\n%s", shown)
	}
	if !strings.Contains(strings.ToLower(shown), "primary client") {
		t.Fatalf("missing primary client was not named:\n%s", shown)
	}
	if !strings.Contains(shown, "1000.25") || !strings.Contains(shown, "Synthetic ACH retainer") || !strings.Contains(shown, "ach") {
		t.Fatalf("ACH draft was discarded:\n%s", shown)
	}
	if e.count("trust_ledger") != before {
		t.Fatalf("refused ACH wrote %d ledger rows", e.count("trust_ledger")-before)
	}

	now := time.Now().UTC()
	if err := e.practice.InsertParty(e.ctx, domain.MatterParty{
		Meta:     domain.Meta{ID: mustID(t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		MatterID: matter.ID, ContactID: e.clientID, Role: "client", Primary: true,
	}); err != nil {
		t.Fatal(err)
	}

	code, body, h = staff.do("POST", "/trust/ledger", draft)
	if code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("corrected ACH post %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("corrected ACH posted %d rows", e.count("trust_ledger")-before)
	}
	code, body, h = staff.do("POST", "/trust/ledger", draft)
	if code != http.StatusSeeOther {
		t.Fatalf("replay ACH post %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("replay posted a second ledger row")
	}

	_, again, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if !strings.Contains(string(again), "1000.25") && !strings.Contains(string(again), "1,000.25") {
		t.Fatalf("reloaded matter ledger lacks the ACH deposit:\n%s", again)
	}
}

// TestPGB04NonPrimaryClientDoesNotPostDeposit: a matter whose only client party is
// not primary still names the primary-client prerequisite, refuses a $1,000.25 ACH
// deposit, writes no ledger row, and keeps the typed draft.
func TestPGB04NonPrimaryClientDoesNotPostDeposit(t *testing.T) {
	e := newEnv(t)
	matter := e.matterWithoutClient("2026-0101", "Non Primary Only")
	now := time.Now().UTC()
	if err := e.practice.InsertParty(e.ctx, domain.MatterParty{
		Meta:     domain.Meta{ID: mustID(t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		MatterID: matter.ID, ContactID: e.clientID, Role: "client", Primary: false,
	}); err != nil {
		t.Fatal(err)
	}
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, page, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust page %d %s", code, page)
	}
	if !strings.Contains(strings.ToLower(string(page)), "primary client") {
		t.Fatalf("matter with only a non-primary client does not name the primary-client prerequisite:\n%s", page)
	}
	forms := pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("matter trust entry forms: %d", len(forms))
	}
	if got := formValues(forms[0]).Get("client_id"); got != "" {
		t.Fatalf("matter trust filled client_id %q from a non-primary party", got)
	}

	before := e.count("trust_ledger")
	draft := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"entry_type":       "deposit",
		"amount":           "1000.25",
		"method":           "ach",
		"description":      "Synthetic ACH retainer",
		"effective_on":     e.svc.now().Format("2006-01-02"),
	})
	code, body, h := staff.do("POST", "/trust/ledger", draft)
	shown := string(body)
	if code == http.StatusSeeOther {
		loc := h.Get("Location")
		if strings.Contains(loc, "notice=Posted") {
			t.Fatalf("non-primary client posted a deposit: %s", loc)
		}
		_, followed, _ := staff.do("GET", loc, nil)
		shown = string(followed)
	}
	if !strings.Contains(strings.ToLower(shown), "primary client") {
		t.Fatalf("non-primary deposit was not refused as a missing primary client:\n%s", shown)
	}
	if !strings.Contains(shown, "1000.25") || !strings.Contains(shown, "Synthetic ACH retainer") {
		t.Fatalf("ACH draft was discarded after a non-primary refusal:\n%s", shown)
	}
	if e.count("trust_ledger") != before {
		t.Fatalf("non-primary deposit wrote %d ledger rows", e.count("trust_ledger")-before)
	}
}

// TestPGB04NonPrimaryFundedMatterShowsExistingBalance: a matter whose only client is
// not primary, but that already holds a ledger deposit posted through the general
// ledger, shows that existing trust balance on Matter Trust and after a refused
// Matter Trust deposit. Posting from Matter Trust still requires a primary client.
func TestPGB04NonPrimaryFundedMatterShowsExistingBalance(t *testing.T) {
	e := newEnv(t)
	matter := e.matterWithoutClient("2026-0103", "Funded Non Primary")
	now := time.Now().UTC()
	if err := e.practice.InsertParty(e.ctx, domain.MatterParty{
		Meta:     domain.Meta{ID: mustID(t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		MatterID: matter.ID, ContactID: e.clientID, Role: "client", Primary: false,
	}); err != nil {
		t.Fatal(err)
	}
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, ledger, _ := staff.do("GET", "/trust/ledger", nil)
	if code != http.StatusOK {
		t.Fatalf("ledger page %d", code)
	}
	forms := pageForms(t, ledger)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("ledger entry forms: %d", len(forms))
	}
	posted := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"matter_id":        string(matter.ID),
		"entry_type":       "deposit",
		"amount":           "2500.00",
		"method":           "ach",
		"description":      "Existing non-primary retainer",
		"effective_on":     e.svc.now().Format("2006-01-02"),
	})
	before := e.count("trust_ledger")
	code, body, h := staff.do("POST", "/trust/ledger", posted)
	if code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("general ledger deposit for a non-primary client %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("general ledger deposit wrote %d rows", e.count("trust_ledger")-before)
	}

	code, page, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust page %d %s", code, page)
	}
	shown := string(page)
	if !strings.Contains(strings.ToLower(shown), "primary client") {
		t.Fatalf("funded non-primary matter does not name the primary-client prerequisite:\n%s", shown)
	}
	if got := matterTrustBalanceShown(t, shown); got != "2500.00" {
		t.Fatalf("Matter Trust showed existing balance %q, want 2500.00:\n%s", got, shown)
	}
	if !strings.Contains(shown, "Existing non-primary retainer") {
		t.Fatalf("Matter Trust ledger lacks the existing deposit:\n%s", shown)
	}
	forms = pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("matter trust entry forms: %d", len(forms))
	}
	if got := formValues(forms[0]).Get("client_id"); got != "" {
		t.Fatalf("matter trust filled client_id %q from a non-primary party", got)
	}

	draft := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"entry_type":       "deposit",
		"amount":           "1000.25",
		"method":           "ach",
		"description":      "Synthetic ACH retainer",
		"effective_on":     e.svc.now().Format("2006-01-02"),
	})
	code, refused, h := staff.do("POST", "/trust/ledger", draft)
	refusedPage := string(refused)
	if code == http.StatusSeeOther {
		loc := h.Get("Location")
		if strings.Contains(loc, "notice=Posted") {
			t.Fatalf("non-primary client posted a Matter Trust deposit: %s", loc)
		}
		_, followed, _ := staff.do("GET", loc, nil)
		refusedPage = string(followed)
	}
	if !strings.Contains(strings.ToLower(refusedPage), "primary client") {
		t.Fatalf("refused Matter Trust deposit did not name the primary-client prerequisite:\n%s", refusedPage)
	}
	if got := matterTrustBalanceShown(t, refusedPage); got != "2500.00" {
		t.Fatalf("showMatterPost showed existing balance %q, want 2500.00:\n%s", got, refusedPage)
	}
	if !strings.Contains(refusedPage, "1000.25") || !strings.Contains(refusedPage, "Synthetic ACH retainer") {
		t.Fatalf("ACH draft was discarded after a non-primary refusal:\n%s", refusedPage)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("refused Matter Trust deposit wrote %d ledger rows", e.count("trust_ledger")-before-1)
	}
}

func matterTrustBalanceShown(t *testing.T, page string) string {
	t.Helper()
	const marker = "<dt>Trust balance</dt><dd"
	i := strings.Index(page, marker)
	if i < 0 {
		t.Fatalf("Matter Trust page has no trust balance:\n%s", page)
	}
	rest := page[i+len(marker):]
	gt := strings.Index(rest, ">")
	end := strings.Index(rest, "</dd>")
	if gt < 0 || end < 0 || end <= gt {
		t.Fatalf("Matter Trust trust balance markup is incomplete:\n%s", page)
	}
	return rest[gt+1 : end]
}

// TestPGB04ACHDraftSurvivesPrimaryClientCorrection: after a refused Matter Trust
// deposit, adding the primary client and reopening Matter Trust restores the ACH
// draft, including the same idempotency key, so the deposit posts once.
func TestPGB04ACHDraftSurvivesPrimaryClientCorrection(t *testing.T) {
	e := newEnv(t)
	matter := e.matterWithoutClient("2026-0102", "Draft Survives Link")
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, page, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust page %d %s", code, page)
	}
	forms := pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("matter trust entry forms: %d", len(forms))
	}
	key := formValues(forms[0]).Get("idempotency_key")
	if key == "" {
		t.Fatal("matter trust form has no idempotency key")
	}
	draft := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"entry_type":       "deposit",
		"amount":           "1000.25",
		"method":           "ach",
		"description":      "Synthetic ACH retainer",
		"effective_on":     e.svc.now().Format("2006-01-02"),
	})
	before := e.count("trust_ledger")
	code, body, _ := staff.do("POST", "/trust/ledger", draft)
	if code == http.StatusSeeOther {
		t.Fatalf("missing primary client redirected instead of keeping the draft: %d", code)
	}
	if e.count("trust_ledger") != before {
		t.Fatalf("refused ACH wrote %d ledger rows", e.count("trust_ledger")-before)
	}
	if !strings.Contains(string(body), "1000.25") {
		t.Fatalf("refused post discarded the ACH draft:\n%s", body)
	}

	now := time.Now().UTC()
	if err := e.practice.InsertParty(e.ctx, domain.MatterParty{
		Meta:     domain.Meta{ID: mustID(t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		MatterID: matter.ID, ContactID: e.clientID, Role: "client", Primary: true,
	}); err != nil {
		t.Fatal(err)
	}

	code, restored, _ := staff.do("GET", "/trust/matters/"+string(matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("reopened matter trust %d %s", code, restored)
	}
	forms = pageForms(t, restored)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("reopened matter trust entry forms: %d", len(forms))
	}
	vals := formValues(forms[0])
	if vals.Get("amount") != "1000.25" || vals.Get("method") != "ach" || vals.Get("description") != "Synthetic ACH retainer" {
		t.Fatalf("reopened Matter Trust lost the ACH draft: amount=%q method=%q description=%q\n%s", vals.Get("amount"), vals.Get("method"), vals.Get("description"), restored)
	}
	if vals.Get("idempotency_key") != key {
		t.Fatalf("reopened Matter Trust idempotency key %q, want %q", vals.Get("idempotency_key"), key)
	}

	code, body, h := staff.do("POST", "/trust/ledger", fill(t, forms[0], nil))
	if code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("restored ACH post %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("restored ACH posted %d rows", e.count("trust_ledger")-before)
	}
	code, body, h = staff.do("POST", "/trust/ledger", fill(t, forms[0], nil))
	if code != http.StatusSeeOther {
		t.Fatalf("replay restored ACH %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("replay posted a second ledger row")
	}
}

// TestPGB04DebitAdjustmentKeepsDirection: a refused debit adjustment keeps debit
// selected, so correcting only the amount posts -1000 cents.
func TestPGB04DebitAdjustmentKeepsDirection(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 500_00))
	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")

	code, page, _ := attorney.do("GET", "/trust/ledger", nil)
	if code != http.StatusOK {
		t.Fatalf("ledger page %d", code)
	}
	forms := pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("ledger entry forms: %d", len(forms))
	}
	before := e.count("trust_ledger")
	bad := fill(t, forms[0], map[string]string{
		"trust_account_id":     string(e.account),
		"matter_id":            string(e.matter.ID),
		"entry_type":           "adjustment",
		"adjustment_direction": "debit",
		"amount":               "not-an-amount",
		"method":               "other",
		"description":          "Synthetic debit adjustment",
		"effective_on":         e.svc.now().Format("2006-01-02"),
	})
	code, refused, _ := attorney.do("POST", "/trust/ledger", bad)
	if code != http.StatusOK {
		t.Fatalf("invalid debit adjustment %d %s", code, refused)
	}
	if e.count("trust_ledger") != before {
		t.Fatalf("invalid debit adjustment wrote %d ledger rows", e.count("trust_ledger")-before)
	}
	forms = pageForms(t, refused)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("refused ledger entry forms: %d", len(forms))
	}
	if got := formValues(forms[0]).Get("adjustment_direction"); got != "debit" {
		t.Fatalf("refused debit adjustment came back as %q:\n%s", got, refused)
	}

	code, body, h := attorney.do("POST", "/trust/ledger", fill(t, forms[0], map[string]string{"amount": "10.00"}))
	if code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("corrected debit adjustment %d %s %v", code, body, h)
	}
	var cents int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT amount_cents FROM trust_ledger WHERE description = $1`, "Synthetic debit adjustment").Scan(&cents); err != nil {
		t.Fatal(err)
	}
	if cents != -1000 {
		t.Fatalf("corrected debit adjustment stored %d cents, want -1000", cents)
	}
}

// TestPGB04ReplayKeepsNewerRefusedDraft: replaying an earlier succeeded Matter Trust
// deposit leaves one ledger row and does not erase a newer refused draft that used a
// different idempotency key.
func TestPGB04ReplayKeepsNewerRefusedDraft(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, page, _ := staff.do("GET", "/trust/matters/"+string(e.matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust page %d %s", code, page)
	}
	forms := pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("matter trust entry forms: %d", len(forms))
	}
	first := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"entry_type":       "deposit",
		"amount":           "1000.25",
		"method":           "ach",
		"description":      "First successful ACH",
		"effective_on":     e.svc.now().Format("2006-01-02"),
	})
	firstKey := first.Get("idempotency_key")
	if firstKey == "" {
		t.Fatal("first Matter Trust form has no idempotency key")
	}

	before := e.count("trust_ledger")
	code, body, h := staff.do("POST", "/trust/ledger", first)
	if code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("first ACH post %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("first ACH posted %d rows", e.count("trust_ledger")-before)
	}

	code, page, _ = staff.do("GET", "/trust/matters/"+string(e.matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("matter trust after first post %d %s", code, page)
	}
	forms = pageForms(t, page)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("matter trust entry forms after first post: %d", len(forms))
	}
	newer := fill(t, forms[0], map[string]string{
		"trust_account_id": string(e.account),
		"entry_type":       "deposit",
		"amount":           "not-an-amount",
		"method":           "ach",
		"description":      "Newer refused ACH",
		"effective_on":     e.svc.now().Format("2006-01-02"),
		"idempotency_key":  "b04-newer-refused-draft",
	})
	code, refused, _ := staff.do("POST", "/trust/ledger", newer)
	if code == http.StatusSeeOther {
		t.Fatalf("invalid newer deposit redirected instead of keeping the draft: %d", code)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("refused newer deposit wrote %d ledger rows", e.count("trust_ledger")-before-1)
	}
	if !strings.Contains(string(refused), "Newer refused ACH") {
		t.Fatalf("refused post discarded the newer draft:\n%s", refused)
	}

	code, body, h = staff.do("POST", "/trust/ledger", first)
	if code != http.StatusSeeOther {
		t.Fatalf("replay first ACH post %d %s %v", code, body, h)
	}
	if e.count("trust_ledger") != before+1 {
		t.Fatalf("replay posted a second ledger row")
	}

	code, restored, _ := staff.do("GET", "/trust/matters/"+string(e.matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("reopened matter trust %d %s", code, restored)
	}
	forms = pageForms(t, restored)["/trust/ledger"]
	if len(forms) != 1 {
		t.Fatalf("reopened matter trust entry forms: %d", len(forms))
	}
	vals := formValues(forms[0])
	if vals.Get("description") != "Newer refused ACH" || vals.Get("amount") != "not-an-amount" || vals.Get("method") != "ach" {
		t.Fatalf("replaying the earlier deposit erased the newer refused draft: amount=%q method=%q description=%q\n%s", vals.Get("amount"), vals.Get("method"), vals.Get("description"), restored)
	}
	if vals.Get("idempotency_key") != "b04-newer-refused-draft" {
		t.Fatalf("reopened Matter Trust idempotency key %q, want newer refused draft key", vals.Get("idempotency_key"))
	}
	if vals.Get("idempotency_key") == firstKey {
		t.Fatal("reopened Matter Trust restored the earlier succeeded deposit key")
	}
}

func (e *env) matterWithoutClient(number, name string) domain.Matter {
	e.t.Helper()
	now := time.Now().UTC()
	m := domain.Matter{Meta: domain.Meta{ID: mustID(e.t), CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		Number: number, Name: name, Status: "open", BillingType: "hourly", ResponsibleAttorneyID: e.attorney.UserID}
	m, err := e.practice.InsertMatter(e.ctx, m, func([]string) (string, error) { return number, nil })
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}
