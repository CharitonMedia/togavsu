package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGStaffBannerListAdminOnly(t *testing.T) {
	e := newEnv(t)
	e.user("Cora Client", "cora@client.example", domain.RoleClient)
	raw := e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "id: matter-clock", "id: banner-mod")
		replace(f, modules.ManifestFile, "name: Matter Clock", "name: Banner")
		f[modules.ManifestFile] = append(f[modules.ManifestFile], []byte("staff_banner:\n  path: /banner\n  height: 40\n")...)
		replace(f, modules.ManifestFile, "permissions:\n", "permissions:\n  - scope: banner:show\n    reason: Staff banner.\n")
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("banner-mod")

	if r := e.do("GET", "/api/v1/modules/banners", nil, e.as("client")...); r.code != http.StatusForbidden {
		t.Errorf("client GET banners: %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/api/v1/modules/banners", nil, e.as("staff")...); r.code != http.StatusForbidden {
		t.Errorf("staff GET banners: %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/api/v1/modules/banners", nil, e.as("attorney")...); r.code != http.StatusForbidden {
		t.Errorf("attorney GET banners: %d %s", r.code, r.body)
	}
	got := e.do("GET", "/api/v1/modules/banners", nil, e.as("admin")...)
	if got.code != http.StatusOK || !strings.Contains(got.body, "banner-mod") {
		t.Fatalf("admin GET banners: %d %s", got.code, got.body)
	}
}
