package msgraph

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// EventSubscriptionLimit is the longest life Microsoft Graph allows a
// subscription on Outlook events (10,080 minutes, from Graph's subscription
// resource reference). Renew before it runs out.
func EventSubscriptionLimit() time.Duration { return 10080 * time.Minute }

// Subscription is a Graph change-notification subscription.
type Subscription struct {
	ID              string
	Resource        string
	ChangeType      string
	NotificationURL string
	Expires         time.Time
}

type subscriptionWire struct {
	ID                       string `json:"id,omitempty"`
	ChangeType               string `json:"changeType,omitempty"`
	NotificationURL          string `json:"notificationUrl,omitempty"`
	LifecycleNotificationURL string `json:"lifecycleNotificationUrl,omitempty"`
	Resource                 string `json:"resource,omitempty"`
	ExpirationDateTime       string `json:"expirationDateTime"`
	ClientState              string `json:"clientState,omitempty"`
}

func (w subscriptionWire) subscription() (Subscription, error) {
	s := Subscription{ID: w.ID, Resource: w.Resource, ChangeType: w.ChangeType, NotificationURL: w.NotificationURL}
	if w.ExpirationDateTime != "" {
		t, err := time.Parse(time.RFC3339Nano, w.ExpirationDateTime)
		if err != nil {
			return s, &Error{Kind: KindProvider, Plain: "Microsoft sent a subscription Togavsu couldn't read.", cause: err}
		}
		s.Expires = t.UTC()
	}
	return s, nil
}

// SubscriptionInput describes a new subscription to one calendar's events.
type SubscriptionInput struct {
	UserID, CalendarID string
	// NotificationURL is Togavsu's https address for change notifications,
	// built from the firm's public address. Graph checks it with a
	// validationToken request before it creates the subscription.
	NotificationURL string
	// LifecycleNotificationURL is optional; Graph sends reauthorizationRequired,
	// subscriptionRemoved and missed notices there.
	LifecycleNotificationURL string
	// ClientState is the secret Graph echoes on every notification. Make one
	// with NewClientState and keep it in the secret store.
	ClientState string
	Expires     time.Time
}

// NewClientState returns a random clientState for a subscription.
func NewClientState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateSubscription asks for created, updated and deleted notices on one
// calendar's events.
func (c *Client) CreateSubscription(ctx context.Context, in SubscriptionInput) (Subscription, error) {
	p, err := calendarPath(in.UserID, in.CalendarID)
	if err != nil {
		return Subscription{}, err
	}
	u, err := url.Parse(in.NotificationURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Subscription{}, &Error{Kind: KindConfig, Plain: "Push sync needs the firm's public address to start with https://. Set it in Firm settings or turn off calendar.sync_push."}
	}
	if in.ClientState == "" || len(in.ClientState) > 128 {
		return Subscription{}, &Error{Kind: KindConfig, Plain: "A subscription needs a client state of 1 to 128 characters."}
	}
	if err := c.checkExpiry(in.Expires); err != nil {
		return Subscription{}, err
	}
	body := subscriptionWire{
		ChangeType:               "created,updated,deleted",
		NotificationURL:          in.NotificationURL,
		LifecycleNotificationURL: in.LifecycleNotificationURL,
		Resource:                 strings.TrimPrefix(p, "/") + "/events",
		ExpirationDateTime:       in.Expires.UTC().Format(time.RFC3339Nano),
		ClientState:              in.ClientState,
	}
	var out subscriptionWire
	if _, err := c.do(ctx, http.MethodPost, "/subscriptions", nil, body, &out); err != nil {
		var ge *Error
		if errors.As(err, &ge) && ge.Kind == KindInvalidRequest && strings.Contains(strings.ToLower(ge.Message), "validation") {
			ge.Kind = KindValidation
			ge.Plain = "Microsoft couldn't reach Togavsu's notification address. Check the firm's public address, or turn off calendar.sync_push; the regular poll keeps running."
		}
		return Subscription{}, err
	}
	return out.subscription()
}

// RenewSubscription moves a subscription's expiry. A subscription Graph has
// already dropped matches ErrNotFound; create a new one then.
func (c *Client) RenewSubscription(ctx context.Context, id string, expires time.Time) (Subscription, error) {
	if strings.TrimSpace(id) == "" {
		return Subscription{}, &Error{Kind: KindConfig, Plain: "There's no subscription to renew."}
	}
	if err := c.checkExpiry(expires); err != nil {
		return Subscription{}, err
	}
	var out subscriptionWire
	body := subscriptionWire{ExpirationDateTime: expires.UTC().Format(time.RFC3339Nano)}
	if _, err := c.do(ctx, http.MethodPatch, "/subscriptions/"+url.PathEscape(id), nil, body, &out); err != nil {
		return Subscription{}, err
	}
	return out.subscription()
}

// DeleteSubscription removes a subscription. One that's already gone counts
// as deleted.
func (c *Client) DeleteSubscription(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	_, err := c.do(ctx, http.MethodDelete, "/subscriptions/"+url.PathEscape(id), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Notification is one change notice from Graph. It names the event that
// changed; the next delta sync fetches the change itself.
type Notification struct {
	SubscriptionID string
	ChangeType     string // created, updated or deleted
	Resource       string
	EventID        string
	TenantID       string
	// LifecycleEvent is set on lifecycle notices: reauthorizationRequired,
	// subscriptionRemoved or missed.
	LifecycleEvent string
}

type notificationWire struct {
	SubscriptionID string `json:"subscriptionId"`
	ClientState    string `json:"clientState"`
	ChangeType     string `json:"changeType"`
	Resource       string `json:"resource"`
	TenantID       string `json:"tenantId"`
	LifecycleEvent string `json:"lifecycleEvent"`
	ResourceData   struct {
		ID string `json:"id"`
	} `json:"resourceData"`
}

// maxNotificationBody caps one notification POST.
const maxNotificationBody = 1 << 20

// ClientStateLookup returns the clientState stored for a subscription id,
// and false when Togavsu has no such subscription.
type ClientStateLookup func(ctx context.Context, subscriptionID string) (string, bool)

// NotificationHandler answers Graph's notification POSTs. A request with a
// validationToken query is the subscription handshake: the handler echoes
// the token as text/plain with 200. Otherwise it reads the notices, keeps
// only those whose clientState matches the stored one, passes them to
// deliver and replies 202. Notices with a wrong or unknown clientState are
// dropped and never reach deliver. Graph wants the reply within a few
// seconds, so deliver should only queue a sync and return; its ctx ends
// with the request.
func NotificationHandler(lookup ClientStateLookup, deliver func(context.Context, []Notification)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "Use POST.", http.StatusMethodNotAllowed)
			return
		}
		if token, ok := r.URL.Query()["validationToken"]; ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, strings.Join(token, ""))
			return
		}
		notes, err := ReadNotifications(r, lookup)
		if err != nil {
			http.Error(w, "The notification couldn't be read.", http.StatusBadRequest)
			return
		}
		if len(notes) > 0 && deliver != nil {
			deliver(r.Context(), notes)
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

// ReadNotifications parses a notification POST and returns the notices
// whose clientState matches, compared in constant time.
func ReadNotifications(r *http.Request, lookup ClientStateLookup) ([]Notification, error) {
	var body struct {
		Value []notificationWire `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxNotificationBody)).Decode(&body); err != nil {
		return nil, err
	}
	var out []Notification
	for _, n := range body.Value {
		want, ok := lookup(r.Context(), n.SubscriptionID)
		if !ok || want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(n.ClientState)) != 1 {
			continue
		}
		out = append(out, Notification{
			SubscriptionID: n.SubscriptionID, ChangeType: n.ChangeType, Resource: n.Resource,
			EventID: n.ResourceData.ID, TenantID: n.TenantID, LifecycleEvent: n.LifecycleEvent,
		})
	}
	return out, nil
}

func (c *Client) checkExpiry(t time.Time) error {
	now := c.now()
	if !t.After(now) || t.Sub(now) > EventSubscriptionLimit() {
		return &Error{Kind: KindConfig, Plain: "A subscription has to end in the future and within Microsoft's limit of 10,080 minutes."}
	}
	return nil
}
