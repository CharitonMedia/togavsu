package core

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// chargeResponse is stored inside the ordinary idempotency result so problem
// responses replay with their original content type as well as status and body.
type chargeResponse struct {
	ContentType string `json:"content_type"`
	Data        string `json:"data"`
	Attempt     string `json:"attempt,omitempty"`
}

// idempotentCharge commits a reservation BEFORE calling LawPay. Charge and record
// then run outside that transaction: a failed ledger/payment write must not erase
// the reservation or its missed-charge diagnostics. If the process or result write
// fails, the reservation refuses another charge; it never asserts payment success.
func (a *App) idempotentCharge(w http.ResponseWriter, r *http.Request, p domain.Principal, op string, raw []byte, charge func(http.ResponseWriter)) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		charge(w)
		return
	}
	attempt, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	reservation := chargeResponse{ContentType: "application/json", Data: `{"code":"payment_outcome_unknown","error":"Payment outcome is not confirmed. Please contact the firm before attempting another payment."}`, Attempt: string(attempt)}
	res, replay, err := a.idempotentTx(r.Context(), p, op, key, raw, func(context.Context) (idemResult, error) {
		return idemResult{Status: http.StatusConflict, Body: reservation}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if !replay {
		recorded := httptest.NewRecorder()
		charge(recorded)
		response := chargeResponse{ContentType: recorded.Header().Get("Content-Type"), Data: recorded.Body.String()}
		// Cancellation after a gateway approval must not discard its stored response.
		// If persistence is unavailable the committed reservation still blocks a charge.
		out, _ := json.Marshal(response)
		before, _ := json.Marshal(reservation)
		// The primary key permits at most one reservation; RETURNING also makes
		// a missing reservation an error.
		var savedKey string
		saveErr := a.Pool.QueryRowContext(context.WithoutCancel(r.Context()), `UPDATE core_idempotency SET status=$1,response=$2 WHERE actor=$3 AND operation=$4 AND idem_key=$5 AND response=$6 RETURNING idem_key`, recorded.Code, string(out), idempotencyActor(p), op, key, string(before)).Scan(&savedKey)
		if saveErr != nil {
			log.Printf("LawPay idempotency result not saved: operation=%s error=%v; reservation retained", op, saveErr)
		}
		for k, values := range recorded.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(recorded.Body.Bytes())
		return
	}
	data, err := json.Marshal(res.Body)
	var response chargeResponse
	if err == nil {
		err = json.Unmarshal(data, &response)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", response.ContentType)
	w.WriteHeader(res.Status)
	_, _ = w.Write([]byte(response.Data))
}
