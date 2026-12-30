package core

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestPasuMakeBrowser runs scripts/ci/pasu-make-qc.mjs in headless Chrome: a picture and a
// video asked for in AI Chat, changed and saved, on a desktop and on a phone. A stand-in
// plays Google; the picture and the video are drawn by the script.
func TestPasuMakeBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	if out == "" || os.Getenv("CHROME") == "" || os.Getenv("PUPPETEER_CORE") == "" {
		t.Skip("run this case in hosted UI visual QC")
	}
	google, stand := newGoogleStandIn(t)
	made := t.TempDir()
	google.say = func(http.ResponseWriter, map[string]any) bool {
		time.Sleep(2 * time.Second) // long enough to see it wait, and to leave the page
		pic, _ := os.ReadFile(filepath.Join(made, "picture.png"))
		vid, _ := os.ReadFile(filepath.Join(made, "clip.mp4"))
		google.mu.Lock()
		defer google.mu.Unlock()
		google.pic, google.vid = string(pic), string(vid)
		return false
	}
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, stand)
	d.matter("Estate of Browser", "", nil)
	chooseMakers(t, d.admin)
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := []map[string]string{}
	for _, c := range d.staff.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": c.Name, "value": c.Value})
	}
	raw, err := json.Marshal(map[string]any{"base": d.srv.URL, "cookies": cookies, "made": made})
	if err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	report, err := exec.Command("node", filepath.Join("..", "..", "scripts", "ci", "pasu-make-qc.mjs"), plan, out).CombinedOutput()
	if err != nil {
		t.Fatalf("pictures and videos in the browser: %v\n%s", err, report)
	}
	t.Logf("%s", report)
}
