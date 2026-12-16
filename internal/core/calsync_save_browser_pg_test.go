package core

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
)

// Exercise real form submissions through the save interceptor, with an in-process
// calendar provider and disposable database. No external calendar is contacted.
func TestCalendarSyncSaveBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	mods := os.Getenv("PUPPETEER_CORE")
	if out == "" || mods == "" || os.Getenv("CHROME") == "" {
		t.Skip("TOGAVSU_QC_DIR, CHROME and PUPPETEER_CORE are required")
	}
	fake := calfake.New()
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.CalendarProviders = map[string]calsync.Connector{calsync.ProviderGoogle: fake.Connector(), calsync.ProviderMicrosoft: fake.Connector()}
	})
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []map[string]string
	for _, ck := range d.admin.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
	}
	raw, err := json.Marshal(map[string]any{"base": d.srv.URL, "cookies": cookies, "syntheticKey": googleKey, "out": out})
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "testdata/calendar-save-browser.mjs", plan)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("calendar browser: %v\n%s", err, output)
	}
	if count := d.count("SELECT COUNT(*) FROM calendar_accounts WHERE provider = 'google'"); count != 0 {
		t.Fatalf("account removal did not commit: %d", count)
	}
}
