package core

import (
	"net/url"
	"strings"
	"testing"
)

// LawPay's script compiles text to code when it starts and calls LawPay's API for the token,
// and its frames come taller than a text box. A page without any of these shows an empty
// card box nobody can type in.
func TestHostedFieldsPageLetsLawPayDrawItsBoxes(t *testing.T) {
	u, err := url.Parse("https://cdn.example.test/hostedfields/fields.js")
	if err != nil {
		t.Fatal(err)
	}
	policy := hostedFieldsPolicy(u)
	for _, want := range []string{"script-src 'self' 'unsafe-eval' https://cdn.example.test;", "frame-src 'self' https://cdn.example.test;", "connect-src 'self' https://api.affinipay.com"} {
		if !strings.Contains(policy+";", want) {
			t.Errorf("%q is missing from %q", want, policy)
		}
	}
	if !strings.Contains(payStyles, ".lawpay-field iframe{display:block;width:100%;height:100%") {
		t.Error("LawPay's boxes don't fit ours")
	}
}
