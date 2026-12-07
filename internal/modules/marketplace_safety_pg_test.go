package modules_test

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/marketplace"
	service "github.com/CharitonMedia/togavsu/marketplace"
)

// Exercise the real marketplace and core alert consumer with an installed sample
// server. The runtime records both Stop and Remove, so either action fails this test.
func TestMKT12PullAndBanKeepInstalledModuleRunning(t *testing.T) {
	for _, action := range []string{"pull", "ban"} {
		t.Run(action, func(t *testing.T) {
			var database atomic.Uint64
			scan := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
					t.Error("bad scanner authorization")
				}
				w.Header().Set("Content-Type", "application/json")
				db := database.Load()
				if r.URL.Path == "/v1/database" {
					fmt.Fprintf(w, `{"clamav_db":"%d/Dec 7 2026"}`, db)
				} else if db == 0 {
					io.WriteString(w, `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
				} else {
					fmt.Fprintf(w, `{"verdict":"malware","engine":{"clamav_db":"%d/Dec 7 2026"},"malware":[{"where":"image","path":"app/fixture","signature":"Test.Malware"}],"image":{"available":true,"digest_matches":true}}`, db)
				}
			})
			e, m, call := installFromMarketplace(t, scan)
			e.logTime(e.staff, e.open.ID, 10)
			e.market.SetInstalled(e.svc)
			before, err := e.svc.Installed(e.ctx, "matter-clock")
			if err != nil {
				t.Fatal(err)
			}
			base := e.rt.BaseURL("matter-clock")
			deployments, stops := e.rt.Deployments(), e.rt.Stopped()
			assertRunning := func() {
				t.Helper()
				after, err := e.svc.Installed(e.ctx, "matter-clock")
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("installed module changed: %+v %v", after, err)
				}
				view, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
				if err != nil || !view.Enabled || e.rt.BaseURL("matter-clock") != base {
					t.Fatalf("module disabled or runtime replaced: %+v %v", view, err)
				}
				if !reflect.DeepEqual(deployments, e.rt.Deployments()) || !reflect.DeepEqual(stops, e.rt.Stopped()) {
					t.Fatal("marketplace stopped, removed or redeployed an installed module")
				}
				res, err := http.Get(base + "/healthz")
				if err != nil {
					t.Fatalf("installed runtime stopped responding: %v", err)
				}
				defer res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Fatalf("installed health: %d", res.StatusCode)
				}
				r := e.do("GET", "/m/matter-clock/widget?context="+url.QueryEscape(e.contextFor("staff", "matter-clock", "")), nil)
				if r.code != http.StatusOK || !strings.Contains(r.body, e.open.Number) {
					t.Fatalf("installed widget through core: %d %s", r.code, r.body)
				}
			}
			assertRunning()
			kind := marketplace.KindPull
			if action == "pull" {
				if code, b := call("POST", "/v1/operator/listings/matter-clock/pull", "synthetic-operator-token-0123456789abcdef", map[string]string{"note": "Synthetic pull."}); code != http.StatusOK {
					t.Fatalf("pull: %d %s", code, b)
				}
			} else {
				kind = marketplace.KindMalware
				database.Store(27800)
				if err := m.Report("192.0.2.1", service.Report{ModuleID: "matter-clock", Version: "1.0.0", Reason: "Check this image."}); err != nil {
					t.Fatal(err)
				}
				if err := m.ScanTick(e.ctx); err != nil {
					t.Fatal(err)
				}
				assertRunning()
				pending, err := e.market.Check(e.ctx)
				if err != nil || len(pending.New) != 1 || pending.New[0].Kind != marketplace.KindPull || !strings.Contains(pending.New[0].Note, "pending automatic verification") {
					t.Fatalf("pending pull must reach running firm: %+v %v", pending, err)
				}
				assertRunning()
				database.Store(27801)
				if err := m.ScanTick(e.ctx); err != nil {
					t.Fatal(err)
				}
				if code, _ := call("POST", "/v1/sessions", "", map[string]string{"email": "author@example.test", "password": "synthetic author password"}); code != http.StatusForbidden {
					t.Fatalf("author not banned: %d", code)
				}
			}
			result, err := e.market.Check(e.ctx)
			if err != nil || len(result.New) != 1 || result.New[0].Kind != kind {
				t.Fatalf("installed firm alert: %+v %v", result, err)
			}
			if _, err := e.market.FetchForInstall(e.ctx, e.admin, "matter-clock", "1.0.0"); err == nil {
				t.Fatal("pulled module still installable")
			}
			assertRunning()
			if _, err := e.market.Check(e.ctx); err != nil {
				t.Fatal(err)
			}
			assertRunning()
		})
	}
}
