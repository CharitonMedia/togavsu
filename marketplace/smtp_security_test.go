package marketplace

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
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
