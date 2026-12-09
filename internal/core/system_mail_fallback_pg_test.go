package core

import (
	"context"
	"crypto/ed25519"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

// installMailRouter installs a module that declares container.system_mail, approves
// mail:system and turns routing on.
func installMailRouter(t *testing.T, x *ext, h http.HandlerFunc) {
	t.Helper()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("mail-router", h)
	pkg := x.build(func(f map[string][]byte) {
		m := string(f[modules.ManifestFile])
		m = strings.Replace(m, "id: matter-clock", "id: mail-router", 1)
		m = strings.Replace(m, "name: Matter Clock", "name: Mail Router", 1)
		m = strings.Replace(m, "  events: /events\n", "  events: /events\n  system_mail: /system-mail\n", 1)
		m = strings.Replace(m, "permissions:\n", "permissions:\n  - scope: mail:system\n    reason: Deliver system mail.\n    required: false\n", 1)
		f[modules.ManifestFile] = []byte(m)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("mail-router")
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.route_through_email_module", map[string]any{"value": true})
}

func queueOutboxMail(t *testing.T, x *ext, id, to string) {
	t.Helper()
	if _, err := x.app.Pool.ExecContext(context.Background(), `INSERT INTO core.mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body) VALUES ($1, 1, 1, '', 'system', '', $2, 'Synthetic notice', 'Synthetic body')`, id, to); err != nil {
		t.Fatal(err)
	}
}

// retryDue makes every queued mail's next try due now, as if its wait over
// api.webhook_window_hours had passed.
func retryDue(t *testing.T, x *ext) {
	t.Helper()
	if _, err := x.app.Pool.ExecContext(context.Background(), `UPDATE core.mail_outbox SET updated_at = 1 WHERE sent_at = 0`); err != nil {
		t.Fatal(err)
	}
	if x.app.supervisorMailOutbox == "" {
		return
	}
	box := supervisor.OpenOutbox(x.app.supervisorMailOutbox)
	notices, err := box.Take()
	if err != nil {
		t.Fatal(err)
	}
	for i := range notices {
		notices[i].LastTry = nil
	}
	if err := finishDrain(box, notices, nil); err != nil {
		t.Fatal(err)
	}
}

// drainDue makes queued mail due, then runs DeliverMail.
func drainDue(t *testing.T, x *ext) {
	t.Helper()
	retryDue(t, x)
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func outboxRow(t *testing.T, x *ext, id string) (sent bool, attempts int, lastError string) {
	t.Helper()
	var sentAt int64
	if err := x.app.Pool.QueryRowContext(context.Background(), `SELECT sent_at, attempts, last_error FROM core.mail_outbox WHERE id = $1`, id).Scan(&sentAt, &attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	return sentAt != 0, attempts, lastError
}

// TestCORE05SystemMailFallsBackAfterAttempts: a module that keeps answering 5xx did not
// take the mail; after api.webhook_attempts tries spread over the retry window core
// sends it by SMTP, once. A drain before the next try is due doesn't try or count it.
func TestCORE05SystemMailFallsBackAfterAttempts(t *testing.T) {
	x := newExt(t)
	var mu sync.Mutex
	var keys []string
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	})
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 3})

	id, to := "018f1a00-7b3c-7d4e-8a11-mailfallbk001", "fallback@firm.example"
	queueOutboxMail(t, x, id, to)
	for i := 1; i <= 3; i++ {
		drainDue(t, x)
		if i == 1 {
			// The second try waits its share of api.webhook_window_hours.
			if _, err := x.app.DeliverMail(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, attempts, _ := outboxRow(t, x, id); attempts != 1 {
				t.Fatalf("drain before the next try was due: attempts = %d, want 1", attempts)
			}
		}
		sent, attempts, lastError := outboxRow(t, x, id)
		if i < 3 && (sent || len(x.smtp.to(to)) != 0) {
			t.Fatalf("attempt %d: sent by SMTP before the module's attempts ran out", i)
		}
		if i == 3 && (!sent || lastError != "") {
			t.Fatalf("attempt %d: sent=%v attempts=%d last_error=%q, want sent by SMTP", i, sent, attempts, lastError)
		}
	}
	if got := len(x.smtp.to(to)); got != 1 {
		t.Fatalf("SMTP copies = %d, want 1", got)
	}
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 {
		t.Fatalf("module posts = %d, want 3", len(keys))
	}
	for _, k := range keys {
		if k != id {
			t.Fatalf("Idempotency-Key %q, want %q", k, id)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestCORE05SystemMailResetIsNotSentTwice: the module takes the mail and the connection
// drops before its answer. Core must not send it by SMTP while it has tries left, even
// when the module is down on the next try, and the module's answer to the same
// Idempotency-Key settles it.
func TestCORE05SystemMailResetIsNotSentTwice(t *testing.T) {
	x := newExt(t)
	var mu sync.Mutex
	accepted := map[string]int{}
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		accepted[key]++
		first := accepted[key] == 1
		mu.Unlock()
		if first {
			// The module sent the mail, then the connection drops before the answer.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusAccepted) // replay of the first answer
	})
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 3})

	id, to := "018f1a00-7b3c-7d4e-8a11-mailreset0001", "reset@firm.example"
	queueOutboxMail(t, x, id, to)
	before := len(x.smtp.messages())
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sent, _, _ := outboxRow(t, x, id); sent || len(x.smtp.messages()) != before {
		t.Fatal("dropped connection after send fell back to SMTP")
	}

	// The module is now down: connection refused. The mail stays held, not sent by SMTP.
	x.app.sysMail.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})}
	drainDue(t, x)
	sent, _, lastError := outboxRow(t, x, id)
	if sent || len(x.smtp.to(to)) != 0 {
		t.Fatal("held mail was sent by SMTP while the module was down")
	}
	if !strings.Contains(lastError, "may already have") {
		t.Fatalf("last_error = %q, want the held message", lastError)
	}

	// The module is back; its answer to the same key settles it without a second copy.
	x.app.sysMail.HTTP = nil
	drainDue(t, x)
	if sent, _, _ := outboxRow(t, x, id); !sent {
		t.Fatal("module replay did not settle the held mail")
	}
	if len(x.smtp.to(to)) != 0 {
		t.Fatal("recipient got an SMTP copy")
	}
	mu.Lock()
	defer mu.Unlock()
	if accepted[id] != 2 {
		t.Fatalf("module posts for the mail = %d, want 2", accepted[id])
	}
	if got := fallbackAlerts(t, x, id, to); got != 0 {
		t.Fatalf("admin fallback notices = %d, want 0", got)
	}
}

// dropFirstThen installs a mail router whose first post for a key is taken and the
// connection dropped before the answer; later posts get status.
func dropFirstThen(t *testing.T, x *ext, status func() int) {
	t.Helper()
	dropFirstThenAnswer(t, x, status, "")
}

// dropFirstThenAnswer is dropFirstThen with a problem body on every answer after the
// dropped connection.
func dropFirstThenAnswer(t *testing.T, x *ext, status func() int, body string) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		seen[key]++
		first := seen[key] == 1
		mu.Unlock()
		if first {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		if body != "" {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		w.WriteHeader(status())
		if body != "" {
			_, _ = io.WriteString(w, body)
		}
	})
}

func requireHeld(t *testing.T, x *ext, id, to, when string) {
	t.Helper()
	sent, _, lastError := outboxRow(t, x, id)
	if sent || len(x.smtp.to(to)) != 0 {
		t.Fatalf("%s: held mail was sent by SMTP", when)
	}
	if !strings.Contains(lastError, "may already have") {
		t.Fatalf("%s: last_error = %q, want the held message", when, lastError)
	}
}

// TestCORE05HeldMailStaysHeldWhenRoutingOff: turning routing off does not release a
// held mail to SMTP, since the module may already have sent it.
func TestCORE05HeldMailStaysHeldWhenRoutingOff(t *testing.T) {
	x := newExt(t)
	dropFirstThen(t, x, func() int { return http.StatusAccepted })
	id, to := "018f1a00-7b3c-7d4e-8a11-mailheldoff01", "heldoff@firm.example"
	queueOutboxMail(t, x, id, to)
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireHeld(t, x, id, to, "after the dropped connection")

	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.route_through_email_module", map[string]any{"value": false})
	drainDue(t, x)
	requireHeld(t, x, id, to, "after routing was turned off")
}

// TestCORE05HeldMailReleasedByFailureAnswer: the module answers a repeated key with its
// first answer, so a 502 send_failed to a held mail means it looked up the key and did
// not send it. The mail leaves the hold and goes the normal way: a later refused
// connection sends it by SMTP.
func TestCORE05HeldMailReleasedByFailureAnswer(t *testing.T) {
	x := newExt(t)
	dropFirstThenAnswer(t, x, func() int { return http.StatusBadGateway }, `{"code":"send_failed","detail":"provider refused"}`)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 5})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailheld5xx1", "held5xx@firm.example"
	queueOutboxMail(t, x, id, to)
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireHeld(t, x, id, to, "after the dropped connection")

	drainDue(t, x)
	sent, _, lastError := outboxRow(t, x, id)
	if sent || len(x.smtp.to(to)) != 0 {
		t.Fatal("a 502 answer sent the mail by SMTP before its tries ran out")
	}
	if strings.Contains(lastError, "may already have") {
		t.Fatalf("last_error = %q: a 502 answer did not release the hold", lastError)
	}

	x.app.sysMail.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})}
	drainDue(t, x)
	if sent, _, _ := outboxRow(t, x, id); !sent || len(x.smtp.to(to)) != 1 {
		t.Fatalf("released mail: sent=%v, SMTP copies=%d, want sent once by SMTP", sent, len(x.smtp.to(to)))
	}
	if got := fallbackAlerts(t, x, id, to); got != 0 {
		t.Fatalf("admin fallback notices = %d, want 0", got)
	}
}

// TestCORE05HeldMailStaysHeldWhenRouteLookupFails: an error looking up the module route
// must not replace the hold marker, or a later drain with routing off would send by SMTP.
func TestCORE05HeldMailStaysHeldWhenRouteLookupFails(t *testing.T) {
	x := newExt(t)
	dropFirstThen(t, x, func() int { return http.StatusAccepted })
	id, to := "018f1a00-7b3c-7d4e-8a11-mailheldrte1", "heldroute@firm.example"
	queueOutboxMail(t, x, id, to)
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireHeld(t, x, id, to, "after the dropped connection")

	// The module's webhook secret no longer opens, so the route lookup fails.
	if _, err := x.app.Pool.ExecContext(context.Background(), `UPDATE core.modules SET webhook_secret = 'zz-not-sealed' WHERE id = 'mail-router'`); err != nil {
		t.Fatal(err)
	}
	drainDue(t, x)
	requireHeld(t, x, id, to, "after the route lookup failed")

	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.route_through_email_module", map[string]any{"value": false})
	drainDue(t, x)
	requireHeld(t, x, id, to, "after routing was turned off")
}

// TestCORE05HeldMailStaysHeldWhileKeyInProgress: a 409 means the module is still working
// on the first request with this key, so there is no answer yet and the mail stays held
// until its tries run out, then goes by SMTP once.
func TestCORE05HeldMailStaysHeldWhileKeyInProgress(t *testing.T) {
	x := newExt(t)
	dropFirstThenAnswer(t, x, func() int { return http.StatusConflict }, `{"code":"in_progress","message":"still working"}`)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 4})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailheld4091", "held409@firm.example"
	queueOutboxMail(t, x, id, to)
	for _, when := range []string{"after the dropped connection", "after a 409 answer", "after a second 409 answer"} {
		drainDue(t, x)
		requireHeld(t, x, id, to, when)
	}
	requireSMTPFallback(t, x, id, to)
}

// TestCORE05KeyConflictKeepsHeldMailHeld: an idempotency_conflict means the module
// already has a request under this key, so it may have sent the mail. The mail stays
// held through later drains and goes by SMTP only once its tries run out.
func TestCORE05KeyConflictKeepsHeldMailHeld(t *testing.T) {
	x := newExt(t)
	dropFirstThenAnswer(t, x, func() int { return http.StatusConflict }, `{"code":"idempotency_conflict","message":"key reused with a different body"}`)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 4})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailconf4091", "conflict409@firm.example"
	queueOutboxMail(t, x, id, to)
	for _, when := range []string{"after the dropped connection", "after a conflict answer", "after a second conflict answer"} {
		drainDue(t, x)
		requireHeld(t, x, id, to, when)
	}
	requireSMTPFallback(t, x, id, to)
}

// TestCORE05AnswersBeforeKeyLookupKeepHeldMailHeld: a 500 from a crash or an
// unhealthy store, a 401 signature refusal, and a bare 409 or 502 can all come before
// the module looks up the Idempotency-Key, so none of them shows the module did not send
// the first request. The held mail stays held through every one while it has tries
// left, then goes by SMTP once and the admins are told once.
func TestCORE05AnswersBeforeKeyLookupKeepHeldMailHeld(t *testing.T) {
	x := newExt(t)
	answers := []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusConflict, http.StatusBadGateway}
	var mu sync.Mutex
	next := 0
	dropFirstThen(t, x, func() int {
		mu.Lock()
		defer mu.Unlock()
		code := answers[next%len(answers)]
		next++
		return code
	})
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 6})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailpre5001", "prekey@firm.example"
	queueOutboxMail(t, x, id, to)
	drainDue(t, x)
	requireHeld(t, x, id, to, "after the dropped connection")
	for _, when := range []string{"after a 500 answer", "after a 401 answer", "after a bare 409 answer", "after a bare 502 answer"} {
		drainDue(t, x)
		requireHeld(t, x, id, to, when)
	}
	if got := fallbackAlerts(t, x, id, to); got != 0 {
		t.Fatalf("admin fallback notices before the last try = %d, want 0", got)
	}
	requireSMTPFallback(t, x, id, to)
}

// requireSMTPFallback runs the held mail's last try: the module still gives no answer
// that settles it, so it goes by SMTP once and the admins get one notice. A later drain
// sends nothing more.
func requireSMTPFallback(t *testing.T, x *ext, id, to string) {
	t.Helper()
	drainDue(t, x)
	if sent, _, lastError := outboxRow(t, x, id); !sent || lastError != "" || len(x.smtp.to(to)) != 1 {
		t.Fatalf("last try: sent=%v last_error=%q SMTP copies=%d, want sent once by SMTP", sent, lastError, len(x.smtp.to(to)))
	}
	drainDue(t, x)
	if got := len(x.smtp.to(to)); got != 1 {
		t.Fatalf("SMTP copies after another drain = %d, want 1", got)
	}
	if got := fallbackAlerts(t, x, id, to); got != 1 {
		t.Fatalf("admin fallback notices = %d, want 1", got)
	}
}

// TestCORE05HeldSupervisorNoticeKeepsRecipients: a held supervisor notice goes back to
// the module with the recipients of the try that left it held, even after the admin
// list changes, so the request under its Idempotency-Key stays the same.
func TestCORE05HeldSupervisorNoticeKeepsRecipients(t *testing.T) {
	x := newExt(t)
	var mu sync.Mutex
	var bodies []string
	seen := map[string]int{}
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		seen[key]++
		first := seen[key] == 1
		bodies = append(bodies, string(raw))
		mu.Unlock()
		if first {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	x.app.supervisorMailOutbox = filepath.Join(t.TempDir(), "supervisor-mail.jsonl")
	outbox := supervisor.OpenOutbox(x.app.supervisorMailOutbox)
	if err := outbox.Notify(context.Background(), "Module alert", "Synthetic supervisor notice"); err != nil {
		t.Fatal(err)
	}
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 0 {
		t.Fatalf("first drain sent=%d err=%v, want held", n, err)
	}
	rows, err := outbox.List()
	if err != nil || len(rows) != 1 || !strings.HasPrefix(rows[0].LastError, moduleUncertainPrefix) || len(rows[0].To) == 0 {
		t.Fatalf("after the dropped connection: %+v %v, want a held notice with its recipients", rows, err)
	}
	if _, err := x.app.Pool.ExecContext(context.Background(), `UPDATE users SET email = 'changed-admin@firm.example' WHERE email = $1`, rows[0].To[0]); err != nil {
		t.Fatal(err)
	}
	retryDue(t, x)
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 1 {
		t.Fatalf("second drain sent=%d err=%v", n, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || bodies[0] != bodies[1] {
		t.Fatalf("held notice changed between tries:\n%v", bodies)
	}
	for _, msg := range x.smtp.messages() {
		if strings.Contains(msg.Data, "Synthetic supervisor notice") {
			t.Fatal("held notice also went by SMTP")
		}
	}
}

// TestCORE05SupervisorNoticeKeepsRecipientsAfterFailureAnswer: a notice the module
// answered with a failure goes back with the recipients of its first try, even after
// the admin list changes, so the module never sees a changed request under the same
// Idempotency-Key and the notice is delivered rather than held for good.
func TestCORE05SupervisorNoticeKeepsRecipientsAfterFailureAnswer(t *testing.T) {
	x := newExt(t)
	var mu sync.Mutex
	var bodies []string
	seen := map[string]int{}
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		seen[key]++
		first := seen[key] == 1
		bodies = append(bodies, string(raw))
		prev := ""
		if len(bodies) > 1 {
			prev = bodies[len(bodies)-2]
		}
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if prev != string(raw) {
			// What the email module answers (SPEC 8.8) when a key comes back with a
			// different request.
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"idempotency_conflict"}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	x.app.supervisorMailOutbox = filepath.Join(t.TempDir(), "supervisor-mail.jsonl")
	outbox := supervisor.OpenOutbox(x.app.supervisorMailOutbox)
	if err := outbox.Notify(context.Background(), "Module alert", "Synthetic supervisor notice"); err != nil {
		t.Fatal(err)
	}
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 0 {
		t.Fatalf("first drain sent=%d err=%v, want a failure answer", n, err)
	}
	rows, err := outbox.List()
	if err != nil || len(rows) != 1 || strings.HasPrefix(rows[0].LastError, moduleUncertainPrefix) || len(rows[0].To) == 0 {
		t.Fatalf("after the failure answer: %+v %v, want an unheld notice with its recipients", rows, err)
	}
	if _, err := x.app.Pool.ExecContext(context.Background(), `UPDATE users SET email = 'changed-admin@firm.example' WHERE email = $1`, rows[0].To[0]); err != nil {
		t.Fatal(err)
	}
	retryDue(t, x)
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 1 {
		t.Fatalf("second drain sent=%d err=%v", n, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || bodies[0] != bodies[1] {
		t.Fatalf("notice changed between tries:\n%v", bodies)
	}
}

// fallbackAlerts counts the admin notices that held mail id went by SMTP. A notice
// names only the mail id: the mail's subject and recipient stay out, since it may be a
// walled matter's.
func fallbackAlerts(t *testing.T, x *ext, id, to string) int {
	t.Helper()
	var n int
	for _, msg := range x.smtp.messages() {
		if !strings.Contains(msg.Data, "System mail sent by SMTP") || !strings.Contains(msg.Data, id) {
			continue
		}
		if strings.Contains(msg.Data, "Synthetic notice") || strings.Contains(msg.Data, "Synthetic body") || strings.Contains(msg.Data, to) {
			t.Fatalf("fallback notice names the mail's subject or recipient:\n%s", msg.Data)
		}
		n++
	}
	return n
}

// TestCORE05HeldMailFallbackRetriedUntilSMTPWorks: a module timeout no longer retries
// forever. When SMTP refuses the fallback on the last try, the mail stays held and a
// later drain sends it once SMTP works, with one admin notice.
func TestCORE05HeldMailFallbackRetriedUntilSMTPWorks(t *testing.T) {
	x := newExt(t)
	dropFirstThen(t, x, func() int { return http.StatusBadGateway })
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 2})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailheldtold1", "heldtold@firm.example"
	queueOutboxMail(t, x, id, to)
	drainDue(t, x)
	requireHeld(t, x, id, to, "after the dropped connection")

	// The module stays down, so the mail never gets an answer.
	x.app.sysMail.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})}
	x.smtp.setReject(true)
	drainDue(t, x)
	requireHeld(t, x, id, to, "with SMTP refusing the fallback")
	x.smtp.setReject(false)
	if got := fallbackAlerts(t, x, id, to); got != 0 {
		t.Fatalf("notices while SMTP refused = %d, want 0", got)
	}
	requireSMTPFallback(t, x, id, to)
}

// TestCORE05ModuleTimeoutFallsBackAfterAttempts: a module that keeps timing out after
// reading the request is tried api.webhook_attempts times with the same key, then the
// mail goes by SMTP once.
func TestCORE05ModuleTimeoutFallsBackAfterAttempts(t *testing.T) {
	x := newExt(t)
	var mu sync.Mutex
	var keys []string
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		mu.Unlock()
		time.Sleep(100 * time.Millisecond) // longer than the client timeout below
	})
	x.app.sysMail.HTTP = &http.Client{Timeout: 30 * time.Millisecond}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 3})
	id, to := "018f1a00-7b3c-7d4e-8a11-mailtimeout3x", "timeout3@firm.example"
	queueOutboxMail(t, x, id, to)
	drainDue(t, x)
	requireHeld(t, x, id, to, "after the first timeout")
	drainDue(t, x)
	requireHeld(t, x, id, to, "after the second timeout")
	requireSMTPFallback(t, x, id, to)
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 {
		t.Fatalf("module posts = %d, want 3", len(keys))
	}
	for _, k := range keys {
		if k != id {
			t.Fatalf("Idempotency-Key %q, want %q", k, id)
		}
	}
}

// TestCORE05HeldSupervisorNoticeFallsBackAfterAttempts: a supervisor notice the module
// never answers doesn't wait forever either. After api.webhook_attempts tries it goes
// by SMTP once, to the recipients of its first try, and leaves the outbox.
func TestCORE05HeldSupervisorNoticeFallsBackAfterAttempts(t *testing.T) {
	x := newExt(t)
	installMailRouter(t, x, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	})
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.webhook_attempts", map[string]any{"value": 2})
	x.app.supervisorMailOutbox = filepath.Join(t.TempDir(), "supervisor-mail.jsonl")
	outbox := supervisor.OpenOutbox(x.app.supervisorMailOutbox)
	if err := outbox.Notify(context.Background(), "Module alert", "Synthetic supervisor notice"); err != nil {
		t.Fatal(err)
	}
	smtpCopies := func() int {
		n := 0
		for _, msg := range x.smtp.messages() {
			if strings.Contains(msg.Data, "Synthetic supervisor notice") {
				n++
			}
		}
		return n
	}
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 0 {
		t.Fatalf("first drain sent=%d err=%v, want held", n, err)
	}
	rows, err := outbox.List()
	if err != nil || len(rows) != 1 || !strings.HasPrefix(rows[0].LastError, moduleUncertainPrefix) || smtpCopies() != 0 {
		t.Fatalf("after the dropped connection: %+v %v, want a held notice and no SMTP copy", rows, err)
	}
	retryDue(t, x)
	if n, err := x.app.drainSupervisorMail(context.Background()); err != nil || n != 1 {
		t.Fatalf("last try sent=%d err=%v, want sent by SMTP", n, err)
	}
	if rows, err := outbox.List(); err != nil || len(rows) != 0 {
		t.Fatalf("after the SMTP fallback: %+v %v, want an empty outbox", rows, err)
	}
	if got := smtpCopies(); got != 1 {
		t.Fatalf("SMTP copies = %d, want 1", got)
	}
}
