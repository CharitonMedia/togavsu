package compose

import (
	"bytes"
	"encoding/json"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
)

// importStatement posts a synthetic statement file through the Bank statements form.
func importStatement(t *testing.T, c *client, account, name, data string) resp {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("csrf", c.csrf)
	_ = w.WriteField("idempotency_key", "synthetic-import-"+name)
	fw, err := w.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte(data))
	_ = w.Close()
	req, err := http.NewRequest("POST", c.base+"/trust/bank/"+account+"/import", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	res, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return resp{code: res.StatusCode, body: string(raw), loc: res.Header.Get("Location")}
}

// syntheticCSV is a bank CSV with made-up rows.
const syntheticCSV = "Date,Description,Amount\n2026-03-02,Synthetic deposit,640.00\n2026-03-03,Synthetic bank fee,-5.00\n"

// The bank, bank lines, import, worksheet, reconciliation and notification screens draw
// their panels with the setup bar for staff as well as attorneys, and a panel with
// nothing to show on a visit is left off.
func TestTrustBankPagesDrawPanelsAndSetupBar(t *testing.T) {
	e := newEnv(t)
	id, _, clientID := e.matter("Estate of Marchetti", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": e.account, "client_id": clientID, "matter_id": id,
		"entry_type": "deposit", "amount_cents": 640_00, "method": "check", "description": "Synthetic deposit"})
	bal := int64(640_00)
	rec := str(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/trust-reconciliations", map[string]any{"trust_account_id": e.account,
		"statement_on": "2026-03-31", "statement_balance_cents": bal}).json, "id")
	bank := "/trust/bank/" + e.account
	for path, panels := range map[string][]string{
		"/trust/bank":    {"bank-about", "bank-accounts"},
		bank:             {"match-help", "suggestions", "unmatched-lines", "match-by-hand", "matched", "imports"},
		bank + "/import": {"import-result", "import-next", "import-choose", "import-sample"},
		bank + "/worksheet?end=2026-03-31&statement_balance=640.00": {"worksheet-form", "three-way", "in-transit", "outstanding", "client-balances", "sign-off"},
		"/trust/reconciliations/" + rec:                             {"reconciliation", "recon-sign"},
		"/trust/notifications":                                      {"notes-actions", "notes-list"},
	} {
		for _, c := range []*client{e.staff, e.atty} {
			for _, mode := range []string{"", "edit=1"} {
				url := path
				if mode != "" && strings.Contains(path, "?") {
					url += "&" + mode
				} else if mode != "" {
					url += "?" + mode
				}
				body := c.must(http.StatusOK, "GET", url, nil).body
				has(t, body, `id="page-setups"`)
				at := -1
				for _, p := range panels {
					i := strings.Index(body, `data-panel="`+p+`"`)
					if i <= at {
						t.Fatalf("%s: panel %s missing or out of order", url, p)
					}
					at = i
				}
				if mode != "" {
					has(t, body, `id="edit-done"`, `id="customize-hint"`, `id="hidden-panels"`)
				}
			}
		}
	}
	// An unsigned reconciliation has no report, Reopen or versions; the worksheet has no
	// bank lines with no ledger entry before a statement is imported.
	lacks(t, e.atty.must(http.StatusOK, "GET", "/trust/reconciliations/"+rec, nil).body, `data-panel="recon-report"`, `data-panel="reopen"`, `data-panel="versions"`)
	lacks(t, e.atty.must(http.StatusOK, "GET", bank+"/worksheet", nil).body, `data-panel="bank-only"`)
	// The accountant arranges the bank screens too.
	has(t, e.acct.must(http.StatusOK, "GET", bank, nil).body, `data-panel="unmatched-lines"`, `id="page-setups"`)

	// An import's result shows what it did and where to go next, with the setup bar,
	// and Customize opens the import screen, which a browser can open.
	r := importStatement(t, e.admin, e.account, "synthetic.csv", syntheticCSV)
	if r.code != http.StatusOK || !strings.Contains(r.body, "Import choices") {
		t.Fatalf("CSV import asks for columns: %d %.1500s", r.code, r.body)
	}
	has(t, r.body, `data-panel="import-choose"`, `data-panel="import-sample"`, "Synthetic bank fee")
	var importHref string
	for _, m := range regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(r.body, -1) {
		raw := html.UnescapeString(m[1])
		if strings.Contains(raw, bank+"/import?") {
			importHref = raw
			break
		}
	}
	u, err := url.Parse(importHref)
	posted := regexp.MustCompile(`name="upload_id" value="([^"]+)"`).FindStringSubmatch(r.body)
	if err != nil || u.Query().Get("edit") != "1" || u.Query().Get("upload_id") == "" || posted == nil || posted[1] != u.Query().Get("upload_id") {
		t.Fatalf("import customize href %q upload %v", importHref, posted)
	}
	lacks(t, r.body, `data-panel="import-result"`)

	// Every page is listed for agents.
	listed := layoutPages(t, e.staff)
	for _, pg := range []string{"trust-bank", "trust-bank-lines", "trust-bank-import", "trust-worksheet", "trust-signoff", "trust-notifications"} {
		has(t, listed, `"id":"`+pg+`"`)
	}
	has(t, listed, `"id":"match-by-hand"`, `"id":"notes-list"`)
}

// An agent arranges a bank screen for one user through the layout API: the new order and
// the hidden panel show for that user only, and the bank lines stay the same.
func TestTrustBankLinesLayoutByAgent(t *testing.T) {
	e := newEnv(t)
	path := "/trust/bank/" + e.account
	api := "/api/v1/me/layout?page=trust-bank-lines"
	var working struct {
		Widgets []dashboard.LayoutWidget `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(e.staff.must(http.StatusOK, "GET", api, nil).body), &working); err != nil || len(working.Widgets) == 0 {
		t.Fatalf("working layout %v %+v", err, working)
	}
	at := map[string]int{}
	for i, w := range working.Widgets {
		at[w.WidgetID] = i
	}
	imports, suggestions := at["imports"], at["suggestions"]
	ws := working.Widgets
	ws[imports].Y, ws[suggestions].Y = ws[suggestions].Y, ws[imports].Y
	ws[at["match-help"]].Hidden = true
	e.staff.must(http.StatusOK, "PUT", api, map[string]any{"widgets": ws})

	page := e.staff.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="match-help"`)
	if i, j := strings.Index(page, `data-panel="imports"`), strings.Index(page, `data-panel="suggestions"`); i < 0 || j < 0 || i > j {
		t.Fatalf("Imported statements did not move above Suggested matches:\n%s", page)
	}
	has(t, page, "Every imported bank line is matched.", "No statements imported yet.")
	// The attorney's bank lines and the staff member's other bank screens keep the
	// standard arrangement.
	other := e.atty.must(http.StatusOK, "GET", path, nil).body
	has(t, other, `data-panel="match-help"`)
	if strings.Index(other, `data-panel="imports"`) < strings.Index(other, `data-panel="suggestions"`) {
		t.Fatal("the attorney's bank lines changed")
	}
	has(t, e.staff.must(http.StatusOK, "GET", "/trust/bank", nil).body, `data-panel="bank-about"`)
}
