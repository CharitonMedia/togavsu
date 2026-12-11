package trust

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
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

type nopSettingsAudit struct{}

func (nopSettingsAudit) SettingChanged(context.Context, settings.Change) error { return nil }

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
	reg, err := settings.New(securityReadFails{mem}, nopSettingsAudit{})
	if err != nil {
		t.Fatal(err)
	}
	if err := (SMTP{Settings: reg}).Send(ctx, "client@example.test", "s", "t"); !errors.Is(err, errSecurityRead) {
		t.Fatalf("err = %v, want the mail.smtp_security read error", err)
	}
}

// A saved blank mail.smtp_security is an error, not auto: the send stops before any
// dial with an error that names the setting.
func TestSMTPSecuritySavedBlankStopsSend(t *testing.T) {
	ctx := context.Background()
	for _, blank := range []string{"", "   "} {
		mem := settings.NewMemory()
		for k, v := range map[string]string{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": "465", "mail.smtp_from": "firm@example.test", "mail.smtp_security": blank} {
			if err := mem.Put(ctx, k, v, time.Unix(1800000000, 0), domain.ID("")); err != nil {
				t.Fatal(err)
			}
		}
		reg, err := settings.New(mem, nopSettingsAudit{})
		if err != nil {
			t.Fatal(err)
		}
		err = (SMTP{Settings: reg}).Send(ctx, "client@example.test", "s", "t")
		if !errors.Is(err, smtpsend.ErrSecurityBlank) || !strings.Contains(err.Error(), "mail.smtp_security") {
			t.Fatalf("saved %q: err = %v, want the saved blank error", blank, err)
		}
	}
}
