package msgraph

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Kind sorts errors so callers can act on them without reading text.
type Kind string

const (
	KindConfig          Kind = "config"           // a field the admin entered is missing or malformed
	KindAuth            Kind = "auth"             // Microsoft refused the sign-in
	KindPermission      Kind = "permission"       // signed in, but no access to the mailbox or calendar
	KindPersonalAccount Kind = "personal_account" // a personal Microsoft account, which application access can't reach
	KindUserNotFound    Kind = "user_not_found"
	KindNotFound        Kind = "not_found" // the calendar, event or subscription isn't there
	KindResyncRequired  Kind = "resync_required"
	KindThrottled       Kind = "throttled"
	KindInvalidRequest  Kind = "invalid_request" // Graph rejected what was sent
	KindValidation      Kind = "subscription_validation"
	KindBadLink         Kind = "bad_link"
	KindNetwork         Kind = "network"
	KindProvider        Kind = "provider" // anything else Microsoft returned
)

// Error is every failure this package returns. Error() reads as a plain
// sentence for the person, followed by Microsoft's own message when there is
// one. It never holds the client secret or an access token.
type Error struct {
	Kind   Kind
	Status int    // HTTP status, 0 when no reply came back
	Code   string // Graph error code or the AADSTS code
	// Message is Microsoft's own text, with credentials removed.
	Message string
	// Plain says what went wrong and what to do, for the person.
	Plain string
	// RetryAfter is Microsoft's Retry-After on a throttled reply.
	RetryAfter time.Duration
	cause      error
}

func (e *Error) Error() string {
	if e.Message == "" || e.Message == e.Plain {
		return e.Plain
	}
	return e.Plain + " Microsoft said: " + e.Message
}

func (e *Error) Unwrap() error { return e.cause }

// Is matches on Kind, so errors.Is(err, msgraph.ErrResyncRequired) works.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind && t.Status == 0 && t.Code == "" && t.Message == "" && t.Plain == ""
}

// Sentinels for errors.Is.
var (
	ErrResyncRequired  = &Error{Kind: KindResyncRequired}
	ErrPersonalAccount = &Error{Kind: KindPersonalAccount}
	ErrNotFound        = &Error{Kind: KindNotFound}
	ErrAuth            = &Error{Kind: KindAuth}
	ErrPermission      = &Error{Kind: KindPermission}
	ErrThrottled       = &Error{Kind: KindThrottled}
	ErrUserNotFound    = &Error{Kind: KindUserNotFound}
	ErrValidation      = &Error{Kind: KindValidation}
)

const personalPlain = "Personal Microsoft accounts like Outlook.com, Hotmail and Live can't be connected, because Microsoft doesn't allow application access to them. They can keep using the read-only iCal feed."

// tokenFailure maps a token endpoint error. Microsoft's AADSTS codes are
// documented at learn.microsoft.com/entra/identity-platform/reference-error-codes.
func tokenFailure(status int, te tokenError) *Error {
	e := &Error{Kind: KindAuth, Status: status, Code: te.Error, Message: firstLine(te.Description)}
	code := 0
	if len(te.Codes) > 0 {
		code = te.Codes[0]
		e.Code = "AADSTS" + strconv.Itoa(code)
	}
	switch code {
	case 90002, 90023:
		e.Plain = "Microsoft couldn't find that tenant id. Copy the directory (tenant) id from the app registration's overview page in Entra."
	case 700016:
		e.Plain = "Microsoft couldn't find that client id in this tenant. Copy the application (client) id from the app registration's overview page, and check the tenant id."
	case 7000215:
		e.Plain = "Microsoft didn't accept the client secret. Enter the secret's value, not its id, or make a new secret in Entra."
	case 7000222:
		e.Plain = "The client secret has expired. Make a new one under Certificates and secrets in Entra and enter it here."
	case 500011, 65001:
		e.Kind = KindPermission
		e.Plain = "The app registration hasn't been granted access to Microsoft Graph. Add the Calendars.ReadWrite application permission in Entra and grant admin consent."
	case 9002331, 50020, 500200:
		e.Kind = KindPersonalAccount
		e.Plain = personalPlain
	default:
		switch {
		case status == http.StatusTooManyRequests:
			e.Kind = KindThrottled
			e.Plain = "Microsoft is getting too many sign-in requests. Try again in a few minutes."
		case te.Error == "invalid_client":
			e.Plain = "Microsoft didn't accept the client id or client secret. Check both against the app registration in Entra."
		default:
			e.Plain = "Microsoft refused to sign Togavsu in. Check the tenant id, client id and client secret."
		}
	}
	return e
}

type graphErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// graphFailure maps a Graph error reply. Codes come from Microsoft's Graph
// error reference and the Outlook calendar API's documented errors.
func graphFailure(resp *http.Response, data []byte) *Error {
	var b graphErrorBody
	_ = json.Unmarshal(data, &b)
	e := &Error{Kind: KindProvider, Status: resp.StatusCode, Code: b.Error.Code, Message: firstLine(b.Error.Message)}
	code := strings.ToLower(b.Error.Code)
	switch {
	case code == "syncstatenotfound" || code == "syncstateinvalid" || code == "resyncrequired" || code == "fullsyncrequired" ||
		resp.StatusCode == http.StatusGone && resp.Request != nil && strings.HasSuffix(resp.Request.URL.Path, "/delta"):
		e.Kind = KindResyncRequired
		e.Plain = "Microsoft asked for a full sync of this calendar. Togavsu will start the calendar's sync again from the beginning."
	case code == "mailboxnotenabledforrestapi" || code == "mailboxnotsupportedforrestapi":
		e.Kind = KindPersonalAccount
		e.Plain = "That user has no Microsoft 365 mailbox Togavsu can reach. " + personalPlain
	case code == "errorinvaliduser" || code == "errornonexistentmailbox" || code == "request_resourcenotfound" && strings.Contains(b.Error.Message, "User"):
		e.Kind = KindUserNotFound
		e.Plain = "Microsoft couldn't find that user in the tenant. Check the user's work email address."
	case resp.StatusCode == http.StatusUnauthorized:
		e.Kind = KindAuth
		e.Plain = "Microsoft didn't accept Togavsu's sign-in. Check the tenant id, client id and client secret."
	case resp.StatusCode == http.StatusForbidden:
		e.Kind = KindPermission
		e.Plain = "Togavsu doesn't have permission to that calendar. In Entra, give the app the Calendars.ReadWrite application permission and grant admin consent, and check any application access policy on the mailbox."
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		e.Kind = KindNotFound
		e.Plain = "Microsoft couldn't find that calendar, event or subscription. It may have been deleted in Outlook."
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
		e.Kind = KindThrottled
		e.RetryAfter = retryAfter(resp)
		e.Plain = "Microsoft is busy or limiting requests right now. Togavsu will try again on the next sync."
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusPreconditionFailed:
		e.Kind = KindInvalidRequest
		e.Plain = "Microsoft turned down the change to the calendar."
	default:
		e.Plain = "Microsoft returned an error. Try again, and check Microsoft 365 service health if it keeps happening."
	}
	return e
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return s
}
