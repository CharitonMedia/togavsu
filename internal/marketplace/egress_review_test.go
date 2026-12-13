package marketplace

import (
	"github.com/CharitonMedia/togavsu/internal/domain"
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

func TestEgressNoticeIDsAreStableUUIDs(t *testing.T) {
	id := egressNoticeID("module", "2026-12-06", "admin", "notification")
	if _, err := domain.ParseID(id); err != nil {
		t.Fatalf("invalid notification ID: %v", err)
	}
	if id != egressNoticeID("module", "2026-12-06", "admin", "notification") {
		t.Fatal("unstable ID")
	}
	for _, other := range []string{egressNoticeID("other", "2026-12-06", "admin", "notification"), egressNoticeID("module", "2026-12-07", "admin", "notification"), egressNoticeID("module", "2026-12-06", "admin", "mail")} {
		if other == id {
			t.Fatal("different notices share an ID")
		}
	}
}
