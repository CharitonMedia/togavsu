package core

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPasuWorkspaceBrowser is selected by the hosted UI visual QC job.
// It uses a synthetic local app, and writes only synthetic screenshots.
func TestPasuWorkspaceBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	if out == "" || os.Getenv("CHROME") == "" || os.Getenv("PUPPETEER_CORE") == "" {
		t.Skip("run this case in hosted UI visual QC")
	}
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	oldMatter, _ := d.matter("Hidden beyond picker cap", "", map[string]any{"opened_on": "2022-04-05"})
	d.matter("Newer matter in picker", "", map[string]any{"opened_on": "2026-04-05"})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic accessible board card", "assignee_id": d.staffID,
	}).json, "id")
	// A real receipt resolves canonical task and matter text and the actual sender
	// in the recipient session; nothing is injected into the rendered page.
	inboxTitle := strings.Repeat("W", domain.PasuTaskTitleMaxChars)
	inboxMatter := strings.Repeat("M", 100)
	senderName := strings.Repeat("S", 80)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+d.attyID, map[string]any{"name": senderName})
	sender, senderID := d.atty, d.attyID
	longMatter, _ := d.matter(inboxMatter, "", map[string]any{"opened_on": "2021-04-05"})
	inboxTask := str(t, sender.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": inboxTitle, "matter_id": longMatter, "assignee_id": senderID,
	}).json, "id")
	receipt := str(t, sender.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": inboxTask, "recipient_id": d.staffID, "request_key": "synthetic-long-inbox-browser",
	}).json, "id")
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := []map[string]string{}
	for _, c := range d.staff.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": c.Name, "value": c.Value})
	}
	plan := map[string]any{
		"base": d.srv.URL, "task": task, "oldMatter": oldMatter, "cookies": cookies,
		"inbox": map[string]any{"receipt": receipt, "task": inboxTask, "title": inboxTitle,
			"matter": inboxMatter, "sender": senderName, "recipient": d.staffID},
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "pasu-browser-plan.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", filepath.Join("..", "..", "scripts", "ci", "pasu-qc.mjs"), p, out)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Pasu browser evidence: %v\n%s", err, output)
	}
	t.Logf("Pasu visual evidence: %s", output)
	for _, name := range []string{"pasu-desktop.png", "pasu-mobile.png", "pasu-mobile-touch-viewport.png", "pasu-desktop-narrow.png", "pasu-desktop-side.png", "pasu-mobile-inbox-long.png", "pasu-qc.json"} {
		if st, err := os.Stat(filepath.Join(out, name)); err != nil || st.Size() == 0 {
			t.Fatalf("missing visual evidence %s: %v", name, err)
		}
	}
	row := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task, nil).json
	if row["state"] != "open" || num(t, row, "version") != 4 {
		t.Fatalf("browser did not perform one keyboard, one drag and one touch mutation: %v", row)
	}
	handoff := items(t, d.staff.must(http.StatusOK, "GET", pasuInboxPath, nil))
	if len(handoff) != 1 || handoff[0]["id"] != receipt || handoff[0]["accepted_at"] != nil {
		t.Fatalf("visual check unexpectedly changed the received handoff: %v", handoff)
	}
}
