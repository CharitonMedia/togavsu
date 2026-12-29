package core

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func f02HTML(t *testing.T, c *client, path string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header.Get("Content-Type"), string(body)
}

func f02Cards(t *testing.T, r resp) []map[string]any {
	t.Helper()
	raw, _ := r.json["cards"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func f02CardIDs(cards []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, card := range cards {
		if id, _ := card["id"].(string); id != "" {
			out[id] = card
		}
	}
	return out
}

func TestPGPasuF02SearchableAuthorizedCardPicker(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic F02 picker matter", "", nil)
	owned := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 Harbor filing card", "assignee_id": d.staffID, "matter_id": matter,
	}).json, "id")
	other := str(t, d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 Unrelated office card", "assignee_id": d.attyID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	thread := "/api/v1/pasu/chat/conversations/" + str(t, created, "id")
	candidates := thread + "/task-candidates"

	byTitle := f02Cards(t, d.staff.must(http.StatusOK, "GET", candidates+"?q="+url.QueryEscape("Harbor filing"), nil))
	found := f02CardIDs(byTitle)
	if _, ok := found[owned]; !ok {
		t.Fatalf("title search missed the authorized card: %v", byTitle)
	}
	if _, ok := found[other]; ok {
		t.Fatalf("title search returned a non-matching card: %v", byTitle)
	}
	if found[owned]["title"] != "F02 Harbor filing card" || found[owned]["owner_name"] != "Sam Staff" {
		t.Fatalf("picker card omitted title or owner: %v", found[owned])
	}

	byOwner := f02Cards(t, d.staff.must(http.StatusOK, "GET", candidates+"?q="+url.QueryEscape("Sam Staff"), nil))
	if _, ok := f02CardIDs(byOwner)[owned]; !ok {
		t.Fatalf("owner search missed the authorized card: %v", byOwner)
	}

	d.acct.must(http.StatusForbidden, "GET", candidates, nil)
	d.atty.must(http.StatusNotFound, "GET", candidates, nil)
	d.atty.must(http.StatusForbidden, "POST", thread+"/task-links", map[string]any{"task_id": owned})
	_, contact := testkit.Matter(t, d.admin.kit(), d.area, d.adminID,
		"Synthetic F02 portal boundary", "f02-portal@client.example", nil)
	kit, _ := testkit.EnrollUser(t, d.app.Identity, d.srv.URL, d.admin.kit(),
		"Synthetic F02 portal client", "f02-portal@client.example", domain.ID(contact), domain.RoleClient)
	portal := wrapClient(kit)
	portal.must(http.StatusForbidden, "GET", candidates, nil)
	portal.must(http.StatusForbidden, "POST", thread+"/task-links", map[string]any{"task_id": owned})

	chatOnly := d.token(map[string]any{"name": "F02 chat without tasks", "scopes": []string{"pasu_chat:read", "pasu_chat:write"}})
	chatOnly.must(http.StatusForbidden, "GET", candidates, nil)
	chatOnly.must(http.StatusForbidden, "POST", thread+"/task-links", map[string]any{"task_id": owned})

	missing := "01900000-0000-7000-8000-00000000f002"
	d.staff.must(http.StatusNotFound, "POST", thread+"/task-links", map[string]any{"task_id": missing})
	if strings.Contains(d.staff.must(http.StatusOK, "GET", candidates+"?q="+missing, nil).body, missing) {
		t.Fatal("picker search disclosed an unknown task id")
	}

	linked := d.staff.must(http.StatusCreated, "POST", thread+"/task-links", map[string]any{"task_id": owned}).json
	if linked["task_id"] != owned {
		t.Fatalf("link by selected card id: %v", linked)
	}
	reopened := d.staff.must(http.StatusOK, "GET", thread, nil).json
	links, _ := reopened["task_links"].([]any)
	if len(links) != 1 || links[0] != owned {
		t.Fatalf("reopened thread lost the linked card: %v", reopened["task_links"])
	}
}

func TestPGPasuF02LinkedCardOpensHTMLBoardAndReturns(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 board resolve card", "assignee_id": d.attyID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	thread := "/api/v1/pasu/chat/conversations/" + id
	d.staff.must(http.StatusCreated, "POST", thread+"/task-links", map[string]any{"task_id": task})

	chatCode, chatType, chatBody := f02HTML(t, d.staff, "/pasu?view=chat")
	if chatCode != http.StatusOK || !strings.Contains(chatType, "text/html") {
		t.Fatalf("chat page: %d %s", chatCode, chatType)
	}
	if strings.Contains(chatBody, "Task ID") {
		t.Fatal("chat page still asks for a raw task ID")
	}
	if !strings.Contains(chatBody, "data-chat-task-search") {
		t.Fatal("chat page has no searchable card picker")
	}

	returnTo := "/pasu?view=chat&conversation=" + id
	boardPath := "/pasu?view=firm&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)
	code, ctype, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK {
		t.Fatalf("board card page status %d: %s", code, body)
	}
	if !strings.Contains(ctype, "text/html") || strings.Contains(ctype, "application/json") {
		t.Fatalf("ordinary board navigation returned %s", ctype)
	}
	if strings.HasPrefix(strings.TrimSpace(body), "{") || strings.Contains(body, `"title":`) && strings.Contains(body, `"version":`) && !strings.Contains(body, "<html") {
		t.Fatal("ordinary board navigation rendered a raw API payload")
	}
	if !strings.Contains(body, `data-task-id="`+task+`"`) || !strings.Contains(body, "F02 board resolve card") {
		t.Fatal("board page did not resolve and highlight the selected card")
	}
	if !strings.Contains(body, `href="`+returnTo+`"`) && !strings.Contains(body, `href="`+strings.ReplaceAll(returnTo, "&", "&amp;")+`"`) {
		t.Fatalf("board page omitted the safe return path to the Pasu thread: %s", body)
	}

	api := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task, nil)
	if api.json["title"] != "F02 board resolve card" {
		t.Fatalf("API task read changed: %v", api.json)
	}

	for _, unsafe := range []string{
		"https://evil.example/pasu",
		"//evil.example/pasu",
		"/\\evil.example",
		"javascript:alert(1)",
		"/login",
		"/pasu/../../etc/passwd",
	} {
		_, _, unsafeBody := f02HTML(t, d.staff, "/pasu?view=firm&card="+url.QueryEscape(task)+"&return="+url.QueryEscape(unsafe))
		if strings.Contains(unsafeBody, unsafe) || strings.Contains(unsafeBody, "evil.example") || strings.Contains(unsafeBody, "javascript:") {
			t.Fatalf("unsafe return URL was echoed: %s", unsafe)
		}
	}

	reopenCode, reopenType, reopenBody := f02HTML(t, d.staff, returnTo)
	if reopenCode != http.StatusOK || !strings.Contains(reopenType, "text/html") {
		t.Fatalf("return path: %d %s", reopenCode, reopenType)
	}
	if !strings.Contains(reopenBody, "data-pasu-chat") {
		t.Fatal("return path did not reopen the Pasu chat thread surface")
	}

	d.acct.must(http.StatusForbidden, "GET", boardPath, nil)
}

func TestPGPasuF02OfficeAndMatterFiling(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const convs = "/api/v1/pasu/chat/conversations"

	office := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json
	officeID := str(t, office, "id")
	officeThread := convs + "/" + officeID
	_, _, officeChat := f02HTML(t, d.staff, "/pasu?view=chat")
	if !strings.Contains(officeChat, "data-chat-filing-matter-missing") {
		t.Fatal("office chat page has no missing-matter explanation")
	}

	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{"destination": "matter"})
	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{"destination": "matter", "matter_id": "", "folder_id": ""})
	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{"destination": "matter", "matter_id": nil})

	officeFiled := d.staff.must(http.StatusOK, "POST", officeThread+"/filing", map[string]any{"destination": "office"}).json
	officeFiling := officeFiled["filing"].(map[string]any)
	officeFile := str(t, officeFiling, "file_id")
	officeVersion := str(t, officeFiling, "version_id")
	placed := d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+officeFile, nil).json
	if placed["library"] != true || placed["matter_id"] != nil {
		t.Fatalf("office filing was not stored in the office library: %v", placed)
	}
	code, body := d.download(d.staff, officeFile, officeVersion)
	if code != http.StatusOK || !strings.Contains(string(body), "Pasu conversation "+officeID) {
		t.Fatalf("office transcript contents: %d %s", code, body)
	}
	repeat := d.staff.must(http.StatusOK, "POST", officeThread+"/filing", map[string]any{"destination": "office"}).json
	same := repeat["filing"].(map[string]any)
	if repeat["created"] != false || same["file_id"] != officeFile || same["version_id"] != officeVersion {
		t.Fatalf("repeat office filing was not idempotent: %v", repeat)
	}

	matter, _ := d.matter("Synthetic F02 filing matter", "", nil)
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil))
	if len(folders) == 0 {
		t.Fatal("expected default folders for a new synthetic matter")
	}
	folder := str(t, folders[0], "id")
	matterConv := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": matter}).json
	matterThread := convs + "/" + str(t, matterConv, "id")
	d.staff.must(http.StatusBadRequest, "POST", matterThread+"/filing", map[string]any{"destination": "matter", "matter_id": matter})
	d.staff.must(http.StatusBadRequest, "POST", matterThread+"/filing", map[string]any{"destination": "matter", "matter_id": matter, "folder_id": ""})

	matterFiled := d.staff.must(http.StatusOK, "POST", matterThread+"/filing", map[string]any{
		"destination": "matter", "matter_id": matter, "folder_id": folder,
	}).json
	matterFiling := matterFiled["filing"].(map[string]any)
	matterFile := str(t, matterFiling, "file_id")
	matterVersion := str(t, matterFiling, "version_id")
	matterPlaced := d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+matterFile, nil).json
	if matterPlaced["folder_id"] != folder || matterPlaced["matter_id"] != matter {
		t.Fatalf("matter filing location: %v", matterPlaced)
	}
	code, body = d.download(d.staff, matterFile, matterVersion)
	if code != http.StatusOK || !strings.Contains(string(body), "Matter: "+matter) {
		t.Fatalf("matter transcript contents: %d %s", code, body)
	}
	matterRepeat := d.staff.must(http.StatusOK, "POST", matterThread+"/filing", map[string]any{
		"destination": "matter", "matter_id": matter, "folder_id": folder,
	}).json
	matterSame := matterRepeat["filing"].(map[string]any)
	if matterRepeat["created"] != false || matterSame["file_id"] != matterFile || matterSame["version_id"] != matterVersion {
		t.Fatalf("repeat matter filing was not idempotent: %v", matterRepeat)
	}

	otherMatter, _ := d.matter("Synthetic F02 closed filing matter", "", nil)
	d.staff.must(http.StatusNotFound, "POST", matterThread+"/filing", map[string]any{
		"destination": "matter", "matter_id": otherMatter, "folder_id": folder,
	})
	d.acct.must(http.StatusForbidden, "POST", officeThread+"/filing", map[string]any{"destination": "office"})
}

func TestPGPasuF02OfficeFilingRejectsMatterAndFolderFields(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const convs = "/api/v1/pasu/chat/conversations"
	office := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{}).json
	officeThread := convs + "/" + str(t, office, "id")
	matter, _ := d.matter("Synthetic F02 office filing parity matter", "", nil)

	d.staff.must(http.StatusOK, "POST", officeThread+"/filing", map[string]any{"destination": "office"})
	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{
		"destination": "office", "matter_id": matter,
	})
	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{
		"destination": "office", "folder_id": "",
	})
	d.staff.must(http.StatusBadRequest, "POST", officeThread+"/filing", map[string]any{
		"destination": "office", "matter_id": "",
	})
}

func TestPasuF02SafeReturnPath(t *testing.T) {
	ok := "/pasu?view=chat&conversation=01900000-0000-7000-8000-00000000f002"
	if got := pasuSafeReturnPath(ok); got != ok {
		t.Fatalf("safe return = %q", got)
	}
	for _, raw := range []string{
		"", "https://evil.example/", "//evil.example", "/\\evil", "javascript:alert(1)",
		"/login", "/pasu/../../admin", "pasu?view=chat",
		"/pasu?view=firm", "/pasu?view=chat", "/pasu", "/pasu?conversation=",
		"/pasu?view=firm&conversation=01900000-0000-7000-8000-00000000f002",
	} {
		if got := pasuSafeReturnPath(raw); got != "" {
			t.Fatalf("unsafe return %q accepted as %q", raw, got)
		}
	}
	if got := pasuSafeReturnPath("/pasu?conversation=01900000-0000-7000-8000-00000000f002"); got != "" {
		t.Fatalf("conversation-only Pasu return path was accepted as %q", got)
	}
	if got := pasuSafeReturnPath("/pasu?view=chat&conversation=01900000-0000-7000-8000-00000000f002"); got == "" {
		t.Fatal("chat conversation return path was rejected")
	}
}

func TestPasuF02ReturnPathRequiresChatViewAndConversation(t *testing.T) {
	id := "01900000-0000-7000-8000-00000000f002"
	if got := pasuSafeReturnPath("/pasu?conversation=" + id); got != "" {
		t.Fatalf("return path without view=chat was accepted as %q", got)
	}
	ok := "/pasu?view=chat&conversation=" + id
	if got := pasuSafeReturnPath(ok); got != ok {
		t.Fatalf("chat conversation return path = %q", got)
	}
}

func TestPasuF02ChatPageWiresPickerAndFilingContext(t *testing.T) {
	root := moduleRoot(t)
	page, err := os.ReadFile(filepath.Join(root, "web", "templates", "pasu", "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile(filepath.Join(root, "web", "static", "pasu-chat.js"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)
	script := string(js)
	chat := html
	if i := strings.Index(html, `data-pasu-chat`); i >= 0 {
		chat = html[i:]
		if j := strings.Index(chat, `{{define "pasu-form-nav"}}`); j >= 0 {
			chat = chat[:j]
		}
	}
	if strings.Contains(chat, `name="task_id"`) || strings.Contains(chat, ">Task ID<") || strings.Contains(chat, "Task ID") {
		t.Fatal("chat template still uses a raw task ID field")
	}
	for _, want := range []string{"data-chat-task-search", "data-chat-task-results", "data-chat-filing-matter-missing", "data-chat-filing-destination"} {
		if !strings.Contains(html, want) {
			t.Fatalf("chat template missing %s", want)
		}
	}
	if strings.Contains(script, `"/api/v1/pasu/tasks/"`) || strings.Contains(script, "/api/v1/pasu/tasks/") {
		t.Fatal("chat script still opens linked cards as raw API JSON")
	}
	if !strings.Contains(script, "task-candidates") || !strings.Contains(script, "view=firm") || !strings.Contains(script, "return=") {
		t.Fatal("chat script does not search authorized cards or open the HTML board with a return path")
	}
	if !strings.Contains(script, "conversation=") {
		t.Fatal("chat script does not restore the conversation from the return path")
	}
}

func TestPasuF02ChatScriptPickerAndFiling(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-f02-chat.mjs")),
		nodeVisiblePath(filepath.Join(root, "web", "static", "pasu-chat.js")),
		nodeVisiblePath(filepath.Join(root, "web", "templates", "pasu", "page.html")),
	)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Pasu F02 chat script: %v\n%s", err, out)
	}
}

func TestPGPasuF02HiddenFirmPanelStillShowsDeepLinkedCard(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 hidden firm panel card", "assignee_id": d.staffID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	returnTo := "/pasu?view=chat&conversation=" + id
	d.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/firm-board/hide?page=pasu", nil)

	boardPath := "/pasu?view=firm&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)
	code, ctype, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK {
		t.Fatalf("hidden-panel board card page status %d: %s", code, body)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Fatalf("hidden-panel board navigation returned %s", ctype)
	}
	if !strings.Contains(body, `data-task-id="`+task+`"`) || !strings.Contains(body, "F02 hidden firm panel card") {
		t.Fatal("saved layout hiding Firm tasks omitted the resolved deep-linked card")
	}
	if !strings.Contains(body, `href="`+returnTo+`"`) && !strings.Contains(body, `href="`+strings.ReplaceAll(returnTo, "&", "&amp;")+`"`) {
		t.Fatal("hidden-panel board page omitted the conversation return path")
	}
}

func f02MoveStates(form string) []string {
	re := regexp.MustCompile(`<select name="new_state">(.*?)</select>`)
	m := re.FindStringSubmatch(form)
	if len(m) != 2 {
		return nil
	}
	var states []string
	for _, opt := range regexp.MustCompile(`<option value="([^"]+)"`).FindAllStringSubmatch(m[1], -1) {
		states = append(states, html.UnescapeString(opt[1]))
	}
	return states
}

func TestPGPasuF02HiddenMyBoardLinkedCardKeepsMoveDestinations(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 hidden my-board linked card", "assignee_id": d.attyID,
	}).json, "id")
	d.admin.must(http.StatusOK, "POST", "/api/v1/users/"+d.attyID+"/deactivate", nil)
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	returnTo := "/pasu?view=chat&conversation=" + str(t, created, "id")
	d.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/my-board/hide?page=pasu", nil)

	hiddenBoard := d.staff.must(http.StatusOK, "GET", "/pasu?view=my", nil).body
	if strings.Contains(hiddenBoard, `data-panel="my-board"`) || strings.Contains(hiddenBoard, `data-task-id="`+task+`"`) {
		t.Fatal("hiding My tasks left the board panel or linked card on the ordinary board page")
	}

	boardPath := "/pasu?view=my&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)
	code, ctype, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") {
		t.Fatalf("hidden my-board linked card page: %d %s", code, ctype)
	}
	if !strings.Contains(body, `data-panel="my-board"`) {
		t.Fatal("opening a linked card did not reveal the hidden My tasks panel")
	}
	if !strings.Contains(body, `data-task-id="`+task+`"`) || !strings.Contains(body, "F02 hidden my-board linked card") {
		t.Fatal("hidden my-board page omitted the resolved linked card")
	}
	if !strings.Contains(body, `aria-current="true"`) || !f02HasReturnLink(body, returnTo) {
		t.Fatal("hidden my-board page omitted the highlighted card or conversation return link")
	}
	for _, state := range []string{"open", "in_progress", "done", "waived"} {
		if !strings.Contains(body, `data-state="`+state+`"`) {
			t.Fatalf("revealed hidden board omitted the %s column: %s", state, body)
		}
	}

	article := f02CardArticle(t, body, task)
	move := f02Form(t, article, "/pasu/actions/move")
	gotStates := f02MoveStates(move)
	for _, state := range []string{"open", "in_progress", "done", "waived"} {
		found := false
		for _, got := range gotStates {
			if got == state {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("Move to select omitted board state %s: %v from %s", state, gotStates, move)
		}
	}
	if f02Hidden(move, "card") != task || f02Hidden(move, "return") != returnTo {
		t.Fatalf("Move task form omitted the highlighted card or conversation return path: %s", move)
	}

	assign := f02Form(t, article, "/pasu/actions/assign")
	keep := `value="` + d.attyID + `" selected>Keep current assignee (unavailable)`
	if !strings.Contains(assign, keep) {
		t.Fatalf("hidden-board card omitted the selected unavailable-assignee option: %s", assign)
	}
	if f02DefaultAssignee(assign) != d.attyID {
		t.Fatalf("hidden-board assignment select defaulted to %q instead of the unavailable assignee", f02DefaultAssignee(assign))
	}
	if !strings.Contains(assign, `value="`+d.staffID+`"`) {
		t.Fatalf("hidden-board assignment select omitted remaining staff: %s", assign)
	}
	send := f02Form(t, article, "/pasu/actions/send")
	if !strings.Contains(send, `value="`+d.staffID+`"`) {
		t.Fatalf("hidden-board handoff select omitted remaining staff: %s", send)
	}

	moved := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/move", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf},
		"card": {f02Hidden(move, "card")}, "return": {f02Hidden(move, "return")},
		"task_id": {task}, "version": {f02CardVersion(t, article)}, "new_state": {"done"},
	})
	movedQuery := f02RedirectQuery(t, moved.loc)
	if movedQuery.Get("card") != task || movedQuery.Get("return") != returnTo {
		t.Fatalf("hidden-board move redirect dropped card or return context: %s", moved.loc)
	}
	movedCode, _, movedBody := f02HTML(t, d.staff, moved.loc)
	if movedCode != http.StatusOK {
		t.Fatalf("followed hidden-board move redirect status %d: %s", movedCode, movedBody)
	}
	after := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task, nil).json
	if after["state"] != "done" {
		t.Fatalf("hidden-board move left the task in state %v", after["state"])
	}
	movedArticle := f02CardArticle(t, movedBody, task)
	if !strings.Contains(movedArticle, `aria-current="true"`) || !f02HasReturnLink(movedBody, returnTo) {
		t.Fatal("followed hidden-board move lost the highlighted card or Return to conversation")
	}
	if !strings.Contains(movedBody, "Return to conversation") {
		t.Fatal("followed hidden-board move omitted the Return to conversation label")
	}
}

func TestPGPasuF02TaskCandidatesCursorReachesDuplicateTitles(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	first := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 duplicate picker title", "assignee_id": d.staffID,
	}).json, "id")
	second := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 duplicate picker title", "assignee_id": d.staffID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	candidates := "/api/v1/pasu/chat/conversations/" + str(t, created, "id") + "/task-candidates"

	page1 := d.staff.must(http.StatusOK, "GET", candidates+"?q="+url.QueryEscape("F02 duplicate picker title")+"&limit=1", nil)
	cards1 := f02Cards(t, page1)
	if len(cards1) != 1 {
		t.Fatalf("limit=1 page size: %v", cards1)
	}
	next, _ := page1.json["next_cursor"].(string)
	if next == "" {
		t.Fatal("limit=1 duplicate-title search omitted next_cursor")
	}
	page2 := d.staff.must(http.StatusOK, "GET", candidates+"?q="+url.QueryEscape("F02 duplicate picker title")+"&limit=1&cursor="+url.QueryEscape(next), nil)
	cards2 := f02Cards(t, page2)
	if len(cards2) != 1 {
		t.Fatalf("cursor page size: %v", cards2)
	}
	got := map[string]bool{str(t, cards1[0], "id"): true, str(t, cards2[0], "id"): true}
	if !got[first] || !got[second] || cards1[0]["id"] == cards2[0]["id"] {
		t.Fatalf("cursor pagination did not reach both identical-title cards: %v then %v", cards1, cards2)
	}
}

func TestPGPasuF02DeletedCardKeepsConversationReturn(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 deleted board card", "assignee_id": d.staffID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	returnTo := "/pasu?view=chat&conversation=" + id
	if _, err := d.superuser().Exec(`DELETE FROM pasu_tasks WHERE id=$1`, task); err != nil {
		t.Fatal(err)
	}

	code, ctype, body := f02HTML(t, d.staff, "/pasu?view=firm&card="+url.QueryEscape(task)+"&return="+url.QueryEscape(returnTo))
	if code != http.StatusNotFound {
		t.Fatalf("deleted card status %d: %s", code, body)
	}
	if !strings.Contains(ctype, "text/html") {
		t.Fatalf("deleted card returned %s", ctype)
	}
	if !strings.Contains(body, `href="`+returnTo+`"`) && !strings.Contains(body, `href="`+strings.ReplaceAll(returnTo, "&", "&amp;")+`"`) {
		t.Fatalf("deleted-card 404 omitted the validated conversation return link: %s", body)
	}

	_, _, loose := f02HTML(t, d.staff, "/pasu?view=firm&card="+url.QueryEscape(task)+"&return="+url.QueryEscape("/pasu?view=firm"))
	if strings.Contains(loose, `href="/pasu?view=firm"`) {
		t.Fatal("deleted-card 404 accepted /pasu?view=firm as a return target")
	}
	_, _, chatOnly := f02HTML(t, d.staff, "/pasu?view=firm&card="+url.QueryEscape(task)+"&return="+url.QueryEscape("/pasu?view=chat"))
	if strings.Contains(chatOnly, `href="/pasu?view=chat"`) {
		t.Fatal("deleted-card 404 accepted a chat URL without conversation=")
	}
	looseConversation := "/pasu?conversation=" + id
	_, _, conversationOnly := f02HTML(t, d.staff, "/pasu?view=firm&card="+url.QueryEscape(task)+"&return="+url.QueryEscape(looseConversation))
	if strings.Contains(conversationOnly, `href="`+looseConversation+`"`) || strings.Contains(conversationOnly, "Return to conversation") {
		t.Fatal("deleted-card 404 accepted /pasu?conversation=<id> without view=chat")
	}
}

func TestPGPasuF02ConversationQueryOpensChatView(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	id := str(t, created, "id")
	code, ctype, body := f02HTML(t, d.staff, "/pasu?conversation="+id)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") {
		t.Fatalf("conversation query page: %d %s", code, ctype)
	}
	if !strings.Contains(body, "data-pasu-chat") {
		t.Fatal("omitted view with conversation=<id> opened My Board instead of chat")
	}
	code, ctype, body = f02HTML(t, d.staff, "/pasu?view=chat&conversation="+id)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") || !strings.Contains(body, "data-pasu-chat") {
		t.Fatal("explicit view=chat&conversation=<id> did not open the chat surface")
	}
}

func TestPGPasuF02ClosedAndArchivedMattersRejectFiling(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const convs = "/api/v1/pasu/chat/conversations"

	closed, _ := d.matter("Synthetic F02 closed filing matter", "", nil)
	closedFolders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+closed, nil))
	if len(closedFolders) == 0 {
		t.Fatal("expected folders on the soon-to-be-closed matter")
	}
	closedFolder := str(t, closedFolders[0], "id")
	closedConv := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": closed}).json
	closedThread := convs + "/" + str(t, closedConv, "id")
	d.staff.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{
		"reason": "Synthetic F02 close", "acknowledge": true,
	})
	closedFiling := d.staff.do("POST", closedThread+"/filing", map[string]any{
		"destination": "matter", "matter_id": closed, "folder_id": closedFolder,
	})
	if closedFiling.code != http.StatusBadRequest && closedFiling.code != http.StatusConflict {
		t.Fatalf("closed matter filing status %d: %s", closedFiling.code, closedFiling.body)
	}
	office := d.staff.must(http.StatusOK, "POST", closedThread+"/filing", map[string]any{"destination": "office"}).json
	if office["created"] != true {
		t.Fatalf("office filing on a closed-matter conversation failed: %v", office)
	}

	archived, _ := d.matter("Synthetic F02 archived filing matter", "", nil)
	archivedFolders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+archived, nil))
	if len(archivedFolders) == 0 {
		t.Fatal("expected folders on the soon-to-be-archived matter")
	}
	archivedFolder := str(t, archivedFolders[0], "id")
	archivedConv := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": archived}).json
	archivedThread := convs + "/" + str(t, archivedConv, "id")
	d.staff.must(http.StatusOK, "POST", "/api/v1/matters/"+archived+"/archive", nil)
	archivedFiling := d.staff.do("POST", archivedThread+"/filing", map[string]any{
		"destination": "matter", "matter_id": archived, "folder_id": archivedFolder,
	})
	if archivedFiling.code != http.StatusBadRequest && archivedFiling.code != http.StatusConflict {
		t.Fatalf("archived matter filing status %d: %s", archivedFiling.code, archivedFiling.body)
	}
}

func f02HasReturnLink(body, returnTo string) bool {
	return strings.Contains(body, `href="`+returnTo+`"`) || strings.Contains(body, `href="`+html.EscapeString(returnTo)+`"`)
}

func f02CardArticle(t *testing.T, body, task string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<article class="pasu-card"[^>]*data-task-id="` + regexp.QuoteMeta(task) + `".*?</article>`)
	got := re.FindString(body)
	if got == "" {
		t.Fatalf("board page omitted card %s", task)
	}
	return got
}

func f02Form(t *testing.T, article, action string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<form class="pasu-card-action"[^>]*action="` + regexp.QuoteMeta(action) + `".*?</form>`)
	got := re.FindString(article)
	if got == "" {
		t.Fatalf("card omitted %s form", action)
	}
	return got
}

func f02Hidden(form, name string) string {
	re := regexp.MustCompile(`<input type="hidden" name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	m := re.FindStringSubmatch(form)
	if len(m) != 2 {
		return ""
	}
	return html.UnescapeString(m[1])
}

func f02CardVersion(t *testing.T, article string) string {
	t.Helper()
	m := regexp.MustCompile(`data-version="([0-9]+)"`).FindStringSubmatch(article)
	if len(m) != 2 {
		t.Fatal("card omitted its version")
	}
	return m[1]
}

func f02DefaultAssignee(form string) string {
	keep := regexp.MustCompile(`<option value="([^"]*)" selected>Keep current assignee \(unavailable\)</option>`).FindStringSubmatch(form)
	if len(keep) == 2 {
		return html.UnescapeString(keep[1])
	}
	selected := regexp.MustCompile(`<option value="([^"]*)"[^>]* selected>`).FindStringSubmatch(form)
	if len(selected) == 2 {
		return html.UnescapeString(selected[1])
	}
	return ""
}

func f02RedirectQuery(t *testing.T, loc string) url.Values {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("redirect %q: %v", loc, err)
	}
	return u.Query()
}

func TestPGPasuF02InjectedUnavailableAssigneeKeepsAssignment(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 injected unavailable assignee card", "assignee_id": d.attyID,
	}).json, "id")
	d.admin.must(http.StatusOK, "POST", "/api/v1/users/"+d.attyID+"/deactivate", nil)
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	returnTo := "/pasu?view=chat&conversation=" + str(t, created, "id")

	filtered := "/pasu?view=firm&filters=1&assignment=unassigned&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)
	code, ctype, body := f02HTML(t, d.staff, filtered)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") {
		t.Fatalf("filtered linked card page: %d %s", code, ctype)
	}
	if strings.Contains(d.staff.must(http.StatusOK, "GET", "/pasu?view=firm&filters=1&assignment=unassigned", nil).body, `data-task-id="`+task+`"`) {
		t.Fatal("unassigned filter still listed the assigned card, so the injected fallback was not exercised")
	}
	article := f02CardArticle(t, body, task)
	if !strings.Contains(body, `aria-current="true"`) {
		t.Fatal("filtered board did not highlight the injected linked card")
	}
	assign := f02Form(t, article, "/pasu/actions/assign")
	keep := `value="` + d.attyID + `" selected>Keep current assignee (unavailable)`
	if !strings.Contains(assign, keep) {
		t.Fatalf("injected card omitted the selected unavailable-assignee option: %s", assign)
	}
	if f02DefaultAssignee(assign) != d.attyID {
		t.Fatalf("injected assignment select defaulted to %q instead of the unavailable assignee", f02DefaultAssignee(assign))
	}

	d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/assign", url.Values{
		"view": {"firm"}, "csrf": {d.staff.csrf}, "filters": {"1"}, "assignment": {"unassigned"},
		"task_id": {task}, "version": {f02CardVersion(t, article)},
		"assignee_id": {f02DefaultAssignee(assign)},
	})
	after := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task, nil).json
	if after["assignee_id"] != d.attyID {
		t.Fatalf("saving the default assignment cleared the unavailable assignee: %v", after)
	}
}

func TestPGPasuF02BoardActionsKeepCardAndReturnContext(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 board action context card", "assignee_id": d.staffID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	returnTo := "/pasu?view=chat&conversation=" + str(t, created, "id")
	boardPath := "/pasu?view=my&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)

	code, ctype, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") {
		t.Fatalf("linked my-board card page: %d %s", code, ctype)
	}
	if !strings.Contains(body, `aria-current="true"`) || !f02HasReturnLink(body, returnTo) {
		t.Fatal("linked board page omitted the highlighted card or conversation return link")
	}
	article := f02CardArticle(t, body, task)
	for _, action := range []string{"/pasu/actions/move", "/pasu/actions/assign"} {
		form := f02Form(t, article, action)
		if f02Hidden(form, "card") != task {
			t.Fatalf("%s form omitted the highlighted card: %s", action, form)
		}
		if f02Hidden(form, "return") != returnTo {
			t.Fatalf("%s form omitted the conversation return path: %s", action, form)
		}
	}

	moved := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/move", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf}, "card": {f02Hidden(f02Form(t, article, "/pasu/actions/move"), "card")},
		"return":  {f02Hidden(f02Form(t, article, "/pasu/actions/move"), "return")},
		"task_id": {task}, "version": {f02CardVersion(t, article)}, "new_state": {"done"},
	})
	movedQuery := f02RedirectQuery(t, moved.loc)
	if movedQuery.Get("card") != task || movedQuery.Get("return") != returnTo {
		t.Fatalf("move redirect dropped card or return context: %s", moved.loc)
	}
	movedCode, _, movedBody := f02HTML(t, d.staff, moved.loc)
	if movedCode != http.StatusOK {
		t.Fatalf("followed move redirect status %d: %s", movedCode, movedBody)
	}
	movedArticle := f02CardArticle(t, movedBody, task)
	if !strings.Contains(movedArticle, `aria-current="true"`) || !f02HasReturnLink(movedBody, returnTo) {
		t.Fatal("followed move page lost the highlighted card or Back to chat return link")
	}

	assigned := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/assign", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf},
		"card":    {f02Hidden(f02Form(t, movedArticle, "/pasu/actions/assign"), "card")},
		"return":  {f02Hidden(f02Form(t, movedArticle, "/pasu/actions/assign"), "return")},
		"task_id": {task}, "version": {f02CardVersion(t, movedArticle)}, "assignee_id": {d.staffID},
	})
	assignedQuery := f02RedirectQuery(t, assigned.loc)
	if assignedQuery.Get("card") != task || assignedQuery.Get("return") != returnTo {
		t.Fatalf("assignment redirect dropped card or return context: %s", assigned.loc)
	}
	assignedCode, _, assignedBody := f02HTML(t, d.staff, assigned.loc)
	if assignedCode != http.StatusOK {
		t.Fatalf("followed assignment redirect status %d: %s", assignedCode, assignedBody)
	}
	if !strings.Contains(f02CardArticle(t, assignedBody, task), `aria-current="true"`) || !f02HasReturnLink(assignedBody, returnTo) {
		t.Fatal("followed assignment page lost the highlighted card or conversation return link")
	}

	unsafe := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/assign", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf}, "card": {task}, "return": {"https://evil.example/pasu"},
		"task_id": {task}, "version": {f02CardVersion(t, f02CardArticle(t, assignedBody, task))}, "assignee_id": {d.staffID},
	})
	if strings.Contains(unsafe.loc, "evil.example") || strings.Contains(unsafe.loc, "https://") {
		t.Fatalf("unsafe POSTed return was echoed in the redirect: %s", unsafe.loc)
	}
	if q := f02RedirectQuery(t, unsafe.loc); q.Get("return") != "" {
		t.Fatalf("unsafe POSTed return survived as %q", q.Get("return"))
	}
}

func TestPGPasuF02MovedFilteredCardKeepsUnavailableAssignee(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 moved filtered unavailable card", "assignee_id": d.attyID,
	}).json, "id")
	d.admin.must(http.StatusOK, "POST", "/api/v1/users/"+d.attyID+"/deactivate", nil)
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	returnTo := "/pasu?view=chat&conversation=" + str(t, created, "id")
	boardPath := "/pasu?view=firm&filters=1&state=open&card=" + url.QueryEscape(task) + "&return=" + url.QueryEscape(returnTo)

	code, _, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK {
		t.Fatalf("open-filter linked card page status %d: %s", code, body)
	}
	article := f02CardArticle(t, body, task)
	moved := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/move", url.Values{
		"view": {"firm"}, "csrf": {d.staff.csrf}, "filters": {"1"}, "state": {"open"},
		"card": {task}, "return": {returnTo}, "task_id": {task},
		"version": {f02CardVersion(t, article)}, "new_state": {"done"},
	})
	q := f02RedirectQuery(t, moved.loc)
	if q.Get("card") != task || q.Get("return") != returnTo {
		t.Fatalf("filtered move redirect dropped card or return context: %s", moved.loc)
	}
	followedCode, _, followed := f02HTML(t, d.staff, moved.loc)
	if followedCode != http.StatusOK {
		t.Fatalf("followed filtered move status %d: %s", followedCode, followed)
	}
	if strings.Contains(d.staff.must(http.StatusOK, "GET", "/pasu?view=firm&filters=1&state=open", nil).body, `data-task-id="`+task+`"`) {
		t.Fatal("open filter still listed the moved card")
	}
	movedArticle := f02CardArticle(t, followed, task)
	if !strings.Contains(movedArticle, `aria-current="true"`) || !f02HasReturnLink(followed, returnTo) {
		t.Fatal("moved filtered card lost highlight or conversation return")
	}
	assign := f02Form(t, movedArticle, "/pasu/actions/assign")
	if !strings.Contains(assign, `value="`+d.attyID+`" selected>Keep current assignee (unavailable)`) {
		t.Fatalf("moved injected card omitted the unavailable-assignee option: %s", assign)
	}
}

func f02CreateForm(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<form class="pasu-filter" method="post" action="/pasu/actions/create">.*?</form>`)
	got := re.FindString(body)
	if got == "" {
		t.Fatal("board page omitted the New task form")
	}
	return got
}

func TestPGPasuF02NewTaskAfterDeletedLinkedCardDoesNotKeepMissingCard(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	orig := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 linked card deleted before create", "assignee_id": d.staffID,
	}).json, "id")
	live := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "F02 live card beside deleted highlight", "assignee_id": d.staffID,
	}).json, "id")
	created := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	returnTo := "/pasu?view=chat&conversation=" + str(t, created, "id")
	boardPath := "/pasu?view=my&card=" + url.QueryEscape(orig) + "&return=" + url.QueryEscape(returnTo)

	code, ctype, body := f02HTML(t, d.staff, boardPath)
	if code != http.StatusOK || !strings.Contains(ctype, "text/html") {
		t.Fatalf("linked my-board card page: %d %s", code, ctype)
	}
	createForm := f02CreateForm(t, body)
	if f02Hidden(createForm, "card") != "" {
		t.Fatalf("New task form carried the highlighted card: %s", createForm)
	}
	if f02Hidden(createForm, "return") != returnTo {
		t.Fatalf("New task form omitted the conversation return path: %s", createForm)
	}
	origArticle := f02CardArticle(t, body, orig)
	for _, action := range []string{"/pasu/actions/move", "/pasu/actions/assign"} {
		form := f02Form(t, origArticle, action)
		if f02Hidden(form, "card") != orig {
			t.Fatalf("%s form omitted the highlighted card: %s", action, form)
		}
		if f02Hidden(form, "return") != returnTo {
			t.Fatalf("%s form omitted the conversation return path: %s", action, form)
		}
	}
	liveArticle := f02CardArticle(t, body, live)
	liveMove := f02Form(t, liveArticle, "/pasu/actions/move")
	if got := f02Hidden(liveMove, "card"); got != live {
		t.Fatalf("Move task on the live card carried %q instead of the card being acted upon: %s", got, liveMove)
	}
	if f02Hidden(liveMove, "return") != returnTo {
		t.Fatalf("Move task on the live card omitted the conversation return path: %s", liveMove)
	}

	if _, err := d.superuser().Exec(`DELETE FROM pasu_tasks WHERE id=$1`, orig); err != nil {
		t.Fatal(err)
	}

	createdTask := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/create", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf},
		"return":          {f02Hidden(createForm, "return")},
		"idempotency_key": {f02Hidden(createForm, "idempotency_key")},
		"title":           {"F02 task created after linked card vanished"},
		"card":            {orig},
	})
	createdQuery := f02RedirectQuery(t, createdTask.loc)
	if createdQuery.Get("card") != "" {
		t.Fatalf("New task redirect kept the deleted card: %s", createdTask.loc)
	}
	if createdQuery.Get("return") != returnTo {
		t.Fatalf("New task redirect dropped the conversation return path: %s", createdTask.loc)
	}
	followedCode, _, followed := f02HTML(t, d.staff, createdTask.loc)
	if followedCode != http.StatusOK {
		t.Fatalf("followed New task redirect status %d: %s", followedCode, followed)
	}
	if !strings.Contains(followed, "F02 task created after linked card vanished") {
		t.Fatal("created task was missing from the followed board page")
	}
	if !f02HasReturnLink(followed, returnTo) {
		t.Fatal("followed New task page lost the conversation return link")
	}

	moved := d.staff.must(http.StatusSeeOther, "POST", "/pasu/actions/move", url.Values{
		"view": {"my"}, "csrf": {d.staff.csrf},
		"card": {f02Hidden(liveMove, "card")}, "return": {f02Hidden(liveMove, "return")},
		"task_id": {live}, "version": {f02CardVersion(t, liveArticle)}, "new_state": {"done"},
	})
	movedQuery := f02RedirectQuery(t, moved.loc)
	if movedQuery.Get("card") == orig {
		t.Fatalf("moving the live card redirected to the deleted highlight: %s", moved.loc)
	}
	if movedQuery.Get("card") != live || movedQuery.Get("return") != returnTo {
		t.Fatalf("moving the live card dropped its card or return context: %s", moved.loc)
	}
	movedCode, _, movedBody := f02HTML(t, d.staff, moved.loc)
	if movedCode != http.StatusOK {
		t.Fatalf("followed live-card move status %d: %s", movedCode, movedBody)
	}
	if !strings.Contains(f02CardArticle(t, movedBody, live), `aria-current="true"`) || !f02HasReturnLink(movedBody, returnTo) {
		t.Fatal("followed live-card move lost the acted-upon card highlight or conversation return")
	}
}
