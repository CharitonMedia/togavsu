package modules_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/egress"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGMailEgressSavedSettingsAndRefusalAudit(t *testing.T) {
	for _, port := range []int{993, 443} {
		for _, secret := range []bool{false, true} {
			t.Run(strconv.Itoa(port)+"/"+map[bool]string{false: "plain", true: "sealed"}[secret], func(t *testing.T) {
				e := newEnv(t)
				raw := e.build(func(f map[string][]byte) {
					setNetwork(f, "network:\n  - host_setting: mail_host\n    port: "+strconv.Itoa(port)+"\n    reason: Read firm mail.")
					flag := "false"
					if secret {
						flag = "true"
					}
					f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "permissions:\n", "permissions:\n  - scope: module_settings:write\n    reason: Configure this module.\n", 1))
					f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "\nsettings:\n", "\nsettings:\n  - key: mail_host\n    type: string\n    label: IMAP server\n    default: default.firm.example\n    secret: "+flag+"\n", 1))
				})
				if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
					t.Fatal(r.body)
				}
				if r := e.approveAll("matter-clock"); r.code != 200 {
					t.Fatal(r.body)
				}
				p := e.app.EgressProxy().(*egress.Proxy)
				p.Resolver = egressResolver(func(_ context.Context, host string) ([]net.IPAddr, error) {
					ip := "192.168.1.10"
					if host == "togavsu-mod-matter-clock" {
						ip = "172.28.0.2"
					}
					if host == "loop.firm.example" {
						ip = "127.0.0.1"
					}
					return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
				})
				p.InterfaceAddrs = func() ([]net.Addr, error) {
					_, subnet, _ := net.ParseCIDR("172.28.0.1/24")
					return []net.Addr{subnet}, nil
				}
				dials := 0
				p.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
					dials++
					if addr != net.JoinHostPort("192.168.1.10", strconv.Itoa(port)) {
						t.Errorf("dial: %s", addr)
					}
					return nil, errors.New("test stops at validated dial")
				}
				request := func(host string, want int) {
					t.Helper()
					r := httptest.NewRequest(http.MethodConnect, "http://"+net.JoinHostPort(host, strconv.Itoa(port)), nil)
					r.Host = net.JoinHostPort(host, strconv.Itoa(port))
					r.RemoteAddr = "172.28.0.2:12345"
					w := httptest.NewRecorder()
					p.ServeHTTP(w, r)
					if w.Code != want {
						t.Fatalf("%s status %d", host, w.Code)
					}
				}
				set := func(value string) {
					t.Helper()
					if r := e.do("PUT", "/api/v1/modules/matter-clock/settings", map[string]string{"mail_host": value}, e.as("admin")...); r.code != http.StatusOK {
						t.Fatalf("admin settings: %d %s", r.code, r.body)
					}
				}
				auth := []string{"Authorization", "Bearer " + e.rt.Last("matter-clock").Secrets["togavsu_api_token"], modules.ContextHeader, e.contextFor("admin", "matter-clock", "")}
				refuse := func() {
					t.Helper()
					before := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='setting_write_denied:mail_host'`)
					r := e.do("PUT", "/api/v1/modules/matter-clock/own-settings", map[string]string{"mail_host": "10.0.0.5", "increment_minutes": "15"}, auth...)
					if r.code != http.StatusForbidden || !strings.Contains(r.body, "only a firm admin") || !strings.Contains(r.body, "mail_host") {
						t.Fatalf("module destination write: %d %s", r.code, r.body)
					}
					if got := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='setting_write_denied:mail_host' AND source='module' AND actor_id=$1 AND reason LIKE '%module=matter-clock%' AND old_value='' AND new_value=''`, string(e.admin.UserID)); got != before+1 {
						t.Fatalf("refusal audits: %d, previously %d", got, before)
					}
					if e.count(`SELECT COUNT(*) FROM core.module_settings WHERE module_id='matter-clock' AND key='increment_minutes'`) != 0 {
						t.Fatal("refused mixed write partially committed")
					}
				}
				request("default.firm.example", 403) // a default is not an admin's saved value
				value := " Mail.Firm.Example:" + strconv.Itoa(port) + " "
				if port == 443 {
					value = " https://Mail.Firm.Example:443/api "
				}
				set(value)
				refuse()
				request("10.0.0.5", 403)
				request("mail.firm.example", 502)
				wrongPort := 443
				if port == 443 {
					wrongPort = 993
				}
				r := httptest.NewRequest(http.MethodConnect, "http://mail.firm.example:"+strconv.Itoa(wrongPort), nil)
				r.Host, r.RemoteAddr = "mail.firm.example:"+strconv.Itoa(wrongPort), "172.28.0.2:12345"
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("undeclared port: %d", w.Code)
				}
				set("new.firm.example")
				request("mail.firm.example", 403)
				request("new.firm.example", 502)
				set("")
				request("new.firm.example", 403)
				set("loop.firm.example")
				request("loop.firm.example", 403)
				if dials != 2 {
					t.Fatalf("dials %d", dials)
				}
				if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='egress_denied'`); n != 5 {
					t.Fatalf("audits: %d", n)
				}
				if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND record_id='matter-clock'`); n != 1 {
					t.Fatalf("mail digests: %d", n)
				}
				if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.module_permissions SET decision='declined' WHERE module_id='matter-clock' AND scope=$1`, "network-setting:mail_host:"+strconv.Itoa(port)); err != nil {
					t.Fatal(err)
				}
				set("new.firm.example")
				refuse() // a declined permission still makes this setting admin-owned
				request("new.firm.example", 403)
				if r := e.do("PUT", "/api/v1/modules/matter-clock/own-settings", map[string]string{"increment_minutes": "15"}, auth...); r.code != http.StatusOK {
					t.Fatalf("ordinary module setting: %d %s", r.code, r.body)
				}
				if e.count(`SELECT COUNT(*) FROM core.module_settings WHERE module_id='matter-clock' AND key='increment_minutes' AND value='15'`) != 1 {
					t.Fatal("ordinary module setting was not saved")
				}
				if dials != 2 {
					t.Fatal("revoked permission allowed")
				}
			})
		}
	}
}

// A future network approval must not promote a value written by the running module.
func TestPGPendingHostSettingWriteDenied(t *testing.T) {
	e := newEnv(t)
	build := func(candidate bool) []byte {
		return e.build(func(f map[string][]byte) {
			manifest := strings.Replace(string(f[modules.ManifestFile]), "permissions:\n", "permissions:\n  - scope: module_settings:write\n    reason: Configure this module.\n", 1)
			manifest = strings.Replace(manifest, "\nsettings:\n", "\nsettings:\n  - key: future_host\n    type: string\n    label: Future server\n", 1)
			f[modules.ManifestFile] = []byte(manifest)
			if candidate {
				withVersion(f, "1.1.0")
				setNetwork(f, "network:\n  - host_setting: future_host\n    port: 443\n    reason: Connect to the configured server.")
			}
		})
	}
	if r := e.do("POST", "/api/v1/modules", build(false), e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatal(r.body)
	}
	e.approveAll("matter-clock")
	if r := e.do("POST", "/api/v1/modules/matter-clock/update", build(true), e.as("admin")...); r.code != http.StatusAccepted || r.json["outcome"] != "awaiting_approval" {
		t.Fatalf("update: %d %s", r.code, r.body)
	}
	// Exercise the shared service directly, including a background module without a viewer.
	for _, viewer := range []bool{false, true} {
		p := domain.Principal{ModuleID: "matter-clock", Source: domain.SourceModule}
		if viewer {
			p.UserID, p.Roles = e.admin.UserID, e.admin.Roles
		}
		_, err := e.svc.SetModuleSettings(e.ctx, p, "matter-clock", map[string]string{"future_host": "10.0.0.5"})
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeForbidden || !strings.Contains(api.Message, "future_host") {
			t.Fatalf("pending destination write: %v", err)
		}
	}
	if got := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='setting_write_denied:future_host' AND source='module' AND reason LIKE '%module=matter-clock%'`); got != 2 {
		t.Fatalf("pending refusal audits: %d", got)
	}
	if e.count(`SELECT COUNT(*) FROM core.module_settings WHERE module_id='matter-clock' AND key='future_host'`) != 0 {
		t.Fatal("pending destination was saved by the module")
	}
}
