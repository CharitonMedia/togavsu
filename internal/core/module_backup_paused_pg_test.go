package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// A module that didn't answer the resume after a backup is flagged on the Modules
// tab with a link to the Help topic on reconnecting it, until a resume reaches it.
func TestModulesTabFlagsAModulePausedAfterABackup(t *testing.T) {
	x := newExt(t)
	var failing atomic.Bool
	x.rt.Serve("matter-clock", func(m testkit.Module) http.Handler {
		clock := x.rt.Default(m)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/quiesce" && failing.Load() {
				http.Error(w, "still writing the index", http.StatusServiceUnavailable)
				return
			}
			clock.ServeHTTP(w, r)
		})
	})
	x.trustKey("Synthetic paused module", x.priv.Public().(ed25519.PublicKey))
	x.installSample()
	ctx := context.Background()

	failing.Store(true)
	if got, err := x.app.Modules.Quiesce(ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"}); err != nil || len(got) != 1 || got[0].State != modules.QuiesceFailed {
		t.Fatalf("resume: %+v %v", got, err)
	}
	tab := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil)
	for _, want := range []string{`mod-failed">Failed<`, "It stopped saving after a backup", "still writing the index", `href="/help/topics/admin-module-reconnect"`, ">Try again<"} {
		if !strings.Contains(tab.body, want) {
			t.Fatalf("modules tab lacks %q", want)
		}
	}
	help := x.admin.must(http.StatusOK, "GET", "/help/topics/admin-module-reconnect", nil)
	if !strings.Contains(help.body, "Reconnect a module") || !strings.Contains(help.body, "Turn off") {
		t.Fatalf("help topic: %s", help.body)
	}
	if out := os.Getenv("TOGAVSU_MODULE_HELP_QC_OUT"); out != "" {
		checkModuleHelpInBrowser(t, x, out)
	}

	failing.Store(false)
	if got, err := x.app.Modules.Quiesce(ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"}); err != nil || len(got) != 1 || got[0].State != modules.QuiesceResumed {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if tab = x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil); strings.Contains(tab.body, "stopped saving after a backup") {
		t.Fatal("still flagged after the module resumed")
	}
}

func checkModuleHelpInBrowser(t *testing.T, x *ext, out string) {
	t.Helper()
	base, err := url.Parse(x.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []map[string]string
	for _, cookie := range x.admin.http.Jar.Cookies(base) {
		cookies = append(cookies, map[string]string{"name": cookie.Name, "value": cookie.Value, "url": base.String()})
	}
	plan, err := json.Marshal(map[string]any{"base": base.String(), "cookies": cookies})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "node", "testdata/module-help-qc.cjs", out)
	cmd.Stdin = strings.NewReader(string(plan))
	res, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("module help browser QC: %v\n%s", err, res)
	}
	t.Logf("module help browser QC:\n%s", res)
}
