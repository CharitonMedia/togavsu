package core

import (
	"context"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// recoveryMailStatus is the last password-reset mail outcome. It never stores an
// address or a token.
type recoveryMailStatus struct {
	mu   sync.Mutex
	last string
}

func (s *recoveryMailStatus) set(v string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.last = v
	s.mu.Unlock()
}

func (s *recoveryMailStatus) get() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func mailConfigured(ctx context.Context, reg *settings.Registry) bool {
	if reg == nil {
		return false
	}
	host, herr := reg.Get(ctx, "mail.smtp_host")
	from, ferr := reg.Get(ctx, "mail.smtp_from")
	return herr == nil && ferr == nil && strings.TrimSpace(host) != "" && strings.TrimSpace(from) != ""
}

func (a *App) adminTabNotice(ctx context.Context, tab string) string {
	switch tab {
	case settings.TabSecurity:
		return a.securityNotice(ctx)
	case settings.TabMail:
		return a.mailNotice(ctx)
	default:
		return ""
	}
}

func (a *App) securityNotice(ctx context.Context) string {
	roles := []struct{ key, label string }{
		{"security.totp_required.admin", "administrators"},
		{"security.totp_required.attorney", "attorneys"},
		{"security.totp_required.staff", "staff"},
		{"security.totp_required.accountant", "accountants"},
		{"security.totp_required.client", "clients"},
	}
	var required, optional []string
	for _, role := range roles {
		on := false
		if a.Settings != nil {
			if v, err := a.Settings.Get(ctx, role.key); err == nil {
				on = v == "true"
			}
		}
		if on {
			required = append(required, role.label)
		} else {
			optional = append(optional, role.label)
		}
	}
	var b strings.Builder
	b.WriteString("Passwords need at least 12 characters and cannot be a repeated character, a common guess, or the account email. ")
	if len(required) == 0 {
		b.WriteString("Two-factor is optional for every role until an administrator requires it.")
		return b.String()
	}
	b.WriteString("Two-factor is required for ")
	b.WriteString(strings.Join(required, ", "))
	if len(optional) != 0 {
		b.WriteString(". Two-factor is optional for ")
		b.WriteString(strings.Join(optional, ", "))
	}
	b.WriteString(".")
	return b.String()
}

func (a *App) mailNotice(ctx context.Context) string {
	configured := mailConfigured(ctx, a.Settings)
	last := ""
	if a.recoveryMail != nil {
		last = a.recoveryMail.get()
	}
	var b strings.Builder
	if !configured {
		b.WriteString("Password reset mail cannot be sent until the mail server and from address are set.")
	} else {
		b.WriteString("Password reset mail can be sent with the current mail settings.")
	}
	switch last {
	case "sent":
		b.WriteString(" Last password reset mail: sent.")
	case "failed":
		b.WriteString(" Last password reset mail: failed. Check the mail server settings and try a test send.")
	case "unconfigured":
		b.WriteString(" Last password reset mail: not sent because mail is not configured.")
	}
	return b.String()
}

func recoveryMailOutcome(err error) string {
	if err == nil {
		return "sent"
	}
	if err == errMailNotConfigured || strings.Contains(err.Error(), "not configured") {
		return "unconfigured"
	}
	return "failed"
}
