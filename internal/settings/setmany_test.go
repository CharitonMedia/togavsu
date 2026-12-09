package settings_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestSetManyChecksEveryValueBeforeWriting covers the admin page's one Save per tab:
// one bad value refuses the whole batch with an error for that key and writes nothing;
// a good batch writes every changed value and audits each one with old and new values.
func TestSetManyChecksEveryValueBeforeWriting(t *testing.T) {
	ctx := context.Background()
	mem := settings.NewMemory()
	audit := &recordAudit{}
	reg, err := settings.New(mem, audit)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.SetMany(ctx, []settings.Update{
		{Key: "billing.payment_terms_days", Value: "45"},
		{Key: "billing.time_increment_minutes", Value: "7"},
		{Key: "billing.grace_period_days", Value: "ten"},
	}, actor())
	var fe settings.FieldErrors
	if !errors.As(err, &fe) || len(fe) != 2 || fe["billing.time_increment_minutes"] == nil || fe["billing.grace_period_days"] == nil {
		t.Fatalf("want two field errors, got %v", err)
	}
	if !errors.Is(fe["billing.time_increment_minutes"], settings.ErrInvalid) {
		t.Fatalf("field error should wrap ErrInvalid: %v", fe["billing.time_increment_minutes"])
	}
	if got, _ := reg.Get(ctx, "billing.payment_terms_days"); got != "30" || len(audit.changes) != 0 {
		t.Fatalf("a refused batch wrote %q with %d audits", got, len(audit.changes))
	}
	changes, err := reg.SetMany(ctx, []settings.Update{
		{Key: "billing.payment_terms_days", Value: "45"},
		{Key: "billing.time_increment_minutes", Value: "6"},
		{Key: "practice.case_number_examples", Value: `["23AR-CV00825","2026-CV-1"]`},
	}, actor())
	if err != nil {
		t.Fatal(err)
	}
	// The unchanged increment is not a change; the examples also write derived patterns.
	if len(changes) != 3 || len(audit.changes) != 3 {
		t.Fatalf("changes %+v audits %d", changes, len(audit.changes))
	}
	if changes[0].Key != "billing.payment_terms_days" || changes[0].Old != "30" || changes[0].New != "45" {
		t.Fatalf("payment terms change %+v", changes[0])
	}
	if changes[2].Key != "practice.case_number_patterns" {
		t.Fatalf("derived patterns not written: %+v", changes)
	}
	if _, err := reg.SetMany(ctx, []settings.Update{{Key: "billing.payment_terms_days", Value: "60"}}, domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleStaff}}); !errors.Is(err, settings.ErrForbidden) {
		t.Fatalf("staff batch: %v", err)
	}
}

func TestSameValueAcrossSpellings(t *testing.T) {
	def := func(key string) settings.Definition {
		for _, d := range settings.Definitions() {
			if d.Key == key {
				return d
			}
		}
		t.Fatalf("no %s", key)
		return settings.Definition{}
	}
	cases := []struct {
		key, a, b string
		same      bool
	}{
		{"security.idle_timeout", "12h", "12h0m0s", true},
		{"billing.default_hourly_rate_cents", "150", "150.00", true},
		{"billing.default_hourly_rate_cents", "150", "150.01", false},
		{"lawpay.consult_fee_cents", "17500", "17500", true},
		{"lawpay.consult_fee_cents", "17500", "175.00", false},
		{"modules.staff_banner_order", `["a", "b"]`, `["a","b"]`, true},
		{"modules.staff_banner_order", `["a","b"]`, `["b","a"]`, false},
		{"firm.name", "A", "a", false},
	}
	for _, c := range cases {
		if got := settings.SameValue(def(c.key), c.a, c.b); got != c.same {
			t.Errorf("SameValue(%s, %q, %q) = %v", c.key, c.a, c.b, got)
		}
	}
}

// TestMoneyPlain covers the $ field: whole-cent settings show and take dollars while
// storing cents; decimal money settings store the typed amount as dollars and cents.
func TestMoneyPlain(t *testing.T) {
	var fee, rate settings.Definition
	for _, d := range settings.Definitions() {
		switch d.Key {
		case "lawpay.consult_fee_cents":
			fee = d
		case "billing.default_hourly_rate_cents":
			rate = d
		}
	}
	for _, d := range settings.Definitions() {
		if d.Kind == settings.KindCents && settings.PlainOf(d) != settings.PlainMoney {
			t.Errorf("%s is money but not shown with a $ field", d.Key)
		}
	}
	if got := settings.MoneyInput(fee, "17500"); got != "175.00" {
		t.Fatalf("fee input %q", got)
	}
	if got := settings.DisplayPlain(fee, fee.Default); got != "$175.00" {
		t.Fatalf("fee display %q", got)
	}
	if got := settings.DisplayPlain(rate, rate.Default); got != "$0.00" {
		t.Fatalf("rate display %q", got)
	}
	for typed, want := range map[string]string{"$1,750": "175000", "175.5": "17550", " 175.00 ": "17500"} {
		got, err := settings.ParsePlainForm(fee, url.Values{"value": {typed}})
		if err != nil || got != want {
			t.Errorf("fee %q stored %q %v, want %q", typed, got, err, want)
		}
	}
	if got, err := settings.ParsePlainForm(rate, url.Values{"value": {"$350"}}); err != nil || got != "350.00" {
		t.Fatalf("rate stored %q %v", got, err)
	}
	if _, err := settings.ParsePlainForm(rate, url.Values{"value": {"12.345"}}); !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("three decimals accepted: %v", err)
	}
}

// TestWholeCentsTakesDollars keeps API callers that send a dollar amount working for a
// money setting stored in whole cents: "175.00" is stored as "17500", and a whole
// number is still read as cents.
func TestWholeCentsTakesDollars(t *testing.T) {
	ctx := context.Background()
	reg, err := settings.New(settings.NewMemory(), &recordAudit{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ in, stored string }{{"200.50", "20050"}, {"175.00", "17500"}, {"30000", "30000"}} {
		if _, err := reg.Set(ctx, "lawpay.consult_fee_cents", c.in, actor()); err != nil {
			t.Fatalf("set %q: %v", c.in, err)
		}
		if got, _ := reg.Get(ctx, "lawpay.consult_fee_cents"); got != c.stored {
			t.Fatalf("%q stored as %q, want %q", c.in, got, c.stored)
		}
	}
	if _, err := reg.Set(ctx, "lawpay.consult_fee_cents", "1.234", actor()); !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("1.234 accepted: %v", err)
	}
	changes, err := reg.SetMany(ctx, []settings.Update{{Key: "lawpay.min_deposit_cents", Value: "2.50"}}, actor())
	if err != nil || len(changes) != 1 || changes[0].New != "250" {
		t.Fatalf("batch dollars: %+v %v", changes, err)
	}
}

// TestHelpLinesFollowLayoutRule6 holds the admin page's layout rule 6: the line under
// each setting is one short sentence or two (15 words at most; detail goes in More),
// and a count of days shows "days" beside its box.
func TestHelpLinesFollowLayoutRule6(t *testing.T) {
	const maxWords = 15
	for _, d := range settings.Definitions() {
		if n := len(strings.Fields(d.Help)); n > maxWords {
			t.Errorf("%s help is %d words; move the detail into More: %q", d.Key, n, d.Help)
		}
		if strings.Contains(d.Help+d.More, "—") {
			t.Errorf("%s help has an em dash", d.Key)
		}
		countsDays := strings.HasSuffix(d.Key, "_days") || strings.Contains(d.Key, ".days_")
		if d.Kind == settings.KindInt && countsDays && d.Suffix != "days" {
			t.Errorf("%s counts days but shows %q beside its box", d.Key, d.Suffix)
		}
	}
	if got := settings.MessageLabel("modules.service_call_limit.getNote"); got != "per-minute limit for Read a note" {
		t.Errorf("module call limit named %q in messages", got)
	}
}
