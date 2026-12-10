package google

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Kind sorts a Google failure into what the caller does next.
type Kind string

const (
	KindAuth         Kind = "auth"          // Google refused the key or the access token
	KindDelegation   Kind = "delegation"    // domain-wide delegation isn't allowed for this user
	KindForbidden    Kind = "forbidden"     // the account can't read or change this calendar
	KindNotFound     Kind = "not_found"     // no such calendar, event or channel
	KindGone         Kind = "gone"          // the event was already deleted
	KindFullSync     Kind = "full_sync"     // the sync token expired; read the calendar again
	KindRateLimit    Kind = "rate_limit"    // Google is limiting requests
	KindPrecondition Kind = "precondition"  // the If-Match etag didn't match
	KindConflict     Kind = "conflict"      // an event with that id already exists
	KindInvalid      Kind = "invalid"       // Google turned down the request as written
	KindServer       Kind = "server"        // Google had a problem on its side
	KindNetwork      Kind = "network"       // Togavsu couldn't reach Google
	KindKey          Kind = "key"           // the service account key can't be read
	KindAPIOff       Kind = "api_off"       // the Calendar API isn't turned on in the Cloud project
	KindScope        Kind = "scope"         // the sign-in doesn't carry calendar access
	KindNotification Kind = "notification"  // a push notification failed its checks
	KindTest         Kind = "test_mismatch" // the connection test read back something unexpected
)

// Sentinel errors for errors.Is. Every *Error matches the sentinel for its Kind.
var (
	ErrFullSyncRequired = errors.New("google calendar: full sync required")
	ErrNotFound         = errors.New("google calendar: not found")
	ErrGone             = errors.New("google calendar: deleted")
	ErrPrecondition     = errors.New("google calendar: etag did not match")
	ErrConflict         = errors.New("google calendar: already exists")
	ErrBadNotification  = errors.New("google calendar: push notification failed its checks")
)

// Error is a failed Google call. Plain() is the sentence a person sees; Error() adds
// Google's own message so the provider's words reach the screen (CAL-02). Neither ever
// carries the key, the signed assertion or an access token.
//
// An Error with Local set was made by this client before any request was sent, such as a
// watch address that isn't https. Its Message is Togavsu's own sentence, and neither
// Plain() nor Error() says "Google said" or reads as Google turning anything down.
type Error struct {
	Op         string // events.insert, token, ...
	Kind       Kind
	HTTPStatus int
	Reason     string // Google's reason code, such as fullSyncRequired or requiredAccessLevel
	Message    string // Google's message, as sent
	Subject    string // the delegated user, when there is one
	Account    string // the service account email
	Local      bool   // made by the client; nothing was sent to Google
	cause      error
}

// localError is an Error the client makes itself, with no request sent. message is a
// plain sentence in Togavsu's own words.
func localError(op string, kind Kind, message string) *Error {
	return &Error{Op: op, Kind: kind, Message: message, Local: true}
}

func (e *Error) Error() string {
	msg := e.Plain()
	if e.Local {
		return msg
	}
	if e.Message != "" && e.Kind != KindNetwork {
		msg += " Google said: " + strings.TrimSpace(e.Message)
	}
	return msg
}

// Unwrap returns the transport error behind a network failure.
func (e *Error) Unwrap() error { return e.cause }

// Is matches the package sentinels by Kind.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrFullSyncRequired:
		return e.Kind == KindFullSync
	case ErrNotFound:
		return e.Kind == KindNotFound
	case ErrGone:
		return e.Kind == KindGone
	case ErrPrecondition:
		return e.Kind == KindPrecondition
	case ErrConflict:
		return e.Kind == KindConflict
	case ErrBadNotification:
		return e.Kind == KindNotification
	}
	return false
}

// Plain is the error in plain words, with what to do about it.
func (e *Error) Plain() string {
	if e.Local {
		if m := strings.TrimSpace(e.Message); m != "" {
			return m
		}
		return "Togavsu stopped this request before sending it to Google."
	}
	switch e.Kind {
	case KindKey:
		return "The service account key can't be read. Download a new JSON key for the service account in Google Cloud and enter it again."
	case KindAuth:
		return "Google didn't accept the service account key. Check that the key is current and the service account still exists, or enter a new key."
	case KindDelegation:
		who := "this user"
		if e.Subject != "" {
			who = e.Subject
		}
		return "Google Workspace hasn't let the service account act for " + who + ". In the Google Admin console, add the service account's client id under domain-wide delegation with the calendar scope (the audit log scope is optional), or check that the email is a Workspace user."
	case KindForbidden:
		share := "the service account"
		if e.Account != "" {
			share = e.Account
		}
		return "The service account can't change events on this calendar. Share the calendar with " + share + " and choose Make changes to events."
	case KindNotFound:
		return "Google can't find this calendar or event. Check the calendar id and that the calendar is shared with the service account."
	case KindGone:
		return "This event was already deleted in Google Calendar."
	case KindFullSync:
		return "Google asked Togavsu to read this calendar again from the start. The next sync does that on its own."
	case KindAPIOff:
		return "The Google Calendar API isn't turned on for the service account's Google Cloud project. Turn it on under APIs and services in Google Cloud, then try again."
	case KindScope:
		return "Google didn't give Togavsu calendar access. With domain-wide delegation, check that the calendar scope is listed for the service account's client id in the Google Admin console."
	case KindRateLimit:
		return "Google is limiting requests right now. Try again in a few minutes."
	case KindPrecondition:
		return "The event changed in Google Calendar since Togavsu last read it. Sync the calendar and try again."
	case KindConflict:
		return "Google already has an event with this id. Sync the calendar and try again."
	case KindInvalid:
		return "Google turned down the request."
	case KindServer:
		return "Google Calendar had a problem on its side. Try again later."
	case KindNetwork:
		return "Togavsu couldn't reach Google. Check the server's internet connection and try again."
	case KindNotification:
		return "A calendar change notice from Google didn't match a channel Togavsu opened, so it was ignored."
	case KindTest:
		return "The test event Togavsu wrote didn't read back the same. Try the test again."
	}
	return "Google Calendar returned an error."
}

// apiError is Google's JSON error body:
// {"error":{"code":404,"message":"Not Found","errors":[{"domain":"global","reason":"notFound","message":"Not Found"}]}}
type apiError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Errors  []struct {
			Domain  string `json:"domain"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
}

// fromResponse reads a non-2xx Calendar API answer.
func (c *Client) fromResponse(op string, resp *http.Response) *Error {
	e := &Error{Op: op, HTTPStatus: resp.StatusCode, Subject: c.subject, Account: c.sa.email}
	body, _ := io.ReadAll(resp.Body)
	var ae apiError
	if json.Unmarshal(body, &ae) == nil {
		e.Message = ae.Error.Message
		for _, item := range ae.Error.Errors {
			if item.Reason != "" {
				e.Reason = item.Reason
				break
			}
		}
	}
	e.Kind = kindFor(resp.StatusCode, e.Reason)
	return e
}

func kindFor(status int, reason string) Kind {
	switch reason {
	case "fullSyncRequired":
		return KindFullSync
	case "rateLimitExceeded", "userRateLimitExceeded", "quotaExceeded", "dailyLimitExceeded":
		return KindRateLimit
	case "duplicate":
		return KindConflict
	case "accessNotConfigured":
		return KindAPIOff
	case "insufficientPermissions":
		return KindScope
	}
	switch status {
	case http.StatusUnauthorized:
		return KindAuth
	case http.StatusForbidden:
		return KindForbidden
	case http.StatusNotFound:
		return KindNotFound
	case http.StatusGone:
		return KindGone
	case http.StatusConflict:
		return KindConflict
	case http.StatusPreconditionFailed:
		return KindPrecondition
	case http.StatusTooManyRequests:
		return KindRateLimit
	}
	if status >= http.StatusInternalServerError {
		return KindServer
	}
	return KindInvalid
}

func (c *Client) networkError(op string, err error) *Error {
	return &Error{Op: op, Kind: KindNetwork, Subject: c.subject, Account: c.sa.email, cause: err}
}
