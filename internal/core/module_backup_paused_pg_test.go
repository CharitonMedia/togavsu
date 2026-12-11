package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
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
	tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil)
	for _, want := range []string{`id="paused-matter-clock"`, "Paused after a backup since", "still writing the index", `href="/help/topics/admin-module-reconnect"`} {
		if !strings.Contains(tab.body, want) {
			t.Fatalf("modules tab lacks %q", want)
		}
	}
	help := x.admin.must(http.StatusOK, "GET", "/help/topics/admin-module-reconnect", nil)
	if !strings.Contains(help.body, "Reconnect a module") || !strings.Contains(help.body, "Disable") {
		t.Fatalf("help topic: %s", help.body)
	}

	failing.Store(false)
	if got, err := x.app.Modules.Quiesce(ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"}); err != nil || len(got) != 1 || got[0].State != modules.QuiesceResumed {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if tab = x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil); strings.Contains(tab.body, "Paused after a backup") {
		t.Fatal("still flagged after the module resumed")
	}
}
