package core

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func botPicture(t *testing.T, side int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// TestPGPasuBotFaces holds what a face may be, and who may load a bot's picture.
func TestPGPasuBotFaces(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	peer, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic bot peer", "bot-face-peer@firm.example", domain.RoleStaff)
	const bots = "/api/v1/pasu/bots"
	face := func(bot map[string]any) map[string]any { return bot["face"].(map[string]any) }

	// The assistant that everyone starts with has a face, and keeps it.
	first := d.staff.must(http.StatusOK, "GET", bots, nil).json["bots"].([]any)[0].(map[string]any)
	again := d.staff.must(http.StatusOK, "GET", bots+"/"+str(t, first, "id"), nil).json
	if str(t, face(first), "shape") != str(t, face(again), "shape") || str(t, face(first), "color") != str(t, face(again), "color") {
		t.Fatalf("a face that nobody chose changed: %v, %v", face(first), face(again))
	}

	for name, body := range map[string]map[string]any{
		"a shape nobody drew": {"name": "Ink", "face": map[string]any{"shape": "dragon"}},
		"an unknown color":    {"name": "Ink", "face": map[string]any{"color": "url(x)"}},
		"not a picture":       {"name": "Ink", "picture": base64.StdEncoding.EncodeToString([]byte("<svg onload=x>"))},
		"a huge picture":      {"name": "Ink", "picture": botPicture(t, domain.PasuBotPictureMaxSide+1)},
	} {
		if got := d.staff.do("POST", bots, body); got.code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, got.code, got.body)
		}
	}

	bot := d.staff.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Ink", "face": map[string]any{"shape": "mug", "color": "rose"}, "picture": botPicture(t, 64)}).json["bot"].(map[string]any)
	at := str(t, face(bot), "picture")
	if face(bot)["shape"] != "mug" || face(bot)["color"] != "rose" {
		t.Fatalf("the chosen face: %v", face(bot))
	}
	got, err := d.staff.http.Get(d.staff.base + at)
	if err != nil {
		t.Fatal(err)
	}
	_ = got.Body.Close()
	if got.StatusCode != http.StatusOK || got.Header.Get("Content-Type") != "image/png" || got.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(got.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("the picture was sent as %d with %v", got.StatusCode, got.Header)
	}
	peer.must(http.StatusNotFound, "GET", at, nil)

	// Taking the picture away leaves the drawing, and the row goes with it.
	bot = d.staff.must(http.StatusOK, "PATCH", bots+"/"+str(t, bot, "id"), map[string]any{"version": bot["version"], "picture": ""}).json
	if face(bot)["picture"] != nil || face(bot)["shape"] != "mug" {
		t.Fatalf("the face without its picture: %v", face(bot))
	}
	d.staff.must(http.StatusNotFound, "GET", at, nil)
}

// TestPGPasuBotChats follows a person who talks with a bot: what the model is told, whose
// chats are listed where, and what the list at the left says of it.
func TestPGPasuBotChats(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	pasuChatFileModels(t, d, model.Server)
	const bots, base = "/api/v1/pasu/bots", "/api/v1/pasu/chat/conversations"
	peer, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic chat peer", "bot-chat-peer@firm.example", domain.RoleStaff)

	// While the firm doesn't use bots, the pages show none.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": false})
	if page := d.staff.must(http.StatusOK, "GET", "/pasu", nil).body; strings.Contains(page, "data-pasu-rail") {
		t.Fatal("the page shows bots while they are off")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	d.staff.must(http.StatusOK, "PUT", bots+"/icm", map[string]any{"namespace": "user", "path": "CONTEXT.md", "content": "Sign letters as MULBERRY."})
	bot := d.staff.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Quill <b>", "role": "Drafts letters", "instructions": "Keep letters under one page. HAWTHORN."}).json["bot"].(map[string]any)
	id := str(t, bot, "id")
	for _, view := range []string{"my", "firm", "inbox", "bots", "chat"} {
		page := d.staff.must(http.StatusOK, "GET", "/pasu?view="+view, nil).body
		if !strings.Contains(page, "data-pasu-rail") || !strings.Contains(page, `data-bot-id="`+id+`"`) || strings.Contains(page, "Quill <b>") {
			t.Fatalf("%s doesn't show the bot, or shows its name as markup", view)
		}
	}
	rail := func(query string) string {
		t.Helper()
		got := d.staff.must(http.StatusOK, "GET", "/pasu/rail?"+query, nil)
		if strings.Contains(got.body, "<html") {
			t.Fatal("the list came with a whole page around it")
		}
		return got.body
	}

	// A chat with the bot. A colleague can't use a bot that isn't theirs.
	peer.must(http.StatusNotFound, "POST", base, map[string]any{"bot_id": id})
	peer.must(http.StatusNotFound, "GET", "/api/v1/pasu/chat/start?bot_id="+id, nil)
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models?bot_id="+id, nil).json["models"].([]any); len(got) != 2 {
		t.Fatalf("the models for the bot: %v", got)
	}
	plain := str(t, d.staff.must(http.StatusCreated, "POST", base, map[string]any{}).json, "id")
	conv := d.staff.must(http.StatusCreated, "POST", base, map[string]any{"bot_id": id}).json
	if of := conv["bot"].(map[string]any); of["name"] != "Quill <b>" || of["away"] != nil {
		t.Fatalf("the chat names its bot as %v", of)
	}
	chat := str(t, conv, "id")
	thread := base + "/" + chat
	pick := func(conn, text string) map[string]any {
		return map[string]any{"text": text, "connection_id": conn, "connection_revision": 1, "model": "refresh-model"}
	}
	d.staff.must(http.StatusCreated, "POST", thread+"/messages", pick("files-no", "A letter about the PEAR orchard"))
	pasuChatWaitBody(t, d.staff, thread, "Answer 1")
	asked := model.last()
	rules, told, notes, words := strings.Index(asked, "The firm's rules come first"), strings.Index(asked, "HAWTHORN"), strings.Index(asked, "MULBERRY"), strings.Index(asked, "PEAR")
	if rules < 0 || told < rules || notes < told || words < notes || strings.Count(asked, "HAWTHORN") != 1 {
		t.Fatalf("the model was asked in the wrong order (%d %d %d %d): %s", rules, told, notes, words, asked)
	}

	// Each list holds its own chats.
	for query, want := range map[string]string{"?bot_id=" + id: chat, "?bot_id=none": plain} {
		if got := pasuChatListIDs(t, d.staff, base+query); len(got) != 1 || got[0] != want {
			t.Errorf("%s lists %v, want %s", query, got, want)
		}
	}
	if got := pasuChatListIDs(t, d.staff, base); len(got) != 2 {
		t.Errorf("everything together lists %v", got)
	}

	// The answer counts as new until its owner has seen it, and seeing it changes nothing else.
	if got := rail("view=my"); !strings.Contains(got, "Answer 1") || !strings.Contains(got, `bot-badge">1`) || !strings.Contains(got, "conversation="+chat) {
		t.Fatalf("the list after an answer: %s", got)
	}
	peer.must(http.StatusNotFound, "POST", thread+"/seen", nil)
	was := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "POST", thread+"/seen", nil)
	if now := d.staff.must(http.StatusOK, "GET", thread, nil).json; now["version"] != was["version"] || now["updated_at"] != was["updated_at"] {
		t.Error("seeing a chat counted as a change to it")
	}
	if got := rail("view=my"); strings.Contains(got, `bot-badge">`) {
		t.Fatalf("a chat that was seen still counts: %s", got)
	}
	if got := peer.must(http.StatusOK, "GET", "/pasu/rail", nil).body; strings.Contains(got, "Answer 1") || strings.Contains(got, id) {
		t.Fatal("a colleague's list shows someone else's bot")
	}

	// A paused bot can be read, not asked.
	bot = d.staff.must(http.StatusOK, "GET", bots+"/"+id, nil).json
	d.staff.must(http.StatusOK, "PATCH", bots+"/"+id, map[string]any{"version": bot["version"], "enabled": false})
	if got := d.staff.do("POST", thread+"/messages", pick("files-no", "Still there?")); got.code != http.StatusConflict || !strings.Contains(got.body, "is paused") {
		t.Fatalf("a paused bot was asked: %d %s", got.code, got.body)
	}
	if away := d.staff.must(http.StatusOK, "GET", thread, nil).json["bot"].(map[string]any)["away"]; away != "Quill <b> is paused." {
		t.Fatalf("the open chat says %v", away)
	}
	if got := rail(""); !strings.Contains(got, "Paused") {
		t.Fatalf("the list of bots doesn't say that it is paused: %s", got)
	}
	page := d.staff.must(http.StatusOK, "GET", "/pasu?view=chat&bot="+id+"&conversation="+chat, nil).body
	if !strings.Contains(page, `aria-current="page"`) || !strings.Contains(page, `data-chat-bot="`+id+`"`) {
		t.Fatal("the bot's page doesn't show which bot is open")
	}

	// A bot that is put away leaves its chats among the plain ones, where they can be found.
	bot = d.staff.must(http.StatusOK, "GET", bots+"/"+id, nil).json
	d.staff.must(http.StatusOK, "PATCH", bots+"/"+id, map[string]any{"version": bot["version"], "archived": true})
	if got := pasuChatListIDs(t, d.staff, base+"?bot_id=none"); len(got) != 2 || !slices.Contains(got, chat) {
		t.Fatalf("the chats with a bot that was put away can't be found: %v", got)
	}
}

// TestPGPasuBotChatKeepsClientFilesIn holds that work on a matter reaches only a connection
// that may read client files, and only a bot that may work on matters.
func TestPGPasuBotChatKeepsClientFilesIn(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	pasuChatFileModels(t, d, model.Server)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	const bots, base = "/api/v1/pasu/bots", "/api/v1/pasu/chat/conversations"
	matter, _ := d.matter("Synthetic bot matter", "", nil)
	hire := func(name string, scopes ...string) string {
		t.Helper()
		return str(t, d.staff.must(http.StatusCreated, "POST", bots, map[string]any{"name": name, "allowed_scopes": scopes}).json["bot"].(map[string]any), "id")
	}
	office := hire("Office only", "user")
	if got := d.staff.do("POST", base, map[string]any{"bot_id": office, "matter_id": matter}); got.code != http.StatusConflict || !strings.Contains(got.body, "isn't allowed to work on matters") {
		t.Fatalf("a bot without matters: %d %s", got.code, got.body)
	}
	worker := hire("Matter worker", "user", "matter")
	conv := d.staff.must(http.StatusCreated, "POST", base, map[string]any{"bot_id": worker, "matter_id": matter}).json
	thread := base + "/" + str(t, conv, "id")
	say := func(conn string) resp {
		return d.staff.do("POST", thread+"/messages", map[string]any{"text": "What is next?", "connection_id": conn, "connection_revision": 1, "model": "refresh-model"})
	}
	if got := say("files-no"); got.code != http.StatusConflict {
		t.Fatalf("a matter went to a connection that may not read client files: %d %s", got.code, got.body)
	}
	if got := say("files-yes"); got.code != http.StatusCreated {
		t.Fatalf("the cleared connection: %d %s", got.code, got.body)
	}
	pasuChatWaitBody(t, d.staff, thread, "Answer 1")
}
