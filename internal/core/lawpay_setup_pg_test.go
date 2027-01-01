package core

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

var webhookBox = regexp.MustCompile(`<input id="lawpay-webhook-url" value="([^"]*)" readonly>`)

func webhookAddress(page string) string {
	m := webhookBox.FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// saveSettings posts an admin tab's form with only these settings on it, as the page does.
func saveSettings(f *fin, tab string, fields map[string]string) resp {
	f.t.Helper()
	v := url.Values{"csrf": {f.admin.csrf}, "tab": {tab}}
	for key, value := range fields {
		v.Add("keys", key)
		v.Set(key+":value", value)
	}
	return f.admin.raw("POST", "/admin/settings", []byte(v.Encode()), "Content-Type", "application/x-www-form-urlencoded")
}

func settingSet(f *fin, key string) bool {
	f.t.Helper()
	return fmt.Sprint(f.admin.must(200, "GET", "/api/v1/settings/"+key, nil).json["configured"]) == "true"
}

// An admin opens the Payments tab on a new install: the webhook address is there, a refused
// box doesn't cost them the keys they typed, and the tab says what is still missing.
func TestPaymentsTabSetsUpLawPay(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	tab := f.admin.must(200, "GET", "/admin?tab=payments", nil).body
	address := webhookAddress(tab)
	if address == "" || webhookAddress(f.admin.must(200, "GET", "/admin?tab=payments", nil).body) != address {
		t.Fatal("no lasting webhook address", address)
	}
	if strings.Contains(tab, "lawpay.webhook_token:value") || !strings.Contains(tab, `data-copy-from="lawpay-webhook-url"`) {
		t.Fatal("the token still has a box, or the address has no Copy")
	}
	if !strings.Contains(tab, "<strong>Still missing:</strong> LawPay secret key, Hosted fields public key and LawPay operating account.") || !strings.Contains(tab, "Online trust deposits are off.") {
		t.Fatal("the tab doesn't say what is missing")
	}
	if row := between(tab, `<article id="s-lawpay.core_trust_account"`, "</article>"); !strings.Contains(row, `<select id="v-lawpay.core_trust_account"`) || !strings.Contains(row, `<option value="`+f.account+`">`) || !strings.Contains(row, `<option value="" selected>None</option>`) {
		t.Fatal("the trust account isn't a list", row)
	}

	// One refused box: the keys are saved, the fee isn't, and the page says all of it.
	bad := saveSettings(f, "payments", map[string]string{"lawpay.secret_key": "sample-secret", "lawpay.consult_fee_cents": "20000", "lawpay.core_trust_account": "not an account"})
	if bad.code != http.StatusOK || !strings.Contains(bad.body, "Saved LawPay secret key. Nothing else was saved. Fix Togavsu trust account, the box marked below, then save again.") {
		t.Fatal("refused save", bad.code, between(bad.body, "<main", "</nav>"))
	}
	if strings.Contains(bad.body, "sample-secret") || !settingSet(f, "lawpay.secret_key") {
		t.Fatal("the typed key was shown or lost")
	}
	if got := fmt.Sprint(f.admin.must(200, "GET", "/api/v1/settings/lawpay.consult_fee_cents", nil).json["value"]); got != "17500" {
		t.Fatal("a refused save wrote the fee", got)
	}
	if !strings.Contains(bad.body, "<strong>Still missing:</strong> Hosted fields public key and LawPay operating account.") || !strings.Contains(bad.body, "Already saved: LawPay secret key.") {
		t.Fatal("the redrawn tab doesn't say what is missing")
	}
	done := saveSettings(f, "payments", map[string]string{"lawpay.public_key": "sample-public", "lawpay.operating_account": "synthetic-op"})
	notice, _ := url.QueryUnescape(done.loc)
	if !strings.Contains(notice, "Saved ") || !strings.Contains(notice, "Hosted fields public key") || strings.Contains(notice, "redacted") || strings.Contains(notice, "sample-public") {
		t.Fatal("save notice", done.code, notice)
	}
	tab = f.admin.must(200, "GET", "/admin?tab=payments", nil).body
	if strings.Contains(tab, "Still missing") || !strings.Contains(tab, "all LawPay needs for consultation fees") {
		t.Fatal("the tab still says something is missing")
	}

	hook := func(address string, want int) {
		t.Helper()
		res, err := http.Post(address, "application/json", strings.NewReader(`{"id":"sample","status":"COMPLETED"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatal("webhook address", res.StatusCode, want)
		}
	}
	hook(address, http.StatusOK)
	// A new address replaces the old one.
	f.admin.raw("POST", "/admin/payments/webhook-address", []byte(url.Values{"csrf": {f.admin.csrf}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	next := webhookAddress(f.admin.must(200, "GET", "/admin?tab=payments", nil).body)
	if next == "" || next == address {
		t.Fatal("the address didn't change")
	}
	hook(next, http.StatusOK)
	hook(address, http.StatusUnauthorized)
	// An account closed later stays picked until someone picks another.
	f.admin.must(200, "PATCH", "/api/v1/settings/lawpay.core_trust_account", map[string]any{"value": f.account})
	f.admin.must(200, "PATCH", "/api/v1/trust-accounts/"+f.account, map[string]any{"active": false})
	if row := between(f.admin.must(200, "GET", "/admin?tab=payments", nil).body, `<article id="s-lawpay.core_trust_account"`, "</article>"); !strings.Contains(row, `<option value="`+f.account+`" selected>`) {
		t.Fatal("a closed account was dropped", row)
	}
}

// Check connection says what LawPay answered, in words that name the thing to fix.
func TestCheckLawPayConnection(t *testing.T) {
	f, g := pmsCore(t)
	check := func() map[string]any {
		t.Helper()
		return f.admin.must(200, "POST", "/api/v1/payments/check-lawpay", nil).json
	}
	for _, c := range []struct {
		name     string
		accounts []adapters.Account
		refuse   *adapters.LawPayError
		ok, key  bool
		says     string
	}{
		{"fine", []adapters.Account{{ID: "synthetic-op", Name: "Sample Operating"}, {ID: "synthetic-trust", Name: "Sample IOLTA", Trust: true}}, nil, true, true, `The operating account is "Sample Operating", and LawPay says it isn't a trust account.`},
		{"trust", []adapters.Account{{ID: "synthetic-op", Name: "Sample IOLTA", Trust: true}}, nil, false, true, `But "Sample IOLTA", under LawPay operating account, is a trust account there.`},
		{"not listed", []adapters.Account{{ID: "another", Name: "Sample Operating"}, {ID: "synthetic-trust", Name: "Sample IOLTA", Trust: true}}, nil, false, true, `LawPay lists "Sample Operating", "Sample IOLTA" (trust).`},
		{"trust isn't", []adapters.Account{{ID: "synthetic-op", Name: "Sample Operating"}, {ID: "synthetic-trust", Name: "Sample Other"}}, nil, false, true, `But "Sample Other", under LawPay trust account, isn't a trust account there.`},
		{"bad key", nil, &adapters.LawPayError{HTTPStatus: 401}, false, false, "LawPay refused the secret key."},
		{"no answer", nil, &adapters.LawPayError{HTTPStatus: 500}, false, false, "nothing is confirmed"},
	} {
		g.SetAccounts(c.accounts...)
		if c.refuse != nil {
			g.RefuseNext("Accounts", c.refuse)
		}
		got := check()
		if got["ok"] != c.ok || got["secret_key_accepted"] != c.key || !strings.Contains(fmt.Sprint(got["message"]), c.says) {
			t.Errorf("%s: %v", c.name, got)
		}
		if strings.Contains(fmt.Sprint(got["message"]), "synthetic-") {
			t.Errorf("%s shows a stored id: %v", c.name, got)
		}
	}
	g.SetAccounts(adapters.Account{ID: "synthetic-op", Name: "Sample Operating"}, adapters.Account{ID: "synthetic-trust", Trust: true})
	press := f.admin.raw("POST", "/admin/payments/check-lawpay", []byte(url.Values{"csrf": {f.admin.csrf}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	if said, _ := url.QueryUnescape(press.loc); !strings.Contains(said, "notice=LawPay accepted the secret key.") {
		t.Fatal("the button", press.code, said)
	}
	f.acct.must(403, "POST", "/api/v1/payments/check-lawpay", nil)
	f.admin.must(200, "POST", "/api/v1/settings/lawpay.secret_key/reset", nil)
	f.admin.must(409, "POST", "/api/v1/payments/check-lawpay", nil)
	if g.ChargeCalls != 0 {
		t.Fatal("a check charged something")
	}
}
