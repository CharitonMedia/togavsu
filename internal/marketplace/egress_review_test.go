package marketplace

import (
	"strings"
	"testing"
)

func TestEgressHostSanitization(t *testing.T) {
	for _, host := range []string{"evil<script>\r\n@example.com:443", strings.Repeat("x", 300), "<svg onload='evil'>é.test"} {
		got := SanitizeEgressHost(host)
		if len(got) > 253 {
			t.Fatal("host too long")
		}
		for _, c := range got {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".-:", c)) {
				t.Fatalf("unsafe host: %q", got)
			}
		}
	}
	if SanitizeEgressHost("api.example.com:443") != "api.example.com:443" {
		t.Fatal("valid host changed")
	}
}
