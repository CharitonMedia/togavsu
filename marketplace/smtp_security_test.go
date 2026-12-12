package marketplace

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
)

func TestSMTPSecurityConfig(t *testing.T) {
	cfg := Defaults()
	if cfg.SMTPSecurity != domain.MailSecurityAuto {
		t.Fatalf("default smtp_security %q, want auto", cfg.SMTPSecurity)
	}
	cfg.SMTPHost, cfg.MailFrom, cfg.OperatorEmail = "smtp.example.test", "market@example.test", "operator@example.test"
	for _, v := range []string{domain.MailSecurityAuto, domain.MailSecuritySTARTTLS, domain.MailSecurityImplicitTLS} {
		cfg.SMTPSecurity = v
		if err := validateConfig(cfg); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
	}
	cfg.SMTPSecurity = "ssl"
	if err := validateConfig(cfg); err == nil || !strings.Contains(err.Error(), "smtp_security") {
		t.Fatalf("accepted smtp_security ssl: %v", err)
	}
	// STARTTLS on 465 would wait on a TLS server's handshake with no end, so it is refused;
	// auto and implicit_tls are fine there.
	cfg.SMTPPort = 465
	for _, v := range []string{domain.MailSecurityAuto, domain.MailSecurityImplicitTLS} {
		cfg.SMTPSecurity = v
		if err := validateConfig(cfg); err != nil {
			t.Fatalf("465 %s: %v", v, err)
		}
	}
	cfg.SMTPSecurity = domain.MailSecuritySTARTTLS
	if err := validateConfig(cfg); err == nil || !strings.Contains(err.Error(), "465") {
		t.Fatalf("accepted starttls on port 465: %v", err)
	}
}

// smtpConfig points mail at ln with security.
func smtpConfig(t *testing.T, ln net.Listener, security string) Config {
	t.Helper()
	cfg := Defaults()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg.SMTPHost, cfg.MailFrom, cfg.SMTPSecurity = host, "market@example.test", security
	cfg.SMTPPort, _ = strconv.Atoi(port)
	return cfg
}

// plainSMTP greets, answers EHLO without STARTTLS and reports every command it reads.
func plainSMTP(ln net.Listener, seen chan<- string) {
	defer close(seen)
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	conn.Write([]byte("220 fake\r\n"))
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		seen <- strings.ToUpper(strings.TrimSpace(line))
		conn.Write([]byte("250 ok\r\n"))
	}
}

// Marketplace mail goes through smtpsend: STARTTLS stays required, so a server without
// it gets no address or message.
func TestSendSMTPRequiresSTARTTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 32)
	go plainSMTP(ln, seen)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = sendSMTP(ctx, smtpConfig(t, ln, domain.MailSecurityAuto), Message{To: "author@example.test", Subject: "hi", Body: "body"})
	if !errors.Is(err, smtpsend.ErrNoSTARTTLS) {
		t.Fatalf("err = %v, want ErrNoSTARTTLS", err)
	}
	for cmd := range seen {
		if strings.HasPrefix(cmd, "MAIL") || strings.HasPrefix(cmd, "RCPT") || strings.HasPrefix(cmd, "DATA") {
			t.Fatalf("the server saw %q in plaintext", cmd)
		}
	}
}

// smtp_security implicit_tls starts TLS on connect and verifies the certificate: a
// self-signed one is refused before any SMTP command.
func TestSendSMTPImplicitTLSVerifiesCertificate(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	cert := s.TLS.Certificates[0]
	s.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 32)
	go plainSMTP(tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}}), seen)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = sendSMTP(ctx, smtpConfig(t, ln, domain.MailSecurityImplicitTLS), Message{To: "author@example.test", Subject: "hi", Body: "body"})
	var verr *tls.CertificateVerificationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want a certificate verification error", err)
	}
	for cmd := range seen {
		t.Fatalf("the server saw %q after a failed handshake", cmd)
	}
}

// A stalled implicit-TLS handshake must become a durable per-message retry,
// not block the next message. Use a short limit on the same path MailTick uses.
func TestOutboxStalledImplicitTLSRecordsRetryAndContinues(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		close(accepted)
		buf := make([]byte, 4096)
		for {
			if _, err = c.Read(buf); err != nil {
				return
			}
		}
	}()
	e := newEnv(t)
	e.m.now = func() time.Time { return e.now }
	clearMail(t, e)
	if err = e.m.commit(func(st *State) error {
		e.m.queueMail(st, "first@example.test", "first", "body")
		e.m.queueMail(st, "second@example.test", "second", "body")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := smtpConfig(t, ln, domain.MailSecurityImplicitTLS)
	delivered := false
	e.m.SetMailSender(func(ctx context.Context, msg Message) error {
		if msg.Subject == "first" {
			return sendSMTP(ctx, cfg, msg)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("subsequent send has no deadline")
		}
		delivered = true
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The connection's deadline is the send context's, so the read that hits it can
	// return a net timeout a moment before the context reports its own deadline.
	if err = e.m.mailTick(ctx, 200*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected stalled handshake deadline: %v", err)
	}
	select {
	case <-accepted:
	default:
		t.Fatal("no real SMTP connection")
	}
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("stalled connection not closed")
	}
	if !delivered {
		t.Fatal("later message did not proceed")
	}
	pending := snapshot(e).Outbox
	if len(pending) != 1 || pending[0].Subject != "first" || pending[0].Attempts != 1 || pending[0].LastError == "" || !pending[0].NextAttempt.Equal(e.now.Add(time.Minute)) {
		t.Fatalf("retry not recorded: %+v", pending)
	}
	reopened, err := Open(e.dir, cfg.AuthorSession(), func() time.Time { return e.now })
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.st.Outbox) != 1 || reopened.st.Outbox[0].Attempts != 1 {
		t.Fatal("retry did not persist")
	}
}

func TestMailTickBoundsEachSend(t *testing.T) {
	e := newEnv(t)
	clearMail(t, e)
	if err := e.m.commit(func(st *State) error { e.m.queueMail(st, "first@example.test", "first", "body"); return nil }); err != nil {
		t.Fatal(err)
	}
	called := false
	e.m.SetMailSender(func(ctx context.Context, _ Message) error {
		called = true
		d, ok := ctx.Deadline()
		if !ok || time.Until(d) > 60*time.Second || time.Until(d) < 55*time.Second {
			t.Errorf("missing 60 second per-send deadline")
		}
		return nil
	})
	if err := e.m.MailTick(context.Background()); err != nil || !called {
		t.Fatalf("mail tick: %v", err)
	}
}
