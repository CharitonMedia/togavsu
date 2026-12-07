package marketplace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStripeAsyncPayment(t *testing.T) {
	e := newEnv(t)
	_ = e.author("Fee", "fee@example.test")
	secret := filepath.Join(e.dir, "webhook")
	if err := os.WriteFile(secret, []byte("synthetic-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	configure(t, e, func(c *Config) { c.FeeMode = "stripe"; c.StripeWebhookSecretFile = secret })
	aid := snapshot(e).Authors[0].ID
	if err := e.m.commit(func(st *State) error {
		st.Checkouts = append(st.Checkouts, Checkout{ID: "checkout", SessionID: "session", AuthorID: aid, Mode: "stripe", AmountCents: 2000, Currency: "usd"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	event := func(id, kind, status, session string) error {
		raw, _ := json.Marshal(map[string]any{"id": id, "type": kind, "data": map[string]any{"object": map[string]any{"id": session, "client_reference_id": aid, "payment_status": status, "amount_total": 2000, "currency": "usd", "metadata": map[string]string{"checkout_id": "checkout"}}}})
		return e.m.StripeWebhook(stripeSignature("synthetic-secret", raw, e.now), raw)
	}
	if err := event("pending", "checkout.session.completed", "unpaid", "session"); err != nil {
		t.Fatal(err)
	}
	if snapshot(e).Authors[0].FeePaid {
		t.Fatal("unpaid completion paid author")
	}
	if err := event("bad", "checkout.session.async_payment_succeeded", "paid", "wrong"); err != nil {
		t.Fatal("unrelated async checkout must be acknowledged", err)
	}
	if snapshot(e).Authors[0].FeePaid || snapshot(e).Checkouts[0].Completed {
		t.Fatal("unrelated async checkout paid author")
	}
	if err := event("paid", "checkout.session.async_payment_succeeded", "paid", "session"); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Authors[0].FeePaid || !snapshot(e).Checkouts[0].Completed {
		t.Fatal("async success ignored")
	}
}
