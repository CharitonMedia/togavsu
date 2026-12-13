package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func stripeWebhookEnv(t *testing.T) (*env, author, Author) {
	t.Helper()
	e := newEnv(t)
	login := e.author("Payer", "payer@example.test")
	a, err := e.m.Author(login.token)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(e.dir, "webhook-secret")
	if err := os.WriteFile(secret, []byte("synthetic-webhook-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	configure(t, e, func(c *Config) { c.FeeMode = "stripe"; c.StripeWebhookSecretFile = secret })
	if err := e.m.commit(func(st *State) error {
		st.Checkouts = append(st.Checkouts, Checkout{ID: "checkout", AuthorID: a.ID, SessionID: "session", Mode: "stripe", AmountCents: 2000, Currency: "usd", CreatedAt: e.now})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clearMail(t, e)
	return e, login, a
}

func stripeWebhookObject(a Author) map[string]any {
	return map[string]any{"id": "session", "client_reference_id": a.ID, "payment_status": "paid", "amount_total": 2000, "currency": "usd", "metadata": map[string]string{"checkout_id": "checkout"}}
}

func postStripeWebhook(t *testing.T, e *env, id, kind string, object any, validSignature bool) resp {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"id": id, "type": kind, "data": map[string]any{"object": object}})
	if err != nil {
		t.Fatal(err)
	}
	secret := "synthetic-webhook-secret"
	if !validSignature {
		secret = "wrong-secret"
	}
	req := httptest.NewRequest("POST", "/v1/stripe/webhook", strings.NewReader(string(raw)))
	req.Header.Set("Stripe-Signature", stripeSignature(secret, raw, e.now))
	s, err := NewServer(e.m, e.m.config(), opToken, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return resp{code: w.Code, body: w.Body.Bytes()}
}

func TestMKT10StripeUnrelatedEventsAreAcknowledgedOnce(t *testing.T) {
	for _, kind := range []string{"checkout.session.completed", "checkout.session.async_payment_succeeded"} {
		for _, reason := range []string{"unknown checkout", "missing checkout_id", "missing metadata", "other session", "other author", "unsupported type", "other object shape"} {
			t.Run(kind+"/"+reason, func(t *testing.T) {
				e, _, a := stripeWebhookEnv(t)
				object := stripeWebhookObject(a)
				switch reason {
				case "unknown checkout":
					object["metadata"] = map[string]string{"checkout_id": "another-product"}
				case "missing checkout_id":
					object["metadata"] = map[string]string{}
				case "missing metadata":
					delete(object, "metadata")
				case "other session":
					object["id"] = "another-session"
				case "other author":
					object["client_reference_id"] = "another-author"
				}
				eventKind := kind
				var payload any = object
				if reason == "unsupported type" {
					eventKind = "invoice.paid"
					payload = map[string]any{"metadata": []string{"another-product"}}
				}
				if reason == "other object shape" {
					payload = "another-product"
				}
				before := snapshot(e)
				expectCode(t, postStripeWebhook(t, e, "ignored", eventKind, payload, true), 200, "")
				after := snapshot(e)
				if !reflect.DeepEqual(before, after) {
					t.Fatal("unrelated event changed marketplace state")
				}
				expectCode(t, postStripeWebhook(t, e, "ignored", eventKind, payload, true), 200, "")
				if !reflect.DeepEqual(after, snapshot(e)) {
					t.Fatal("repeat changed state")
				}

			})
		}
	}
}

func TestMKT10StripeBannedAuthorPaymentRecordedAndEmailedOnce(t *testing.T) {
	for _, kind := range []string{"checkout.session.completed", "checkout.session.async_payment_succeeded"} {
		t.Run(kind, func(t *testing.T) {
			e, login, a := stripeWebhookEnv(t)
			if err := e.m.commit(func(st *State) error { e.m.ban(st, a.ID, "", "", "operator ban"); return nil }); err != nil {
				t.Fatal(err)
			}
			before := snapshot(e)
			object := stripeWebhookObject(a)
			expectCode(t, postStripeWebhook(t, e, "banned-paid", kind, object, true), 200, "")
			st := snapshot(e)
			wantAuthor := before.Authors[0]
			wantAuthor.FeePaid = true
			wantCheckout := before.Checkouts[0]
			wantCheckout.Completed = true
			if !reflect.DeepEqual(st.Authors[0], wantAuthor) || !reflect.DeepEqual(st.Checkouts[0], wantCheckout) || len(st.StripeEvents) != 1 || st.StripeEvents[0] != "banned-paid" {
				t.Fatal("fee or ban state incorrect")
			}
			if len(st.Outbox) != 1 || st.Outbox[0].To != e.m.config().OperatorEmail {
				t.Fatal("one operator email required", st.Outbox)
			}
			msg := st.Outbox[0]
			for _, text := range []string{"Banned author", a.ID, "checkout", "session", "ban remains in force", "publishing stays blocked", "return this registration payment", "Stripe dashboard"} {
				if !strings.Contains(msg.Body, text) {
					t.Fatalf("operator email missing %q: %s", text, msg.Body)
				}
			}
			expectCode(t, postStripeWebhook(t, e, "banned-paid", kind, object, true), 200, "")
			if !reflect.DeepEqual(st, snapshot(e)) {
				t.Fatal("repeat changed state or queued another email")
			}
			// Delivery through the existing operator path happens once, including after restart.
			var sent []Message
			e.m.SetMailSender(func(_ context.Context, msg Message) error { sent = append(sent, msg); return nil })
			if err := e.m.MailTick(context.Background()); err != nil {
				t.Fatal(err)
			}
			cfg := e.m.config()
			reopened, err := Open(e.dir, cfg.AuthorSession(), e.clock)
			if err != nil {
				t.Fatal(err)
			}
			if err := reopened.ApplyConfig(cfg); err != nil {
				t.Fatal(err)
			}
			e.m = reopened
			e.m.SetMailSender(func(_ context.Context, msg Message) error { sent = append(sent, msg); return nil })
			expectCode(t, postStripeWebhook(t, e, "banned-paid", kind, object, true), 200, "")
			if err := e.m.MailTick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 1 || sent[0].ID != msg.ID || len(snapshot(e).Outbox) != 0 {
				t.Fatal("operator email delivered more than once", sent)
			}
			// Use the pre-ban author value as well: publishing checks current ban state.
			if _, err := e.m.Publish(a, Upload{}); !errors.Is(err, ErrAuthorBanned) {
				t.Fatal("paid banned author can publish", err)
			}
			expectCode(t, e.publish(login, pkg(t, "still-banned", "1.0.0"), nil), 401, "unauthenticated")
			if len(snapshot(e).Listings) != 0 || !snapshot(e).Authors[0].Banned || !snapshot(e).Keys[0].Revoked || len(snapshot(e).Tokens) != 0 {
				t.Fatal("ban restrictions changed")
			}
		})
	}
}

func TestMKT10StripeSignatureAndOwnPaymentMismatchStillFail(t *testing.T) {
	for _, kind := range []string{"checkout.session.completed", "checkout.session.async_payment_succeeded"} {
		for _, failure := range []string{"signature", "unrelated bad signature", "amount", "currency"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				e, _, a := stripeWebhookEnv(t)
				object := stripeWebhookObject(a)
				status, code := 400, "validation"
				valid := true
				switch failure {
				case "signature", "unrelated bad signature":
					valid = false
					status = 401
					code = "unauthenticated"
				case "amount":
					object["amount_total"] = 1999
				case "currency":
					object["currency"] = "eur"
				}
				if failure == "unrelated bad signature" {
					delete(object, "metadata")
				}
				before := snapshot(e)
				for i := 0; i < 2; i++ {
					expectCode(t, postStripeWebhook(t, e, "failed", kind, object, valid), status, code)
					if !reflect.DeepEqual(before, snapshot(e)) {
						t.Fatal("failed event changed state or was counted")
					}
				}
				// A rejected event is not counted: a corrected signed event can still pay.
				expectCode(t, postStripeWebhook(t, e, "failed", kind, stripeWebhookObject(a), true), 200, "")
				if !snapshot(e).Authors[0].FeePaid || !snapshot(e).Checkouts[0].Completed {
					t.Fatal("valid payment lost after rejection")
				}
			})
		}
	}
}

func TestMKT06UnrelatedStripeEventsDoNotAccumulate(t *testing.T) {
	e, _, a := stripeWebhookEnv(t)
	own := stripeWebhookObject(a)
	expectCode(t, postStripeWebhook(t, e, "ours", "checkout.session.completed", own, true), 200, "")
	before := snapshot(e)
	for i := 0; i < 100; i++ {
		object := stripeWebhookObject(a)
		object["metadata"] = map[string]string{"checkout_id": "other-product"}
		for n := 0; n < 2; n++ {
			expectCode(t, postStripeWebhook(t, e, fmt.Sprintf("unrelated-%d", i), "checkout.session.completed", object, true), 200, "")
		}
	}
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("unrelated IDs accumulated or changed state")
	}
	cfg := e.m.config()
	e.open()
	if err := e.m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	expectCode(t, postStripeWebhook(t, e, "ours", "checkout.session.completed", own, true), 200, "")
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("own event replay changed state after restart")
	}
	if len(before.StripeEvents) != 1 || before.StripeEventCheckouts["ours"] != "checkout" {
		t.Fatal("own event provenance missing", before.StripeEvents)
	}
}

func TestMKT06StripeLoadPrunesOnlyProvenUnrelatedIDs(t *testing.T) {
	e, _, a := stripeWebhookEnv(t)
	expectCode(t, postStripeWebhook(t, e, "ours", "checkout.session.completed", stripeWebhookObject(a), true), 200, "")
	if err := e.m.commit(func(st *State) error {
		st.StripeEvents = append(st.StripeEvents, "proven-unrelated", "legacy-unknown")
		st.StripeEventCheckouts["proven-unrelated"] = "other-product"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := e.m.config()
	e.open()
	if err := e.m.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	st := snapshot(e)
	if !reflect.DeepEqual(st.StripeEvents, []string{"ours", "legacy-unknown"}) || len(st.StripeEventCheckouts) != 1 {
		t.Fatal("load lost own dedupe or kept proven unrelated event", st.StripeEvents)
	}
	before := snapshot(e)
	expectCode(t, postStripeWebhook(t, e, "legacy-unknown", "checkout.session.completed", stripeWebhookObject(a), true), 200, "")
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("ambiguous legacy event applied twice")
	}
}

func TestMKT10StripeBannedDistinctEventsEachEmailOnce(t *testing.T) {
	e, _, a := stripeWebhookEnv(t)
	if err := e.m.commit(func(st *State) error { e.m.ban(st, a.ID, "", "", "operator ban"); return nil }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"paid-event", "async-event"} {
		for n := 0; n < 2; n++ {
			expectCode(t, postStripeWebhook(t, e, id, "checkout.session.async_payment_succeeded", stripeWebhookObject(a), true), 200, "")
		}
	}
	st := snapshot(e)
	if len(st.StripeEvents) != 2 || len(st.Outbox) != 2 || !st.Authors[0].Banned || !st.Authors[0].FeePaid || !st.Checkouts[0].Completed {
		t.Fatal("distinct own events not counted/emailed exactly once", st)
	}
	for _, msg := range st.Outbox {
		if msg.To != e.m.config().OperatorEmail {
			t.Fatal("wrong email recipient", msg)
		}
	}
}
