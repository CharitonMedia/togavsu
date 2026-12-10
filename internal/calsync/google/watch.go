package google

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Push notification headers Google sends to a watch channel's address.
const (
	HeaderChannelID         = "X-Goog-Channel-Id"
	HeaderChannelToken      = "X-Goog-Channel-Token"
	HeaderChannelExpiration = "X-Goog-Channel-Expiration"
	HeaderResourceID        = "X-Goog-Resource-Id"
	HeaderResourceURI       = "X-Goog-Resource-Uri"
	HeaderResourceState     = "X-Goog-Resource-State"
	HeaderMessageNumber     = "X-Goog-Message-Number"
)

// Channel is an events.watch push channel. Token is Togavsu's secret for the channel; store
// it in the secret store, not beside the link.
type Channel struct {
	ID          string
	ResourceID  string
	ResourceURI string
	Token       string
	Expiration  time.Time // when Google closes the channel; open a new one before then
}

// String keeps the channel token out of formatted output.
func (ch Channel) String() string { return "google.Channel(" + ch.ID + ")" }

// GoString implements fmt.GoStringer for %#v.
func (ch Channel) GoString() string { return ch.String() }

// Format implements fmt.Formatter so every verb prints String and never the token.
func (ch Channel) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, ch.String()) }

// NewChannel makes a random channel id and token for Watch.
func NewChannel() (Channel, error) {
	id, err := randomToken()
	if err != nil {
		return Channel{}, err
	}
	tok, err := randomToken()
	if err != nil {
		return Channel{}, err
	}
	return Channel{ID: id, Token: tok}, nil
}

// randomToken is random text in Google's channel id alphabet.
func randomToken() (string, error) {
	b := make([]byte, sha256.Size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return eventIDEncoding.EncodeToString(b), nil
}

type channelBody struct {
	ID          string `json:"id"`
	Type        string `json:"type,omitempty"`
	Address     string `json:"address,omitempty"`
	Token       string `json:"token,omitempty"`
	ResourceID  string `json:"resourceId,omitempty"`
	ResourceURI string `json:"resourceUri,omitempty"`
	Expiration  string `json:"expiration,omitempty"` // milliseconds since the epoch, as a string
}

// Watch is events.watch: Google posts to address (https, the firm's public address) when
// the calendar's events change. ch.ID and ch.Token come from NewChannel. The channel's
// lifetime is Google's default; Togavsu sets none.
func (c *Client) Watch(ctx context.Context, calendarID, address string, ch Channel) (Channel, error) {
	if !strings.HasPrefix(address, "https://") {
		return Channel{}, localError("events.watch", KindInvalid, "Google only sends change notices to an https address, so Togavsu didn't ask. Set the firm's public address to an https one.")
	}
	var out channelBody
	in := channelBody{ID: ch.ID, Type: "web_hook", Address: address, Token: ch.Token}
	if _, err := c.call(ctx, "events.watch", http.MethodPost, calPath(calendarID, "events", "watch"), nil, nil, in, &out); err != nil {
		return Channel{}, err
	}
	res := Channel{ID: out.ID, ResourceID: out.ResourceID, ResourceURI: out.ResourceURI, Token: ch.Token}
	if ms, err := strconv.ParseInt(out.Expiration, 10, 64); err == nil {
		res.Expiration = time.UnixMilli(ms)
	}
	return res, nil
}

// StopChannel is channels.stop. A channel Google no longer knows counts as stopped.
func (c *Client) StopChannel(ctx context.Context, ch Channel) error {
	_, err := c.call(ctx, "channels.stop", http.MethodPost, "/channels/stop", nil, nil, channelBody{ID: ch.ID, ResourceID: ch.ResourceID}, nil)
	if e, ok := err.(*Error); ok && e.Kind == KindNotFound {
		return nil
	}
	return err
}

// Notification is one validated push notification. State is sync (the channel opened),
// exists (something changed: run a sync) or not_exists.
type Notification struct {
	ChannelID     string
	ResourceID    string
	ResourceURI   string
	State         string
	MessageNumber int64
	Expiration    string
}

// NotificationChannelID reads the channel id from a push notification so the caller can
// find the stored Channel before calling ParseNotification.
func NotificationChannelID(h http.Header) string { return h.Get(HeaderChannelID) }

// ParseNotification checks a push notification's headers against the channel Togavsu
// opened: the channel id, the token (compared in constant time) and, when known, the
// resource id. Any mismatch is ErrBadNotification. Google's notice has no body.
func ParseNotification(h http.Header, ch Channel) (Notification, error) {
	bad := &Error{Op: "notification", Kind: KindNotification}
	n := Notification{
		ChannelID:   h.Get(HeaderChannelID),
		ResourceID:  h.Get(HeaderResourceID),
		ResourceURI: h.Get(HeaderResourceURI),
		State:       h.Get(HeaderResourceState),
		Expiration:  h.Get(HeaderChannelExpiration),
	}
	if ch.ID == "" || ch.Token == "" || n.ChannelID != ch.ID {
		return Notification{}, bad
	}
	if !hmac.Equal([]byte(h.Get(HeaderChannelToken)), []byte(ch.Token)) {
		return Notification{}, bad
	}
	if ch.ResourceID != "" && n.ResourceID != ch.ResourceID {
		return Notification{}, bad
	}
	switch n.State {
	case "sync", "exists", "not_exists":
	default:
		return Notification{}, bad
	}
	if v := h.Get(HeaderMessageNumber); v != "" {
		num, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Notification{}, bad
		}
		n.MessageNumber = num
	}
	return n, nil
}
