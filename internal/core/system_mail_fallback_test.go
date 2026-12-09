package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// TestSystemMailModuleAny2xxAccepted: a 2xx answer means the module took the mail
// (CORE-05: the module answers 202), so core never retries or falls back after one.
func TestSystemMailModuleAny2xxAccepted(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusAccepted, http.StatusNoContent} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(code)
		}))
		m := &systemMailer{HTTP: srv.Client(), Now: func() time.Time { return time.Unix(1800000000, 0) }}
		route := modules.SystemMailRoute{BaseURL: srv.URL, Path: "/system-mail", Secret: "synthetic-secret"}
		err := m.postModule(context.Background(), route, systemMail{ID: "synthetic-mail", To: []string{"synthetic@example.test"}, Text: "Synthetic notice"})
		srv.Close()
		if err != nil {
			t.Errorf("module answered %d: %v, want accepted", code, err)
		}
	}
}

func postSynthetic(t *testing.T, client *http.Client, base string) error {
	t.Helper()
	m := &systemMailer{HTTP: client, Now: func() time.Time { return time.Unix(1800000000, 0) }}
	route := modules.SystemMailRoute{BaseURL: base, Path: "/system-mail", Secret: "synthetic-secret"}
	return m.postModule(context.Background(), route, systemMail{ID: "synthetic-mail", To: []string{"synthetic@example.test"}, Text: "Synthetic notice"})
}

// TestSystemMailDroppedAfterSendIsHeld: a connection the module drops after reading
// the request may have delivered the mail, so it is held, never sent by SMTP.
func TestSystemMailDroppedAfterSendIsHeld(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	err := postSynthetic(t, srv.Client(), srv.URL)
	if !errors.As(err, &moduleUncertain{}) {
		t.Fatalf("dropped connection after send: %v, want held", err)
	}
}

// TestSystemMailNeverReachedIsUnreached: a refused connection or a request cancelled
// before it was written cannot have reached the module, so SMTP may send it.
func TestSystemMailNeverReachedIsUnreached(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	if err := postSynthetic(t, &http.Client{}, "http://"+addr); !errors.As(err, &moduleUnreached{}) {
		t.Fatalf("refused connection: %v, want unreached", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := &systemMailer{HTTP: &http.Client{}, Now: time.Now}
	route := modules.SystemMailRoute{BaseURL: "http://" + addr, Path: "/system-mail", Secret: "synthetic-secret"}
	if err := m.postModule(ctx, route, systemMail{ID: "synthetic-mail", To: []string{"synthetic@example.test"}}); !errors.As(err, &moduleUnreached{}) {
		t.Fatalf("cancelled before send: %v, want unreached", err)
	}
}

// TestSystemMailTransportResendRefusedIsHeld: the module reads the POST on a reused
// connection and goes down. Go's transport resends a request with an Idempotency-Key on
// a fresh connection, and that redial is refused. The last error is a refused dial, but
// the first try reached the module, so the mail is held, not sent by SMTP.
func TestSystemMailTransportResendRefusedIsHeld(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if posts.Add(1) == 1 {
			w.WriteHeader(http.StatusAccepted) // leaves the connection in the pool
			return
		}
		// The module took the mail, then goes down: no new connections, this one drops.
		_ = ln.Close()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := &http.Client{Transport: &http.Transport{}}
	base := "http://" + ln.Addr().String()
	if err := postSynthetic(t, client, base); err != nil {
		t.Fatalf("first post: %v", err)
	}
	err = postSynthetic(t, client, base)
	if errors.As(err, &moduleUnreached{}) || !errors.As(err, &moduleUncertain{}) {
		t.Fatalf("resend refused after the module read the request: %v, want held", err)
	}
	if n := posts.Load(); n != 2 {
		t.Fatalf("module read %d posts, want 2", n)
	}
}

// mailSettings is a settings registry with the catalog defaults (8 attempts, 24 hours).
func mailSettings(t *testing.T) *settings.Registry {
	t.Helper()
	reg, err := settings.New(settings.NewMemory(), core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// TestSystemMailHeldStaysHeldWithoutAnAnswer: an error that is not the module's answer,
// such as no request being made at all, never releases a held mail to SMTP, even past
// its tries.
func TestSystemMailHeldStaysHeldWithoutAnAnswer(t *testing.T) {
	m := &systemMailer{Settings: mailSettings(t)}
	msg := systemMail{ID: "held-no-answer", Kind: "system", To: []string{"held@firm.example"}, Retried: true, Attempts: 9,
		LastError: moduleUncertainPrefix + heldToldNote}
	for _, err := range []error{errors.New("modules: empty webhook secret"), moduleUnreached{err: errors.New("connection refused")}} {
		got := m.afterModuleFailure(context.Background(), msg, err)
		if !errors.As(got, &moduleUncertain{}) {
			t.Fatalf("%v: got %v, want the mail kept held", err, got)
		}
	}
}

// TestSystemMailRetriesSpreadOverWindow: queued mail's module tries wait the doubling
// delays of api.webhook_window_hours; with the defaults (8 tries, 24 hours) the waits
// add up to the whole window. Once the tries are used up, mail that isn't held is due
// at once for its SMTP fallback, and a held mail keeps going back to the module at the
// longest wait, not on every drain.
func TestSystemMailRetriesSpreadOverWindow(t *testing.T) {
	start := time.Unix(1800000000, 0)
	now := start
	m := &systemMailer{Settings: mailSettings(t), Now: func() time.Time { return now }}
	ctx := context.Background()
	msg := systemMail{ID: "spread", Retried: true, LastError: moduleUncertainPrefix}
	if m.due(ctx, msg) != nil {
		t.Fatal("first try not due")
	}
	var total time.Duration
	for n := 1; n < 8; n++ {
		msg.Attempts, msg.LastTry = n, now
		wait := modules.RetryDelay(n, 8, 24*time.Hour)
		now = msg.LastTry.Add(wait - time.Second)
		if !errors.Is(m.due(ctx, msg), trust.ErrNotDue) {
			t.Fatalf("try %d due %v early", n+1, time.Second)
		}
		now = msg.LastTry.Add(wait)
		if m.due(ctx, msg) != nil {
			t.Fatalf("try %d not due after %v", n+1, wait)
		}
		total += wait
	}
	if total < 23*time.Hour || total > 24*time.Hour {
		t.Fatalf("waits add up to %v, want the 24 hour window", total)
	}
	longest := modules.RetryDelay(7, 8, 24*time.Hour)
	for _, attempts := range []int{8, 12} {
		msg.Attempts, msg.LastTry = attempts, now
		if !errors.Is(m.due(ctx, msg), trust.ErrNotDue) {
			t.Fatalf("held mail with %d tries due before the longest wait", attempts)
		}
		now = msg.LastTry.Add(longest - time.Second)
		if !errors.Is(m.due(ctx, msg), trust.ErrNotDue) {
			t.Fatalf("held mail with %d tries due %v early", attempts, time.Second)
		}
		now = msg.LastTry.Add(longest)
		if m.due(ctx, msg) != nil {
			t.Fatalf("held mail with %d tries not due after %v", attempts, longest)
		}
	}
	released := systemMail{ID: "spread", Retried: true, Attempts: 8, LastTry: now, LastError: "module answered 502"}
	if m.due(ctx, released) != nil {
		t.Fatal("mail that isn't held, with its tries used up, isn't due for SMTP")
	}
	// Mail sent once for a caller is never held back.
	if m.due(ctx, systemMail{Attempts: 3, LastTry: now}) != nil {
		t.Fatal("caller mail held back")
	}
}

// TestSystemMailCallerMailNeverFallsBackWhenUncertain: mail sent once for a caller
// gets one try. A timeout after the request went out returns the held error and sends
// nothing by SMTP, so a second copy can't go out.
func TestSystemMailCallerMailNeverFallsBackWhenUncertain(t *testing.T) {
	m := &systemMailer{Settings: mailSettings(t)}
	msg := systemMail{ID: "caller", Kind: "system", To: []string{"caller@firm.example"}}
	got := m.afterModuleFailure(context.Background(), msg, moduleUncertain{err: errors.New("timeout")})
	if !errors.As(got, &moduleUncertain{}) {
		t.Fatalf("got %v, want the held error and no SMTP", got)
	}
}

// failingSettings fails every read of the webhook retry settings, like a brief
// database error, and reads everything else from memory.
type failingSettings struct{ *settings.Memory }

func (f failingSettings) Get(ctx context.Context, key string) (string, bool, error) {
	if strings.HasPrefix(key, "api.webhook_") {
		return "", false, errors.New("synthetic database error")
	}
	return f.Memory.Get(ctx, key)
}

// TestSystemMailSettingsReadErrorKeepsMailHeld: when api.webhook_attempts or
// api.webhook_window_hours can't be read, held mail with tries left isn't sent by
// SMTP. It stays as it was (trust.ErrNotDue), and a first uncertain try gets the held
// marker.
func TestSystemMailSettingsReadErrorKeepsMailHeld(t *testing.T) {
	reg, err := settings.New(failingSettings{settings.NewMemory()}, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	m := &systemMailer{Settings: reg, Now: func() time.Time { return time.Unix(1800000000, 0) }}
	ctx := context.Background()
	held := systemMail{ID: "held-read-error", Kind: "system", To: []string{"held@firm.example"}, Retried: true, Attempts: 2,
		LastError: moduleUncertainPrefix, LastTry: time.Unix(1700000000, 0)}
	if err := m.due(ctx, held); !errors.Is(err, trust.ErrNotDue) {
		t.Fatalf("due: %v, want the mail put off", err)
	}
	if err := m.deliver(ctx, held); !errors.Is(err, trust.ErrNotDue) {
		t.Fatalf("deliver: %v, want the mail left as it was", err)
	}
	if err := m.keepHeld(ctx, held, moduleUncertain{err: errors.New("timeout")}); !errors.Is(err, trust.ErrNotDue) {
		t.Fatalf("keepHeld on held mail: %v, want the mail left as it was", err)
	}
	first := systemMail{ID: "first-read-error", Kind: "system", To: []string{"held@firm.example"}, Retried: true}
	got := m.keepHeld(ctx, first, moduleUncertain{err: errors.New("timeout")})
	if !errors.As(got, &moduleUncertain{}) || strings.Contains(got.Error(), "SMTP") {
		t.Fatalf("keepHeld on a first try: %v, want it held with no SMTP", got)
	}
	got = m.afterModuleFailure(ctx, systemMail{ID: "refused-read-error", Kind: "system", To: []string{"held@firm.example"}, Retried: true},
		moduleFailed{msg: "module answered 502"})
	if got == nil || errors.Is(got, trust.ErrNotDue) || strings.Contains(got.Error(), "SMTP") {
		t.Fatalf("afterModuleFailure: %v, want the module error kept for the next drain", got)
	}
}
