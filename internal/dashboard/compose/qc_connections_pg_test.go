package compose

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestConnectionsInBrowser runs qc/connections.mjs in headless Chrome: an administrator
// connects a server of the firm's own and PACER, chooses tools and people, and AI Chat looks
// things up, asks first where it has to, and shows what went out. Stand-ins play the model and
// every service. It runs only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestConnectionsInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	out := testkit.NewServices(t)
	out.Found = "1. Example v. Sample, 999 S.W.9th 101 (Mo. App. 2031). A landlord who was told that a tree was rotten answers for the damage when it falls.\n2. Specimen v. Placeholder, 998 S.W.9th 55 (Mo. 2029). Nobody had told the landlord, so the tenant recovered nothing.\n\nMade-up cases, for a practice site."
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"practice-model"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		asked := string(raw)
		at := func(s string) int { return strings.LastIndex(asked, s) }
		look := func(use, with string) string {
			return "```lookup\n{\"use\": \"" + use + "\", \"with\": " + with + "}\n```"
		}
		tree, docket, alert := at("rotten tree"), at("Orchard have a federal"), at("Tell me when")
		words := ""
		switch last := max(tree, docket, alert); {
		case strings.Contains(asked, "BEGIN UNTRUSTED RESULT") && last == docket:
			words = "Yes, one. **Orchard v. Smith**, 2:31-cv-00041, was filed in the Eastern District of Missouri on February 3, 2031, according to PACER."
		case strings.Contains(asked, "BEGIN UNTRUSTED RESULT"):
			words = "It turns on whether the landlord knew.\n\n- **Example v. Sample** (Mo. App. 2031): the landlord had been told that the tree was rotten, and paid for the damage.\n- **Specimen v. Placeholder** (Mo. 2029): nobody had told the landlord, and the tenant recovered nothing.\n\nBoth are from Office library. Read them before you rely on them."
		case last == docket:
			words = look("pacer.find_cases", `{"case_title": "Orchard v."}`)
		case last == alert:
			words = look("office-library.save_alert", `{"query": "landlord rotten tree", "court": "mo"}`)
		case last == tree:
			words = look("office-library.search_opinions", `{"query": "landlord duty rotten tree falls tenant car", "court": "mo"}`)
		default:
			words = "Hello."
		}
		part, _ := json.Marshal(map[string]any{"model": "practice-model", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": words}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", part)
	}))
	defer model.Close()
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(model.Certificate())
		c.PasuConnect.Loopback = true
		c.PasuConnect.Pacer.Login, c.PasuConnect.Pacer.Search = out.URL+"/pacer/login", out.URL+"/pacer/search"
	})
	e.matter("Estate of Browser", nil)
	route := map[string]any{"connection_id": "practice", "connection_revision": 1, "model": "practice-model", "operation": "chat"}
	private := map[string]any{"route": route, "endpoint_id": "practice", "account_id": "practice", "revision": 1, "source": "admin", "reference_id": "private",
		"effective_at": time.Now().Add(-time.Hour), "expires_at": time.Now().Add(24 * time.Hour),
		"conditions": map[string]any{"private_processing": true, "training": "unknown", "retention": "unknown", "retention_days": 0, "exclusion": false}}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []any{map[string]any{"id": "practice", "revision": 1, "provider": "local", "endpoint_id": "practice", "base_url": model.URL + "/v1", "account_id": "practice", "mode": "local", "enabled": true, "has_credential": false}},
		"approvals":   []any{map[string]any{"route": route, "revision": 1, "approved": true, "allow_general": true, "allow_protected": true, "evidence": private}}})
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.admin.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "address": out.URL + "/old/mcp", "signed": out.URL + "/signed/mcp", "key": out.Key})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/connections.mjs", planFile, os.Getenv("TOGAVSU_UI_QC_OUT"))
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("connections browser case failed: %v", err)
	}
	calls := strings.Join(out.Calls(), "\n")
	if strings.Contains(calls, "save_alert") || strings.Count(calls, "pacer cases") != 1 || strings.Count(calls, "search_opinions") != 2 {
		t.Fatalf("what went out: %s", calls)
	}
}
