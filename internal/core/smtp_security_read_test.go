package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

var errSecurityRead = errors.New("synthetic mail.smtp_security read error")

// securityReadFails fails every read of mail.smtp_security and reads everything else
// from memory.
type securityReadFails struct{ *settings.Memory }

func (f securityReadFails) Get(ctx context.Context, key string) (string, bool, error) {
	if key == "mail.smtp_security" {
		return "", false, errSecurityRead
	}
	return f.Memory.Get(ctx, key)
}

// A failed read of mail.smtp_security stops the send before any dial; it is not read
// as "" (auto), which could pick STARTTLS or plaintext over an explicit implicit_tls.
func TestSMTPSecurityReadErrorStopsSend(t *testing.T) {
	ctx := context.Background()
	mem := settings.NewMemory()
	for k, v := range map[string]string{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": "465", "mail.smtp_from": "firm@example.test"} {
		if err := mem.Put(ctx, k, v, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := settings.New(securityReadFails{mem}, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	err = smtpMailer{Settings: reg}.Send(ctx, billing.Message{To: []string{"client@example.test"}, Subject: "s", Text: "t"})
	if !errors.Is(err, errSecurityRead) {
		t.Fatalf("err = %v, want the mail.smtp_security read error", err)
	}
}

// The No-Go preflight reads mail.smtp_security too, so a failed read stops the decision
// before any refund instead of after it.
func TestSMTPSecurityReadErrorFailsMailPreflight(t *testing.T) {
	ctx := context.Background()
	mem := settings.NewMemory()
	for k, v := range map[string]string{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": "465", "mail.smtp_from": "firm@example.test"} {
		if err := mem.Put(ctx, k, v, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := settings.New(securityReadFails{mem}, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	if err := (&systemMailer{Settings: reg}).Configured(ctx); !errors.Is(err, errSecurityRead) {
		t.Fatalf("err = %v, want the mail.smtp_security read error", err)
	}
}
