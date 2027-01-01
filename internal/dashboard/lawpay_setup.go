package dashboard

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const (
	keyWebhookToken = "lawpay.webhook_token"
	keyCoreTrust    = "lawpay.core_trust_account"
	builtInLawPay   = "lawpay"
)

// lawPayNeeds are the settings built-in LawPay can't charge a consultation fee or an
// invoice without.
var lawPayNeeds = []string{"lawpay.secret_key", "lawpay.public_key", "lawpay.operating_account"}

// lawPaySetup is what the Payments tab says about built-in LawPay above its settings: the
// address to paste into LawPay, what is saved and what is still missing.
type lawPaySetup struct {
	WebhookURL     string
	BuiltIn        bool
	Saved, Missing string
	// TrustOff is set until online trust deposits have both of their accounts.
	TrustOff bool
	CanCheck bool
}

// webhookToken is the secret in LawPay's webhook address. Togavsu makes it the first time
// an admin opens the Payments tab, so the address is there before anything is typed.
// ponytail: ceiling: one lock in one process keeps two first visits from making two
// tokens. Upgrade path: a put-if-absent in the settings store. Trigger: a second core.
func (h *Handler) webhookToken(ctx context.Context, p domain.Principal) (string, error) {
	h.tokenMu.Lock()
	defer h.tokenMu.Unlock()
	token, err := h.Svc.d.Settings.Get(ctx, keyWebhookToken)
	if err != nil || token != "" || demo.Enabled {
		return token, err
	}
	token = rand.Text()
	_, err = h.Svc.d.Settings.Set(ctx, keyWebhookToken, token, p)
	return token, err
}

func (h *Handler) lawPaySetup(r *http.Request, p domain.Principal) (*lawPaySetup, error) {
	ctx := r.Context()
	token, err := h.webhookToken(ctx, p)
	if err != nil {
		return nil, err
	}
	out := &lawPaySetup{CanCheck: h.CheckLawPay != nil}
	if token != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		out.WebhookURL = scheme + "://" + r.Host + "/hooks/lawpay?" + url.Values{"token": {token}}.Encode()
	}
	processor, err := h.Svc.d.Settings.Get(ctx, "payments.processor")
	if err != nil {
		return nil, err
	}
	out.BuiltIn = processor == builtInLawPay
	var saved, missing []string
	for _, key := range lawPayNeeds {
		value, err := h.Svc.d.Settings.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if value == "" {
			missing = append(missing, settings.MessageLabel(key))
		} else {
			saved = append(saved, settings.MessageLabel(key))
		}
	}
	out.Saved, out.Missing = andList(saved), andList(missing)
	for _, key := range []string{"lawpay.trust_account", keyCoreTrust} {
		value, err := h.Svc.d.Settings.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		out.TrustOff = out.TrustOff || value == ""
	}
	return out, nil
}

// andList writes names as people do: "a", "a and b", "a, b and c".
func andList(names []string) string {
	if len(names) == 0 {
		return ""
	}
	first, last := names[:len(names)-1], names[len(names)-1]
	if len(first) == 0 {
		return last
	}
	return strings.Join(first, ", ") + " and " + last
}

// trustChoices lists the active trust accounts by name, keeping a stored one that is no
// longer active so that saving another setting doesn't drop it.
func (h *Handler) trustChoices(ctx context.Context, p domain.Principal, stored string) ([]PaymentProcessorChoice, error) {
	out := []PaymentProcessorChoice{{Label: "None"}}
	accounts, err := h.TrustAccounts(ctx, p)
	if err != nil {
		return nil, err
	}
	out = append(out, accounts...)
	for _, c := range out {
		if c.ID == stored {
			return out, nil
		}
	}
	return append(out, PaymentProcessorChoice{ID: stored, Label: "An account that isn't active"}), nil
}

const paymentsTab = "/admin?tab=" + settings.TabPayments

// webhookAddressPost makes a new webhook address, for when the old one got out.
func (h *Handler) webhookAddressPost(r *http.Request, p domain.Principal) (string, string, error) {
	if err := admin(p); err != nil {
		return paymentsTab, "", err
	}
	if demo.Enabled {
		return paymentsTab, "", domain.Forbidden(demo.Locked)
	}
	if _, err := h.Svc.d.Settings.Set(r.Context(), keyWebhookToken, rand.Text(), p); err != nil {
		return paymentsTab, "", settingErr(keyWebhookToken, err)
	}
	return paymentsTab, "Made a new webhook address. Paste it into LawPay now, because the old one has stopped working.", nil
}

// checkLawPayPost asks LawPay whether it knows the saved key and operating account.
func (h *Handler) checkLawPayPost(r *http.Request, p domain.Principal) (string, string, error) {
	if err := admin(p); err != nil {
		return paymentsTab, "", err
	}
	if h.CheckLawPay == nil {
		return paymentsTab, "", domain.NotFound("LawPay")
	}
	notice, err := h.CheckLawPay(r.Context(), p)
	return paymentsTab, notice, err
}
