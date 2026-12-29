package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// meetingTape stands in for ffmpeg: what the page sends is its own sound, ten seconds long.
type meetingTape struct{ doctender.FFmpeg }

func (meetingTape) Audio(_ context.Context, path string, _, _ time.Duration) ([]byte, error) {
	said, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pcm := make([]byte, 10*16000*2)
	copy(pcm, said)
	return append([]byte("RIFF\xff\xff\xff\xffWAVEdata\xff\xff\xff\xff"), pcm...), nil
}

// meetingModels hears and reads a made-up meeting. It counts voices anew in every answer, as
// real ones do.
type meetingModels struct {
	*httptest.Server
	mu    sync.Mutex
	down  bool
	atEnd func() // runs once, during the reading at the end
	heard []string
	asked []string
	reads map[string]string // the answer to a question that holds the key
}

const meetingRoundSays = "ROUND"

var meetingSays = map[string]string{
	"PIECE1": `{"start":%[1]g,"end":%[2]g,"speaker":1,"text":"Sam, please call the clerk about the QUINCE hearing by Friday."},{"start":%[3]g,"end":%[4]g,"speaker":0,"text":"Will do. And I'll order the copies."}`,
	"PIECE2": `{"start":%[1]g,"end":%[2]g,"speaker":2,"text":"I'll water the plants."},{"start":%[3]g,"end":%[4]g,"speaker":1,"text":"Somebody should look at the MEDLAR lease."}`,
	"PIECE3": `{"start":%[1]g,"end":%[2]g,"speaker":0,"text":"Forget the copies."}`,
	"TARDY":  `{"start":%[1]g,"end":%[2]g,"text":"The coffee is out."}`,
	"LATE":   `{"start":%[1]g,"end":%[2]g,"text":"Ada will sign the PLUM letter. Avery Admin calls the clerk after all."}`,
}

func (m *meetingModels) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, `{"data":[{"id":"whisper-office"},{"id":"office-writer"}]}`)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := io.ReadAll(file)
		sound, lead, says := string(raw), 0.0, []string{}
		m.heard = append(m.heard, sound[:min(len(sound), 60)])
		if strings.Contains(sound, meetingRoundSays) {
			a, b := 0, 1
			if len(raw) > 11*16000*2 { // a piece comes after it, and the answer counts the other way round
				a, b, lead = 1, 0, 12
			}
			says = append(says, fmt.Sprintf(`{"start":0,"end":2,"speaker":%d,"text":"I'm Ada."},{"start":3,"end":5,"speaker":%d,"text":"I'm Sam."},{"start":6,"end":8,"speaker":2,"text":"Good morning."}`, a, b))
		}
		for key, text := range meetingSays {
			if strings.Contains(sound, key) {
				says = append(says, strings.Split(fmt.Sprintf(text, lead+1, lead+3, lead+4, lead+6), "%!(EXTRA")[0])
			}
		}
		_, _ = io.WriteString(w, `{"text":"x","segments":[`+strings.Join(says, ",")+`]}`)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	question := string(raw)
	m.asked = append(m.asked, question)
	if m.atEnd != nil && strings.Contains(question, "The meeting is over.") {
		m.atEnd()
		m.atEnd = nil
	}
	fresh := question[max(strings.LastIndex(question, "NEW LINES"), 0):]
	answer := `{}`
	for key, text := range m.reads {
		if last := strings.HasPrefix(key, "last:"); last == strings.Contains(question, "The meeting is over.") && strings.Contains(fresh, strings.TrimPrefix(key, "last:")) && strings.Contains(fresh, "PLUM") == strings.Contains(key, "PLUM") {
			answer = text
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "office-writer", "choices": []any{map[string]any{"message": map[string]any{"content": answer}}}})
}

// TestPGPasuMeeting follows a staff meeting from the first name to who has what: the cards come
// while it goes on, each with its person, and nothing that was said is lost when a model or the
// page is away.
func TestPGPasuMeeting(t *testing.T) {
	model := &meetingModels{reads: map[string]string{
		"QUINCE": `{"tasks":[{"title":"Call the clerk about the QUINCE hearing","who":"Sam Staff","how":"named","due":"%s","quote":"Sam, please call the clerk about the QUINCE hearing","sure":true},
			{"title":"Order the copies","who":"Sam Staff","how":"speaker","quote":"I'll order the copies","sure":true}]}`,
		"MEDLAR":      `{"tasks":[{"title":"Water the plants","who":"","how":"speaker","quote":"I'll water the plants","sure":true}],"same":[{"ref":"%s","quote":"look at the MEDLAR lease"}]}`,
		"Forget":      `{"changes":[{"ref":"C2","dropped":true,"quote":"Forget the copies"}]}`,
		"last:QUINCE": `{"tasks":[{"title":"Call the clerk about the QUINCE hearing","who":"Sam Staff","how":"named","quote":"Sam, please call the clerk"}],"summary":["The hearing is on Friday."]}`,
		"PLUM":        `{"tasks":[{"title":"Sign the PLUM letter","who":"Ada Attorney","how":"named","quote":"Ada will sign the PLUM letter","sure":true}],"changes":[{"ref":"C1","who":"Avery Admin","how":"named","quote":"Avery Admin calls the clerk after all"}]}`,
		"last:PLUM":   `{"summary":["The hearing is on Friday.","The letter is ready."]}`,
	}}
	model.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { model.serve(t, w, r) }))
	t.Cleanup(model.Close)
	var ahead atomic.Int64
	d := newDocs(t, func(c *Config) {
		c.NoBackground = true
		c.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		c.DocTenderAdapters = func(deps *doctender.Deps) { deps.Media = meetingTape{} }
	}, pasuTestTrust(model.Server))
	const api, tasks = "/api/v1/pasu/meetings", "/api/v1/pasu/tasks"

	// Nobody talks for nothing: what is missing is said before.
	if got := d.staff.must(http.StatusConflict, "POST", api, map[string]any{"title": ""}); !strings.Contains(got.body, "No model is set for recordings") || !strings.Contains(got.body, "Ask an administrator") {
		t.Fatal(got.body)
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2, "approvals": []any{},
		"connections": []pasuConnectionView{{ID: "ears", Revision: 1, Provider: inference.Local, EndpointID: "ears", BaseURL: model.URL + "/v1", AccountID: "ears", Mode: "local", Enabled: true}}})
	d.admin.must(http.StatusOK, "POST", aiPath+"/connections/ears/refresh", map[string]any{})
	d.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/ears", map[string]any{"name": "Office", "client_files": true})
	d.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{
		"everyday": map[string]any{"connection_id": "ears", "model": "office-writer", "effort": ""},
		"speech":   map[string]any{"connection_id": "ears", "model": "whisper-office", "effort": ""}}})

	lease := str(t, d.staff.must(http.StatusCreated, "POST", tasks, map[string]any{"title": "Renew the MEDLAR lease"}).json, "id")
	friday := firmToday(t)
	for friday.Weekday() != time.Friday {
		friday = friday.AddDate(0, 0, 1)
	}
	model.reads["QUINCE"] = fmt.Sprintf(model.reads["QUINCE"], friday.Format(time.DateOnly))
	model.reads["MEDLAR"] = fmt.Sprintf(model.reads["MEDLAR"], lease[len(lease)-8:])

	id := str(t, d.staff.must(http.StatusCreated, "POST", api, map[string]any{"title": " Monday  meeting "}).json, "id")
	see := func(c *client) map[string]any {
		t.Helper()
		return c.must(http.StatusOK, "GET", api+"/"+id, nil).json
	}
	list := func(v map[string]any, key string) []map[string]any {
		out := []map[string]any{}
		for _, x := range v[key].([]any) {
			out = append(out, x.(map[string]any))
		}
		return out
	}
	wait := func(what string, done func(map[string]any) bool) map[string]any {
		t.Helper()
		var v map[string]any
		for range 200 {
			if v = see(d.staff); done(v) {
				return v
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no %s: %v", what, v)
		return nil
	}
	send := func(n int, says string) resp {
		return d.staff.raw("PUT", fmt.Sprintf("%s/%s/pieces/%d?at=%d&seconds=10", api, id, n, n*60), []byte(says), "Content-Type", "audio/webm;codecs=opus")
	}
	read := func(v map[string]any) bool { return num(t, v, "waiting") == 0 }

	// The introduction round, then a minute of talk. The board has the cards at once.
	if got := send(0, meetingRoundSays); got.code != http.StatusOK {
		t.Fatal(got.body)
	}
	v := wait("round", func(v map[string]any) bool { return v["round_done"] == true })
	voices := list(v, "voices")
	if len(voices) != 3 || voices[0]["name"] != "Ada Attorney" || voices[1]["name"] != "Sam Staff" || voices[2]["name"] != "" || voices[2]["said"] != "Good morning." {
		t.Fatalf("voices %v", voices)
	}
	send(1, "PIECE1")
	send(1, "PIECE1") // the page didn't hear back and sends it again
	v = wait("cards", func(v map[string]any) bool { return len(v["cards"].([]any)) == 2 })
	cards := list(v, "cards")
	if cards[0]["title"] != "Call the clerk about the QUINCE hearing" || cards[0]["who"] != d.staffID || cards[0]["due"] != friday.Format(time.DateOnly) || cards[0]["maybe"] != false || cards[0]["by"] != "Ada Attorney" || cards[0]["at"] != 61.0 {
		t.Fatalf("%v", cards[0])
	}
	if cards[1]["who"] != d.staffID || cards[1]["by"] != "Sam Staff" || cards[1]["maybe"] != false {
		t.Fatalf("%v", cards[1])
	}
	clerk := d.staff.must(http.StatusOK, "GET", tasks+"/"+str(t, cards[0], "task_id"), nil).json
	if words := str(t, clerk, "description"); !strings.HasPrefix(words, "Monday meeting, ") || !strings.Contains(words, "Ada Attorney: “Sam, please call the clerk about the QUINCE hearing”") || !strings.Contains(words, "/pasu/meetings/"+id+"#at-61") {
		t.Fatal(words)
	}
	if page := d.staff.must(http.StatusOK, "GET", "/pasu?view=firm&card="+str(t, clerk, "id"), nil).body; !strings.Contains(page, `href="/pasu/meetings/`+id+`#at-61"`) {
		t.Fatal("the card doesn't lead back to what was said")
	}

	// A model that is away for a while loses nothing. An unknown voice that takes something on
	// is a maybe, and what was on the board before stays one card.
	model.mu.Lock()
	model.down = true
	model.mu.Unlock()
	send(2, "PIECE2")
	v = wait("problem", func(v map[string]any) bool { return v["problem"] != "" })
	if num(t, v, "waiting") != 1 {
		t.Fatalf("%v", v)
	}
	model.mu.Lock()
	model.down = false
	model.mu.Unlock()
	ahead.Store(int64(time.Minute))
	d.app.runPasuMeetings(context.Background())
	v = wait("more cards", func(v map[string]any) bool { return len(v["cards"].([]any)) == 4 })
	ahead.Store(0)
	cards = list(v, "cards")
	if v["problem"] != "" || cards[2]["maybe"] != true || cards[2]["who"] != "" || cards[3]["again"] != true || cards[3]["task_id"] != lease {
		t.Fatalf("%v", v)
	}
	if n := d.count(`SELECT count(*) FROM core.notifications WHERE kind IN ('pasu_task','pasu_bot')`); n != 0 {
		t.Fatalf("%d notices while people were talking", n)
	}

	// Whose voice it was settles the card.
	v = d.staff.must(http.StatusOK, "POST", api+"/"+id+"/voices", map[string]any{"voice": voices[2]["voice"], "user_id": d.adminID}).json
	if got := list(v, "cards")[2]; got["who"] != d.adminID || got["maybe"] != false {
		t.Fatalf("%v", got)
	}

	// Only whoever started it changes it. Those who were heard may read it.
	if v := see(d.atty); v["runs"] != false {
		t.Fatalf("%v", v)
	}
	d.atty.must(http.StatusForbidden, "POST", api+"/"+id+"/end", map[string]any{"rest": []int{3}})
	d.acct.must(http.StatusForbidden, "GET", api+"/"+id, nil)

	// It ends while the last piece is still on its way, waits for it, and is written up once.
	d.staff.must(http.StatusOK, "POST", api+"/"+id+"/end", map[string]any{"rest": []int{3}})
	time.Sleep(200 * time.Millisecond)
	if v := see(d.staff); v["state"] != "ending" || num(t, v, "missing") != 1 {
		t.Fatalf("%v", v)
	}
	send(3, "PIECE3")
	v = wait("end", func(v map[string]any) bool { return v["state"] == "done" })
	cards = list(v, "cards")
	if len(cards) != 4 || cards[1]["maybe"] != true || !strings.Contains(str(t, cards[1], "why"), "called it off") || len(v["summary"].([]any)) != 1 || !read(v) {
		t.Fatalf("%v", v)
	}
	if n := d.count(`SELECT count(*) FROM core.settings WHERE key LIKE 'pasu.private.meetings.sound.%'`); n != 0 {
		t.Fatalf("%d pieces of sound are still there", n)
	}
	if n := d.count(`SELECT count(*) FROM core.settings WHERE key LIKE 'pasu.private.meetings.%' AND value LIKE '%QUINCE%'`); n != 0 {
		t.Fatal("the meeting is stored in the open")
	}
	for user, want := range map[string]int{d.staffID: 1, d.adminID: 1, d.attyID: 0} {
		if n := d.count(`SELECT count(*) FROM core.notifications WHERE user_id=$1 AND kind IN ('pasu_task','pasu_bot')`, user); n != want {
			t.Errorf("%s heard of it %d times, not %d", user, n, want)
		}
	}

	// Each card can be taken back and put there again, and so can all of them.
	decide := func(card, decision string) map[string]any {
		t.Helper()
		return d.staff.must(http.StatusOK, "POST", api+"/"+id+"/cards", map[string]any{"card_id": card, "decision": decision}).json
	}
	v = decide(str(t, cards[1], "id"), "right")
	if list(v, "cards")[1]["maybe"] != false {
		t.Fatalf("%v", v)
	}
	open := func() int {
		return len(items(t, d.staff.must(http.StatusOK, "GET", tasks+"?state=open", nil)))
	}
	if open() != 4 {
		t.Fatalf("%d open tasks", open())
	}
	decide("", "off")
	if open() != 1 {
		t.Fatalf("%d open tasks after undo", open())
	}
	v = decide(str(t, cards[0], "id"), "back")
	if open() != 2 || list(v, "cards")[0]["off"] != false || list(v, "cards")[1]["off"] != true {
		t.Fatalf("%v", v)
	}
	v = d.staff.must(http.StatusOK, "POST", api+"/"+id+"/cards", map[string]any{"card_id": cards[0]["id"], "decision": "give", "user_id": d.attyID}).json
	if list(v, "cards")[0]["who"] != d.attyID {
		t.Fatalf("%v", v)
	}

	// A phone that had no connection brings the rest later, and it is written up after all.
	// Sound that comes while the end is read isn't lost either.
	model.mu.Lock()
	model.atEnd = func() {
		if got := send(5, "TARDY"); got.code != http.StatusOK {
			t.Error(got.body)
		}
	}
	model.mu.Unlock()
	if got := send(4, "LATE"); got.code != http.StatusOK {
		t.Fatal(got.body)
	}
	v = wait("rest", func(v map[string]any) bool { return v["state"] == "done" && len(v["summary"].([]any)) == 2 })
	if lines := list(v, "lines"); lines[len(lines)-1]["text"] != "The coffee is out." {
		t.Fatalf("%v", lines)
	}
	cards = list(v, "cards")
	if len(cards) != 5 || cards[4]["who"] != d.attyID || cards[4]["title"] != "Sign the PLUM letter" || cards[0]["who"] != d.adminID {
		t.Fatalf("%v", cards)
	}
	// Only what is new is told, and so is a task that went to somebody else.
	for user, want := range map[string]int{d.staffID: 2, d.adminID: 2, d.attyID: 1} {
		if n := d.count(`SELECT count(*) FROM core.notifications WHERE user_id=$1 AND kind='pasu_bot'`, user); n != want {
			t.Errorf("after the late piece %s heard of it %d times, not %d", user, n, want)
		}
	}

	// The pages, for whoever may see them.
	if page := d.staff.must(http.StatusOK, "GET", "/pasu/meetings", nil).body; !strings.Contains(page, "Monday meeting") {
		t.Fatal(page)
	}
	if page := d.staff.must(http.StatusOK, "GET", "/pasu/meetings/"+id, nil).body; !strings.Contains(page, `data-pasu-meeting="`+id+`"`) {
		t.Fatal(page)
	}
	if got := d.acct.do("GET", "/pasu/meetings/"+id, nil); got.code < http.StatusBadRequest {
		t.Fatalf("an accountant sees the meeting: %d", got.code)
	}

	// Deleting takes the words and leaves the tasks.
	was := open()
	d.staff.must(http.StatusOK, "DELETE", api+"/"+id, nil)
	d.staff.must(http.StatusNotFound, "GET", api+"/"+id, nil)
	if n := d.count(`SELECT count(*) FROM core.settings WHERE key LIKE $1`, "pasu.private.meetings.%"+id+"%"); n != 0 || open() != was {
		t.Fatalf("%d rows are left, %d open tasks", n, open())
	}

	// A meeting whose page is gone ends by itself, and goes on when the page is back.
	id = str(t, d.staff.must(http.StatusCreated, "POST", api, map[string]any{"title": ""}).json, "id")
	ahead.Store(int64(time.Hour))
	d.app.runPasuMeetings(context.Background())
	ahead.Store(0)
	d.atty.must(http.StatusNotFound, "GET", api+"/"+id, nil) // nobody has said a word in it, so it is only Sam's
	if v := wait("end by itself", func(v map[string]any) bool { return v["state"] == "done" }); v["title"] != "Staff meeting" {
		t.Fatalf("%v", v)
	}
	send(1, "PIECE1")
	if v := wait("words", func(v map[string]any) bool { return len(v["cards"].([]any)) == 2 }); v["state"] != "on" {
		t.Fatalf("%v", v)
	}
	for name, got := range map[string]resp{
		"text":     d.staff.raw("PUT", api+"/"+id+"/pieces/2?at=1&seconds=10", []byte("x"), "Content-Type", "text/plain"),
		"nothing":  d.staff.raw("PUT", api+"/"+id+"/pieces/2?at=1&seconds=10", nil, "Content-Type", "audio/webm"),
		"no time":  d.staff.raw("PUT", api+"/"+id+"/pieces/2", []byte("x"), "Content-Type", "audio/webm"),
		"not one":  d.staff.raw("PUT", api+"/"+id+"/pieces/x?at=1&seconds=10", []byte("x"), "Content-Type", "audio/webm"),
		"too long": d.staff.raw("PUT", api+"/"+id+"/pieces/2?at=1&seconds=1000", []byte("x"), "Content-Type", "audio/webm"),
		"others":   d.atty.raw("PUT", api+"/"+id+"/pieces/2?at=1&seconds=10", []byte("x"), "Content-Type", "audio/webm"),
	} {
		if got.code < http.StatusBadRequest || got.code >= http.StatusInternalServerError {
			t.Errorf("%s: %d %s", name, got.code, got.body)
		}
	}
}
