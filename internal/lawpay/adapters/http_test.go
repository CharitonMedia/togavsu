package adapters

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestHTTPGatewayUsesCentsBasicAuthAndProviderErrors(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "lawpay.invalid" {
			t.Fatalf("outside host refused: %s", r.URL.Host)
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "synthetic-secret" || password != "" {
			t.Fatal("wrong Basic auth")
		}
		calls++
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		switch calls {
		case 1:
			if r.URL.Path != "/v1/charges" || !strings.Contains(string(body), `"amount":"12500"`) {
				t.Fatalf("charge %s %s", r.URL.Path, body)
			}
		case 2:
			if r.URL.Path != "/v1/charges/ch_1/refund" || !strings.Contains(string(body), `"amount":"4000"`) {
				t.Fatalf("refund %s %s", r.URL.Path, body)
			}
		case 3:
			if r.Method != "GET" || r.URL.Path != "/v1/transactions/ch_1" {
				t.Fatal("read path")
			}
			return &http.Response{StatusCode: 422, Status: "422 Unprocessable Entity", Body: io.NopCloser(strings.NewReader(`{"messages":[{"code":"card_declined","message":"Synthetic decline"}]}`))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"ch_1","type":"CHARGE","status":"COMPLETED","account_id":"operating","amount":"12500","reference":"intent","method":{"type":"card"}}`))}, nil
	})}
	g := NewLawPayHTTP("https://lawpay.invalid/v1", "synthetic-secret", client)
	tx, err := g.Charge(context.Background(), ChargeRequest{AccountID: "operating", TokenID: "placeholder", Reference: "intent", AmountCents: 12500})
	if err != nil || tx.AmountCents != 12500 || tx.Reference != "intent" {
		t.Fatalf("charge %+v %v", tx, err)
	}
	if _, err := g.Refund(context.Background(), "ch_1", 4000); err != nil {
		t.Fatal(err)
	}
	_, err = g.Transaction(context.Background(), "ch_1")
	le, ok := err.(*LawPayError)
	if !ok || le.Code != "card_declined" || le.Message != "The card or bank account was declined." || le.HTTPStatus != 422 {
		t.Fatalf("provider error %#v", err)
	}
}
func TestDollarsAreParsedWithoutFloatingPoint(t *testing.T) {
	for _, tc := range []struct {
		input string
		cents int64
		valid bool
	}{{"$1,250.01", 125001, true}, {"0.01", 1, true}, {"50,000.00", 5000000, true}, {"-1", 0, false}, {"1.001", 0, false}, {"1e2", 0, false}} {
		n, err := ParseDollars(tc.input)
		if (err == nil) != tc.valid || tc.valid && n != tc.cents {
			t.Fatalf("%s: %d %v", tc.input, n, err)
		}
	}
}

func TestHTTPReadsAccountsAndWhatAChargeGaveBack(t *testing.T) {
	answers := map[string]string{
		"/v1/merchant": `{"id":"m","merchant_accounts":[{"id":"op","name":"Operating","trust_account":false},{"id":"tr","name":"Trust","trust_account":true},{"id":"old","name":"No word"}],
			"ach_accounts":[{"id":"bank","name":"Trust eCheck","trust_account":true}]}`,
		"/v1/transactions/ch_1": `{"id":"ch_1","type":"CHARGE","status":"COMPLETED","amount":17500,"amount_refunded":2500}`,
		"/v1/transactions/ch_2": `{"id":"ch_2","type":"CHARGE","status":"COMPLETED","amount":17500,"amount_refunded":"lots"}`,
	}
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Fatalf("%s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(answers[r.URL.Path]))}, nil
	})}
	g := NewLawPayHTTP("https://lawpay.invalid/v1", "synthetic-secret", client)
	accounts, err := g.Accounts(context.Background())
	want := []Account{{ID: "op", Name: "Operating"}, {ID: "tr", Name: "Trust", Trust: true}, {ID: "bank", Name: "Trust eCheck", Trust: true}}
	if err != nil || !slices.Equal(accounts, want) {
		t.Fatalf("accounts %+v %v", accounts, err)
	}
	if tx, err := g.Transaction(context.Background(), "ch_1"); err != nil || tx.RefundedCents != 2500 {
		t.Fatalf("%+v %v", tx, err)
	}
	if _, err := g.Transaction(context.Background(), "ch_2"); err == nil {
		t.Fatal("an unreadable refunded amount was taken as nothing refunded")
	}
}
