package marketplace

// Registration checkout follows Chariton Media's raw Stripe form and webhook pattern.
import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Checkout struct {
	ID          string    `json:"id"`
	AuthorID    string    `json:"author_id"`
	SessionID   string    `json:"session_id"`
	Mode        string    `json:"mode"`
	AmountCents int64     `json:"amount_cents"`
	Currency    string    `json:"currency"`
	Completed   bool      `json:"completed"`
	CreatedAt   time.Time `json:"created_at"`
}

func (m *Market) Fee(ctx context.Context, a Author) (string, error) {
	cfg := m.config()
	if cfg.FeeMode == "off" || cfg.AuthorFeeCents == 0 {
		return "", invalid("fee", "the registration fee is disabled")
	}
	id, err := randomText()
	if err != nil {
		return "", err
	}
	checkout := Checkout{ID: id, AuthorID: a.ID, Mode: cfg.FeeMode, AmountCents: cfg.AuthorFeeCents, Currency: cfg.AuthorFeeCurrency, CreatedAt: m.now()}
	err = m.commit(func(st *State) error {
		current := findAuthor(st, a.ID)
		if current == nil {
			return ErrUnauthorized
		}
		if current.Banned {
			return ErrAuthorBanned
		}
		if current.FeePaid {
			return ErrConflict
		}
		st.Checkouts = append(st.Checkouts, checkout)
		return nil
	})
	if err != nil {
		return "", err
	}
	address := strings.TrimRight(cfg.PublicURL, "/") + "/fee/" + id
	if cfg.FeeMode == "dummy" {
		return address, nil
	}
	secret, err := readSecret(cfg.StripeSecretFile)
	if err != nil {
		return "", err
	}
	if secret == "" {
		return "", errors.New("Stripe secret is empty")
	}
	values := url.Values{"mode": {"payment"}, "client_reference_id": {a.ID}, "line_items[0][price_data][currency]": {cfg.AuthorFeeCurrency}, "line_items[0][price_data][unit_amount]": {strconv.FormatInt(cfg.AuthorFeeCents, 10)}, "line_items[0][price_data][product_data][name]": {"Togavsu marketplace author registration"}, "line_items[0][quantity]": {"1"}, "metadata[checkout_id]": {id}, "success_url": {address}, "cancel_url": {address}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.StripeURL, "/")+"/v1/checkout/sessions", strings.NewReader(values.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Idempotency-Key", id)
	req.Header.Set("Stripe-Version", "2025-03-31.basil")
	res, err := m.client().Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, cfg.MaxJSONBytes)).Decode(&out) != nil || out.ID == "" || out.URL == "" {
		return "", errors.New("Stripe checkout unavailable")
	}
	err = m.commit(func(st *State) error {
		for i := range st.Checkouts {
			if st.Checkouts[i].ID == id {
				st.Checkouts[i].SessionID = out.ID
				return nil
			}
		}
		return ErrNotFound
	})
	return out.URL, err
}
func (m *Market) Checkout(id string) (Checkout, error) {
	var out Checkout
	err := ErrNotFound
	m.read(func(st *State) {
		for _, c := range st.Checkouts {
			if c.ID == id {
				out = c
				err = nil
			}
		}
	})
	return out, err
}
func (m *Market) PayDummy(id, card string) error {
	if m.config().FeeMode != "dummy" {
		return ErrNotFound
	}
	if strings.NewReplacer(" ", "", "-", "").Replace(card) != "4242424242424242" {
		return invalid("card", "test payment declined")
	}
	return m.commit(func(st *State) error {
		for i := range st.Checkouts {
			c := &st.Checkouts[i]
			if c.ID == id && c.Mode == "dummy" {
				a := findAuthor(st, c.AuthorID)
				if a == nil {
					return ErrNotFound
				}
				if a.Banned {
					return ErrAuthorBanned
				}
				c.Completed = true
				a.FeePaid = true
				return nil
			}
		}
		return ErrNotFound
	})
}

// VerifyStripe verifies timestamp.raw-body HMAC with any v1 signature, as in the seller.
func VerifyStripe(secret, header string, body []byte, now time.Time, skew time.Duration) error {
	var stamp string
	var signatures []string
	for _, part := range strings.Split(header, ",") {
		pair := strings.SplitN(part, "=", 2)
		if len(pair) != 2 {
			continue
		}
		switch pair[0] {
		case "t":
			stamp = pair[1]
		case "v1":
			signatures = append(signatures, pair[1])
		}
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || secret == "" {
		return errors.New("webhook signature invalid")
	}
	diff := now.Sub(time.Unix(seconds, 0))
	if diff < 0 {
		diff = -diff
	}
	if diff > skew {
		return errors.New("webhook timestamp outside configured skew")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	for _, sig := range signatures {
		raw, e := hex.DecodeString(sig)
		if e == nil && hmac.Equal(raw, expected) {
			return nil
		}
	}
	return errors.New("webhook signature invalid")
}
func (m *Market) StripeWebhook(header string, body []byte) error {
	cfg := m.config()
	if cfg.FeeMode != "stripe" {
		return ErrNotFound
	}
	secret, err := readSecret(cfg.StripeWebhookSecretFile)
	if err != nil {
		return err
	}
	if VerifyStripe(secret, header, body, m.now(), dur("s", cfg.StripeWebhookSkewSeconds)) != nil {
		return ErrUnauthorized
	}
	var event struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &event) != nil || event.ID == "" {
		// A verified payload without an event ID cannot be counted or applied.
		return nil
	}
	return m.commit(func(st *State) error {
		if slices.Contains(st.StripeEvents, event.ID) {
			return nil
		}
		if event.Type == "checkout.session.completed" || event.Type == "checkout.session.async_payment_succeeded" {
			var v struct {
				ID                string `json:"id"`
				ClientReferenceID string `json:"client_reference_id"`
				PaymentStatus     string `json:"payment_status"`
				AmountTotal       int64  `json:"amount_total"`
				Currency          string `json:"currency"`
				Metadata          struct {
					CheckoutID string `json:"checkout_id"`
				} `json:"metadata"`
			}
			// Other products on this Stripe account may use different payloads.
			if json.Unmarshal(event.Data.Object, &v) == nil && v.Metadata.CheckoutID != "" {
				for i := range st.Checkouts {
					c := &st.Checkouts[i]
					if c.ID == v.Metadata.CheckoutID && c.Mode == "stripe" && c.SessionID != "" && c.SessionID == v.ID && c.AuthorID == v.ClientReferenceID {
						if v.AmountTotal != c.AmountCents || !strings.EqualFold(v.Currency, c.Currency) {
							return invalid("event", "checkout payment mismatch")
						}
						a := findAuthor(st, c.AuthorID)
						if a == nil {
							break
						}
						if v.PaymentStatus == "paid" {
							a.FeePaid = true
							c.Completed = true
							if a.Banned {
								m.queueMail(st, m.cfg.OperatorEmail, "Banned marketplace author completed registration fee", fmt.Sprintf("Banned author %s completed the registration fee (checkout %s, Stripe session %s). The ban remains in force and publishing stays blocked. Decide whether to return this registration payment in the Stripe dashboard.", a.ID, c.ID, c.SessionID))
							}
						}
						// Keep only matched marketplace events. Payloads and other
						// products' event IDs never enter durable dedupe state.
						st.StripeEvents = append(st.StripeEvents, event.ID)
						if st.StripeEventCheckouts == nil {
							st.StripeEventCheckouts = map[string]string{}
						}
						st.StripeEventCheckouts[event.ID] = c.ID
						return nil
					}
				}
			}
		}
		return nil
	})
}
