package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	testSecret = "synthetic-secret"
	testToken  = "tok_test_card_placeholder"
)

// fixedNow is 9 PM on 2026-12-09 in Testcounty (America/Chicago), already 2026-12-10 in UTC.
var fixedNow = time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)

func chicago(t *testing.T) *time.Location {
	t.Helper()
	z, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skipf("no zone data: %v", err)
	}
	return z
}

type seen struct {
	method, path, key string
	body              map[string]any
}

// local8am serves canned 8am answers on loopback and records each request. The client's
// transport refuses any host other than this server.
func local8am(t *testing.T, answer func(seen) (int, string)) (*LawPayHTTP, *[]seen) {
	t.Helper()
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != testSecret || pass != "" {
			t.Errorf("wrong Basic auth on %s %s", r.Method, r.URL.Path)
		}
		s := seen{method: r.Method, path: r.URL.Path, key: r.Header.Get(IdempotencyHeader)}
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("content type %q", r.Header.Get("Content-Type"))
			}
			if err := json.Unmarshal(raw, &s.body); err != nil {
				t.Errorf("body %s: %v", raw, err)
			}
		}
		got = append(got, s)
		code, body := answer(s)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != base.Host {
			return nil, fmt.Errorf("outside host refused: %s", r.URL.Host)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	g := NewLawPayHTTP(srv.URL+"/v1", testSecret, client)
	g.Zone, g.Now = chicago(t), func() time.Time { return fixedNow }
	return g, &got
}

const recurringJSON = `{"id":"rc_1","status":"ACTIVE","account_id":"trust_acct","description":"Plan for 2026-0001",
"amount":10000,"max_amount":"110000","total_amount":0,"max_occurrences":11,"total_occurrences":0,"next_payment":"2026-12-10",
"schedule":{"start":"2026-12-10","interval_unit":"month","interval_delay":1},"method":{"type":"CARD","number":"************1111"}}`

var monthly = Schedule{Start: "2026-12-10", IntervalUnit: IntervalMonth, IntervalDelay: 1}

func wantRecurring(t *testing.T, r Recurring) {
	t.Helper()
	want := Recurring{ID: "rc_1", Status: RecurringActive, AccountID: "trust_acct", Description: "Plan for 2026-0001", MethodType: "card",
		NextPayment: "2026-12-10", AmountCents: 10000, MaxAmountCents: 110000, MaxOccurrences: 11, Schedule: monthly}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("recurring\n got %+v\nwant %+v", r, want)
	}
}

func jsonEqual(t *testing.T, got map[string]any, want string) {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, w) {
		g, _ := json.Marshal(got)
		t.Fatalf("body\n got %s\nwant %s", g, want)
	}
}

// PLN-03: the down payment charge carries 8am's recurring element with the schedule,
// max_occurrences and max_amount, and the answer names the recurring charge.
func TestChargeWithRecurringElementPLN03(t *testing.T) {
	g, got := local8am(t, func(seen) (int, string) {
		return 200, `{"id":"ch_1","type":"CHARGE","status":"COMPLETED","account_id":"trust_acct","amount":"10000","method":{"type":"card"},"recurring_charge_id":"rc_1"}`
	})
	tx, err := g.Charge(context.Background(), ChargeRequest{AccountID: "trust_acct", TokenID: testToken, AmountCents: 10000, IdempotencyKey: "key-1",
		Recurring: &RecurringElement{Description: "Plan for 2026-0001", AmountCents: 10000, Schedule: monthly, MaxOccurrences: 11, MaxAmountCents: 110000}})
	if err != nil || tx.ID != "ch_1" || tx.RecurringChargeID != "rc_1" || tx.AmountCents != 10000 {
		t.Fatalf("charge %+v %v", tx, err)
	}
	s := (*got)[0]
	if s.method != "POST" || s.path != "/v1/charges" || s.key != "key-1" {
		t.Fatalf("request %+v", s)
	}
	jsonEqual(t, s.body, `{"amount":"10000","account_id":"trust_acct","method":"`+testToken+`","recurring":{"description":"Plan for 2026-0001",
		"amount":"10000","schedule":{"start":"2026-12-10","interval_unit":"MONTH","interval_delay":1},"max_occurrences":11,"max_amount":"110000"}}`)
}

// A charge without the recurring element keeps the existing body and sends no key.
func TestPlainChargeBodyUnchanged(t *testing.T) {
	g, got := local8am(t, func(seen) (int, string) {
		return 200, `{"id":"ch_1","type":"CHARGE","status":"COMPLETED","amount":"500"}`
	})
	tx, err := g.Charge(context.Background(), ChargeRequest{AccountID: "op", TokenID: testToken, AmountCents: 500})
	if err != nil || tx.RecurringChargeID != "" {
		t.Fatalf("%+v %v", tx, err)
	}
	if s := (*got)[0]; s.key != "" {
		t.Fatalf("key sent %q", s.key)
	}
	jsonEqual(t, (*got)[0].body, `{"amount":"500","account_id":"op","method":"`+testToken+`"}`)
}

// Each recurring and scheduled call sends 8am's method, path, body and idempotency key and
// reads 8am's recurring charge answer.
func TestRecurringCallsUse8amShapes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, method, path, key, body string
		call                          func(*LawPayHTTP) (Recurring, error)
	}{
		{"CreateRecurring", "POST", "/v1/recurring/charges", "k-create",
			`{"description":"Plan for 2026-0001","account_id":"trust_acct","amount":"10000","method":"` + testToken + `",
			"schedule":{"start":"2026-12-10","interval_unit":"MONTH","interval_delay":1},"max_occurrences":11,"max_amount":"110000","reference":"plan-1"}`,
			func(g *LawPayHTTP) (Recurring, error) {
				return g.CreateRecurring(ctx, RecurringRequest{Description: "Plan for 2026-0001", AccountID: "trust_acct", TokenID: testToken, Reference: "plan-1",
					AmountCents: 10000, Schedule: monthly, MaxOccurrences: 11, MaxAmountCents: 110000, IdempotencyKey: "k-create"})
			}},
		{"GetRecurring", "GET", "/v1/recurring/charges/rc_1", "", "", func(g *LawPayHTTP) (Recurring, error) { return g.GetRecurring(ctx, "rc_1") }},
		{"UpdateRecurringMethod", "PATCH", "/v1/recurring/charges/rc_1", "k-method", `{"method":"` + testToken + `"}`,
			func(g *LawPayHTTP) (Recurring, error) {
				return g.UpdateRecurringMethod(ctx, "rc_1", testToken, "k-method")
			}},
		{"UpdateRecurringSchedule", "PATCH", "/v1/recurring/charges/rc_1", "k-schedule",
			`{"schedule":{"start":"2026-12-24","interval_unit":"WEEK","interval_delay":2}}`,
			func(g *LawPayHTTP) (Recurring, error) {
				return g.UpdateRecurringSchedule(ctx, "rc_1", Schedule{Start: "2026-12-24", IntervalUnit: IntervalWeek, IntervalDelay: 2}, "k-schedule")
			}},
		{"CancelRecurring", "PATCH", "/v1/recurring/charges/rc_1", "k-cancel", `{"status":"CANCELED"}`,
			func(g *LawPayHTTP) (Recurring, error) { return g.CancelRecurring(ctx, "rc_1", "k-cancel") }},
		{"ScheduleFromCharge", "POST", "/v1/charges/ch_1/schedule", "k-sched",
			`{"amount":"75000","schedule":{"start":"2026-12-10","interval_unit":"MONTH","interval_delay":1},"max_occurrences":1}`,
			func(g *LawPayHTTP) (Recurring, error) {
				return g.ScheduleFromCharge(ctx, ScheduleRequest{ChargeID: "ch_1", AmountCents: 75000, Schedule: monthly, MaxOccurrences: 1, IdempotencyKey: "k-sched"})
			}},
		{"GetScheduled", "GET", "/v1/recurring/charges/rc_1", "", "", func(g *LawPayHTTP) (Recurring, error) { return g.GetScheduled(ctx, "rc_1") }},
		{"CancelScheduled", "PATCH", "/v1/recurring/charges/rc_1", "k-cs", `{"status":"CANCELED"}`,
			func(g *LawPayHTTP) (Recurring, error) { return g.CancelScheduled(ctx, "rc_1", "k-cs") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, got := local8am(t, func(seen) (int, string) { return 200, recurringJSON })
			r, err := tc.call(g)
			if err != nil {
				t.Fatal(err)
			}
			wantRecurring(t, r)
			if len(*got) != 1 {
				t.Fatalf("%d requests", len(*got))
			}
			s := (*got)[0]
			if s.method != tc.method || s.path != tc.path || s.key != tc.key {
				t.Fatalf("request %s %s key %q", s.method, s.path, s.key)
			}
			if tc.body == "" {
				if s.body != nil {
					t.Fatalf("unexpected body %v", s.body)
				}
				return
			}
			jsonEqual(t, s.body, tc.body)
		})
	}
}

// ListOccurrences reads id, amount, status, due date, attempts and the charged transaction.
func TestListOccurrencesReadsTransactionOnceCharged(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		list := `[{"id":"oc_1","amount":10000,"status":"PAID","due_date":"2026-12-10","attempts":1,"transactions":[{"id":"tx_f","status":"FAILED"},{"id":"tx_1","status":"COMPLETED"}]},
		{"id":"oc_2","amount":"10000","status":"failed","due_date":"2027-01-10","attempts":2,"transactions":[{"id":"tx_d","status":"FAILED"}]},
		{"id":"oc_3","amount":10000,"status":"PENDING","due_date":"2027-02-10","attempts":0}]`
		if wrap {
			list = `{"data":` + list + `}`
		}
		g, got := local8am(t, func(seen) (int, string) { return 200, list })
		occ, err := g.ListOccurrences(context.Background(), "rc_1")
		if err != nil {
			t.Fatal(err)
		}
		want := []Occurrence{
			{ID: "oc_1", Status: OccurrencePaid, DueDate: "2026-12-10", TransactionID: "tx_1", AmountCents: 10000, Attempts: 1},
			{ID: "oc_2", Status: OccurrenceFailed, DueDate: "2027-01-10", AmountCents: 10000, Attempts: 2},
			{ID: "oc_3", Status: OccurrencePending, DueDate: "2027-02-10", AmountCents: 10000},
		}
		if !reflect.DeepEqual(occ, want) {
			t.Fatalf("occurrences\n got %+v\nwant %+v", occ, want)
		}
		if s := (*got)[0]; s.method != "GET" || s.path != "/v1/recurring/charges/rc_1/occurrences" {
			t.Fatalf("request %+v", s)
		}
	}
}

// A paid occurrence with no amount, or a null one, reads as zero cents, which the core
// treats as no confirmed amount: it posts nothing for it (recordAutopayPaid).
func TestListOccurrencesReadsAbsentAmountAsZero(t *testing.T) {
	list := `[{"id":"oc_1","status":"PAID","due_date":"2026-12-10","attempts":1,"transactions":[{"id":"tx_1","status":"COMPLETED"}]},
	{"id":"oc_2","amount":null,"status":"PAID","due_date":"2027-01-10","attempts":1,"transactions":[{"id":"tx_2","status":"COMPLETED"}]}]`
	g, _ := local8am(t, func(seen) (int, string) { return 200, list })
	occ, err := g.ListOccurrences(context.Background(), "rc_1")
	if err != nil {
		t.Fatal(err)
	}
	want := []Occurrence{
		{ID: "oc_1", Status: OccurrencePaid, DueDate: "2026-12-10", TransactionID: "tx_1", Attempts: 1},
		{ID: "oc_2", Status: OccurrencePaid, DueDate: "2027-01-10", TransactionID: "tx_2", Attempts: 1},
	}
	if !reflect.DeepEqual(occ, want) {
		t.Fatalf("occurrences\n got %+v\nwant %+v", occ, want)
	}
}

// Every new call maps 8am's errors the way Charge does: the first message and code with
// the HTTP status, or the compact body with code unknown.
func TestRecurringCallsMapProviderErrors(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*LawPayHTTP) error{
		"Charge": func(g *LawPayHTTP) error {
			_, err := g.Charge(ctx, ChargeRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Recurring: &RecurringElement{AmountCents: 1, Schedule: monthly}})
			return err
		},
		"CreateRecurring": func(g *LawPayHTTP) error {
			_, err := g.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: monthly})
			return err
		},
		"GetRecurring":    func(g *LawPayHTTP) error { _, err := g.GetRecurring(ctx, "rc_1"); return err },
		"ListOccurrences": func(g *LawPayHTTP) error { _, err := g.ListOccurrences(ctx, "rc_1"); return err },
		"UpdateRecurringMethod": func(g *LawPayHTTP) error {
			_, err := g.UpdateRecurringMethod(ctx, "rc_1", testToken, "k")
			return err
		},
		"UpdateRecurringSchedule": func(g *LawPayHTTP) error {
			_, err := g.UpdateRecurringSchedule(ctx, "rc_1", monthly, "k")
			return err
		},
		"CancelRecurring": func(g *LawPayHTTP) error { _, err := g.CancelRecurring(ctx, "rc_1", "k"); return err },
		"ScheduleFromCharge": func(g *LawPayHTTP) error {
			_, err := g.ScheduleFromCharge(ctx, ScheduleRequest{ChargeID: "ch_1", AmountCents: 1, Schedule: monthly, MaxOccurrences: 1})
			return err
		},
		"GetScheduled":    func(g *LawPayHTTP) error { _, err := g.GetScheduled(ctx, "sc_1"); return err },
		"CancelScheduled": func(g *LawPayHTTP) error { _, err := g.CancelScheduled(ctx, "sc_1", "k"); return err },
	}
	for name, call := range calls {
		for _, tc := range []struct {
			status        int
			body          string
			code, message string
		}{
			{422, `{"messages":[{"code":"card_declined","message":"Synthetic decline"}]}`, "card_declined", "The card or bank account was declined."},
			{404, `{"messages":[{"code":"not_found","message":"Not found"}]}`, "not_found", "LawPay has no record of it."},
			{422, `{"messages":[{"code":"synthetic_new_code","message":"Synthetic"}]}`, "unknown", "LawPay refused the request."},
			{500, `{"error": "synthetic outage"}`, "unknown", "LawPay refused the request."},
			{502, `<html>bad gateway</html>`, "unknown", "LawPay refused the request."},
		} {
			t.Run(fmt.Sprintf("%s/%d", name, tc.status), func(t *testing.T) {
				g, _ := local8am(t, func(seen) (int, string) { return tc.status, tc.body })
				var le *LawPayError
				if err := call(g); !errors.As(err, &le) || le.HTTPStatus != tc.status || le.Code != tc.code || le.Message != tc.message {
					t.Fatalf("got %#v", err)
				}
			})
		}
	}
}

// 8am won't start a schedule on the day it's made: today or earlier in the firm's time
// zone is refused before any request. At fixedNow it is still 2026-12-09 in Chicago.
func TestScheduleStartingTodayIsRefusedBeforeCalling8am(t *testing.T) {
	ctx := context.Background()
	g, got := local8am(t, func(seen) (int, string) { return 200, recurringJSON })
	for _, tc := range []struct {
		s    Schedule
		want error
	}{
		{Schedule{Start: "2026-12-09", IntervalUnit: IntervalMonth, IntervalDelay: 1}, ErrStartTooSoon},
		{Schedule{Start: "2026-12-01", IntervalUnit: IntervalWeek, IntervalDelay: 1}, ErrStartTooSoon},
		{Schedule{Start: "12/10/2026", IntervalUnit: IntervalWeek, IntervalDelay: 1}, ErrStartDate},
		{Schedule{Start: "2026-12-10", IntervalUnit: "YEAR", IntervalDelay: 1}, ErrInterval},
		{Schedule{Start: "2026-12-10", IntervalUnit: IntervalDay, IntervalDelay: 0}, ErrInterval},
	} {
		errs := []error{}
		_, err := g.Charge(ctx, ChargeRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Recurring: &RecurringElement{AmountCents: 1, Schedule: tc.s}})
		errs = append(errs, err)
		_, err = g.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: tc.s})
		errs = append(errs, err)
		_, err = g.UpdateRecurringSchedule(ctx, "rc_1", tc.s, "k")
		errs = append(errs, err)
		_, err = g.ScheduleFromCharge(ctx, ScheduleRequest{ChargeID: "ch_1", AmountCents: 1, Schedule: tc.s, MaxOccurrences: 1})
		errs = append(errs, err)
		for i, err := range errs {
			var api *domain.APIError
			if !errors.Is(err, tc.want) || !errors.As(err, &api) || api.Code != domain.CodeValidation {
				t.Fatalf("%+v call %d: %v", tc.s, i, err)
			}
		}
	}
	if len(*got) != 0 {
		t.Fatalf("8am was called %d times", len(*got))
	}
	// 2026-12-10 is tomorrow in Chicago, though it is already today in UTC.
	if _, err := g.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: monthly}); err != nil {
		t.Fatal(err)
	}
	if CheckStart("2026-12-10", fixedNow, nil) != ErrStartTooSoon {
		t.Fatal("a nil zone is UTC, where 2026-12-10 is today")
	}
}

// The demo build answers every schedule call with ErrNotSupported.
func TestDemoHasNoSchedules(t *testing.T) {
	ctx := context.Background()
	var d LawPay = Demo{}
	_, e1 := d.CreateRecurring(ctx, RecurringRequest{})
	_, e2 := d.GetRecurring(ctx, "x")
	_, e3 := d.ListOccurrences(ctx, "x")
	_, e4 := d.UpdateRecurringMethod(ctx, "x", "t", "k")
	_, e5 := d.UpdateRecurringSchedule(ctx, "x", Schedule{}, "k")
	_, e6 := d.CancelRecurring(ctx, "x", "k")
	_, e7 := d.ScheduleFromCharge(ctx, ScheduleRequest{})
	_, e8 := d.GetScheduled(ctx, "x")
	_, e9 := d.CancelScheduled(ctx, "x", "k")
	for i, err := range []error{e1, e2, e3, e4, e5, e6, e7, e8, e9} {
		if !errors.Is(err, ErrNotSupported) {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	if !strings.Contains(ErrNotSupported.Error(), "doesn't support payment plans") {
		t.Fatal(ErrNotSupported)
	}
}

// PLN-13: no answer or error from the new calls carries the secret key or the hosted
// fields token, even when 8am echoes the method back.
func TestRecurringAnswersCarryNoSecretOrTokenPLN13(t *testing.T) {
	echo := strings.Replace(recurringJSON, `"method":{"type":"CARD","number":"************1111"}`, `"method":{"type":"CARD","token":"`+testToken+`"}`, 1)
	g, _ := local8am(t, func(seen) (int, string) { return 200, echo })
	ctx := context.Background()
	var out []any
	r1, _ := g.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: monthly})
	r2, _ := g.UpdateRecurringMethod(ctx, "rc_1", testToken, "k")
	r3, _ := g.GetRecurring(ctx, "rc_1")
	out = append(out, r1, r2, r3)
	dump := fmt.Sprintf("%#v", out)
	for _, secret := range []string{testSecret, testToken, "1111"} {
		if strings.Contains(dump, secret) {
			t.Fatalf("answer holds %q: %s", secret, dump)
		}
	}
	gErr, _ := local8am(t, func(seen) (int, string) {
		return 422, `{"messages":[{"code":"invalid_request","message":"Synthetic invalid schedule"}]}`
	})
	_, err := gErr.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: monthly})
	if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("error %v", err)
	}
}

// PLN-13: an error answer from 8am that quotes a card number, a bank account and routing
// number, or a Hosted Fields token, in its message, its code or anywhere else in its body,
// leaves none of them in the error: its Error text, its code, its message or its fields.
// Only a known code and the HTTP status are kept.
func TestLawPayErrorsKeepNoProviderWordsPLN13(t *testing.T) {
	const card, account, routing = "4242818175753939", "60718293045", "091300159"
	typed := "card " + card + " account " + account + " routing " + routing + " token " + testToken
	for _, tc := range []struct {
		name, body, code string
	}{
		{"message", `{"messages":[{"code":"card_declined","message":"Declined: ` + typed + `"}]}`, "card_declined"},
		{"code", `{"messages":[{"code":"` + card + `_` + testToken + `","message":"` + typed + `"}]}`, UnknownCode},
		{"second message", `{"messages":[{"code":"invalid_request","message":"Bad"},{"code":"` + account + `","message":"` + typed + `"}]}`, "invalid_request"},
		{"other body", `{"error":"` + typed + `","echo":{"number":"` + card + `","routing_number":"` + routing + `"}}`, UnknownCode},
		{"not json", `Synthetic outage ` + typed, UnknownCode},
	} {
		for name, call := range everyCall() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				g, _ := local8am(t, func(seen) (int, string) { return http.StatusUnprocessableEntity, tc.body })
				err := call(g)
				var le *LawPayError
				if !errors.As(err, &le) || le.HTTPStatus != http.StatusUnprocessableEntity || le.Code != tc.code || le.SafeCode() != tc.code || le.Message != le.SafeMessage() {
					t.Fatalf("got %#v", err)
				}
				dump := fmt.Sprintf("%v %+v %#v %s %s %s", err, le, le, err.Error(), le.Code, le.Message)
				for _, secret := range []string{card, account, routing, testToken, testSecret} {
					if strings.Contains(dump, secret) {
						t.Fatalf("error holds %q: %s", secret, dump)
					}
				}
			})
		}
	}
	// A fake or a test can put anything in the fields; SafeCode, SafeMessage and Error
	// still quote none of it.
	forged := &LawPayError{HTTPStatus: http.StatusPaymentRequired, Code: "card_" + card, Message: typed}
	if forged.SafeCode() != UnknownCode || strings.Contains(forged.Error()+forged.SafeMessage(), card) || strings.Contains(forged.Error()+forged.SafeMessage(), testToken) {
		t.Fatalf("forged error: %s / %s", forged.Error(), forged.SafeMessage())
	}
}

// everyCall runs each of the ten calls once with a known id, token and key.
func everyCall() map[string]func(*LawPayHTTP) error {
	ctx := context.Background()
	return map[string]func(*LawPayHTTP) error{
		"Charge": func(g *LawPayHTTP) error {
			_, err := g.Charge(ctx, ChargeRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, IdempotencyKey: "k",
				Recurring: &RecurringElement{AmountCents: 1, Schedule: monthly, MaxOccurrences: 11, MaxAmountCents: 110000}})
			return err
		},
		"CreateRecurring": func(g *LawPayHTTP) error {
			_, err := g.CreateRecurring(ctx, RecurringRequest{AccountID: "a", TokenID: testToken, AmountCents: 1, Schedule: monthly, IdempotencyKey: "k"})
			return err
		},
		"GetRecurring":    func(g *LawPayHTTP) error { _, err := g.GetRecurring(ctx, "rc_1"); return err },
		"ListOccurrences": func(g *LawPayHTTP) error { _, err := g.ListOccurrences(ctx, "rc_1"); return err },
		"UpdateRecurringMethod": func(g *LawPayHTTP) error {
			_, err := g.UpdateRecurringMethod(ctx, "rc_1", testToken, "k")
			return err
		},
		"UpdateRecurringSchedule": func(g *LawPayHTTP) error {
			_, err := g.UpdateRecurringSchedule(ctx, "rc_1", monthly, "k")
			return err
		},
		"CancelRecurring": func(g *LawPayHTTP) error { _, err := g.CancelRecurring(ctx, "rc_1", "k"); return err },
		"ScheduleFromCharge": func(g *LawPayHTTP) error {
			_, err := g.ScheduleFromCharge(ctx, ScheduleRequest{ChargeID: "ch_1", AmountCents: 1, Schedule: monthly, MaxOccurrences: 1, IdempotencyKey: "k"})
			return err
		},
		"GetScheduled":    func(g *LawPayHTTP) error { _, err := g.GetScheduled(ctx, "sc_1"); return err },
		"CancelScheduled": func(g *LawPayHTTP) error { _, err := g.CancelScheduled(ctx, "sc_1", "k"); return err },
	}
}

// PLN-13: an unclear outcome on every call. The transport fails either before the request
// leaves or after 8am has it and the answer is lost. Either way the caller gets the transport
// error, never a LawPayError or a result, and the error holds no secret key or token. The
// adapter never sends the call a second time.
func TestEveryCallUnclearOutcomePLN13(t *testing.T) {
	for name, call := range everyCall() {
		for _, mode := range []string{"before", "lost"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				var reached atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reached.Add(1)
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, recurringJSON)
				}))
				t.Cleanup(srv.Close)
				base, _ := url.Parse(srv.URL)
				var sent int
				client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host != base.Host {
						return nil, fmt.Errorf("outside host refused: %s", r.URL.Host)
					}
					sent++
					if mode == "lost" {
						resp, err := http.DefaultTransport.RoundTrip(r)
						if err != nil {
							return nil, err
						}
						resp.Body.Close()
					}
					return nil, errors.New("synthetic connection reset")
				})}
				g := NewLawPayHTTP(srv.URL+"/v1", testSecret, client)
				g.Zone, g.Now = chicago(t), func() time.Time { return fixedNow }
				err := call(g)
				var le *LawPayError
				if err == nil || errors.As(err, &le) || !strings.Contains(err.Error(), "synthetic connection reset") {
					t.Fatalf("got %#v", err)
				}
				for _, secret := range []string{testSecret, testToken, base64.StdEncoding.EncodeToString([]byte(testSecret + ":"))} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("error holds %q: %v", secret, err)
					}
				}
				var wantReached int32
				if mode == "lost" {
					wantReached = 1
				}
				if sent != 1 || reached.Load() != wantReached {
					t.Fatalf("sent %d reached %d", sent, reached.Load())
				}
			})
		}
	}
}
