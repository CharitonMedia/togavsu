package smtpsend

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// fakeServer answers a minimal SMTP dialogue and records the DATA body.
func fakeServer(t *testing.T, ln net.Listener, got chan<- string) {
	t.Helper()
	serve(t, ln, got, nil, false)
}

// serve is fakeServer that also reports each command on seen (when non-nil) and, with
// stallQuit, never answers QUIT.
func serve(t *testing.T, ln net.Listener, got chan<- string, seen chan<- string, stallQuit bool) {
	t.Helper()
	fake{got: got, seen: seen, stallQuit: stallQuit}.serve(t, ln)
}

// fake is one SMTP dialogue. With startTLS it offers STARTTLS and upgrades with that
// config; with auth it offers AUTH PLAIN. Serve it on a tls.NewListener for implicit TLS.
type fake struct {
	got       chan<- string
	seen      chan<- string
	stallQuit bool
	startTLS  *tls.Config
	auth      bool
}

func (f fake) serve(t *testing.T, ln net.Listener) {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer func() { conn.Close() }()
	r := bufio.NewReader(conn)
	say := func(s string) { conn.Write([]byte(s + "\r\n")) }
	say("220 fake ESMTP")
	var body strings.Builder
	inData, upgraded := false, false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if inData {
			if line == ".\r\n" {
				inData = false
				f.got <- body.String()
				say("250 queued")
				continue
			}
			body.WriteString(line)
			continue
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		if f.seen != nil {
			f.seen <- cmd
		}
		switch {
		case strings.HasPrefix(cmd, "QUIT") && f.stallQuit:
			time.Sleep(10 * time.Second)
			return
		case strings.HasPrefix(cmd, "EHLO"):
			ext := []string{"fake"}
			if f.startTLS != nil && !upgraded {
				ext = append(ext, "STARTTLS")
			}
			if f.auth {
				ext = append(ext, "AUTH PLAIN")
			}
			for i, e := range ext {
				if i < len(ext)-1 {
					say("250-" + e)
				} else {
					say("250 " + e)
				}
			}
		case strings.HasPrefix(cmd, "STARTTLS") && f.startTLS != nil && !upgraded:
			say("220 go ahead")
			conn = tls.Server(conn, f.startTLS)
			r = bufio.NewReader(conn)
			upgraded = true
		case strings.HasPrefix(cmd, "AUTH") && f.auth:
			say("235 ok")
		case strings.HasPrefix(cmd, "DATA"):
			inData = true
			say("354 go ahead")
		case strings.HasPrefix(cmd, "QUIT"):
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func TestSendDeliversMessage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go fakeServer(t, ln, got)
	err = Send(context.Background(), ln.Addr().String(), domain.MailSecurityAuto, false, nil, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nbody\r\n"))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case b := <-got:
		if !strings.Contains(b, "body") {
			t.Fatalf("server got %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server never received DATA")
	}
}

// A server that accepts and then never speaks must not hold Send past cancellation.
func TestSendReturnsWhenCanceledOnSilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	held := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			held <- c // accept, never write the greeting
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Send(ctx, ln.Addr().String(), domain.MailSecurityAuto, false, nil, "a@example.test", []string{"b@example.test"}, []byte("x"))
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send still blocked 5s after cancel")
	}
	select {
	case c := <-held:
		c.Close()
	default:
	}
}

// The deadline alone ends a stalled send even when nobody cancels.
func TestSendHonorsDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			time.Sleep(10 * time.Second)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = Send(ctx, ln.Addr().String(), domain.MailSecurityAuto, false, nil, "a@example.test", []string{"b@example.test"}, []byte("x"))
	if err == nil {
		t.Fatal("want an error from a silent server")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("Send took %v past a 300ms deadline", time.Since(start))
	}
}

// Opus checkpoint P1: with STARTTLS required, a server that does not offer it gets no
// address and no message, and the send fails with ErrNoSTARTTLS.
func TestSendRequiresSTARTTLSWhenAsked(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	seen := make(chan string, 32)
	done := make(chan struct{})
	go func() { serve(t, ln, got, seen, false); close(done) }()
	err = Send(context.Background(), ln.Addr().String(), domain.MailSecurityAuto, true, nil, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nclient data\r\n"))
	if !errors.Is(err, ErrNoSTARTTLS) {
		t.Fatalf("err = %v, want ErrNoSTARTTLS", err)
	}
	<-done
	close(seen)
	for cmd := range seen {
		if strings.HasPrefix(cmd, "MAIL") || strings.HasPrefix(cmd, "RCPT") || strings.HasPrefix(cmd, "DATA") {
			t.Fatalf("the server saw %q in plaintext", cmd)
		}
	}
	if len(got) != 0 {
		t.Fatal("the message was delivered without STARTTLS")
	}
}

// Opus checkpoint P2: once the server accepts the message after DATA, a QUIT that never
// comes back is not a failed send.
func TestSendSucceedsWhenQuitStalls(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go serve(t, ln, got, nil, true)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := Send(ctx, ln.Addr().String(), domain.MailSecurityAuto, false, nil, "from@example.test", []string{"to@example.test"}, []byte("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatalf("Send reported %v for a message the server accepted", err)
	}
	if len(got) != 1 {
		t.Fatal("the server never received DATA")
	}
}
