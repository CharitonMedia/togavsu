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
					f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "settings:", "settings:\n  - key: mail_host\n    type: string\n    label: IMAP server\n    default: default.firm.example\n    secret: "+flag, 1))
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
					if _, err := e.svc.SetModuleSettings(e.ctx, e.admin, "matter-clock", map[string]string{"mail_host": value}); err != nil {
						t.Fatal(err)
					}
				}
				request("default.firm.example", 403) // a default is not an admin's saved value
				value := " Mail.Firm.Example:" + strconv.Itoa(port) + " "
				if port == 443 {
					value = " https://Mail.Firm.Example:443/api "
				}
				set(value)
				request("mail.firm.example", 502)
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
				if n := e.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity='module:matter-clock' AND field='egress_denied'`); n != 4 {
					t.Fatalf("audits: %d", n)
				}
				if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind='module_egress_denied' AND record_id='matter-clock'`); n != 1 {
					t.Fatalf("mail digests: %d", n)
				}
				if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.module_permissions SET decision='declined' WHERE module_id='matter-clock' AND scope=$1`, "network-setting:mail_host:"+strconv.Itoa(port)); err != nil {
					t.Fatal(err)
				}
				set("new.firm.example")
				request("new.firm.example", 403)
				if dials != 2 {
					t.Fatal("revoked permission allowed")
				}
			})
		}
	}
}
