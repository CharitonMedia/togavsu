package smtpsend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// testCert is httptest's self-signed certificate for 127.0.0.1 and a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	return s.TLS.Certificates[0], pool
}

// dialTo sends every dial to target, so a send to a fixed port such as 465 reaches a
// listener on a free one, and verifies certificates against roots.
func dialTo(t *testing.T, target string, roots *x509.CertPool) {
	t.Helper()
	oldDial, oldRoots := dialContext, rootCAs
	dialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	rootCAs = roots
	t.Cleanup(func() { dialContext, rootCAs = oldDial, oldRoots })
}

// tlsOnlyAuth records whether net/smtp offered the credentials over TLS and refuses to
// hand them over otherwise.
type tlsOnlyAuth struct{ sawTLS *bool }

func (a tlsOnlyAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	*a.sawTLS = s.TLS
	if !s.TLS {
		return "", nil, errors.New("credentials offered without TLS")
	}
	return "PLAIN", []byte("\x00user\x00password"), nil
}

func (a tlsOnlyAuth) Next([]byte, bool) ([]byte, error) { return nil, nil }

// run serves f on ln and returns the commands it saw once the dialogue ends.
func run(t *testing.T, ln net.Listener, f fake) <-chan []string {
	t.Helper()
	seen := make(chan string, 64)
	f.seen = seen
	out := make(chan []string, 1)
	go func() {
		f.serve(t, ln)
		close(seen)
		var cmds []string
		for c := range seen {
			cmds = append(cmds, c)
		}
		out <- cmds
	}()
	return out
}

func has(cmds []string, prefix string) bool {
	for _, c := range cmds {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestImplicitTLSPicksByPortAndSetting(t *testing.T) {
	for _, c := range []struct {
		security, port string
		want           bool
	}{
		{domain.MailSecurityAuto, "465", true},
		{domain.MailSecurityAuto, "587", false},
		{domain.MailSecurityAuto, "25", false},
		{domain.MailSecuritySTARTTLS, "465", false},
		{domain.MailSecurityImplicitTLS, "587", true},
	} {
		got, err := ImplicitTLS(c.security, c.port)
		if err != nil || got != c.want {
			t.Errorf("ImplicitTLS(%q, %q) = %v, %v; want %v", c.security, c.port, got, err, c.want)
		}
	}
	if _, err := ImplicitTLS("ssl", "465"); err == nil {
		t.Error("an unknown mail.smtp_security value was accepted")
	}
	// A saved blank is an error, not auto.
	for _, blank := range []string{"", "  ", "\t"} {
		if _, err := ImplicitTLS(blank, "465"); !errors.Is(err, ErrSecurityBlank) {
			t.Errorf("ImplicitTLS(%q) err = %v, want ErrSecurityBlank", blank, err)
		}
	}
}

// Port 465 on auto starts TLS on connect, signs in over it and delivers, with STARTTLS
// required and never offered.
func TestSendPort465AutoUsesImplicitTLS(t *testing.T) {
	cert, pool := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dialTo(t, ln.Addr().String(), pool)
	got := make(chan string, 1)
	done := run(t, tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}}), fake{got: got, auth: true})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var sawTLS bool
	if err := Send(ctx, "127.0.0.1:465", domain.MailSecurityAuto, true, tlsOnlyAuth{&sawTLS}, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nover smtps\r\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
	if b := <-got; !strings.Contains(b, "over smtps") {
		t.Fatalf("server got %q", b)
	}
	cmds := <-done
	if !sawTLS || !has(cmds, "AUTH") {
		t.Fatalf("signed in over TLS %v, commands %v", sawTLS, cmds)
	}
	if has(cmds, "STARTTLS") {
		t.Fatalf("implicit TLS also sent STARTTLS: %v", cmds)
	}
}

// An explicit starttls on port 465 is honoured: plain connect, then STARTTLS before any
// credentials or addresses.
func TestSendHonorsExplicitSTARTTLSOn465(t *testing.T) {
	cert, pool := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dialTo(t, ln.Addr().String(), pool)
	got := make(chan string, 1)
	done := run(t, ln, fake{got: got, auth: true, startTLS: &tls.Config{Certificates: []tls.Certificate{cert}}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var sawTLS bool
	if err := Send(ctx, "127.0.0.1:465", domain.MailSecuritySTARTTLS, true, tlsOnlyAuth{&sawTLS}, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
	<-got
	cmds := <-done
	if !sawTLS || len(cmds) < 2 || !strings.HasPrefix(cmds[1], "STARTTLS") {
		t.Fatalf("signed in over TLS %v, commands %v; want STARTTLS right after EHLO", sawTLS, cmds)
	}
}

// Port 587 on auto still uses STARTTLS. An install with no saved value reads auto from
// the settings registry; a saved blank is refused (see TestImplicitTLSPicksByPortAndSetting).
func TestSend587StillUsesSTARTTLS(t *testing.T) {
	for _, security := range []string{domain.MailSecurityAuto} {
		cert, pool := testCert(t)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		dialTo(t, ln.Addr().String(), pool)
		got := make(chan string, 1)
		done := run(t, ln, fake{got: got, startTLS: &tls.Config{Certificates: []tls.Certificate{cert}}})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = Send(ctx, "127.0.0.1:587", security, true, nil, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nbody\r\n"))
		cancel()
		if err != nil {
			t.Fatalf("security %q: send: %v", security, err)
		}
		<-got
		if cmds := <-done; !has(cmds, "STARTTLS") {
			t.Fatalf("security %q: no STARTTLS in %v", security, cmds)
		}
		ln.Close()
	}
}

// Implicit TLS against a certificate the client doesn't trust fails before any
// credentials, addresses or message cross the connection.
func TestSendImplicitTLSRefusesBadCertificate(t *testing.T) {
	cert, _ := testCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dialTo(t, ln.Addr().String(), x509.NewCertPool())
	got := make(chan string, 1)
	done := run(t, tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}}), fake{got: got, auth: true})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var sawTLS bool
	err = Send(ctx, "127.0.0.1:465", domain.MailSecurityAuto, false, tlsOnlyAuth{&sawTLS}, "from@example.test", []string{"to@example.test"}, []byte("x"))
	var verr *tls.CertificateVerificationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want a certificate verification error", err)
	}
	if cmds := <-done; len(cmds) != 0 || len(got) != 0 {
		t.Fatalf("the server saw %v after a failed handshake", cmds)
	}
}

// oneConn is a listener that hands out conn once, so fake.serve can answer one
// connection that another loop accepted.
type oneConn struct {
	net.Listener
	conn net.Conn
	used atomic.Bool
}

func (l *oneConn) Accept() (net.Conn, error) {
	if l.used.Swap(true) {
		return nil, net.ErrClosed
	}
	return l.conn, nil
}

// Implicit TLS against a server that speaks plain SMTP fails; it never falls back to an
// unencrypted dialogue. The send dials exactly once: the server answers every
// connection, so a second, plaintext connection would be served and counted, not left
// waiting.
func TestSendImplicitTLSNeverFallsBackToPlaintext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	oldDial := dialContext
	dialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return oldDial(ctx, network, addr)
	}
	t.Cleanup(func() { dialContext = oldDial })
	got := make(chan string, 4)
	seen := make(chan string, 256)
	// Every connection is answered at once, each by a separate fake, and counted.
	var accepts atomic.Int32
	var conns sync.WaitGroup
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			conns.Add(1)
			go func() {
				defer conns.Done()
				fake{got: got, seen: seen, auth: true}.serve(t, &oneConn{Listener: ln, conn: c})
			}()
		}
	}()
	var sawTLS bool
	err = Send(context.Background(), ln.Addr().String(), domain.MailSecurityImplicitTLS, false, tlsOnlyAuth{&sawTLS}, "from@example.test", []string{"to@example.test"}, []byte("x"))
	if err == nil {
		t.Fatal("implicit TLS to a plain SMTP server succeeded")
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("the send dialed %d times, want exactly 1", n)
	}
	ln.Close()
	<-served
	conns.Wait()
	close(seen)
	if n := accepts.Load(); n != 1 {
		t.Fatalf("the server accepted %d connections, want exactly 1", n)
	}
	for c := range seen {
		if strings.HasPrefix(c, "AUTH") || strings.HasPrefix(c, "MAIL") || strings.HasPrefix(c, "RCPT") || strings.HasPrefix(c, "DATA") {
			t.Fatalf("the server saw %q in plaintext", c)
		}
	}
	if len(got) != 0 {
		t.Fatal("the message was delivered without TLS")
	}
}

// A send that signs in never offers credentials on an unencrypted connection, even to
// 127.0.0.1, where net/smtp.PlainAuth would allow it, and even with STARTTLS not
// required. Nothing else crosses the connection either.
func TestSendRefusesAuthWithoutTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	done := run(t, ln, fake{got: got, auth: true})
	auth := smtp.PlainAuth("", "user", "password", "127.0.0.1")
	err = Send(context.Background(), ln.Addr().String(), domain.MailSecuritySTARTTLS, false, auth, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nbody\r\n"))
	if !errors.Is(err, ErrAuthWithoutTLS) {
		t.Fatalf("err = %v, want ErrAuthWithoutTLS", err)
	}
	for _, c := range <-done {
		if strings.HasPrefix(c, "AUTH") || strings.HasPrefix(c, "MAIL") || strings.HasPrefix(c, "RCPT") || strings.HasPrefix(c, "DATA") {
			t.Fatalf("the server saw %q in plaintext", c)
		}
	}
	if len(got) != 0 {
		t.Fatal("the message was delivered")
	}
}

// With no username and STARTTLS not required, a server without STARTTLS still gets the
// message as a plaintext relay, with no AUTH.
func TestSendUnauthenticatedPlaintextRelay(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	done := run(t, ln, fake{got: got, auth: true})
	if err := Send(context.Background(), ln.Addr().String(), domain.MailSecuritySTARTTLS, false, nil, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nrelayed\r\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
	if b := <-got; !strings.Contains(b, "relayed") {
		t.Fatalf("server got %q", b)
	}
	if cmds := <-done; has(cmds, "AUTH") || has(cmds, "STARTTLS") {
		t.Fatalf("an unauthenticated relay sent %v", cmds)
	}
}
