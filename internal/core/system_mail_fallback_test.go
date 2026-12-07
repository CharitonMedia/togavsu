package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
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

// TestIsModuleUnreachableResetAfterSend: a connection the module drops after reading
// the request may have delivered the mail, so it must not count as "module not running"
// (which sends by SMTP and can deliver the mail twice).
func TestIsModuleUnreachableResetAfterSend(t *testing.T) {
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
	_, err := srv.Client().Post(srv.URL, "application/json", nil)
	if err == nil {
		t.Fatal("expected a dropped connection")
	}
	if isModuleUnreachable(err) {
		t.Fatalf("dropped connection after send counted as unreachable: %v", err)
	}
	if isModuleUnreachable(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}) {
		t.Fatal("read reset counted as unreachable")
	}
	if !isModuleUnreachable(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}) {
		t.Fatal("dial refused must count as unreachable")
	}
	if !isModuleUnreachable(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", IsNotFound: true}}) {
		t.Fatal("unknown host must count as unreachable")
	}
	if isModuleUnreachable(errors.New("EOF")) {
		t.Fatal("EOF counted as unreachable")
	}
}
