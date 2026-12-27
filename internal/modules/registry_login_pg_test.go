package modules_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

const (
	registryUser = "synthetic-registry-user"
	registryPass = "synthetic-registry-pass"
)

func (e *env) set(key, value string) {
	e.t.Helper()
	if _, err := e.app.Settings.Set(e.ctx, key, value, e.admin); err != nil {
		e.t.Fatal(err)
	}
}

// withImage points the sample's manifest at image.
func withImage(f map[string][]byte, image string) {
	lines := strings.Split(string(f[modules.ManifestFile]), "\n")
	for i, line := range lines {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "image:") {
			lines[i] = line[:len(line)-len(strings.TrimLeft(line, " "))] + "image: " + image
		}
	}
	f[modules.ManifestFile] = []byte(strings.Join(lines, "\n"))
}

func (e *env) saveRegistry(host string) {
	e.t.Helper()
	e.set("modules.registry_host", host)
	e.set("modules.registry_username", registryUser)
	e.set("modules.registry_password", registryPass)
}

func TestPGRegistryLoginGoesOnlyToItsRegistry(t *testing.T) {
	e := newEnv(t)
	e.saveRegistry("GHCR.io")
	for i, tc := range []struct {
		image string
		want  bool
	}{
		{"ghcr.io/firm/clock", true},
		{"ghcr.io.evil.example/firm/clock", false},
		{"registry.example.com/firm/clock", false},
		{"firm/clock", false},
	} {
		version := "1.0." + string(rune('1'+i))
		raw := e.build(func(f map[string][]byte) { withVersion(f, version); withImage(f, tc.image) })
		if i == 0 {
			if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
				t.Fatalf("install: %d %s", r.code, r.body)
			}
			e.approveAll("matter-clock")
		} else if r := e.do("POST", "/api/v1/modules/matter-clock/update", raw, e.as("admin")...); r.code != http.StatusAccepted || strings.Contains(r.body, registryPass) {
			t.Fatalf("update: %d %s", r.code, r.body)
		}
		got := e.rt.Last("matter-clock")
		if got.Version != version || got.Image != tc.image {
			t.Fatalf("deployed %s %s", got.Version, got.Image)
		}
		if (got.RegistryLogin != nil) != tc.want {
			t.Fatalf("%s: login sent = %v", tc.image, got.RegistryLogin != nil)
		}
		if tc.want && (got.RegistryLogin.Username != registryUser || got.RegistryLogin.Password != registryPass) {
			t.Fatal("the login isn't the saved one")
		}
		for name, v := range got.Secrets {
			if strings.Contains(v, registryPass) {
				t.Fatalf("the module got the login in %s", name)
			}
		}
	}
	// The password is sealed at rest, so a backup holds no plain copy, and no audit row
	// or module row names it.
	for _, q := range []string{`SELECT COUNT(*) FROM core.settings WHERE value LIKE '%' || $1 || '%'`,
		`SELECT COUNT(*) FROM core.audit_log WHERE old_value || new_value LIKE '%' || $1 || '%'`,
		`SELECT COUNT(*) FROM core.modules WHERE last_error LIKE '%' || $1 || '%'`} {
		if n := e.count(q, registryPass); n != 0 {
			t.Fatalf("%d rows hold the password: %s", n, q)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM core.settings WHERE key = 'modules.registry_password'`); n != 1 {
		t.Fatalf("%d saved passwords", n)
	}
	// With the password cleared there is no login to send.
	e.set("modules.registry_password", "")
	raw := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0"); withImage(f, "ghcr.io/firm/clock") })
	if r := e.do("POST", "/api/v1/modules/matter-clock/update", raw, e.as("admin")...); r.code != http.StatusAccepted || e.rt.Last("matter-clock").RegistryLogin != nil {
		t.Fatalf("no saved password: %d %s", r.code, r.body)
	}
}

func TestPGRegistryLoginNeedsSupervisorSupport(t *testing.T) {
	e := newEnv(t)
	e.rt.RegistryLoginFail = modules.ErrSupervisorTooOld
	e.saveRegistry("registry.example.com:5000")
	// A module on another registry needs no login, so an older supervisor still takes it.
	e.installSample()
	private := e.build(func(f map[string][]byte) {
		withVersion(f, "1.1.0")
		withImage(f, "registry.example.com:5000/clock")
		f["migrations/0002_new.sql"] = []byte("CREATE TABLE extra_target (id TEXT PRIMARY KEY);")
	})
	r := e.do("POST", "/api/v1/modules/matter-clock/update", private, e.as("admin")...)
	if r.code != http.StatusConflict || !strings.Contains(r.body, modules.ErrSupervisorTooOld.Error()) {
		t.Fatalf("old supervisor: %d %s", r.code, r.body)
	}
	if e.count(`SELECT COUNT(*) FROM core.schema_migrations WHERE owner = 'mod_matter_clock' AND version = 2`) != 0 || e.rt.Last("matter-clock").Version != "1.0.0" {
		t.Fatal("the running version was touched")
	}
	e.rt.RegistryLoginFail = nil
	r = e.do("POST", "/api/v1/modules/matter-clock/update", private, e.as("admin")...)
	if r.code != http.StatusAccepted || e.rt.Last("matter-clock").RegistryLogin == nil {
		t.Fatalf("current supervisor: %d %s", r.code, r.body)
	}
	e.rt.RegistryLoginFail = modules.ErrSupervisorTooOld
	deploys := len(e.rt.Deployments())
	if r := e.do("POST", "/api/v1/modules/matter-clock/enable", nil, e.as("admin")...); r.code != http.StatusConflict || len(e.rt.Deployments()) != deploys {
		t.Fatalf("enable on an old supervisor: %d %s", r.code, r.body)
	}
}

func TestPGRefusedImageDownloadTellsTheAdmin(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.rt.SetDeployFail(&modules.ImageDownloadError{Host: "ghcr.io"})
	raw := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0"); withImage(f, "ghcr.io/firm/clock") })
	if r := e.do("POST", "/api/v1/modules/matter-clock/update", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("update: %d %s", r.code, r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.LastError != "Togavsu couldn't download this module's program from ghcr.io. Check the private registry settings on this tab." {
		t.Fatalf("the admin reads %q", v.LastError)
	}
}

func TestSupervisorRegistryLogin(t *testing.T) {
	var body string
	status, answer := http.StatusOK, `{}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "synthetic"}
	ctx := context.Background()
	d := modules.Deployment{Module: "matter-clock", Image: "ghcr.io/firm/clock", Digest: "sha256:x"}
	if err := s.Deploy(ctx, d); err != nil || strings.Contains(body, "registry_login") {
		t.Fatalf("an older supervisor refuses the field when it's sent empty: %s %v", body, err)
	}
	d.RegistryLogin = &domain.RegistryLogin{Host: "ghcr.io", Username: registryUser, Password: registryPass}
	if err := s.Deploy(ctx, d); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Login domain.RegistryLogin `json:"registry_login"`
	}
	if err := json.Unmarshal([]byte(body), &sent); err != nil || sent.Login != *d.RegistryLogin {
		t.Fatalf("sent %v %v", sent, err)
	}
	status, answer = http.StatusBadGateway, `{"error":"module_image_unavailable","message":"`+registryPass+`"}`
	err := s.Deploy(ctx, d)
	if err == nil || err.Error() != "Togavsu couldn't download this module's program from ghcr.io. Check the private registry settings on this tab." {
		t.Fatalf("refused download: %v", err)
	}
	for want, a := range map[bool]string{true: `{"data_dir":true,"registry_login":true}`, false: `{"data_dir":true}`} {
		status, answer = http.StatusOK, a
		if err := s.CheckRegistryLoginCapability(ctx); (err == nil) != want {
			t.Fatalf("%s: %v", a, err)
		}
	}
}
