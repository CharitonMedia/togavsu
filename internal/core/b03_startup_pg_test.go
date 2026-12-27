package core

import (
	"crypto/ed25519"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestModulesTabShowsStartupFailureAndRetry(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic startup key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("client-portal", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>Client portal screen</h1></body></html>"))
	}))
	x.rt.Handle("phone", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>Phone screen</h1></body></html>"))
	}))
	installReleaseOnTab(t, x, "phone")
	x.approveOnTab("phone")
	installReleaseOnTab(t, x, "client-portal")
	x.rt.DeployFail = errString("portal container refused to start")
	notice, problem := approveNamedOnTab(t, x, "client-portal")
	if problem != "" {
		t.Fatalf("approve portal: %s", problem)
	}
	if !strings.Contains(notice, "didn't start") || !strings.Contains(notice, "portal container refused to start") {
		t.Fatalf("failed start notice: %s", notice)
	}
	tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	out := filepath.Join(t.TempDir(), "modules-failed.html")
	if err := os.WriteFile(out, []byte(tab.body), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="startup-client-portal">failed`, `id="start-error-client-portal"`, "portal container refused to start", "Retry start", `id="startup-phone">running`} {
		if !strings.Contains(string(saved), want) {
			t.Fatalf("persisted modules tab lacks %q", want)
		}
	}
	x.rt.DeployFail = nil
	notice, problem = x.tabForm(x.admin, "retry", mapValues("module_id", "client-portal"), nil)
	if problem != "" || !strings.Contains(notice, "running") {
		t.Fatalf("retry: notice %q problem %q", notice, problem)
	}
	tab = x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	after := filepath.Join(t.TempDir(), "modules-retried.html")
	if err := os.WriteFile(after, []byte(tab.body), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, err = os.ReadFile(after)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "portal container refused to start") {
		t.Fatal("stale portal alert remained after retry")
	}
	if !strings.Contains(string(saved), `id="startup-client-portal">running`) {
		t.Fatal("portal is not running after retry")
	}
	phone := x.admin.must(http.StatusOK, "GET", "/m/phone/", nil)
	portal := x.admin.must(http.StatusOK, "GET", "/m/client-portal/", nil)
	if !strings.Contains(phone.body, "Phone screen") {
		t.Fatalf("phone screen: %s", phone.body)
	}
	if !strings.Contains(portal.body, "Client portal screen") {
		t.Fatalf("portal screen: %s", portal.body)
	}
}

func TestInstallNoticeAndMarketplaceBadgeStayPendingApproval(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic startup key", x.priv.Public().(ed25519.PublicKey))
	notice, problem := x.tabForm(x.admin, "install", nil, releasePackageOnTab(t, x, "phone"))
	if problem != "" {
		t.Fatalf("install: %s", problem)
	}
	if strings.Contains(strings.ToLower(notice), "is installed") {
		t.Fatalf("pending install notice claimed installed: %s", notice)
	}
	if !strings.Contains(strings.ToLower(notice), "pending") {
		t.Fatalf("pending install notice: %s", notice)
	}
	tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	if !strings.Contains(tab.body, `id="startup-phone">pending_approval`) {
		t.Fatal("installed card did not show pending_approval")
	}
}

func TestDuplicateAdminRetryDeploysOnce(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic startup key", x.priv.Public().(ed25519.PublicKey))
	installReleaseOnTab(t, x, "phone")
	x.rt.DeployFail = errString("phone refused to start")
	if _, problem := approveNamedOnTab(t, x, "phone"); problem != "" {
		t.Fatalf("approve: %s", problem)
	}
	x.rt.DeployFail = nil
	if _, problem := x.tabForm(x.admin, "retry", mapValues("module_id", "phone"), nil); problem != "" {
		t.Fatalf("first retry: %s", problem)
	}
	if _, problem := x.tabForm(x.admin, "retry", mapValues("module_id", "phone"), nil); problem != "" {
		t.Fatalf("second retry: %s", problem)
	}
	n := 0
	for _, d := range x.rt.Deployments() {
		if d.Module == "phone" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate retry deployed %d times, want 1", n)
	}
}

func installReleaseOnTab(t *testing.T, x *ext, id string) {
	t.Helper()
	if _, problem := x.tabForm(x.admin, "install", nil, releasePackageOnTab(t, x, id)); problem != "" {
		t.Fatalf("install %s: %s", id, problem)
	}
}

func releasePackageOnTab(t *testing.T, x *ext, id string) []byte {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var root string
	for {
		if _, err := os.Stat(filepath.Join(dir, "scripts", "release", "lib-release.sh")); err == nil {
			root = dir
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root not found")
		}
		dir = parent
	}
	files, err := modulekit.ReadDir(filepath.Join(root, "scripts", "ci", "testdata", "release-modules", id, "package"))
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := modulekit.Archive(files)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := modulekit.SignFile(x.priv, pkg)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func approveNamedOnTab(t *testing.T, x *ext, module string) (string, string) {
	t.Helper()
	v, err := x.app.Modules.Get(t.Context(), x.adminP(), module)
	if err != nil {
		t.Fatal(err)
	}
	vals := mapValues("module_id", module)
	for _, p := range v.Permissions {
		if p.Decision == "pending" || !p.Approved {
			vals["scope:"+p.Scope] = []string{"approve"}
		}
	}
	return x.tabForm(x.admin, "permissions", vals, nil)
}

func mapValues(k, v string) map[string][]string {
	return map[string][]string{k: {v}}
}

type errString string

func (e errString) Error() string { return string(e) }
