package modules

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/web/static"
)

func TestModuleFrameHeight(t *testing.T) {
	css, err := static.FS.ReadFile("app.css")
	if err != nil {
		t.Fatal(err)
	}
	// Matter panels live outside area-module and need the same explicit height.
	for _, rule := range []string{
		`.module-frame{display:block;width:100%;height:calc(100vh - 150px)`,
		`.module-embed .module-frame{height:100vh;`,
	} {
		if !strings.Contains(string(css), rule) || strings.Contains(string(css), ".area-module .module-frame{") {
			t.Errorf("missing shared frame height rule %s", rule)
		}
	}
	for _, tc := range []struct {
		name          string
		screen, staff bool
	}{
		{"client", false, false}, {"staff-tab", true, true}, {"staff-panel", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			w := httptest.NewRecorder()
			sandbox := staffFrameSandbox
			if !tc.staff {
				sandbox = clientFrameSandbox
			}
			writeFrameSandbox(w, r, tc.screen, "Test frame", "/m/test/page", sandbox, "test", tc.staff)
			body := w.Body.String()
			for _, want := range []string{`href="/ui/static/app.css"`, `class="module-frame"`, `sandbox="` + sandbox + `"`} {
				if !strings.Contains(body, want) {
					t.Errorf("missing %s", want)
				}
			}
			if !tc.screen && !strings.Contains(body, `class="module-embed"`) {
				t.Error("bare frame needs viewport height wrapper")
			}
			if strings.Contains(body, "<style>") || strings.Contains(body, `style="`) || strings.Contains(body, "allow-same-origin") {
				t.Error("frame uses inline styles or relaxes its sandbox")
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'self'") {
				t.Error("stylesheet blocked by CSP")
			}
		})
	}
}

func TestBridgeNavigateURL(t *testing.T) {
	mod := "matter-clock"
	okCases := []struct {
		page   string
		params map[string]string
		want   string
	}{
		{"/modules/matter-clock/tabs/hours", nil, "/modules/matter-clock/tabs/hours"},
		{"/modules/matter-clock/tabs/hours", map[string]string{"matter_id": "m1"}, "/modules/matter-clock/tabs/hours?matter_id=m1"},
		{"/modules/matter-clock/widgets/today", nil, "/modules/matter-clock/widgets/today"},
		{"/modules/matter-clock/matter-items/panel", map[string]string{"matter_id": "m1"}, "/modules/matter-clock/matter-items/panel?matter_id=m1"},
		{"/practice/matters/m1", nil, "/practice/matters/m1"},
		{"/billing/invoices", nil, "/billing/invoices"},
		{"/files/f1/edit", nil, "/files/f1/edit"},
		{"/", nil, "/"},
	}
	for _, c := range okCases {
		got, ok := BridgeNavigateURL(mod, c.page, c.params)
		if !ok || got != c.want {
			t.Fatalf("allowed %q params %v: got %q ok=%v want %q", c.page, c.params, got, ok, c.want)
		}
	}
	deny := []string{
		"https://evil.example/",
		"/practice/matters?redirect=https://evil.example/",
		"http://evil.example/practice/matters",
		"//evil.example/practice",
		"/modules/other-mod/tabs/hours",
		"/modules/matter-clock/../other/tabs/x",
		"",
		"practice/matters",
	}
	for _, page := range deny {
		if got, ok := BridgeNavigateURL(mod, page, nil); ok {
			t.Fatalf("denied %q but got %q", page, got)
		}
	}
}

func TestCoreUpdate2IFrameBridgesResolveLinkedNavigation(t *testing.T) {
	embedded, err := static.FS.ReadFile("module-bridge.js")
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"frame":          frameBridgeScript("navigation-phone", true),
		"embedded-panel": string(embedded),
	} {
		t.Run(name, func(t *testing.T) {
			// Cross-module requests must reach the live staff route before the
			// local allowlist, and only a successful resolution may navigate.
			resolve := strings.Index(script, `fetch("/modules/" + encodeURIComponent(moduleId) + "/navigate?"`)
			allowlist := strings.Index(script, "if (!allowed(")
			if resolve < 0 || allowlist < resolve {
				t.Fatal("linked navigation does not use the live route before the local allowlist")
			}
			for _, required := range []string{
				`params: JSON.stringify(d.params || {})`, `credentials: "same-origin"`,
				`r.ok ? r.json() : Promise.reject(r.status)`, `if (body.url) go(body.url)`,
				`ev.source`, `contentWindow`,
			} {
				if !strings.Contains(script, required) {
					t.Fatalf("bridge missing %s", required)
				}
			}
		})
	}
}

func TestFrameBridgeScriptTopLevelNavigate(t *testing.T) {
	staff := frameBridgeScript("matter-clock", true)
	if !strings.Contains(staff, "window.top") || !strings.Contains(staff, "togavsu:editor.open") {
		t.Fatal("staff bridge missing top navigate or editor.open")
	}
	if !strings.Contains(staff, "togavsu:navigate") {
		t.Fatal("staff bridge missing navigate")
	}
}

func TestFrameBridgeScriptClientOmitsEditorOpen(t *testing.T) {
	client := frameBridgeScript("matter-clock", false)
	if strings.Contains(client, "togavsu:editor.open") {
		t.Fatal("client bridge must omit editor.open")
	}
	if !strings.Contains(client, "window.top") || !strings.Contains(client, "togavsu:navigate") {
		t.Fatal("client bridge missing top navigate")
	}
}
