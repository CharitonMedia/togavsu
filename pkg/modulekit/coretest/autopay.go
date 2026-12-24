package coretest

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// Invoice autopay fixtures (batch 3 PRD 5.7) for the client-portal module. The stand-in
// LawPay answers 8am's scheduled charge calls (POST /charges/{id}/schedule, GET and PATCH
// /recurring/charges/{id}, GET /recurring/charges/{id}/occurrences), so the core's real
// autopay code schedules, cancels and reads charges here. Nothing runs by itself: a test
// decides each charge with RunScheduled and records it with PollAutopay.

// LawPayScheduledCharge is one charge the core scheduled from an earlier charge.
type LawPayScheduledCharge struct {
	ID          string
	ChargeID    string // the earlier charge whose card or bank account it charges
	AmountCents int64
	Start       string // the date it charges, 2006-01-02
	Status      string // ACTIVE, COMPLETED or CANCELED, as 8am spells them
	// Outcome is "", "paid" or "failed" once RunScheduled has decided it.
	Outcome       string
	TransactionID string
}

// scheduleOne is the single occurrence, interval and attempt of an autopay charge.
const (
	_ = iota
	scheduleOne
)

type lawPaySchedules struct {
	byID  map[string]*LawPayScheduledCharge
	order []string
	idem  map[string]string // idempotency key to schedule id
}

// Scheduled lists the scheduled charges in the order the core made them.
func (l *LawPay) Scheduled() []LawPayScheduledCharge {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LawPayScheduledCharge, 0, len(l.sched.order))
	for _, id := range l.sched.order {
		out = append(out, *l.sched.byID[id])
	}
	return out
}

// RunScheduled charges one scheduled charge as LawPay would on its date: paid true makes
// a completed transaction, false a failed attempt. It reports whether the charge exists
// and was still active. Call PollAutopay to have the core record the result.
func (l *LawPay) RunScheduled(id string, paid bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.sched.byID[id]
	if !ok || s.Status != adapters.RecurringActive {
		return false
	}
	s.Status, s.Outcome = adapters.RecurringCompleted, "failed"
	if paid {
		s.Outcome, s.TransactionID = "paid", s.ID+"-charge"
	}
	return true
}

// PollAutopay has the core read every scheduled autopay charge from the stand-in and
// record what it finds, as its timer does.
func (c *Core) PollAutopay() {
	c.T.Helper()
	if err := c.app.Billing.PollAutopay(context.Background()); err != nil {
		c.T.Fatal(err)
	}
}

// ConfigureTrust points built-in LawPay at the stand-in with a trust account, so the
// client can pay a trust deposit in the portal and tick the autopay box. It returns the
// core trust account LawPay deposits go to.
func (l *LawPay) ConfigureTrust() string {
	l.core.T.Helper()
	l.Configure()
	acct := l.core.Admin.Must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "IOLTA", "iolta": true, "last_four": "4242"})
	id, _ := acct.JSON["id"].(string)
	for k, v := range map[string]string{"lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": id} {
		l.core.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	return id
}

func (s *LawPayScheduledCharge) wire() map[string]any {
	next := ""
	if s.Status == adapters.RecurringActive {
		next = s.Start
	}
	return map[string]any{"id": s.ID, "status": s.Status, "account_id": "synthetic-trust", "amount": s.AmountCents, "max_occurrences": scheduleOne,
		"next_payment": next, "schedule": map[string]any{"start": s.Start, "interval_unit": adapters.IntervalMonth, "interval_delay": scheduleOne}, "method": map[string]string{"type": "card"}}
}

// serveScheduled answers the scheduled charge calls. It reports whether r was one.
func (l *LawPay) serveScheduled(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/charges/") && strings.HasSuffix(path, "/schedule"):
		l.schedule(w, r, strings.TrimSuffix(strings.TrimPrefix(path, "/charges/"), "/schedule"))
	case strings.HasPrefix(path, "/recurring/charges/"):
		id, occurrences := strings.CutSuffix(strings.TrimPrefix(path, "/recurring/charges/"), "/occurrences")
		l.mu.Lock()
		defer l.mu.Unlock()
		s, ok := l.sched.byID[id]
		if !ok {
			return false // not a scheduled charge, so the next handler answers it
		}
		switch {
		case r.Method == http.MethodGet && occurrences:
			list := []map[string]any{}
			if s.Outcome != "" {
				o := map[string]any{"id": "oc-" + s.ID, "status": "FAILED", "due_date": s.Start, "attempts": scheduleOne, "amount": s.AmountCents, "transactions": []any{}}
				if s.Outcome == "paid" {
					o["status"], o["transactions"] = "PAID", []map[string]string{{"id": s.TransactionID, "status": "COMPLETED"}}
				}
				list = append(list, o)
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(s.wire())
		case r.Method == http.MethodPatch:
			var body struct {
				Status string `json:"status"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Status != adapters.RecurringCancelled || s.Status == adapters.RecurringCompleted {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"code": "invalid_request", "message": "Only an active scheduled charge can be cancelled."}}})
				return true
			}
			s.Status = adapters.RecurringCancelled
			_ = json.NewEncoder(w).Encode(s.wire())
		default:
			http.NotFound(w, r)
		}
	default:
		return false
	}
	return true
}

func (l *LawPay) schedule(w http.ResponseWriter, r *http.Request, chargeID string) {
	var body struct {
		Amount   json.RawMessage `json:"amount"`
		Schedule struct {
			Start string `json:"start"`
		} `json:"schedule"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	amount, err := adapters.ParseCentsJSON(body.Amount)
	l.mu.Lock()
	defer l.mu.Unlock()
	key := r.Header.Get(adapters.IdempotencyHeader)
	if id, ok := l.sched.idem[key]; ok && key != "" {
		_ = json.NewEncoder(w).Encode(l.sched.byID[id].wire())
		return
	}
	known := false
	for i := range l.charges {
		if "synthetic-lawpay-"+strconv.Itoa(i+1) == chargeID {
			known = true
		}
	}
	if !known || err != nil || amount < scheduleOne || body.Schedule.Start == "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"code": "invalid_request", "message": "The request was invalid."}}})
		return
	}
	if l.sched.byID == nil {
		l.sched.byID, l.sched.idem = map[string]*LawPayScheduledCharge{}, map[string]string{}
	}
	s := &LawPayScheduledCharge{ID: "synthetic-scheduled-" + strconv.Itoa(len(l.sched.order)+1), ChargeID: chargeID, AmountCents: amount, Start: body.Schedule.Start, Status: adapters.RecurringActive}
	l.sched.byID[s.ID] = s
	l.sched.order = append(l.sched.order, s.ID)
	if key != "" {
		l.sched.idem[key] = s.ID
	}
	_ = json.NewEncoder(w).Encode(s.wire())
}

// RefuseInserts makes the core's database refuse every insert into the core table whose
// new row matches when (an SQL condition on NEW), as a failed write at that step would.
// The func it returns lets those inserts through again, as the test's cleanup does.
func (c *Core) RefuseInserts(table, when string) func() {
	c.T.Helper()
	return c.refuse("INSERT", table, when)
}

// RefuseUpdates is RefuseInserts for updates: the core's database refuses every update of
// the core table whose new row matches when.
func (c *Core) RefuseUpdates(table, when string) func() {
	c.T.Helper()
	return c.refuse("UPDATE", table, when)
}

// SetPartyRole writes a matter party's role straight to the core's practice store, with
// no check. The core refuses to move a client to another role while money on the matter
// depends on them, so a test that needs a payer who is no longer the matter's client,
// as an install that made the change before that check may hold one, sets it this way.
func (c *Core) SetPartyRole(party, role string) {
	c.T.Helper()
	ctx := context.Background()
	row, err := c.app.Store.Party(ctx, domain.ID(party))
	if err != nil {
		c.T.Fatalf("read party %s: %v", party, err)
	}
	row.Role = role
	if err := c.app.Store.UpdateParty(ctx, row); err != nil {
		c.T.Fatalf("set party role: %v", err)
	}
}

func (c *Core) refuse(op, table, when string) func() {
	c.T.Helper()
	ctx := context.Background()
	trigger := "synthetic_refuse_" + table
	if op != "INSERT" {
		trigger = "synthetic_refuse_" + strings.ToLower(op) + "_" + table
	}
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION core.synthetic_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic refused write'; END $$`,
		`CREATE TRIGGER ` + trigger + ` BEFORE ` + op + ` ON core.` + table + ` FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION core.synthetic_refuse()`,
	} {
		if _, err := c.app.Pool.ExecContext(ctx, q); err != nil {
			c.T.Fatal(err)
		}
	}
	allow := func() {
		if _, err := c.app.Pool.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+trigger+` ON core.`+table); err != nil {
			c.T.Error(err)
		}
	}
	c.T.Cleanup(allow)
	return allow
}
