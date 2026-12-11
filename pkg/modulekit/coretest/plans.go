package coretest

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Payment plan fixtures (batch 3 PRD 5.1 to 5.6 and 5.10) for module suites, such as the
// client portal's plan list and links. They drive the real core endpoints; the LawPay
// stand-in answers the recurring charge calls of LawPay's published API.

// LawPayRecurring is one recurring charge the LawPay stand-in holds.
type LawPayRecurring struct {
	ID             string             `json:"id"`
	Status         string             `json:"status"`
	AccountID      string             `json:"account_id"`
	Amount         string             `json:"amount"`
	MaxOccurrences int                `json:"max_occurrences"`
	Schedule       LawPaySchedule     `json:"schedule"`
	Reference      string             `json:"reference"`
	Occurrences    []LawPayOccurrence `json:"-"`
	method         string
}

// LawPaySchedule is a recurring charge's schedule, as LawPay's API spells it.
type LawPaySchedule struct {
	Start         string `json:"start"`
	IntervalUnit  string `json:"interval_unit"`
	IntervalDelay int    `json:"interval_delay"`
}

// LawPayRecurringElement is the recurring part of a charge that sets up a plan along with
// its down payment.
type LawPayRecurringElement struct {
	Amount         string         `json:"amount"`
	Schedule       LawPaySchedule `json:"schedule"`
	MaxOccurrences int            `json:"max_occurrences"`
}

// startRecurring adds a recurring charge; the caller holds l.mu.
func (l *LawPay) startRecurring(account, method, reference string, e LawPayRecurringElement) string {
	rec := &LawPayRecurring{ID: "synthetic-recurring-" + strconv.Itoa(len(l.recurring)+1), Status: "ACTIVE", AccountID: account,
		Amount: e.Amount, MaxOccurrences: e.MaxOccurrences, Schedule: e.Schedule, Reference: reference, method: method}
	l.recurring = append(l.recurring, rec)
	return rec.ID
}

// LawPayOccurrence is one charge of a recurring charge.
type LawPayOccurrence struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	DueDate       string `json:"due_date"`
	Amount        string `json:"amount"`
	TransactionID string `json:"-"`
}

// serveRecurring answers POST and GET /recurring/charges, GET .../occurrences and PATCH
// /recurring/charges/{id}. It reports whether the request was one of these.
func (l *LawPay) serveRecurring(w http.ResponseWriter, r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/recurring/charges")
	if !ok {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if rest == "" && r.Method == http.MethodPost {
		var in struct {
			LawPayRecurringElement
			AccountID string `json:"account_id"`
			Method    string `json:"method"`
			Reference string `json:"reference"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		if l.decline {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"code": "card_declined", "message": "Synthetic card declined"}}})
			return true
		}
		l.startRecurring(in.AccountID, in.Method, in.Reference, in.LawPayRecurringElement)
		writeRecurring(w, l.recurring[len(l.recurring)-1])
		return true
	}
	id, occurrences := strings.CutSuffix(strings.TrimPrefix(rest, "/"), "/occurrences")
	var rec *LawPayRecurring
	for _, x := range l.recurring {
		if x.ID == id {
			rec = x
		}
	}
	if rec == nil {
		http.NotFound(w, r)
		return true
	}
	switch {
	case occurrences && r.Method == http.MethodGet:
		list := make([]map[string]any, 0, len(rec.Occurrences))
		for _, o := range rec.Occurrences {
			row := map[string]any{"id": o.ID, "status": o.Status, "due_date": o.DueDate, "amount": o.Amount, "transactions": []map[string]string{}}
			if o.TransactionID != "" {
				row["transactions"] = []map[string]string{{"id": o.TransactionID, "status": "COMPLETED"}}
			}
			list = append(list, row)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
	case !occurrences && r.Method == http.MethodGet:
		writeRecurring(w, rec)
	case !occurrences && r.Method == http.MethodPatch:
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		if status, ok := in["status"].(string); ok {
			rec.Status = status
		}
		if method, ok := in["method"].(string); ok {
			rec.method = method
		}
		writeRecurring(w, rec)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
	return true
}

func writeRecurring(w http.ResponseWriter, rec *LawPayRecurring) {
	_ = json.NewEncoder(w).Encode(map[string]any{"id": rec.ID, "status": rec.Status, "account_id": rec.AccountID, "amount": rec.Amount,
		"max_occurrences": rec.MaxOccurrences, "total_occurrences": len(rec.Occurrences), "schedule": rec.Schedule, "method": map[string]string{"type": "card"}})
}

// Recurring returns the recurring charges payment plans set up, oldest first.
func (l *LawPay) Recurring() []LawPayRecurring {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LawPayRecurring, 0, len(l.recurring))
	for _, r := range l.recurring {
		out = append(out, *r)
	}
	return out
}

// ChargeInstallment has LawPay charge recurring charge id's next installment, paid or
// failed, due on dueOn. CheckPaymentPlans then records it.
func (l *LawPay) ChargeInstallment(id, dueOn string, paid bool) {
	l.core.T.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, rec := range l.recurring {
		if rec.ID != id {
			continue
		}
		n := strconv.Itoa(len(rec.Occurrences) + 1)
		o := LawPayOccurrence{ID: id + "-occurrence-" + n, Status: "FAILED", DueDate: dueOn, Amount: rec.Amount}
		if paid {
			o.Status, o.TransactionID = "PAID", id+"-charge-"+n
		}
		rec.Occurrences = append(rec.Occurrences, o)
		return
	}
	l.core.T.Fatalf("coretest: no LawPay recurring charge %s", id)
}

// EnablePaymentPlans points built-in LawPay at the stand-in with trust and operating
// accounts and a core trust account, so payment plans show and can be authorized.
func (c *Core) EnablePaymentPlans() {
	c.T.Helper()
	c.LawPay.Configure()
	account := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "Plan IOLTA", "iolta": true, "last_four": "4242"})
	var row struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(account.Body), &row); err != nil || row.ID == "" {
		c.T.Fatalf("coretest: trust account: %v %s", err, account.Body)
	}
	for k, v := range map[string]string{"lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": row.ID} {
		c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
}

// PaymentPlan is the core's answer for one plan, as GET /api/v1/payment-plans/{id} gives it.
type PaymentPlan struct {
	ID               string `json:"id"`
	MatterID         string `json:"matter_id"`
	PayerContactID   string `json:"payer_contact_id"`
	Status           string `json:"status"`
	TotalCents       int64  `json:"total_cents"`
	DownPaymentCents int64  `json:"down_payment_cents"`
	InstallmentCents int64  `json:"installment_cents"`
	InstallmentCount int    `json:"installment_count"`
	Interval         string `json:"interval"`
	FirstOn          string `json:"first_on"`
	Destination      string `json:"destination"`
	RecurringID      string `json:"recurring_id"`
	// Raw is the whole JSON answer.
	Raw map[string]any `json:"-"`
}

func (c *Core) plan(body string) PaymentPlan {
	c.T.Helper()
	var p PaymentPlan
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		c.T.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body), &p.Raw); err != nil {
		c.T.Fatal(err)
	}
	return p
}

// OfferPaymentPlan has the attorney offer a trust payment plan on matter to payer
// (a contact id), the way New payment plan on the Billing tab does. firstOn is a
// YYYY-MM-DD date after today; interval is week, two_weeks or month. The offered email
// goes through system mail.
func (c *Core) OfferPaymentPlan(matter, payer string, totalCents, downCents int64, count int, interval, firstOn string) PaymentPlan {
	c.T.Helper()
	body := map[string]any{"matter_id": matter, "payer_contact_id": payer, "total_cents": totalCents, "down_payment_cents": downCents,
		"installment_count": count, "interval": interval, "first_on": firstOn, "destination": "trust"}
	key, err := domain.NewID()
	if err != nil {
		c.T.Fatal(err)
	}
	r := c.Attorney.Do("POST", "/api/v1/payment-plans", body, "Idempotency-Key", "coretest-plan-"+string(key))
	if r.Code != http.StatusCreated {
		c.T.Fatalf("coretest: offer payment plan: %d %s", r.Code, r.Body)
	}
	return c.plan(r.Body)
}

// AuthorizePaymentPlan authorizes plan id as who (the client, or staff by phone) with a
// synthetic Hosted Fields token, the way the portal page does.
func (c *Core) AuthorizePaymentPlan(who *User, id string) PaymentPlan {
	c.T.Helper()
	key, err := domain.NewID()
	if err != nil {
		c.T.Fatal(err)
	}
	r := who.Do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": "synthetic-token", "authorize": true}, "Idempotency-Key", "coretest-authorize-"+string(key))
	if r.Code != http.StatusOK {
		c.T.Fatalf("coretest: authorize payment plan: %d %s", r.Code, r.Body)
	}
	return c.plan(r.Body)
}

// GetPaymentPlan reads plan id as who.
func (c *Core) GetPaymentPlan(who *User, id string) PaymentPlan {
	c.T.Helper()
	return c.plan(who.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+id, nil).Body)
}

// ModulePaymentPlan reads plan id with module's own token, outside every wall, the way a
// texting module finds a plan's payer and checks its status before sending a plan notice.
// The answer holds only the plan's id, matter, payer and status; Raw shows what came back.
// module needs payments:read; a plan on a walled matter fails the test.
func (c *Core) ModulePaymentPlan(module, id string) PaymentPlan {
	c.T.Helper()
	return c.plan(c.ModuleClient(module).Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+id, nil).Body)
}

// CheckPaymentPlans runs the core's plan check now, the way the timer does, and returns
// how many running plans it read from LawPay.
func (c *Core) CheckPaymentPlans() int {
	c.T.Helper()
	n, err := c.app.Billing.PollPlans(context.Background())
	if err != nil {
		c.T.Fatal(err)
	}
	return n
}
