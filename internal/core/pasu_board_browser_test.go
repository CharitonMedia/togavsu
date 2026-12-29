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

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPasuBoardInBrowser is selected by the hosted UI visual QC job. It works a
// board of made-up tasks the way an office would: finding, adding, changing,
// finishing and moving them, on a computer and on a phone.
func TestPasuBoardInBrowser(t *testing.T) {
	out := os.Getenv("TOGAVSU_QC_DIR")
	if out == "" || os.Getenv("CHROME") == "" || os.Getenv("PUPPETEER_CORE") == "" {
		t.Skip("run this case in hosted UI visual QC")
	}
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	for id, name := range map[string]string{d.staffID: "Dana Reyes", d.attyID: "Sam Whitlock"} {
		d.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+id, map[string]any{"name": name})
	}
	_, lee := enrollUser(t, d.app, d.srv.URL, d.admin, "Lee Ortiz", "lee@firm.example", domain.RoleStaff)
	matters := map[string]string{}
	for _, name := range []string{"Estate of Wexley", "Okafor adoption", "Harlan estate plan", "Hartwell lease"} {
		matters[name], _ = d.matter(name, "", nil)
	}
	today := d.app.firmTime(t.Context(), d.app.now())
	day := func(n int) string { return today.AddDate(0, 0, n).Format(time.DateOnly) }
	for _, row := range []struct {
		title, matter, who, due, priority, column string
	}{
		{"File the inventory with the court", "Estate of Wexley", d.staffID, day(-1), "urgent", "open"},
		{"Call the clerk about the hearing room", "Okafor adoption", d.attyID, day(0), "high", "open"},
		{"Order a certified copy of the deed", "Harlan estate plan", d.staffID, day(1), "normal", "open"},
		{"Order the plat for lot 9", "Hartwell lease", "", day(12), "normal", "open"},
		{"Renew the postage meter", "", string(lee), day(20), "low", "open"},
		{"Draft the pour-over will", "Harlan estate plan", d.attyID, day(1), "high", pasuInProgress},
		{"Collect the home study report", "Okafor adoption", d.staffID, day(9), "normal", pasuInProgress},
		{"Checklist for closing the Wexley file", "Estate of Wexley", string(lee), day(15), "normal", pasuInProgress},
		{"Send the engagement letter", "Harlan estate plan", d.staffID, "", "normal", "done"},
		{"Name the 14 exhibits", "Hartwell lease", string(lee), "", "normal", "done"},
		{"Holiday closing notice", "", d.attyID, "", "normal", "done"},
		{"Second reminder for an old invoice", "", d.staffID, "", "low", "waived"},
	} {
		body := map[string]any{"title": row.title, "due_on": row.due, "priority": row.priority}
		if row.matter != "" {
			body["matter_id"] = matters[row.matter]
		}
		if row.who != "" {
			body["assignee_id"] = row.who
		}
		id := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, body).json, "id")
		state, started := pasuColumnState(row.column)
		if row.column != "open" {
			d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+id, map[string]any{"version": 1, "state": *state, "in_progress": *started})
		}
		if row.priority == "urgent" {
			d.staff.must(http.StatusCreated, "POST", pasuTaskPath+"/"+id+"/comments", map[string]any{"body": "The appraiser sent the signed copy. It is in the file."})
		}
	}
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookies := []map[string]string{}
	for _, c := range d.staff.http.Jar.Cookies(u) {
		cookies = append(cookies, map[string]string{"name": c.Name, "value": c.Value})
	}
	raw, err := json.Marshal(map[string]any{"base": d.srv.URL, "cookies": cookies, "tomorrow": day(1)})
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
	output, err := exec.Command("node", filepath.Join("..", "..", "scripts", "ci", "pasu-board-qc.mjs"), plan, out).CombinedOutput()
	if err != nil {
		t.Fatalf("the board in a browser: %v\n%s", err, output)
	}
	t.Logf("%s", output)
	var found struct{ State, Title, Description, Priority, DueOn string }
	if err := d.app.Pool.QueryRow(`SELECT state,title,description,priority,to_char(due_on,'YYYY-MM-DD') FROM pasu_tasks WHERE title LIKE 'Order the plat%'`).
		Scan(&found.State, &found.Title, &found.Description, &found.Priority, &found.DueOn); err != nil {
		t.Fatal(err)
	}
	if found.State != "open" || found.Title != "Order the plat for lot 19" || found.Description != "Ask for two copies." || found.Priority != "high" || found.DueOn != day(1) {
		t.Fatalf("the box saved %+v", found)
	}
	if n := d.count(`SELECT count(*) FROM pasu_tasks WHERE title IN ('Buy stamps','Mail the deed') AND state='open' AND assignee_id IS NULL`); n != 2 {
		t.Fatalf("quick add made %d tasks, want 2", n)
	}
}
