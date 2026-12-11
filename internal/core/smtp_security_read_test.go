package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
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

// blankSecurityRegistry stores a working SMTP setup with mail.smtp_security saved as
// value, as a direct database edit can leave it.
func blankSecurityRegistry(t *testing.T, value string) *settings.Registry {
	t.Helper()
	ctx := context.Background()
	mem := settings.NewMemory()
	for k, v := range map[string]string{"mail.smtp_host": "127.0.0.1", "mail.smtp_port": "465", "mail.smtp_from": "firm@example.test", "mail.smtp_security": value} {
		if err := mem.Put(ctx, k, v, time.Unix(1800000000, 0), domain.ID("")); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := settings.New(mem, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// A saved blank mail.smtp_security is an error, not auto: the send stops before any
// dial with an error that names the setting.
func TestSMTPSecuritySavedBlankStopsSend(t *testing.T) {
	for _, blank := range []string{"", "   "} {
		reg := blankSecurityRegistry(t, blank)
		err := smtpMailer{Settings: reg}.Send(context.Background(), billing.Message{To: []string{"client@example.test"}, Subject: "s", Text: "t"})
		if !errors.Is(err, smtpsend.ErrSecurityBlank) || !strings.Contains(err.Error(), "mail.smtp_security") {
			t.Fatalf("saved %q: err = %v, want the saved blank error", blank, err)
		}
	}
}

// The No-Go refund check refuses a saved blank mail.smtp_security with the same error,
// so no refund starts until an admin picks a value.
func TestSMTPSecuritySavedBlankFailsMailPreflight(t *testing.T) {
	for _, blank := range []string{"", "   "} {
		reg := blankSecurityRegistry(t, blank)
		err := (&systemMailer{Settings: reg}).Configured(context.Background())
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeConflict || api.Field != "mail.smtp_security" || api.Message != smtpsend.ErrSecurityBlank.Error() {
			t.Fatalf("saved %q: err = %v, want a conflict naming mail.smtp_security", blank, err)
		}
	}
}
