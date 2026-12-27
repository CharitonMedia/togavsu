package trust

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A client's second matter counts in the client and account totals every firm user is
// shown: the post result, the flag JSON and page, the below-zero email and the flag event
// all carry the overall total that raised the flag (PRD 8.4).
func TestPGSecondMatterCountsInClientTotals(t *testing.T) {
	e := newEnv(t)
	if _, err := e.reg.Set(e.ctx, "trust.flag_email_extra", "bookkeeper@example.test", e.admin); err != nil {
		t.Fatal(err)
	}
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	onM2 := e.in(TypeDeposit, 512347)
	onM2.MatterID = m2.ID
	e.post(e.other, onM2)

	srv := e.server(t)
	staff, attorney := e.as(t, srv, "staff"), e.as(t, srv, "attorney")

	code, body, _ := staff.do("POST", "/api/v1/trust-ledger", e.in(TypeDeposit, 100))
	var dep PostResult
	if code != http.StatusCreated || json.Unmarshal(body, &dep) != nil {
		t.Fatalf("deposit %d %s", code, body)
	}
	if dep.Balances != (Balances{MatterCents: 100, ClientCents: 512447, AccountCents: 512447}) {
		t.Fatalf("staff deposit balances %+v leave out the second matter", dep.Balances)
	}

	// M2 goes to -3876.53 from a restored withdrawal; M1 to 500.00; the client overall to -3376.53.
	e.carriedOver(m2.ID, TypeWithdrawal, -900000)
	e.rebuild()
	e.post(e.staff, e.in(TypeDeposit, 99900))
	e.events.reset()
	code, body, _ = attorney.do("POST", "/api/v1/trust-ledger:bulk", map[string]any{"items": []PostInput{e.in(TypeWithdrawal, 50000)}})
	var bulk struct {
		Data []PostResult `json:"data"`
	}
	if code != http.StatusCreated || json.Unmarshal(body, &bulk) != nil || len(bulk.Data) != 1 {
		t.Fatalf("bulk %d %s", code, body)
	}
	res := bulk.Data[0]
	if res.Balances != (Balances{MatterCents: 50000, ClientCents: -337653, AccountCents: -337653}) {
		t.Fatalf("bulk balances %+v", res.Balances)
	}
	scopes := map[string]Flag{}
	for _, f := range res.Flags {
		scopes[f.Scope] = f
	}
	if len(res.Flags) != 2 || scopes[ScopeClient].BalanceCents != -337653 || scopes[ScopeAccount].BalanceCents != -337653 {
		t.Fatalf("client and account flags: %+v", res.Flags)
	}
	for _, ev := range e.events.events {
		if ev.Name == "trust.flag_raised" && ev.Data["balance_cents"] != "-3376.53" {
			t.Fatalf("flag event total %+v", ev)
		}
	}
	clientFlag := string(scopes[ScopeClient].ID)
	for _, c := range []caller{staff, attorney} {
		code, body, _ := c.do("GET", "/api/v1/trust-flags/"+clientFlag, nil)
		var shown Flag
		if code != http.StatusOK || json.Unmarshal(body, &shown) != nil || shown.BalanceCents != -337653 {
			t.Fatalf("%s client flag %d %s", c.as, code, body)
		}
		if code, body, _ := c.do("GET", "/trust/flags/"+clientFlag, nil); code != http.StatusOK || !strings.Contains(string(body), "-3376.53") {
			t.Fatalf("%s flag page %d %s", c.as, code, body)
		}
	}
	mail, err := e.svc.Outbox(e.ctx, res.Flags[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mail) == 0 {
		t.Fatal("no below-zero email")
	}
	for _, m := range mail {
		if !strings.Contains(m.Body, "client balance: -3376.53") || !strings.Contains(m.Body, "2026-0001") {
			t.Fatalf("%s email %s", m.To, m.Body)
		}
	}
}
