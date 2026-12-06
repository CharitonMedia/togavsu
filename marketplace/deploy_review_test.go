package marketplace

import (
	"os"
	"strings"
	"testing"
)

func TestDeploymentSafetyConfig(t *testing.T) {
	c, err := LoadConfig("../deploy/marketplace/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.PublicURL != "https://marketplace.togavsu.com" || c.OperatorEmail != "pnolan@nemolegal.com" || c.FeeMode != "off" {
		t.Fatalf("deployment config: %+v", c)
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
