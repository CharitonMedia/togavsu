package billing

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func TestPGApplyTrustConcurrentIdempotency(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Concurrent apply", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 150_00)
	path := "/billing/invoices/" + string(inv.ID)
	_, page := a.page(r.attorney, path)
	key := formValue(page, "idempotency_key")
	if key == "" {
		t.Fatal("apply-trust form is missing a per-render idempotency key")
	}

	before := r.ledgerRows()
	var wg sync.WaitGroup
	htmlCodes := make([]int, 2)
	htmlLocs := make([]string, 2)
	wg.Add(2)
	for i := 0; i < 2; i++ {
		i := i
		go func() {
			defer wg.Done()
			htmlCodes[i], htmlLocs[i] = a.form(r.attorney, path+"/apply-trust", url.Values{
				"funds":           {string(client) + "|" + string(r.account)},
				"amount":          {"60.00"},
				"idempotency_key": {key},
			}, true)
		}()
	}
	wg.Wait()
	for i, code := range htmlCodes {
		if code != 303 || strings.Contains(htmlLocs[i], "error=") {
			t.Fatalf("HTML concurrent submit %d: %d %s", i, code, htmlLocs[i])
		}
	}
	if r.ledgerRows() != before+1 {
		t.Fatalf("HTML concurrent submits wrote %d ledger rows, want 1", r.ledgerRows()-before)
	}
	if got := r.heldOn(m.ID, client, r.account); got != 90_00 {
		t.Fatalf("HTML concurrent credit left %d, want 90.00", got)
	}
	pays, err := r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 1 || pays[0].AmountCents != 60_00 {
		t.Fatalf("HTML concurrent payments: %v %+v", err, pays)
	}

	apiBefore := r.ledgerRows()
	body := map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 60_00}
	apiCodes := make([]int, 2)
	apiBodies := make([][]byte, 2)
	apiHdrs := make([]http.Header, 2)
	wg.Add(2)
	for i := 0; i < 2; i++ {
		i := i
		go func() {
			defer wg.Done()
			apiCodes[i], apiBodies[i], apiHdrs[i] = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", body, "Idempotency-Key", "a04-concurrent")
		}()
	}
	wg.Wait()
	if r.ledgerRows() != apiBefore+1 {
		t.Fatalf("API concurrent submits wrote %d ledger rows, want 1", r.ledgerRows()-apiBefore)
	}
	if got := r.heldOn(m.ID, client, r.account); got != 30_00 {
		t.Fatalf("API concurrent credit left %d, want 30.00", got)
	}
	pays, err = r.svc.Payments(r.ctx, r.attorney, PaymentFilter{InvoiceID: inv.ID})
	if err != nil || len(pays) != 2 {
		t.Fatalf("API concurrent payments: %v %+v", err, pays)
	}
	var ids []string
	replays := 0
	for i := 0; i < 2; i++ {
		if apiCodes[i] != 200 {
			t.Fatalf("API concurrent submit %d: %d %s", i, apiCodes[i], apiBodies[i])
		}
		ids = append(ids, decodeMap(t, apiBodies[i])["id"].(string))
		if apiHdrs[i].Get("Idempotent-Replay") == "true" {
			replays++
		}
	}
	if ids[0] != ids[1] {
		t.Fatalf("API concurrent submits returned different payments: %v", ids)
	}
	if replays != 1 {
		t.Fatalf("API concurrent submits replayed %d times, want 1", replays)
	}
}

func TestPGInactiveTrustAccountIsNotEligible(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	invMatter, client := r.matter("Inactive source invoice", "hourly", 0, 0)
	other, _ := r.matter("Inactive source other", "hourly", 0, 0)
	r.logTime(r.attorney, invMatter.ID, "2026-06-01", 20, nil)
	inv := r.sent(invMatter.ID)
	r.depositOn(invMatter.ID, client, r.account, 100_00)
	r.offsetMatter(other.ID, client, r.account, -100_00)
	off := false
	if _, err := r.tr.UpdateAccount(r.ctx, r.admin, r.account, trust.AccountPatch{Active: &off}); err != nil {
		t.Fatal(err)
	}

	col, err := r.svc.CollectionsFor(r.ctx, r.attorney, inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(col.Funded) != 0 || !col.DefaultAcct.IsZero() {
		t.Fatalf("inactive account listed or preselected: %+v", col)
	}
	_, body := a.page(r.attorney, "/billing/invoices/"+string(inv.ID))
	if strings.Contains(body, "100.00 available") || strings.Contains(body, string(r.account)) {
		t.Fatalf("inactive account still offered:\n%s", body)
	}
	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 200 {
		t.Fatalf("GET apply-trust: %d %s", code, raw)
	}
	got := decodeMap(t, raw)
	opts, _ := got["options"].([]any)
	if len(opts) != 0 {
		t.Fatalf("GET apply-trust listed inactive account: %s", raw)
	}
}

func TestPGEligibleTrustLabelsStayDistinct(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	first, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "North Bank", Name: "Shared IOLTA", IOLTA: true, LastFour: "4242"}, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "South Bank", Name: "Shared IOLTA", IOLTA: true, LastFour: "4242"}, "")
	if err != nil {
		t.Fatal(err)
	}
	m, client := r.matter("Same label accounts", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, first.ID, 100_00)
	r.depositOn(m.ID, client, second.ID, 100_00)

	_, body := a.page(r.attorney, "/billing/invoices/"+string(inv.ID))
	opts := optionTexts(body, `name="funds"`)
	if len(opts) < 2 {
		t.Fatalf("picker options:\n%s", body)
	}
	seen := map[string]bool{}
	for _, text := range opts {
		if text == "Choose a funding account" {
			continue
		}
		if seen[text] {
			t.Fatalf("duplicate picker label %q in %v", text, opts)
		}
		seen[text] = true
		if !strings.Contains(text, "North Bank") && !strings.Contains(text, "South Bank") {
			t.Fatalf("picker label missing bank: %q", text)
		}
	}

	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 200 {
		t.Fatalf("GET apply-trust: %d %s", code, raw)
	}
	apiOpts, _ := decodeMap(t, raw)["options"].([]any)
	labels := map[string]bool{}
	for _, row := range apiOpts {
		opt := row.(map[string]any)
		label, _ := opt["label"].(string)
		if label == "" || labels[label] {
			t.Fatalf("API option labels: %s", raw)
		}
		labels[label] = true
	}
}

func TestPGApplyTrustAPIShowsSourcesAndLabels(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	second, err := r.tr.CreateAccount(r.ctx, r.admin, trust.AccountInput{Bank: "Synthetic Bank", Name: "Second IOLTA", IOLTA: true, LastFour: "7777"}, "")
	if err != nil {
		t.Fatal(err)
	}
	m, client := r.matter("API sources", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 200_00)
	r.depositOn(m.ID, client, second.ID, 80_00)

	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust", nil)
	if code != 200 {
		t.Fatalf("GET apply-trust: %d %s", code, raw)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "InvoiceApplyTrust", got)
	opts, _ := got["options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("eligible options: %s", raw)
	}
	for _, row := range opts {
		opt := row.(map[string]any)
		if opt["trust_account_id"] == "" || opt["label"] == "" || opt["matter_id"] != string(m.ID) || opt["matter_label"] == "" {
			t.Fatalf("option missing source details: %s", raw)
		}
		if opt["available_cents"] == nil {
			t.Fatalf("option missing available funds: %s", raw)
		}
	}

	code, raw, _ = a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust",
		map[string]any{"client_id": client, "trust_account_id": second.ID, "amount_cents": 40_00})
	if code != 200 {
		t.Fatalf("POST apply-trust: %d %s", code, raw)
	}
	pay := decodeMap(t, raw)
	if pay["trust_account_id"] != string(second.ID) || pay["trust_account_label"] == "" || strings.Contains(pay["trust_account_label"].(string), string(second.ID)) {
		t.Fatalf("POST apply-trust lost the account label: %s", raw)
	}
	code, raw, _ = a.do(r.attorney, http.MethodGet, "/api/v1/payments/"+pay["id"].(string), nil)
	gotPay := decodeMap(t, raw)
	if code != 200 || gotPay["trust_account_id"] != string(second.ID) || gotPay["trust_account_label"] != pay["trust_account_label"] {
		t.Fatalf("GET payment lost the account label: %d %s", code, raw)
	}
	loadContract(t).check(t, "Payment", gotPay)
}

func TestPGHistoricalTrustAccountLabelSurvivesDeactivation(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Historical label", "hourly", 0, 0)
	r.logTime(r.attorney, m.ID, "2026-06-01", 20, nil)
	inv := r.sent(m.ID)
	r.depositOn(m.ID, client, r.account, 60_00)
	pay, _, err := r.svc.ApplyTrust(r.ctx, r.attorney, inv.ID, client, r.account, 60_00)
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := r.tr.UpdateAccount(r.ctx, r.admin, r.account, trust.AccountPatch{Active: &off}); err != nil {
		t.Fatal(err)
	}
	want := "IOLTA ****4242"
	_, receipt := a.page(r.attorney, "/billing/payments/"+string(pay.ID))
	if !strings.Contains(receipt, want) || strings.Contains(receipt, string(r.account)) {
		t.Fatalf("receipt after deactivation:\n%s", receipt)
	}
	_, hist := a.page(r.attorney, "/billing/invoices/"+string(inv.ID))
	if !strings.Contains(hist, want) || strings.Contains(hist, ">"+string(r.account)+"<") {
		t.Fatalf("invoice history after deactivation:\n%s", hist)
	}
	_, list := a.page(r.attorney, "/billing/payments")
	if !strings.Contains(list, want) {
		t.Fatalf("payments list after deactivation:\n%s", list)
	}
	code, raw, _ := a.do(r.attorney, http.MethodGet, "/api/v1/payments/"+string(pay.ID), nil)
	got := decodeMap(t, raw)
	label, _ := got["trust_account_label"].(string)
	if code != 200 || !strings.Contains(label, want) || label == string(r.account) {
		t.Fatalf("Payment API after deactivation: %d %s", code, raw)
	}
}

func TestPGApplyTrustFlatFeeWithCostsReportsFullAmount(t *testing.T) {
	r := realTrustFx(t)
	a := newAPI(t, r.fx)
	m, client := r.matter("Flat fee with costs", "flat", 500_00, 0)
	r.expense(m.ID, 40_00, 0)
	inv := r.sent(m.ID)
	if inv.BalanceDueCents != 540_00 {
		t.Fatalf("invoice balance %d, want 540.00", inv.BalanceDueCents)
	}
	r.deposit(m.ID, client, 540_00)
	before := r.ledgerRows()
	code, raw, _ := a.do(r.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv.ID)+"/apply-trust",
		map[string]any{"client_id": client, "trust_account_id": r.account, "amount_cents": 540_00})
	if code != 200 {
		t.Fatalf("apply 540: %d %s", code, raw)
	}
	got := decodeMap(t, raw)
	loadContract(t).check(t, "ApplyTrustResult", got)
	if got["applied_cents"] != float64(540_00) {
		t.Fatalf("applied_cents: %s", raw)
	}
	pays, _ := got["payments"].([]any)
	if len(pays) != 2 {
		t.Fatalf("split payments: %s", raw)
	}
	var total float64
	for _, row := range pays {
		total += row.(map[string]any)["amount_cents"].(float64)
	}
	if total != 540_00 {
		t.Fatalf("payments total %v, want 540.00: %s", total, raw)
	}
	if r.ledgerRows() != before+2 {
		t.Fatalf("ledger rows %d, want 2 new", r.ledgerRows()-before)
	}
	after, _ := r.svc.invoice(r.ctx, inv.ID)
	if after.AmountPaidCents != 540_00 || after.Status != StatusPaid {
		t.Fatalf("invoice after split apply: %+v", after)
	}
}

func (r *realTrust) offsetMatter(matter, client, account domain.ID, cents int64) {
	r.t.Helper()
	if _, err := r.tr.Post(r.ctx, r.attorney, trust.PostInput{TrustAccountID: account, ClientID: client, MatterID: matter,
		EntryType: trust.TypeAdjustment, AmountCents: cents, Method: "other", Description: "synthetic offset"}, ""); err == nil {
		return
	}
	id, err := domain.NewID()
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pool.Exec(`INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
		VALUES ($1, 1, 1, $2, $3, $4, $5, 'adjustment', $6, 'other', 'synthetic offset')`,
		string(id), string(r.attorney.UserID), string(account), string(client), string(matter), cents); err != nil {
		r.t.Fatal(err)
	}
}

func formValue(body, name string) string {
	needle := `name="` + name + `" value="`
	i := strings.Index(body, needle)
	if i < 0 {
		return ""
	}
	rest := body[i+len(needle):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func optionTexts(body, marker string) []string {
	i := strings.Index(body, marker)
	if i < 0 {
		return nil
	}
	rest := body[i:]
	end := strings.Index(rest, "</select>")
	if end < 0 {
		return nil
	}
	rest = rest[:end]
	var out []string
	for {
		open := strings.Index(rest, "<option")
		if open < 0 {
			return out
		}
		rest = rest[open:]
		start := strings.Index(rest, ">")
		if start < 0 {
			return out
		}
		rest = rest[start+1:]
		stop := strings.Index(rest, "</option>")
		if stop < 0 {
			return out
		}
		out = append(out, strings.TrimSpace(rest[:stop]))
		rest = rest[stop+9:]
	}
}
