package coretest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// LawPay is a local TLS LawPay API. It approves by default; Decline changes the
// next and subsequent charges until Approve is called. It never contacts LawPay.
type LawPay struct {
	mu      sync.Mutex
	server  *httptest.Server
	decline bool
	charges []LawPayCharge
	sched   lawPaySchedules
	core    *Core
	// recurring holds the recurring charges payment plans set up (plans.go).
	recurring []*LawPayRecurring
}
type LawPayCharge struct {
	AccountID string `json:"account_id"`
	TokenID   string `json:"method"`
	Amount    string `json:"amount"`
	// Recurring is set when the charge also sets up a payment plan's recurring charge.
	Recurring *LawPayRecurringElement `json:"recurring,omitempty"`
}

func newLawPay(c *Core) *LawPay {
	l := &LawPay{core: c}
	l.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if l.serveScheduled(w, r) || l.serveRecurring(w, r) {
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/merchant" {
			_ = json.NewEncoder(w).Encode(map[string]any{"merchant_accounts": []map[string]any{
				{"id": "synthetic-operating", "name": "Operating", "trust_account": false},
				{"id": "synthetic-trust", "name": "Trust", "trust_account": true}}})
			return
		}
		if r.Method != "POST" || r.URL.Path != "/charges" {
			http.NotFound(w, r)
			return
		}
		var charge LawPayCharge
		if err := json.NewDecoder(r.Body).Decode(&charge); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.charges = append(l.charges, charge)
		if l.decline {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"code": "card_declined", "message": "Synthetic card declined"}}})
			return
		}
		answer := map[string]any{"id": "synthetic-lawpay-" + strconv.Itoa(len(l.charges)), "type": "CHARGE", "status": "COMPLETED", "account_id": charge.AccountID, "amount": charge.Amount, "method": map[string]string{"type": "card"}}
		if charge.Recurring != nil {
			answer["recurring_charge_id"] = l.startRecurring(charge.AccountID, charge.TokenID, "", *charge.Recurring)
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	c.T.Cleanup(l.server.Close)
	return l
}

// Configure points built-in LawPay at this stand-in. Fees remain admin settings.
func (l *LawPay) Configure() {
	l.core.T.Helper()
	for k, v := range map[string]string{"lawpay.api_url": l.server.URL, "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-operating"} {
		l.core.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
}

// SetConsultFees changes core's admin settings. A module can keep its earlier
// expected_amount_cents and assert consult_fee_changed with no new Charges.
func (l *LawPay) SetConsultFees(standard, emergency int64, enabled bool) {
	l.core.T.Helper()
	for key, value := range map[string]any{"lawpay.consult_fee_cents": standard, "lawpay.emergency_fee_cents": emergency, "lawpay.consult_fee_enabled": enabled} {
		l.core.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
}
func (l *LawPay) Approve() { l.mu.Lock(); defer l.mu.Unlock(); l.decline = false }
func (l *LawPay) Decline() { l.mu.Lock(); defer l.mu.Unlock(); l.decline = true }
func (l *LawPay) Charges() []LawPayCharge {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]LawPayCharge(nil), l.charges...)
}
func (l *LawPay) gateway(base, secret string) adapters.LawPay {
	return adapters.NewLawPayHTTP(base, secret, l.server.Client())
}
