package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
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
	var posts int
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		posts++
		if posts == 1 {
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
	if posts != 2 {
		t.Fatalf("module read %d posts, want 2", posts)
	}
}
