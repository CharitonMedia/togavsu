package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// batch1ModuleRepos are the five batch 1 marketplace modules (CU2-07).
var batch1ModuleRepos = []string{
	"documents", "email", "client-portal", "lawpay-docuseal", "quickbooks",
}

// cu207Route is one real module path under /m/{id}/ plus a body marker from that
// module's own code (not a stub).
type cu207Route struct {
	path   string
	marker string
}

var cu207RealRoutes = map[string]cu207Route{
	"matter-clock":    {path: "/tab", marker: "Hours this month"},
	"documents":       {path: "/templates", marker: "Templates"},
	"email":           {path: "/inbox", marker: "Inbox"},
	"client-portal":   {path: "/staff/inbox", marker: "Messages"},
	"lawpay-docuseal": {path: "/tab/setup", marker: "LawPay"},
	"quickbooks":      {path: "/setup", marker: "QuickBooks setup"},
}

// TestCU207Batch1ModulesUnchanged installs, runs and uninstalls matter-clock and the five
// batch 1 modules built from their public repositories at main (read-only), packaged with
// cmd/togavsu-module exactly as each repo's package step does (CU2-07 / CORE-CHANGES-2 §4.4).
//
// Each module binary is started out of process through the real testkit module runtime
// (no stub Default handler). The test hits /m/{id}/healthz and one real route per module
// and asserts a response from that module's own code, sends signed/forged events,
// then uninstalls with data deleted
// and asserts schema and routes are gone. A missing network fails the test by name.
func TestCU207Batch1ModulesUnchanged(t *testing.T) {
	if os.Getenv("TOGAVSU_TEST_DATABASE_URL") == "" {
		t.Skip("TOGAVSU_TEST_DATABASE_URL unset")
	}
	repoRoot := cu207RepoRoot(t)
	modsRoot := batch1ReposRoot(t)
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))

	// Do not use a stub Default: every module under test registers its own out-of-process
	// binary via Serve before install/approve.
	x.rt.Default = nil
	matter, contact := x.matter("CU2-07 synthetic matter", "", nil)

	dbHost, dbName := cu207DBHostName(t, x.cfg.DatabaseURL)
	binDir := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "signing.key")
	if err := os.WriteFile(keyFile, []byte(base64.StdEncoding.EncodeToString(x.priv.Seed())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runOne := func(id, bin, signedPath, schema string, installable bool) {
		t.Helper()
		x.rt.Serve(id, func(m testkit.Module) http.Handler {
			return cu207StartProcess(t, bin, m, dbHost, dbName)
		})
		pkg, err := os.ReadFile(signedPath)
		if err != nil {
			t.Fatalf("%s read package: %v", id, err)
		}
		if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
			r := x.admin.upload("/api/v1/modules", nil, pkg)
			t.Fatalf("%s install tab=%q api=%d %s", id, problem, r.code, r.body)
		}
		x.approveOnTab(id)
		mustInstalled(t, x, id)
		if x.count(`SELECT COUNT(*) FROM pg_namespace WHERE nspname = $1`, schema) != 1 {
			t.Fatalf("%s schema %s missing after install", id, schema)
		}
		ct := x.admin.must(http.StatusCreated, "POST", "/api/v1/modules/"+id+"/context-tokens", map[string]any{})
		tok := strings.TrimSpace(str(t, ct.json, "token"))
		if tok == "" {
			t.Fatalf("%s context token empty: %s", id, ct.body)
		}
		hz := x.admin.do("GET", "/m/"+id+"/healthz", nil)
		if hz.code != http.StatusOK || !strings.Contains(hz.body, "ok") {
			t.Fatalf("%s healthz via /m/: %d %s", id, hz.code, hz.body)
		}
		route, ok := cu207RealRoutes[id]
		if !ok {
			t.Fatalf("%s: no real route configured", id)
		}
		page := x.admin.do("GET", "/m/"+id+route.path+"?context="+url.QueryEscape(tok), nil)
		if page.code != http.StatusOK {
			t.Fatalf("%s real route %s: %d %s", id, route.path, page.code, page.body)
		}
		if !strings.Contains(page.body, route.marker) {
			t.Fatalf("%s real route missing marker %q: %s", id, route.marker, page.body[:min(800, len(page.body))])
		}
		if strings.Contains(page.body, "ok:"+id) {
			t.Fatalf("%s still answered with stub body", id)
		}
		if id == "lawpay-docuseal" {
			t.Run(id+"-signing-milestones", func(t *testing.T) {
				// Match the unchanged module's signing event requests using its
				// installed bearer and approvals, including viewerless execution.
				caller := newClient(t, x.srv.URL)
				caller.bearer = x.rt.Last(id).Secrets["togavsu_api_token"]
				for _, action := range []string{"fee_agreement.sent_for_signature", "fee_agreement.client_signed", "fee_agreement.executed"} {
					result := caller.must(http.StatusCreated, "POST", "/api/v1/events", map[string]any{
						"action": action, "record_type": "fee_agreement", "record_id": "synthetic-signing-agreement",
						"matter_id": matter, "summary": "Synthetic signing milestone", "client_visible": true,
					})
					if x.count("SELECT COUNT(*) FROM core.events WHERE id=$1 AND action=$2 AND module_id=$3", str(t, result.json, "id"), action, id) != 1 {
						t.Fatalf("%s milestone not stored with the module actor", action)
					}
				}
			})
		}
		// Exercise the installed manifest and real core sender, without changing any
		// module package. Client-portal deliberately subscribes to nothing (PRD 8.6).
		t.Run(id+"-signed-event", func(t *testing.T) {
			ctx := context.Background()
			installed, err := x.app.Modules.Installed(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			action := "matter.created"
			if len(installed.Manifest.Events) > 0 {
				action = strings.ReplaceAll(installed.Manifest.Events[0], "*", "updated")
			} else if id != "client-portal" {
				t.Fatal("expected module event subscription")
			}
			recordType, recordID := "matter", "synthetic-record"
			if modules.Subscribed(installed.Manifest.Events, "contact.updated") {
				action, recordType, recordID = "contact.updated", "contact", contact
			}
			eventID, err := domain.NewID()
			if err != nil {
				t.Fatal(err)
			}
			queued, err := x.app.Modules.Publish(ctx, domain.Event{Meta: domain.Meta{ID: eventID, CreatedAt: time.Now()}, Action: action, RecordType: recordType, RecordID: domain.ID(recordID)})
			if err != nil {
				t.Fatal(err)
			}
			if id == "client-portal" {
				if len(installed.Manifest.Events) != 0 || queued != 0 {
					t.Fatal("client-portal must have no event subscriptions or deliveries")
				}
				if _, err := x.app.Modules.Pump(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := x.app.Modules.Deliver(ctx); err != nil {
					t.Fatal(err)
				}
				if x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id=$1`, id) != 0 {
					t.Fatal("core queued an event for unsubscribed client-portal")
				}
				for _, request := range x.rt.Requests(id) {
					if request.Method == http.MethodPost && request.Header.Get(modules.SignatureHeader) != "" {
						t.Fatal("core sent an event to unsubscribed client-portal")
					}
				}
				return
			}
			if queued != 1 {
				t.Fatalf("expected one subscribed delivery, got %d", queued)
			}
			var payload string
			if err := x.app.Pool.QueryRowContext(ctx, `SELECT payload FROM core.module_deliveries WHERE module_id=$1 AND event_id=$2`, id, string(eventID)).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			body := []byte(payload)
			secret := x.rt.Last(id).Secrets["togavsu_webhook_secret"]
			send := func(secret string) int {
				req, err := http.NewRequest("POST", x.rt.BaseURL(id)+"/events", bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header = modules.SignWebhookHeaders(secret, time.Now(), body)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				_, _ = io.Copy(io.Discard, resp.Body)
				return resp.StatusCode
			}
			stored := func() int {
				return x.count(fmt.Sprintf(`SELECT COUNT(*) FROM %s.received_events WHERE event_id = $1`, schema), string(eventID))
			}
			if code := send("wrong-secret"); code != http.StatusUnauthorized || stored() != 0 {
				t.Fatalf("%s must refuse a forged event without storing it: HTTP %d", id, code)
			}
			if sent, err := x.app.Modules.Deliver(ctx); err != nil || sent != 1 {
				t.Fatalf("%s core signed event delivery: sent %d, error %v", id, sent, err)
			}
			if stored() != 1 {
				t.Fatalf("%s did not store exactly one verified event", id)
			}
			requests := x.rt.Requests(id)
			header := requests[len(requests)-1].Header
			stamp := header.Get(modules.TimestampHeader)
			if stamp == "" || !strings.HasPrefix(header.Get(modules.SignatureHeader), "t="+stamp+",v1=") {
				t.Fatal("core event did not use matching timestamp-authenticated v1.0.0 headers")
			}
			if code := send(secret); code < 200 || code >= 300 || stored() != 1 {
				t.Fatalf("%s duplicate event must succeed and remain stored once: HTTP %d", id, code)
			}
		})
		uninstallDelete(t, x, id)
		if x.count(`SELECT COUNT(*) FROM pg_namespace WHERE nspname = $1`, schema) != 0 {
			t.Fatalf("%s schema %s still present after uninstall", id, schema)
		}
		gone := x.admin.do("GET", "/m/"+id+"/healthz", nil)
		if gone.code != http.StatusNotFound {
			t.Fatalf("%s route after uninstall: %d %s", id, gone.code, gone.body)
		}
		_ = installable
	}

	// matter-clock from examples/matter-clock in this repo.
	mcBin := filepath.Join(binDir, "matter-clock")
	cu207GoBuild(t, repoRoot, mcBin, "./examples/matter-clock/cmd/matter-clock")
	mcPkg := filepath.Join(t.TempDir(), "matter-clock.signed.json")
	cu207Package(t, repoRoot, keyFile, filepath.Join(repoRoot, "examples/matter-clock/package"), mcPkg, false)
	runOne("matter-clock", mcBin, mcPkg, modules.SchemaFor("matter-clock"), false)

	for _, id := range batch1ModuleRepos {
		modDir := filepath.Join(modsRoot, "togavsu-"+id)
		if _, err := os.Stat(filepath.Join(modDir, "package", "togavsu-module.yaml")); err != nil {
			t.Fatalf("%s package missing at %s: %v", id, modDir, err)
		}
		bin := filepath.Join(binDir, id)
		cu207GoBuild(t, modDir, bin, "./cmd/"+id)
		signed := filepath.Join(t.TempDir(), id+".signed.json")
		cu207Package(t, repoRoot, keyFile, filepath.Join(modDir, "package"), signed, true)
		runOne(id, bin, signed, modules.SchemaFor(id), true)
	}
}

func mustInstalled(t *testing.T, x *ext, id string) {
	t.Helper()
	view := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/"+id, nil)
	if view.json["status"] != "installed" {
		t.Fatalf("%s status: %s", id, view.body)
	}
}

func uninstallDelete(t *testing.T, x *ext, id string) {
	t.Helper()
	x.admin.must(http.StatusOK, "POST", "/api/v1/modules/"+id+"/uninstall", map[string]any{
		"data": "delete", "confirmation": id,
	})
	if r := x.admin.do("GET", "/api/v1/modules/"+id, nil); r.code != http.StatusNotFound {
		t.Fatalf("%s after uninstall: %d %s", id, r.code, r.body)
	}
}

// batch1ReposRoot returns a directory holding togavsu-{id} clones at main. Prefer
// TOGAVSU_BATCH1_MODS; otherwise clone read-only into the test temp dir. A missing
// network fails with an explicit message (never a silent skip).
func batch1ReposRoot(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TOGAVSU_BATCH1_MODS"); root != "" {
		return root
	}
	root := t.TempDir()
	for _, id := range batch1ModuleRepos {
		cu207Clone(t, id, filepath.Join(root, "togavsu-"+id))
	}
	return root
}

// cu207CloneWaits are the pauses before each retry of a clone that GitHub refused for
// a moment. The repositories are public and cloned anonymously, and GitHub sometimes
// answers an anonymous clone from a shared CI address with 403, 429 or a 5xx (the
// Full acceptance run at 4c88688 got a 403 on togavsu-documents while the same clone
// passed on every other main run); those are retried, anything else fails at once.
var cu207CloneWaits = []time.Duration{5 * time.Second, 20 * time.Second, 60 * time.Second}

// cu207Clone clones one public module repository at main. It clears any credential
// helper and extra header the runner's git config carries, so a token scoped to
// another repository is never sent, and retries only GitHub's passing refusals.
func cu207Clone(t *testing.T, id, dest string) {
	t.Helper()
	url := "https://github.com/CharitonMedia/togavsu-" + id + ".git"
	for attempt := 0; ; attempt++ {
		cmd := exec.Command("git", "-c", "credential.helper=", "-c", "http.extraHeader=",
			"clone", "--depth", "1", "--branch", "main", url, dest)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		msg := string(out) + err.Error()
		if cu207NetworkMissing(msg) {
			t.Fatalf("CU2-07 requires network to clone %s (missing network): %v\n%s", url, err, out)
		}
		if attempt >= len(cu207CloneWaits) || !cu207CloneRefusedForNow(msg) {
			t.Fatalf("clone %s after %d attempts: %v\n%s", id, attempt+1, err, out)
		}
		t.Logf("clone %s attempt %d refused, retrying in %s: %s", id, attempt+1, cu207CloneWaits[attempt], strings.TrimSpace(string(out)))
		if err := os.RemoveAll(dest); err != nil {
			t.Fatal(err)
		}
		time.Sleep(cu207CloneWaits[attempt])
	}
}

// cu207CloneRefusedForNow reports whether git's output shows a refusal GitHub lifts on
// its own: rate limiting, a passing 403, or a server error.
func cu207CloneRefusedForNow(msg string) bool {
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"returned error: 403", "returned error: 429", "returned error: 500", "returned error: 502",
		"returned error: 503", "returned error: 504", "rpc failed", "early eof", "connection reset",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func cu207NetworkMissing(msg string) bool {
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"could not resolve host", "name or service not known", "network is unreachable",
		"temporary failure in name resolution", "no route to host", "connection timed out",
		"i/o timeout", "tls handshake timeout", "proxyconnect", "dial tcp",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func cu207RepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// internal/core → repo root
	root := filepath.Clean(filepath.Join(wd, "../.."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %s: %v", root, err)
	}
	return root
}

func cu207DBHostName(t *testing.T, dsn string) (host, name string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host = u.Host
	if host == "" {
		t.Fatal("database URL has no host")
	}
	name = strings.TrimPrefix(u.Path, "/")
	if i := strings.Index(name, "?"); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		name = "postgres"
	}
	return host, name
}

func cu207GoBuild(t *testing.T, dir, out, pkg string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	outb, err := cmd.CombinedOutput()
	if err != nil {
		msg := string(outb) + err.Error()
		if cu207NetworkMissing(msg) {
			t.Fatalf("CU2-07 requires network to go build %s (missing network): %v\n%s", pkg, err, outb)
		}
		t.Fatalf("go build %s in %s: %v\n%s", pkg, dir, err, outb)
	}
}

func cu207Package(t *testing.T, repoRoot, keyFile, pkgDir, outFile string, installable bool) {
	t.Helper()
	args := []string{"run", "./cmd/togavsu-module", "package"}
	if installable {
		args = append(args, "-installable")
	}
	args = append(args, "-dir", pkgDir, "-key", keyFile, "-out", outFile)
	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot
	outb, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("togavsu-module package %s: %v\n%s", pkgDir, err, outb)
	}
}

// cu207StartProcess writes deployment secrets and starts the module binary out of
// process, returning a reverse proxy to its listen address for the testkit Runtime.
func cu207StartProcess(t *testing.T, bin string, m testkit.Module, dbHost, dbName string) http.Handler {
	t.Helper()
	secrets := t.TempDir()
	for name, val := range m.Deployment.Secrets {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(val), 0o600); err != nil {
			t.Fatalf("secret %s: %v", name, err)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cmd := exec.Command(bin, "serve",
		"-listen", addr,
		"-core", m.CoreURL,
		"-secrets", secrets,
		"-db-host", dbHost,
		"-db-name", dbName,
	)
	cmd.Stdout = io.Discard
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", m.ID, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
	base := "http://" + addr
	deadline := time.Now().Add(45 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("%s process exited early: %v\nstderr: %s", m.ID, err, stderr.String())
		default:
		}
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("%s process did not become healthy: %v\nstderr: %s", m.ID, err, stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})
}
