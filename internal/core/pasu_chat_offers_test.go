package core

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

func TestPasuOffersAreReadOutOfAnAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		text, body string
		do         []string
	}{
		"no offer":           {"Hello.\n\n```text\ncode\n```", "Hello.\n\n```text\ncode\n```", nil},
		"one at the end":     {"I can add it.\n\n```offer\n{\"do\": \"add_task\", \"title\": \"Call\"}\n```", "I can add it.", []string{"add_task"}},
		"two in one block":   {"Yes.\n```offer\n{\"do\":\"remember\",\"text\":\"a\"}\n{\"do\":\"add_task\",\"title\":\"b\"}\n```\nBye.", "Yes.\nBye.", []string{"remember", "add_task"}},
		"a list":             {"```offer json\n[{\"do\":\"remember\"},{\"do\":\"x\"}]\n```", "", []string{"remember", "x"}},
		"cut off at the end": {"Sure.\n```offer\n{\"do\":\"remember\",\"text\":\"a\"}", "Sure.", []string{"remember"}},
		"not an offer":       {"Sure.\n```offer\nadd a task please\n```", "Sure.", nil},
	} {
		body, asks := pasuOffersIn(c.text)
		var do []string
		for _, ask := range asks {
			do = append(do, ask.Do)
		}
		if body != c.body || !slices.Equal(do, c.do) {
			t.Errorf("%s: %q %v, want %q %v", name, body, do, c.body, c.do)
		}
	}
}

// TestPasuOffersThatABotMayMake holds that only what the bot may offer, and what can be done
// as it is written, is shown to the person.
func TestPasuOffersThatABotMayMake(t *testing.T) {
	task := pasutasks.Task{ID: "019a0000-0000-7000-8000-00001234abcd", Title: "Order copies", DueOn: "2027-01-05", State: "open"}
	may := pasuOffers{board: true, remember: "user", tasks: []pasutasks.Task{task}}
	long := strings.Repeat("x", domain.PasuOfferTextChars+1)
	refused := []pasuOfferAsk{
		{Do: "add_task"}, {Do: "delete_file", Title: "x"}, {Do: "remember", Text: long}, {Do: "remember"},
		{Do: "change_task", Task: "ffffffff", State: "done"}, {Do: "change_task", State: "done"},
		{Do: "change_task", Task: "1234abcd"}, {Do: "change_task", Task: "1234abcd", State: "deleted"},
		{Do: "change_task", Task: "1234abcd", State: "open", Due: "2027-01-05", Title: "Order copies"},
	}
	if got := may.accept(refused); got != nil {
		t.Fatalf("accepted %+v", got)
	}
	got := may.accept([]pasuOfferAsk{
		{Do: "add_task", Title: " Call\nthe clerk ", Due: "someday", Details: "Ask for the time"},
		{Do: "change_task", Task: "1234abcd", State: "done", Due: "2027-01-09"},
		{Do: "remember", Text: "Mornings are best"},
		{Do: "start_meeting", Due: "2027-01-05"},
	})
	if len(got) != 4 || got[3].Title != "Staff meeting" || got[3].Due != "" || got[0].Title != "Call the clerk" || got[0].Due != "" || got[1].TaskID != task.ID || got[1].TaskState != "done" || got[1].Due != "2027-01-09" || got[2].Text != "Mornings are best" {
		t.Fatalf("%+v", got)
	}
	// A list that somebody talked through comes whole, up to a limit.
	var many []pasuOfferAsk
	for range domain.PasuOffersMax + 1 {
		many = append(many, pasuOfferAsk{Do: "add_task", Title: "Call the clerk"})
	}
	if got := may.accept(many); len(got) != domain.PasuOffersMax {
		t.Fatalf("%d offers", len(got))
	}
	if says := may.prompt("today"); !strings.Contains(says, "in their order and up to 25") || !strings.Contains(says, "Leave none of them out") {
		t.Fatal(says)
	}
	if (pasuOffers{}).accept([]pasuOfferAsk{{Do: "add_task", Title: "x"}, {Do: "remember", Text: "y"}}) != nil || (pasuOffers{}).prompt("today") != "" {
		t.Fatal("a bot that may offer nothing offered something")
	}
}

// TestPGPasuBotOffers follows offers from the answer to the yes and back: nothing happens
// before a yes, a yes does it once and as the person, and undo takes it back.
func TestPGPasuBotOffers(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	pasuChatFileModels(t, d, model.Server)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	const bots, base, tasks = "/api/v1/pasu/bots", "/api/v1/pasu/chat/conversations", "/api/v1/pasu/tasks"
	mine := func() []map[string]any {
		return items(t, d.staff.must(http.StatusOK, "GET", tasks+"?scope=mine", nil))
	}
	old := d.staff.must(http.StatusCreated, "POST", tasks, map[string]any{"title": "Order the PEACH copies", "assignee_id": d.staffID, "due_on": "2027-01-05"}).json
	bot := str(t, d.staff.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Quill"}).json["bot"].(map[string]any), "id")
	start := func(body map[string]any) string {
		return base + "/" + str(t, d.staff.must(http.StatusCreated, "POST", base, body).json, "id")
	}
	ref := str(t, old, "id")[len(str(t, old, "id"))-domain.PasuOfferTaskRefChars:]
	say := func(thread, answer string) map[string]any {
		t.Helper()
		model.answer(answer)
		id := str(t, d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{"text": "Go on", "connection_id": "files-yes", "connection_revision": 1, "model": "refresh-model"}).json["assistant"].(map[string]any), "id")
		return pasuChatWaitMessage(t, d.staff, thread, id)
	}
	offers := func(m map[string]any) []map[string]any {
		var out []map[string]any
		raw, _ := m["offers"].([]any)
		for _, o := range raw {
			out = append(out, o.(map[string]any))
		}
		return out
	}
	answer := func(c *client, code int, m, offer map[string]any, decision string) resp {
		t.Helper()
		return c.must(code, "POST", "/api/v1/pasu/chat/messages/"+str(t, m, "id")+"/offers/"+str(t, offer, "id"), map[string]any{"decision": decision})
	}
	block := "\n```offer\n"

	thread := start(map[string]any{"bot_id": bot})
	m := say(thread, "I can do three things."+block+`{"do":"add_task","title":"Call the clerk","due":"2027-01-15","details":"Ask for the time"}
{"do":"change_task","task":"`+ref+`","state":"done"}
{"do":"remember","text":"Letters are signed PLUM."}`+"\n```")
	if asked := model.last(); !strings.Contains(asked, ref+" | Order the PEACH copies | Tuesday, 2027-01-05") || !strings.Contains(asked, "You can't do anything by yourself, but you can offer to.") {
		t.Fatalf("the bot wasn't told what it may offer: %s", asked)
	}
	got := offers(m)
	if m["body"] != "I can do three things." || len(got) != 3 || got[1]["task_title"] != "Order the PEACH copies" {
		t.Fatalf("the answer: %v", m)
	}
	if len(mine()) != 1 {
		t.Fatal("something was done before a yes")
	}

	// A meeting doesn't start before a model can hear it, and the person reads why.
	deaf := say(thread, "I'm ready."+block+`{"do":"start_meeting","title":"Tuesday meeting"}`+"\n```")
	if meeting := offers(deaf); len(meeting) != 1 || meeting[0]["title"] != "Tuesday meeting" {
		t.Fatalf("%v", deaf)
	} else if got := answer(d.staff, http.StatusConflict, deaf, meeting[0], "yes"); !strings.Contains(got.body, "recordings") {
		t.Fatal(got.body)
	}

	// Only the owner answers. A yes that is pressed twice adds one task.
	d.admin.must(http.StatusNotFound, "POST", "/api/v1/pasu/chat/messages/"+str(t, m, "id")+"/offers/"+str(t, got[0], "id"), map[string]any{"decision": "yes"})
	program := d.token(map[string]any{"name": "Offers", "scopes": []string{"pasu_chat:read", "pasu_chat:write", "pasu_bots:read", "pasu_bots:write", "pasu_tasks:read", "pasu_tasks:write"}})
	answer(program, http.StatusForbidden, m, got[0], "yes")
	answer(d.staff, http.StatusConflict, m, got[0], "undo")
	added := offers(answer(d.staff, http.StatusOK, m, got[0], "yes").json)[0]
	answer(d.staff, http.StatusOK, m, got[0], "yes")
	answer(d.staff, http.StatusConflict, m, got[0], "no")
	if all := mine(); len(all) != 2 || all[0]["id"] != added["task_id"] || all[0]["title"] != "Call the clerk" || all[0]["due_on"] != "2027-01-15" || all[0]["assignee_id"] != d.staffID {
		t.Fatalf("after the yes: %v", all)
	}
	answer(d.staff, http.StatusOK, m, got[0], "undo")
	if state := d.staff.must(http.StatusOK, "GET", tasks+"/"+str(t, added, "task_id"), nil).json["state"]; state != "waived" {
		t.Fatalf("the task that was taken back is %v", state)
	}

	// A change goes back to what it was, unless somebody changed the task since.
	oldAt := tasks + "/" + str(t, old, "id")
	answer(d.staff, http.StatusOK, m, got[1], "yes")
	if state := d.staff.must(http.StatusOK, "GET", oldAt, nil).json["state"]; state != "done" {
		t.Fatalf("the changed task is %v", state)
	}
	// When the chat couldn't keep the answer, a second try ends where the first one did.
	chats, err := d.app.pasuChatRows()
	if err != nil {
		t.Fatal(err)
	}
	forget := func(state string, all bool) {
		t.Helper()
		if _, err := chats.mutate(t.Context(), domain.ID(d.staffID), domain.ID(thread[len(base)+1:]), func(c *pasuChatRecord) ([]domain.ID, error) {
			for i := range c.Messages {
				for j := range c.Messages[i].Offers {
					if o := &c.Messages[i].Offers[j]; string(o.ID) == got[1]["id"] {
						if o.State = state; all {
							o.Was, o.Version = nil, 0
						}
					}
				}
			}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	forget(pasuOfferOpen, true)
	answer(d.staff, http.StatusOK, m, got[1], "yes")
	answer(d.staff, http.StatusOK, m, got[1], "undo")
	forget(pasuOfferDone, false)
	answer(d.staff, http.StatusOK, m, got[1], "undo")
	now := d.staff.must(http.StatusOK, "GET", oldAt, nil).json
	if now["state"] != "open" || now["due_on"] != "2027-01-05" {
		t.Fatalf("taken back, the task is %v", now)
	}

	// What it remembers reaches the next chat, and no longer once it is taken back.
	answer(d.staff, http.StatusOK, m, got[2], "yes")
	next := start(map[string]any{"bot_id": bot})
	m2 := say(next, "Noted."+block+`{"do":"change_task","task":"`+ref+`","due":"2027-02-01"}`+"\n```")
	if !strings.Contains(model.last(), "Letters are signed PLUM.") {
		t.Fatal("the next chat wasn't told what to remember")
	}
	answer(d.staff, http.StatusOK, m, got[2], "undo")
	late := offers(m2)[0]
	answer(d.staff, http.StatusOK, m2, late, "yes")
	now = d.staff.must(http.StatusOK, "GET", oldAt, nil).json
	d.staff.must(http.StatusOK, "PATCH", oldAt, map[string]any{"version": now["version"], "title": "Order two PEACH copies"})
	answer(d.staff, http.StatusConflict, m2, late, "undo")
	say(next, "All right.")
	if asked := model.last(); strings.Contains(asked, "signed PLUM") || !strings.Contains(asked, `change the task \"Order the PEACH copies\"`) || !strings.Contains(asked, "The answer was yes") {
		t.Fatalf("the bot doesn't know what became of its offer, or remembers what was taken back: %s", asked)
	}

	// What stood in the notes before is still there after an undo.
	m = say(next, "Again."+block+`{"do":"remember","text":"Letters are signed PLUM."}`+"\n```")
	d.staff.must(http.StatusOK, "PUT", bots+"/icm", map[string]any{"namespace": "user", "path": "CONTEXT.md", "content": "- Letters are signed PLUM.\n"})
	answer(d.staff, http.StatusOK, m, offers(m)[0], "yes")
	answer(d.staff, http.StatusConflict, m, offers(m)[0], "undo")
	if notes := d.staff.must(http.StatusOK, "GET", bots+"/icm?namespace=user", nil).body; !strings.Contains(notes, `"content":"- Letters are signed PLUM.`) {
		t.Fatalf("the undo took out a note that was there before: %s", notes)
	}

	// A block that fits nothing is answered in words, not with an empty bubble.
	if m := say(next, block+`{"do":"change_task","task":"nothing","state":"done"}`+"\n```"); m["offers"] != nil || !strings.HasPrefix(str(t, m, "body"), "I couldn't match that") {
		t.Fatalf("an offer that can't be made: %v", m)
	}

	// A connection that may not read client files isn't told the tasks, and an API token,
	// which can't say yes, is offered nothing. Both still get an answer.
	firm := str(t, d.admin.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Ledger", "kind": "firm", "published": true}).json["bot"].(map[string]any), "id")
	program = d.token(map[string]any{"name": "Asks", "scopes": []string{"pasu_chat:read", "pasu_chat:write", "pasu_bots:read", "pasu_bots:write"}})
	for _, by := range []struct {
		who          *client
		conn, untold string
	}{{d.staff, "files-no", "PEACH"}, {program, "files-yes", "you can offer to"}} {
		at := base + "/" + str(t, by.who.must(http.StatusCreated, "POST", base, map[string]any{"bot_id": firm}).json, "id")
		model.answer("Fine.")
		id := str(t, by.who.must(http.StatusCreated, "POST", at+"/messages", map[string]any{"text": "Go on", "connection_id": by.conn, "connection_revision": 1, "model": "refresh-model"}).json["assistant"].(map[string]any), "id")
		if m := pasuChatWaitMessage(t, by.who, at, id); m["body"] != "Fine." || strings.Contains(model.last(), by.untold) {
			t.Fatalf("over %s: %v, %s", by.conn, m, model.last())
		}
	}

	// In a matter's chat a task is the matter's. The matter's notes hold what is remembered.
	matter, _ := d.matter("Synthetic offer matter", "", nil)
	me := domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	var both sync.WaitGroup
	for _, note := range []string{"The FIRST note", "The SECOND note"} { // before there are any notes
		both.Go(func() {
			if added, err := d.app.pasuRemember(t.Context(), me, pasuChatRecord{MatterID: matter}, note, true); err != nil || !added {
				t.Errorf("%s: %v %v", note, added, err)
			}
		})
	}
	both.Wait()
	if notes := d.staff.must(http.StatusOK, "GET", bots+"/icm?namespace=matter&scope_id="+matter, nil).body; !strings.Contains(notes, "FIRST") || !strings.Contains(notes, "SECOND") {
		t.Fatalf("two notes at once: %s", notes)
	}
	m = say(start(map[string]any{"bot_id": bot, "matter_id": matter}), "Both."+block+`[{"do":"add_task","title":"File the QUINCE notice"},{"do":"remember","text":"The hearing is about QUINCE."}]`+"\n```")
	if strings.Contains(model.last(), "PEACH") {
		t.Fatal("a matter's chat was shown tasks that aren't the matter's")
	}
	got = offers(m)
	if len(got) != 2 {
		t.Fatalf("the offers about a matter: %v", m)
	}
	task := str(t, offers(answer(d.staff, http.StatusOK, m, got[0], "yes").json)[0], "task_id")
	if at := d.staff.must(http.StatusOK, "GET", tasks+"/"+task, nil).json["matter_id"]; at != matter {
		t.Fatalf("the task is on %v", at)
	}
	answer(d.staff, http.StatusOK, m, got[1], "yes")
	if notes := d.staff.must(http.StatusOK, "GET", bots+"/icm?namespace=matter&scope_id="+matter, nil).body; !strings.Contains(notes, "about QUINCE") {
		t.Fatalf("the matter's notes: %s", notes)
	}
	if notes := d.staff.must(http.StatusOK, "GET", bots+"/icm?namespace=user", nil).body; strings.Contains(notes, "QUINCE") {
		t.Fatal("a matter's note went to the person's notes, which every chat reads")
	}

	// Plain chat makes no offers: its words stay as they came.
	if m := say(start(map[string]any{}), "Here."+block+`{"do":"add_task","title":"No"}`+"\n```"); m["offers"] != nil || !strings.Contains(str(t, m, "body"), "add_task") {
		t.Fatalf("a chat without a bot made an offer: %v", m)
	}
}

// TestPGPasuBotNotesCanBeBroughtBack holds that the newest earlier versions of a note can be
// read by whoever may read the note, and by nobody else.
func TestPGPasuBotNotesCanBeBroughtBack(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	const icm = "/api/v1/pasu/bots/icm"
	words := []string{"one", "two", "three", "four", "five", "six", "seven"}
	for _, w := range words {
		saved := d.staff.must(http.StatusOK, "PUT", icm, map[string]any{"namespace": "user", "path": "CONTEXT.md", "content": w}).body
		if w != "one" && (strings.Contains(saved, `"content":"one"`) || strings.Count(saved, `"content"`) != 1) {
			t.Fatalf("saving a note answered with what it said before: %s", saved)
		}
	}
	doc := d.staff.must(http.StatusOK, "GET", icm+"?namespace=user", nil).json["documents"].([]any)[0].(map[string]any)
	var kept []string
	for _, h := range doc["history"].([]any) {
		if was, _ := h.(map[string]any)["content"].(string); was != "" {
			kept = append(kept, was)
		}
	}
	if want := words[len(words)-1-domain.PasuBotICMKeptVersions : len(words)-1]; !slices.Equal(kept, want) || len(doc["history"].([]any)) != len(words)-1 {
		t.Fatalf("kept %v, want %v", kept, want)
	}
	back := map[string]any{"namespace": "user", "path": "CONTEXT.md", "content": "three", "expected_version": 2}
	d.staff.must(http.StatusConflict, "PUT", icm, back)
	back["expected_version"] = doc["version"]
	d.staff.must(http.StatusOK, "PUT", icm, back)
}
