package demo

import (
	"net"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// SettingValue exposes the effective demo SMTP routing in the locked settings.
// Delivery independently enforces the same destination at the SMTP boundary.
func SettingValue(key string) (string, bool) {
	if !Enabled {
		return "", false
	}
	switch key {
	case "mail.smtp_host", "mail.smtp_port":
		host, port, _ := net.SplitHostPort(bootstrap.DemoSMTP())
		if key == "mail.smtp_host" {
			return host, true
		}
		return port, true
	case "mail.smtp_from":
		return "demo@example.test", true
	case "mail.smtp_username", "mail.smtp_password",
		"modules.registry_host", "modules.registry_username", "modules.registry_password":
		return "", true
	case "mail.smtp_starttls", "mail.route_through_email_module":
		return "false", true
	case "mail.smtp_security":
		return domain.MailSecuritySTARTTLS, true
	case "updates.paused":
		return "true", true
	}
	return "", false
}
