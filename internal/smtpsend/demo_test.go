//go:build demo

package smtpsend

import (
	"context"
	"net"
	"net/smtp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPublicDemoSMTPOverrideAndHold(t *testing.T) {
	t.Setenv("TOGAVSU_DEMO_SMTP", "")
	if err := Send(context.Background(), "internet.invalid:465", domain.MailSecurityImplicitTLS, true, smtp.PlainAuth("", "real-user", "real-password", "internet.invalid"), "from@example.test", []string{"to@example.test"}, []byte("x")); err == nil || !strings.Contains(err.Error(), "not sent") {
		t.Fatal("empty demo relay must hold", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("TOGAVSU_DEMO_SMTP", ln.Addr().String())
	got := make(chan string, 1)
	go fakeServer(t, ln, got)
	if err := Send(context.Background(), "internet.invalid:465", domain.MailSecurityImplicitTLS, true, smtp.PlainAuth("", "real-user", "real-password", "internet.invalid"), "from@example.test", []string{"to@example.test"}, []byte("Subject: demo\r\n\r\nfictional\r\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(<-got, "fictional") {
		t.Fatal("mail catcher missed message")
	}
}
