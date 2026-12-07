package marketplace

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDeploymentSafetyConfig(t *testing.T) {
	c := deploymentConfig(t)
	if _, err := LoadConfig("../deploy/marketplace/config.json"); err == nil || !strings.Contains(err.Error(), "smtp_host") || !strings.Contains(err.Error(), "author email verification needs SMTP") {
		t.Fatalf("deployment must require SMTP configuration: %v", err)
	}
	if c.PublicURL != "https://marketplace.togavsu.com" || c.OperatorEmail != "pnolan@nemolegal.com" || c.FeeMode != "off" {
		t.Fatalf("deployment config: %+v", c)
	}
	if c.StripeURL != "https://api.stripe.com" || Defaults().StripeURL != c.StripeURL {
		t.Fatalf("production Stripe destination: %q (default %q)", c.StripeURL, Defaults().StripeURL)
	}
	if len(c.AllowedInsecureRegistries) != 0 {
		t.Fatal("production deployment permits insecure registry exceptions")
	}
	readme, err := os.ReadFile("../deploy/marketplace/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Caddy", "trusted_proxies", "CIDR", "mail_from", "smtp_host", "operator_email"} {
		if !strings.Contains(string(readme), text) {
			t.Errorf("deployment guide missing %s", text)
		}
	}
}

func deploymentConfig(t *testing.T) Config {
	t.Helper()
	raw, err := os.ReadFile("../deploy/marketplace/config.json")
	if err != nil {
		t.Fatal(err)
	}
	c := Defaults()
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}
