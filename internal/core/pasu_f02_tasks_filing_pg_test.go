package core

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
