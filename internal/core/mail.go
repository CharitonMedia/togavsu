package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// systemMailer routes every core system mail send (CORE-05): through the email module
// when mail.route_through_email_module is on and a declaring module is installed and
// enabled with mail:system approved, otherwise through SMTP.
type systemMailer struct {
	Settings    *settings.Registry
	Modules     *modules.Service
	HTTP        *http.Client
	Now         func() time.Time
	alertModule func(ctx context.Context, kind, recordID string) (string, error)
	// admins lists the addresses that get the held-mail notice (alertHeld).
	admins func(ctx context.Context) ([]string, error)
}

// systemMail is one message for the router and the module POST body.
type systemMail struct {
	ID          string
	Kind        string
	To          []string
	Subject     string
	Text        string
	Attachments []billing.Attachment
	// Retried is set for queued mail (the outbox and the supervisor notices), which is
	// tried again on a later drain; Attempts, LastError and LastTry are its record so
	// far. Mail sent once for a caller is not retried, so it gets one module attempt.
	Retried   bool
	Attempts  int
	LastError string
	// LastTry is when the last try ran; zero means the next try is due now.
	LastTry time.Time
}

// Send implements billing.Mailer.
func (m *systemMailer) Send(ctx context.Context, msg billing.Message) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	return m.deliver(ctx, systemMail{
		ID: string(id), Kind: "billing", To: msg.To, Subject: msg.Subject,
		Text: msg.Text, Attachments: msg.Attachments,
	})
}

// AsSender is trust.Sender / dashboard.Mailer over the router.
func (m *systemMailer) AsSender() trust.Sender { return systemMailSender{m} }

// systemMailSender adapts systemMailer to trust.Sender and trust.OutboxSender.
type systemMailSender struct{ *systemMailer }

func (s systemMailSender) Send(ctx context.Context, to, subject, body string) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	return s.deliver(ctx, systemMail{ID: string(id), Kind: "system", To: []string{to}, Subject: subject, Text: body})
}

func (s systemMailSender) SendOutbox(ctx context.Context, mail trust.Mail) error {
	return s.deliver(ctx, systemMail{
		ID: string(mail.ID), Kind: mail.Kind, To: []string{mail.To},
		Subject: mail.Subject, Text: mail.Body,
		Retried: true, Attempts: mail.Attempts, LastError: mail.Error, LastTry: mail.UpdatedAt,
	})
}

func (m *systemMailer) client() *http.Client {
	if m.HTTP != nil {
		return m.HTTP
	}
	// Bound every module POST so a stalled email module cannot block the outbox drain,
	// password reset or sendModuleMail (CORE-05). Reuse mail.smtp_timeout_seconds.
	sec := ""
	if m.Settings != nil {
		sec, _ = m.Settings.Get(context.Background(), "mail.smtp_timeout_seconds")
	}
	return &http.Client{Timeout: settings.ModuleMailHTTPTimeout(sec)}
}

func (m *systemMailer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *systemMailer) deliver(ctx context.Context, msg systemMail) error {
	if len(msg.To) == 0 {
		return errors.New("system mail has no recipient")
	}
	if msg.ID == "" {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		msg.ID = string(id)
	}
	if msg.Kind == "" {
		msg.Kind = "system"
	}
	if demo.Enabled {
		return m.smtpUnlessHeld(ctx, msg)
	}
	// A held mail goes back to the module even when it is about the routing module, since
	// only the module's answer to the same key can release it.
	if held(msg) {
		if err := m.due(ctx, msg); err != nil {
			return err
		}
	}
	forceSMTP := !held(msg) && m.aboutRoutingModule(ctx, msg)
	routeOn, _ := m.Settings.Get(ctx, "mail.route_through_email_module")
	if !forceSMTP && routeOn == "true" && m.Modules != nil {
		route, ok, err := m.Modules.SystemMailRoute(ctx)
		if err != nil {
			if held(msg) {
				return m.keepHeld(ctx, msg, err) // keep the hold marker on the row
			}
			return err
		}
		if ok {
			if err := m.due(ctx, msg); err != nil {
				return err
			}
			err := m.postModule(ctx, route, msg)
			if err == nil || errors.As(err, &trust.PermanentMailError{}) {
				return err
			}
			return m.afterModuleFailure(ctx, msg, err)
		}
	}
	return m.smtpUnlessHeld(ctx, msg)
}

// held reports queued mail that an earlier try left with the module possibly holding
// it. It stays held until the module answers the same Idempotency-Key.
func held(msg systemMail) bool {
	return msg.Retried && strings.HasPrefix(msg.LastError, moduleUncertainPrefix)
}

// due returns nil when queued mail's next module try has come, and trust.ErrNotDue
// when it hasn't. Tries after the first are spread over api.webhook_window_hours with
// the same doubling delays as module events, so api.webhook_attempts tries cover the
// window. Mail that isn't held and has used up its tries is always due, so its SMTP
// fallback isn't held back. A held mail that has used up its tries never goes by SMTP;
// it keeps going back to the module at the longest wait. If either setting can't be
// read, the error wraps trust.ErrNotDue, so the mail waits as it is for the next drain.
func (m *systemMailer) due(ctx context.Context, msg systemMail) error {
	if !msg.Retried || msg.Attempts == 0 || msg.LastTry.IsZero() {
		return nil
	}
	limit, err := m.attemptLimit(ctx)
	if err != nil {
		return notNow(err)
	}
	attempt := msg.Attempts
	if attempt >= limit {
		if !held(msg) {
			return nil
		}
		attempt = limit - 1 // the longest wait
	}
	window, err := m.retryWindow(ctx)
	if err != nil {
		return notNow(err)
	}
	if m.now().Before(msg.LastTry.Add(modules.RetryDelay(attempt, limit, window))) {
		return trust.ErrNotDue
	}
	return nil
}

// notNow puts queued mail off when a setting its next step needs can't be read. The
// outbox row or supervisor notice stays as it was, with no try counted.
func notNow(err error) error {
	return fmt.Errorf("%w: %v", trust.ErrNotDue, err)
}

// retryWindow is api.webhook_window_hours.
func (m *systemMailer) retryWindow(ctx context.Context) (time.Duration, error) {
	v, err := m.Settings.Get(ctx, "api.webhook_window_hours")
	if err != nil {
		return 0, fmt.Errorf("reading api.webhook_window_hours: %w", err)
	}
	h, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("reading api.webhook_window_hours: %w", err)
	}
	return time.Duration(h) * time.Hour, nil
}

// smtpUnlessHeld sends msg by SMTP unless it is held. A held mail is never sent by
// SMTP, even when routing is turned off or the module is disabled or removed, because
// the module may already have sent it.
func (m *systemMailer) smtpUnlessHeld(ctx context.Context, msg systemMail) error {
	if held(msg) {
		return m.keepHeld(ctx, msg, errors.New("email module routing is off or the module is unavailable"))
	}
	return m.sendSMTP(ctx, msg)
}

// keepHeld returns the held error for msg, so the outbox row or supervisor notice keeps
// the held marker and goes back to the module under the same Idempotency-Key. It never
// sends msg by SMTP. Once queued mail has used up api.webhook_attempts the admins are
// told; the error records whether that notice went out, so a notice SMTP could not send
// is tried again on the mail's next try and a sent one is not repeated. If
// api.webhook_attempts can't be read, held mail stays as it was and other mail gets the
// held marker.
func (m *systemMailer) keepHeld(ctx context.Context, msg systemMail, err error) error {
	var u moduleUncertain
	if !errors.As(err, &u) {
		u = moduleUncertain{err: err}
	}
	if !msg.Retried {
		return u
	}
	u.told = held(msg) && strings.Contains(msg.LastError, heldToldNote)
	if u.told {
		return u
	}
	limit, lerr := m.attemptLimit(ctx)
	if lerr != nil {
		if held(msg) {
			return notNow(lerr)
		}
		return moduleUncertain{err: fmt.Errorf("%v; %w", u.err, lerr)}
	}
	if msg.Attempts+1 >= limit {
		u.told = m.alertHeld(ctx, msg)
	}
	return u
}

// afterModuleFailure decides what a failed module POST means for msg (CORE-05):
//   - No answer after the request went out (timeout, dropped connection): the module
//     may have sent it. It is held: never sent by SMTP, retried with the same key on the
//     spaced schedule until the module answers, and the admins are told once it has used
//     up its attempts. A held mail stays held until the module gives an answer that
//     comes after its Idempotency-Key lookup: 2xx or 422 settles it; 503 not_configured
//     or 502 send_failed releases it. Any other answer (a 500, a 401, a bare 409 or 503) can
//     come before that lookup, so it says nothing about the first request and the mail
//     stays held.
//   - 503 not_configured, or the request never fully written to the module: SMTP now.
//   - The module answered with another failure: on mail that is not held, it did not
//     take the mail. Queued mail is retried through the module up to
//     api.webhook_attempts tries, then sent by SMTP.
func (m *systemMailer) afterModuleFailure(ctx context.Context, msg systemMail, err error) error {
	// Only an answer the module gives after looking up the Idempotency-Key (502
	// send_failed, 503 not_configured) releases a held mail: it means the module has not
	// sent it, so the mail goes the normal way. Any other error on a held mail (no answer,
	// an answer that can come before the key lookup, or no request made at all) keeps it
	// held.
	answered := errors.As(err, &moduleFailed{}) || errors.As(err, &moduleNotConfigured{})
	if errors.As(err, &moduleUncertain{}) || (held(msg) && !answered) {
		return m.keepHeld(ctx, msg, err)
	}
	if errors.As(err, &moduleNotConfigured{}) {
		return m.sendSMTP(ctx, msg)
	}
	// Mail sent once for a caller gets one module try; queued mail gets attemptLimit.
	// If that can't be read, the module's error stands and the next drain tries again.
	last := !msg.Retried
	if msg.Retried {
		limit, lerr := m.attemptLimit(ctx)
		if lerr != nil {
			return fmt.Errorf("%w; %v", err, lerr)
		}
		last = msg.Attempts+1 >= limit
	}
	if last || errors.As(err, &moduleUnreached{}) {
		return m.sendSMTP(ctx, msg)
	}
	return err
}

// attemptLimit is how many tries queued mail gets through the module before SMTP, or
// before the admins are told about a held mail: api.webhook_attempts, the count core uses for module event delivery. The registry
// keeps it at 1 or more. A read error is returned, never taken as 0, so a brief
// database error can't make a try the last one.
func (m *systemMailer) attemptLimit(ctx context.Context) (int, error) {
	v, err := m.Settings.Get(ctx, "api.webhook_attempts")
	if err != nil {
		return 0, fmt.Errorf("reading api.webhook_attempts: %w", err)
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("reading api.webhook_attempts: %w", err)
	}
	return n, nil
}

// alertHeld tells the admins by SMTP that a mail is held, and reports whether the
// notice went out. It names only the mail id, so the held mail's subject and
// recipients stay out of the notice.
func (m *systemMailer) alertHeld(ctx context.Context, msg systemMail) bool {
	if m.admins == nil {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	to, err := m.admins(ctx)
	if err != nil || len(to) == 0 {
		return false
	}
	text := "Togavsu is holding one system mail. Nothing was sent by SMTP.\n\n" +
		"The email module may have sent it but never answered, so Togavsu won't send a second copy by SMTP. " +
		"It has used up the tries set in Webhook attempts, so Togavsu now asks the module about it at the longest gap in the Webhook retry window. " +
		"It sends the mail the normal way only if the module says it didn't go out. " +
		"Turning routing off or disabling the module doesn't release it.\n\n" +
		"If the email module stays down, look in it to see whether this mail went out, and send it again if it didn't.\n\n" +
		"Mail id: " + msg.ID
	return m.sendSMTP(ctx, systemMail{To: to, Subject: "System mail held", Text: text}) == nil
}

func (m *systemMailer) aboutRoutingModule(ctx context.Context, msg systemMail) bool {
	if m.Modules == nil || (msg.Kind != "module_alert" && msg.Kind != "update_failure" && msg.Kind != "module_egress_denied") {
		return false
	}
	route, ok, err := m.Modules.SystemMailRoute(ctx)
	if err != nil || !ok {
		return false
	}
	if m.alertModule != nil {
		mod, err := m.alertModule(ctx, msg.Kind, msg.ID)
		if err == nil && mod == route.ModuleID {
			return true
		}
	}
	if msg.Kind == "module_alert" || msg.Kind == "module_egress_denied" {
		mod, err := m.Modules.OutboxAlertModule(ctx, msg.ID)
		if err == nil && mod == route.ModuleID {
			return true
		}
	}
	return strings.Contains(msg.Subject, route.ModuleID) || strings.Contains(msg.Text, route.ModuleID)
}

type moduleNotConfigured struct{ msg string }

func (e moduleNotConfigured) Error() string { return e.msg }

// moduleFailed is a 502 send_failed answer: the module looked up the Idempotency-Key
// and its send failed, so it did not send the mail.
type moduleFailed struct{ msg string }

func (e moduleFailed) Error() string { return e.msg }

// moduleRefused is any other failure answer (a 500, a 401, a bare 409 or 503). The
// module can give one before it looks up the Idempotency-Key, so on a held mail it
// says nothing about the first request. On other mail it is a failure like moduleFailed.
type moduleRefused struct{ msg string }

func (e moduleRefused) Error() string { return e.msg }

// moduleUncertainPrefix starts the error of a mail the module may already have taken.
// The outbox keeps the error as the row's last_error (a supervisor notice keeps it as
// its own), so the next try knows not to send that mail by SMTP.
const moduleUncertainPrefix = domain.HeldMailPrefix

// heldToldNote ends the error of a held mail once the admins have been told about it.
const heldToldNote = " (the admins have been told)"

// moduleUncertain is a module POST written to the module with no answer back (timeout
// or dropped connection after the request went out), or a later try of such a mail. told
// records that the admins have been told it is held.
type moduleUncertain struct {
	err  error
	told bool
}

func (e moduleUncertain) Error() string {
	s := moduleUncertainPrefix + ": " + e.err.Error()
	if e.told {
		s += heldToldNote
	}
	return s
}
func (e moduleUncertain) Unwrap() error { return e.err }

// moduleUnreached is a module POST whose request was never fully written to the
// module (refused, unknown host, a dial that timed out or was cancelled), so the module
// cannot have the mail and SMTP cannot make a second copy.
type moduleUnreached struct{ err error }

func (e moduleUnreached) Error() string { return e.err.Error() }
func (e moduleUnreached) Unwrap() error { return e.err }

type moduleMailBody struct {
	ID          string             `json:"id"`
	Kind        string             `json:"kind"`
	To          []string           `json:"to"`
	Subject     string             `json:"subject"`
	Text        string             `json:"text"`
	Attachments []moduleMailAttach `json:"attachments"`
}

type moduleMailAttach struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	DataBase64  string `json:"data_base64"`
}

func (m *systemMailer) postModule(ctx context.Context, route modules.SystemMailRoute, msg systemMail) error {
	if route.Secret == "" {
		return errors.New("modules: empty webhook secret")
	}
	atts := make([]moduleMailAttach, 0, len(msg.Attachments))
	for _, a := range msg.Attachments {
		ctype := a.ContentType
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		atts = append(atts, moduleMailAttach{Name: a.Name, ContentType: ctype, DataBase64: base64.StdEncoding.EncodeToString(a.Data)})
	}
	raw, err := json.Marshal(moduleMailBody{
		ID: msg.ID, Kind: msg.Kind, To: msg.To, Subject: msg.Subject, Text: msg.Text, Attachments: atts,
	})
	if err != nil {
		return err
	}
	url := route.BaseURL + route.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", msg.ID)
	at := m.now()
	headers := modules.SignCoreWebhookHeaders(route.Secret, at, raw)
	if headers == nil {
		return errors.New("modules: empty webhook secret")
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	// The transport may write the request more than once: it resends a request with an
	// Idempotency-Key on a fresh connection when a reused one fails, and that redial can
	// be refused. So whether the module may have the mail turns on whether any try wrote
	// the whole request, not on the last error.
	var wrote atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(true)
			}
		},
	}))
	resp, err := m.client().Do(req)
	if err != nil {
		if wrote.Load() {
			return moduleUncertain{err: err}
		}
		return moduleUnreached{err: err}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices:
		// The module answers 202; any 2xx means it took the mail, as for module events.
		return nil
	case resp.StatusCode == http.StatusConflict && problemCode(body) == "in_progress":
		// The module is still working on the first request with this key: no answer yet.
		return moduleUncertain{err: fmt.Errorf("module answered %s: the first request with this key is still in progress", resp.Status)}
	case resp.StatusCode == http.StatusConflict && problemCode(body) == "idempotency_conflict":
		// The module already has a request with this key, so it may have sent the mail.
		// Core fixes a mail's body and recipients at its first try, so this should not happen;
		// if it does, the mail stays held and the admins are told rather than risk a
		// second copy by SMTP. A bare 409 is a failure answer like any other.
		return moduleUncertain{err: fmt.Errorf("module answered %s: it already has a different request with this key", resp.Status)}
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return trust.PermanentMailError{Msg: permanentMessage(body, "module rejected the message")}
	case resp.StatusCode == http.StatusServiceUnavailable && problemCode(body) == "not_configured":
		return moduleNotConfigured{msg: "email module is not configured for system mail"}
	case resp.StatusCode == http.StatusBadGateway && problemCode(body) == "send_failed":
		return moduleFailed{msg: fmt.Sprintf("module answered %s: %s", resp.Status, strings.TrimSpace(string(body)))}
	default:
		return moduleRefused{msg: fmt.Sprintf("module answered %s: %s", resp.Status, strings.TrimSpace(string(body)))}
	}
}

func problemCode(body []byte) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Code
}

func permanentMessage(body []byte, fallback string) string {
	var p struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &p) == nil && strings.TrimSpace(p.Message) != "" {
		return p.Message
	}
	if s := strings.TrimSpace(string(body)); s != "" {
		return s
	}
	return fallback
}

func (m *systemMailer) sendSMTP(ctx context.Context, msg systemMail) error {
	err := smtpMailer{Settings: m.Settings}.Send(ctx, billing.Message{
		To: msg.To, Subject: msg.Subject, Text: msg.Text, Attachments: msg.Attachments,
	})
	if errors.Is(err, errMailNotConfigured) {
		return fmt.Errorf("%w", err)
	}
	return err
}

// smtpMailer is the admin's mail.smtp_* settings (PRD 8.8). systemMailer uses it for
// fallback and for mail about the routing module itself.
type smtpMailer struct {
	Settings *settings.Registry
}

// errMailNotConfigured is returned while mail.smtp_host or mail.smtp_from is empty.
var errMailNotConfigured = billing.ErrMailNotConfigured

func (m smtpMailer) Send(ctx context.Context, msg billing.Message) error {
	if demo.Enabled {
		return sendDemoMail(ctx, msg)
	}
	get := func(k string) string {
		v, _ := m.Settings.Get(ctx, k)
		return v
	}
	host, from, port := get("mail.smtp_host"), get("mail.smtp_from"), get("mail.smtp_port")
	if host == "" || from == "" {
		return errMailNotConfigured
	}
	if !smtpPortOK(port) {
		return errMailNotConfigured
	}
	if len(msg.To) == 0 {
		return errors.New("system mail has no recipient")
	}
	raw, err := buildMessage(from, msg)
	if err != nil {
		return err
	}
	var auth smtp.Auth
	if user := get("mail.smtp_username"); user != "" {
		auth = smtp.PlainAuth("", user, get("mail.smtp_password"), host)
	}
	limit, err := time.ParseDuration(get("mail.smtp_timeout_seconds") + "s")
	if err != nil {
		return errMailNotConfigured
	}
	// A failed read of mail.smtp_security must not become "" (auto): that could turn an
	// explicit implicit_tls into STARTTLS or plaintext. The registry supplies the default
	// when nothing is stored, so an error here is a real failure.
	security, err := m.Settings.Get(ctx, "mail.smtp_security")
	if err != nil {
		return fmt.Errorf("system mail: read mail.smtp_security: %w", err)
	}
	// A saved blank is an error, not auto; the mail waits until an admin picks a value.
	if _, err := smtpsend.ImplicitTLS(security, port); errors.Is(err, smtpsend.ErrSecurityBlank) {
		return fmt.Errorf("system mail: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return smtpsend.Send(ctx, net.JoinHostPort(host, port), security, get("mail.smtp_starttls") != "false", auth, from, msg.To, raw)
}

// buildMessage renders msg as text/plain, or multipart/mixed with base64 attachments.
func buildMessage(from string, msg billing.Message) ([]byte, error) {
	for _, a := range append([]string{from}, msg.To...) {
		if _, err := mail.ParseAddress(a); err != nil {
			return nil, fmt.Errorf("system mail address %q: %w", a, err)
		}
	}
	var b bytes.Buffer
	head := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	head("From", from)
	head("To", strings.Join(msg.To, ", "))
	head("Subject", mime.QEncoding.Encode("utf-8", oneLine(msg.Subject)))
	head("MIME-Version", "1.0")
	text := strings.ReplaceAll(strings.ReplaceAll(msg.Text, "\r\n", "\n"), "\n", "\r\n")
	if len(msg.Attachments) == 0 {
		head("Content-Type", "text/plain; charset=utf-8")
		b.WriteString("\r\n" + text)
		return b.Bytes(), nil
	}
	w := multipart.NewWriter(&b)
	head("Content-Type", "multipart/mixed; boundary="+w.Boundary())
	b.WriteString("\r\n")
	part, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8"}})
	if err != nil {
		return nil, err
	}
	if _, err := part.Write([]byte(text)); err != nil {
		return nil, err
	}
	for _, a := range msg.Attachments {
		ctype := a.ContentType
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		part, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {ctype},
			"Content-Transfer-Encoding": {"base64"},
			"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": oneLine(a.Name)})},
		})
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(base64Lines(a.Data)); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// base64Lines is data in base64 with CRLF after every 76 characters (RFC 2045 6.8).
func base64Lines(data []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(data)
	var b bytes.Buffer
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.Bytes()
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

// Configured checks the current system-mail route before starting a No-Go refund.
func (m *systemMailer) Configured(ctx context.Context) error {
	if demo.Enabled {
		return demoMailConfigured()
	}
	routeOn, err := m.Settings.Get(ctx, "mail.route_through_email_module")
	if err != nil {
		return err
	}
	if routeOn == "true" && m.Modules != nil {
		_, ok, err := m.Modules.SystemMailRoute(ctx)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	host, _ := m.Settings.Get(ctx, "mail.smtp_host")
	from, _ := m.Settings.Get(ctx, "mail.smtp_from")
	port, _ := m.Settings.Get(ctx, "mail.smtp_port")
	if host == "" || from == "" || !smtpPortOK(port) {
		return domain.Conflict(errMailNotConfigured.Error())
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return domain.Conflict(errMailNotConfigured.Error())
	}
	// The send refuses an unreadable, unknown or blank encryption setting, so the
	// preflight refuses it too, before a No-Go refund starts. A saved blank names the
	// setting so the admin knows what to pick.
	security, err := m.Settings.Get(ctx, "mail.smtp_security")
	if err != nil {
		return fmt.Errorf("system mail: read mail.smtp_security: %w", err)
	}
	if _, err := smtpsend.ImplicitTLS(security, port); errors.Is(err, smtpsend.ErrSecurityBlank) {
		return &domain.APIError{Code: domain.CodeConflict, Field: "mail.smtp_security", Message: err.Error()}
	} else if err != nil {
		return domain.Conflict(errMailNotConfigured.Error())
	}
	return nil
}

// smtpPortOK reports whether port is inside the mail.smtp_port range.
func smtpPortOK(port string) bool {
	n, err := strconv.Atoi(port)
	if err != nil {
		return false
	}
	for _, def := range settings.Definitions() {
		if def.Key != "mail.smtp_port" {
			continue
		}
		return int64(n) >= def.Min && int64(n) <= def.Max
	}
	return false
}
