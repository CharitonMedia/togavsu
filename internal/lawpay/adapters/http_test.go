package adapters

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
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
	g := NewLawPayHTTP("https://lawpay.invalid/v1", "synthetic-secret", client, time.Minute)
	tx, err := g.Charge(context.Background(), ChargeRequest{AccountID: "operating", TokenID: "placeholder", Reference: "intent", AmountCents: 12500})
	if err != nil || tx.AmountCents != 12500 || tx.Reference != "intent" {
		t.Fatalf("charge %+v %v", tx, err)
	}
	if _, err := g.Refund(context.Background(), "ch_1", 4000); err != nil {
		t.Fatal(err)
	}
	_, err = g.Transaction(context.Background(), "ch_1")
	le, ok := err.(*LawPayError)
	if !ok || le.Code != "card_declined" || le.Message != "Synthetic decline" || le.HTTPStatus != 422 {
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

func TestReferenceLookupRequiresCompleteExactSearch(t *testing.T) {
	for _, scenario := range []string{"found", "absent", "unavailable", "unsupported", "incomplete", "truncated_last_page", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != "/v1/transactions" || r.URL.Query().Get("qf") != "reference:intent" {
					t.Fatal("invalid reference search")
				}
				filters := r.URL.Query()["qf"]
				if len(filters) != 2 || filters[1] != "type:CHARGE" {
					t.Fatal("search must restrict to charges")
				}
				raw := `{"page":1,"page_size":1,"total_entries":2,"results":[{"id":"prefix","type":"CHARGE","reference":"intent-extra","amount":"1000"}]}`
				if r.URL.Query().Get("page") == "2" {
					raw = `{"page":2,"page_size":1,"total_entries":2,"results":[{"id":"original","type":"CHARGE","status":"COMPLETED","reference":"intent","account_id":"op","amount":"1000","method":{"type":"card"}}]}`
				}
				switch scenario {
				case "absent":
					raw = `{"page":1,"page_size":20,"total_entries":0,"results":[]}`
				case "unavailable":
					return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
				case "unsupported":
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
				case "incomplete":
					raw = `{"results":[]}`
				case "truncated_last_page":
					raw = `{"page":1,"page_size":20,"total_entries":1,"results":[]}`
				case "ambiguous":
					raw = `{"page":1,"page_size":20,"total_entries":2,"results":[{"id":"one","type":"CHARGE","reference":"intent","amount":"1000"},{"id":"two","type":"CHARGE","reference":"intent","amount":"1000"}]}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
			})}
			gateway := NewLawPayHTTP("https://lawpay.invalid/v1", "synthetic", client, time.Minute)
			tx, err := gateway.TransactionByReference(context.Background(), "intent")
			switch scenario {
			case "found":
				if err != nil || calls != 2 || tx.ID != "original" || tx.Reference != "intent" || tx.AmountCents != 1000 {
					t.Fatalf("found: %+v %v calls=%d", tx, err, calls)
				}
			case "absent":
				if !NotFound(err) {
					t.Fatalf("absence: %v", err)
				}
			default:
				if err == nil || NotFound(err) {
					t.Fatalf("unsafe negative search result: %v", err)
				}
			}
		})
	}
}
