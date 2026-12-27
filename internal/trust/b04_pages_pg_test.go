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
