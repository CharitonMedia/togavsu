package modules_test

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// installWithQuiesce installs matter-clock with a data folder and a quiesce path.
func (e *env) installWithQuiesce() {
	e.t.Helper()
	raw := e.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(withContainer(string(f[modules.ManifestFile]), "  data_dir: /var/lib/clock\n  quiesce: /quiesce\n"))
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		e.t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
}

// The service finds an installed module's quiesce path and webhook secret, waits
// for the module to finish its write, and skips modules it can't call.
func TestPGQuiesceInstalledModules(t *testing.T) {
	e := newEnv(t)
	var blocking atomic.Bool
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var actions []string
	e.rt.Serve("matter-clock", func(m testkit.Module) http.Handler {
		clock := matterclock.New(matterclock.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB, SkewSeconds: 300}).Handler()
		mux := http.NewServeMux()
		mux.HandleFunc("POST /quiesce", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if sender, err := modules.VerifyWebhookSender(m.WebhookSecret, r.Header, body, time.Now(), 0); err != nil || sender != marketplace.CoreSenderID {
				t.Errorf("signature: %q %v", sender, err)
			}
			mu.Lock()
			actions = append(actions, string(body))
			mu.Unlock()
			if blocking.Load() {
				entered <- struct{}{}
				<-release
			}
			w.WriteHeader(http.StatusNoContent)
		})
		mux.Handle("/", clock)
		return mux
	})
	e.installWithQuiesce()

	blocking.Store(true)
	var returned atomic.Bool
	type answer struct {
		got []modules.QuiesceResult
		err error
	}
	done := make(chan answer)
	go func() {
		got, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionQuiesce, "bk-1", []string{"matter-clock", "not-installed", "matter-clock"})
		returned.Store(true)
		done <- answer{got, err}
	}()
	<-entered
	time.Sleep(50 * time.Millisecond)
	if returned.Load() {
		t.Fatal("Quiesce returned while the module was still writing")
	}
	close(release)
	a := <-done
	blocking.Store(false)
	want := []modules.QuiesceResult{{Module: "matter-clock", State: modules.QuiesceQuiet}, {Module: "not-installed", State: modules.QuiesceSkipped}}
	if a.err != nil || len(a.got) != 2 || a.got[0] != want[0] || a.got[1] != want[1] {
		t.Fatalf("quiesce: %+v %v", a.got, a.err)
	}

	got, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "", nil)
	if err != nil || len(got) != 1 || got[0] != (modules.QuiesceResult{Module: "matter-clock", State: modules.QuiesceResumed}) {
		t.Fatalf("resume all: %+v %v", got, err)
	}
	mu.Lock()
	if len(actions) != 2 || actions[0] != `{"action":"quiesce","backup":"bk-1"}` || actions[1] != `{"action":"resume","backup":""}` {
		t.Fatalf("bodies: %q", actions)
	}
	mu.Unlock()

	if _, err := e.svc.Quiesce(e.ctx, "pause", "bk-1", nil); code(err) != domain.CodeValidation {
		t.Fatalf("bad action: %v", err)
	}

	// A disabled module is not running, so it has nothing to finish.
	if _, err := e.svc.Disable(e.ctx, e.admin, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	got, err = e.svc.Quiesce(e.ctx, modules.QuiesceActionQuiesce, "bk-2", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceSkipped {
		t.Fatalf("disabled quiesce: %+v %v", got, err)
	}
	got, err = e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-2", nil)
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceSkipped {
		t.Fatalf("disabled resume all: %+v %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(actions) != 3 || !strings.Contains(actions[2], `"action":"quiesce"`) {
		t.Fatalf("disable must drain once, then the disabled module must not be called: %q", actions)
	}
}

// A module that names no quiesce path is skipped, and resume all leaves it out.
func TestPGQuiesceSkipsModulesWithoutAPath(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(withContainer(string(f[modules.ManifestFile]), ""))
	})
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	got, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionQuiesce, "bk-1", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0] != (modules.QuiesceResult{Module: "matter-clock", State: modules.QuiesceSkipped}) {
		t.Fatalf("quiesce: %+v %v", got, err)
	}
	got, err = e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "", nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("resume all: %+v %v", got, err)
	}
}

// A module whose resume after a backup fails shows as paused on its view until a
// later resume reaches it; the time it was first seen paused stays put.
func TestPGBackupPausedShowsUntilTheModuleResumes(t *testing.T) {
	e := newEnv(t)
	var failing atomic.Bool
	e.rt.Serve("matter-clock", func(m testkit.Module) http.Handler {
		clock := matterclock.New(matterclock.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB, SkewSeconds: 300}).Handler()
		mux := http.NewServeMux()
		mux.HandleFunc("POST /quiesce", func(w http.ResponseWriter, r *http.Request) {
			if failing.Load() {
				http.Error(w, "still writing the index", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		mux.Handle("/", clock)
		return mux
	})
	e.installWithQuiesce()
	paused := func() *modules.BackupPause {
		t.Helper()
		v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
		if err != nil {
			t.Fatal(err)
		}
		return v.BackupPaused
	}
	if p := paused(); p != nil {
		t.Fatalf("paused before any backup: %+v", p)
	}

	failing.Store(true)
	got, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceFailed {
		t.Fatalf("failed resume: %+v %v", got, err)
	}
	first := paused()
	if first == nil || first.Since.IsZero() || first.Error == "" {
		t.Fatalf("not flagged after a failed resume: %+v", first)
	}
	if _, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"}); err != nil {
		t.Fatal(err)
	}
	if again := paused(); again == nil || !again.Since.Equal(first.Since) {
		t.Fatalf("second failure moved the time: %+v then %+v", first, again)
	}

	failing.Store(false)
	got, err = e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceResumed {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if p := paused(); p != nil {
		t.Fatalf("still flagged after the module resumed: %+v", p)
	}
}
