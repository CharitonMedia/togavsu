package core

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	standInHost = "generativelanguage.googleapis.com"
	standInKey  = "stand-in-key"
	standInPNG  = "\x89PNG\r\n\x1a\n a made picture"
	standInMP4  = "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom a made video"
)

// googleStandIn answers at Google's address inside the test. Nothing here reaches Google.
type googleStandIn struct {
	mu      sync.Mutex
	asked   []map[string]any
	deleted int
	// say, when set, answers a request to make something in place of the usual answer.
	say      func(w http.ResponseWriter, ask map[string]any) bool
	pic, vid string
}

func (g *googleStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Goog-Api-Key") != standInKey && r.Header.Get("Authorization") != "Bearer "+standInKey {
		http.Error(w, `{"error":{"message":"API key not valid"}}`, http.StatusUnauthorized)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch at := r.URL.Path; {
	case at == "/v1beta/openai/models":
		_, _ = w.Write([]byte(`{"data":[{"id":"models/gemini-3.5-flash"}]}`))
	case at == "/v1beta/models":
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-nano-banana-3","displayName":"Nano Banana 3"},{"name":"models/gemini-omni-1.2-flash","displayName":"Gemini Omni Flash 1.2"}]}`))
	case at == "/v1beta/interactions":
		var ask map[string]any
		_ = json.NewDecoder(r.Body).Decode(&ask)
		g.asked = append(g.asked, ask)
		if g.say != nil {
			g.mu.Unlock()
			done := g.say(w, ask)
			g.mu.Lock()
			if done {
				return
			}
		}
		if ask["response_format"].(map[string]any)["type"] == "video" {
			_, _ = w.Write([]byte(`{"steps":[{"type":"model_output","content":[{"type":"video","uri":"files/v1"}]}],"usage":{"total_output_tokens":46336,"output_tokens_by_modality":[{"modality":"video","tokens":46336}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"steps":[{"type":"model_output","content":[{"type":"image","data":"` + base64.StdEncoding.EncodeToString([]byte(g.pic)) + `"}]}],"usage":{"total_output_tokens":1680}}`))
	case at == "/v1beta/files/v1" && r.Method == http.MethodDelete:
		g.deleted++
		_, _ = w.Write([]byte(`{}`))
	case at == "/v1beta/files/v1":
		_, _ = w.Write([]byte(`{"state":"ACTIVE"}`))
	case at == "/v1beta/files/v1:download":
		_, _ = w.Write([]byte(g.vid))
	default:
		http.NotFound(w, r)
	}
}

func (g *googleStandIn) last() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[len(g.asked)-1]
}

// newGoogleStandIn returns the stand-in and the setting that sends Google's address to it.
func newGoogleStandIn(t *testing.T) (*googleStandIn, func(*Config)) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	card := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{standInHost}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	raw, err := x509.CreateCertificate(rand.Reader, card, card, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	g := &googleStandIn{pic: standInPNG, vid: standInMP4}
	srv := httptest.NewUnstartedServer(g)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return g, func(c *Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(leaf)
		c.PasuResolve = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.IPv4(8, 8, 8, 8)}}, nil
		}
		c.PasuDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
	}
}

// chooseMakers connects the stand-in key and picks its models for both jobs.
func chooseMakers(t *testing.T, admin *client) string {
	t.Helper()
	id := str(t, admin.must(http.StatusOK, "POST", aiPath+"/keys", map[string]any{"card": "gemini", "key": standInKey}).json, "connection_id")
	admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{
		"picture": map[string]any{"connection_id": id, "model": "gemini-nano-banana-3"},
		"video":   map[string]any{"connection_id": id, "model": "gemini-omni-1.2-flash"},
	}, "allow_client_files": []string{}})
	return id
}

// waitMade waits until a reply has left the pending state.
func waitMade(t *testing.T, c *client, conv, id string) map[string]any {
	t.Helper()
	for range 400 {
		for _, raw := range c.must(http.StatusOK, "GET", conv, nil).json["messages"].([]any) {
			if m := raw.(map[string]any); m["id"] == id && m["state"] != "pending" {
				return m
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the reply never settled")
	return nil
}

func TestPGPasuMakesPicturesAndVideos(t *testing.T) {
	google, stand := newGoogleStandIn(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, stand)
	const chat = "/api/v1/pasu/chat"
	conv := chat + "/conversations/" + str(t, d.staff.must(http.StatusCreated, "POST", chat+"/conversations", map[string]any{}).json, "id")

	// Nobody chose a model yet, and the screen says what is missing.
	none := d.staff.must(http.StatusOK, "GET", conv+"/making", nil).json
	if v := none["picture"].(map[string]any); v["ready"] != false || !strings.Contains(v["why"].(string), "No model is chosen") || none["manage"] != "" {
		t.Fatalf("%v", none)
	}
	d.staff.must(http.StatusConflict, "POST", conv+"/making", map[string]any{"kind": "picture", "text": "x"})

	id := chooseMakers(t, d.admin)
	// Only the models that make a thing can be given its job, and they get no other job.
	for job, model := range map[string]string{"picture": "gemini-omni-1.2-flash", "video": "gemini-3.5-flash", "chat": "gemini-nano-banana-3"} {
		d.admin.must(http.StatusConflict, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{job: map[string]any{"connection_id": id, "model": model}}, "allow_client_files": []string{}})
	}
	for _, m := range d.staff.must(http.StatusOK, "GET", chat+"/models", nil).json["models"].([]any) {
		if name := m.(map[string]any)["model"].(string); strings.Contains(name, "banana") || strings.Contains(name, "omni") {
			t.Errorf("%s is offered for a reply", name)
		}
	}
	ready := d.staff.must(http.StatusOK, "GET", conv+"/making", nil).json
	if v := ready["video"].(map[string]any); v["ready"] != true || v["model_name"] != "Gemini Omni Flash 1.2" || v["client_files"] != false || v["cents"].(float64) < 6.9 {
		t.Fatalf("%v", ready)
	}
	if v := d.staff.must(http.StatusOK, "GET", chat+"/making", nil).json; !reflect.DeepEqual(v, ready) {
		t.Errorf("a new chat gets %v, an open one %v", v, ready)
	}

	for _, bad := range []map[string]any{{"kind": "song", "text": "x"}, {"kind": "picture", "text": " "}, {"kind": "picture", "text": "x", "shape": "2:1"},
		{"kind": "video", "text": "x", "seconds": 60}, {"kind": "video", "text": "x", "seconds": 8, "shape": "1:1"}} {
		d.staff.must(http.StatusBadRequest, "POST", conv+"/making", bad)
	}
	made := d.staff.must(http.StatusCreated, "POST", conv+"/making", map[string]any{"kind": "picture", "text": "Courthouse at dusk, wide steps", "shape": "4:3"}).json
	picID := str(t, made["assistant"].(map[string]any), "id")
	pic := waitMade(t, d.staff, conv, picID)
	if media, _ := pic["media"].(map[string]any); pic["state"] != "complete" || pic["body"] != "Here's the picture." || media["media_type"] != "image/png" || media["cost_cents"].(float64) != 5.04 {
		t.Fatalf("%v", pic)
	}
	media := chat + "/messages/" + picID + "/media"
	if code, h, body := fetchMade(t, d.staff, media, ""); code != http.StatusOK || body != standInPNG || h.Get("Content-Type") != "image/png" || h.Get("Content-Disposition") != "" {
		t.Errorf("%d %q %v", code, body, h)
	}
	if _, h, _ := fetchMade(t, d.staff, media+"?download=true", ""); !strings.Contains(h.Get("Content-Disposition"), "AI picture - Courthouse at dusk wide steps.png") {
		t.Errorf("%v", h)
	}
	// The chat is private, so its picture is too: by the chat's address and by the file's own.
	fileID := str(t, pic["media"].(map[string]any), "file_id")
	d.admin.must(http.StatusNotFound, "GET", media, nil)
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/files/"+fileID, nil)
	if list := d.staff.must(http.StatusOK, "GET", "/api/v1/files?library=true", nil).body; strings.Contains(list, fileID) {
		t.Error("a draft shows in the office files")
	}

	// A change sends the picture along; a video can start from it.
	next := d.staff.must(http.StatusCreated, "POST", conv+"/making", map[string]any{"kind": "picture", "text": "at night", "from": picID}).json
	waitMade(t, d.staff, conv, str(t, next["assistant"].(map[string]any), "id"))
	if input := google.last()["input"].([]any); len(input) != 2 || input[0].(map[string]any)["data"] != base64.StdEncoding.EncodeToString([]byte(standInPNG)) {
		t.Errorf("%v", input)
	}
	vid := d.staff.must(http.StatusCreated, "POST", conv+"/making", map[string]any{"kind": "video", "text": "slow push in", "seconds": 8, "from": picID}).json
	vidID := str(t, vid["assistant"].(map[string]any), "id")
	video := waitMade(t, d.staff, conv, vidID)
	if m, _ := video["media"].(map[string]any); video["state"] != "complete" || m["media_type"] != "video/mp4" || m["seconds"] != 8.0 || google.deleted != 1 {
		t.Fatalf("%v, deleted %d", video, google.deleted)
	}
	// A player asks for a part.
	if code, _, part := fetchMade(t, d.staff, chat+"/messages/"+vidID+"/media", "bytes=0-7"); code != http.StatusPartialContent || part != standInMP4[:8] {
		t.Errorf("%d %q", code, part)
	}
	d.staff.must(http.StatusBadRequest, "POST", conv+"/making", map[string]any{"kind": "picture", "text": "x", "from": vidID})

	// A saved copy is an ordinary office file that says it was made by AI.
	saved := d.staff.must(http.StatusCreated, "POST", media+"/filing", map[string]any{"destination": "office"}).json
	copyOf := d.admin.must(http.StatusOK, "GET", "/api/v1/files/"+str(t, saved, "file_id"), nil).json
	if saved["name"] != "AI picture - Courthouse at dusk wide steps.png" || copyOf["library"] != true || copyOf["source"] != "pasu_made" {
		t.Errorf("%v %v", saved, copyOf)
	}
	d.staff.must(http.StatusNotFound, "POST", media+"/filing", map[string]any{"destination": "matter", "matter_id": string(unusedID(t))})

	// Each one is in the AI call log, under the person who asked, with its cost.
	calls := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=pasu_video", nil)
	if !strings.Contains(calls.body, "gemini-omni-1.2-flash") || strings.Contains(calls.body, "slow push in") {
		t.Errorf("%s", calls.body)
	}
}

func fetchMade(t *testing.T, c *client, path, part string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if part != "" {
		req.Header.Set("Range", part)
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
	return res.StatusCode, res.Header, string(body)
}

func unusedID(t *testing.T) domain.ID {
	t.Helper()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPGPasuMakingThatFails(t *testing.T) {
	google, stand := newGoogleStandIn(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, stand)
	id := chooseMakers(t, d.admin)
	const chat = "/api/v1/pasu/chat"
	conv := chat + "/conversations/" + str(t, d.staff.must(http.StatusCreated, "POST", chat+"/conversations", map[string]any{}).json, "id")
	ask := func() string {
		out := d.staff.must(http.StatusCreated, "POST", conv+"/making", map[string]any{"kind": "video", "text": "rain on glass", "seconds": 4})
		return str(t, out.json["assistant"].(map[string]any), "id")
	}
	set := func(say func(http.ResponseWriter, map[string]any) bool) {
		google.mu.Lock()
		google.say = say
		google.mu.Unlock()
	}

	set(func(w http.ResponseWriter, _ map[string]any) bool {
		http.Error(w, `{"error":{"message":"You exceeded your current quota"}}`, http.StatusTooManyRequests)
		return true
	})
	first := ask()
	failed := waitMade(t, d.staff, conv, first)
	if failed["state"] != "failed" || !strings.Contains(failed["problem"].(string), "turn on billing") {
		t.Fatalf("%v", failed)
	}
	// Trying again needs nothing from the person, and asks for the same thing.
	set(nil)
	again := d.staff.must(http.StatusCreated, "POST", chat+"/messages/"+first+"/retry", nil).json
	if done := waitMade(t, d.staff, conv, str(t, again, "id")); done["state"] != "complete" || done["retry_of"] != first {
		t.Fatalf("%v", done)
	}
	if old := waitMade(t, d.staff, conv, first); old["replaced"] != true {
		t.Errorf("the failed try still counts: %v", old)
	}
	// The administrator's model makes it again, whatever the chat's own model is.
	d.staff.must(http.StatusBadRequest, "POST", chat+"/messages/"+str(t, again, "id")+"/retry", map[string]any{"connection_id": id, "connection_revision": 1, "model": "gemini-3.5-flash"})

	// One at a time; stopping one ends the call, and what comes later is thrown away.
	gone, held := make(chan struct{}), make(chan struct{})
	set(func(http.ResponseWriter, map[string]any) bool { close(held); <-gone; return false })
	slow := ask()
	<-held
	d.staff.must(http.StatusConflict, "POST", conv+"/making", map[string]any{"kind": "picture", "text": "another"})
	stopped := d.staff.must(http.StatusOK, "POST", chat+"/messages/"+slow+"/cancel", nil).json
	close(gone)
	if stopped["state"] != "cancelled" || !strings.Contains(stopped["problem"].(string), "may still charge") {
		t.Errorf("%v", stopped)
	}
	set(nil)

	for range 400 {
		if _, runs := pasuChatRuns.Load(slow); !runs {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// A restart in the middle says so instead of waiting for ever.
	rows, err := d.app.pasuChatRows()
	if err != nil {
		t.Fatal(err)
	}
	convID, _, err := rows.conversationIDFor(t.Context(), domain.ID(slow))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.mutate(t.Context(), domain.SystemUserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		for i := range c.Messages {
			if string(c.Messages[i].ID) == slow {
				c.Messages[i].State, c.Messages[i].Problem = "pending", ""
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.app.recoverPasuPendingChat(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := waitMade(t, d.staff, conv, slow); left["state"] != "failed" || left["problem"] != pasuMakeInterrupted {
		t.Errorf("%v", left)
	}

	// A matter's chat can hold client information, so the key must be allowed to read it.
	matterID, _ := d.matter("Sample Estate", "", nil)
	matter := chat + "/conversations/" + str(t, d.staff.must(http.StatusCreated, "POST", chat+"/conversations", map[string]any{"matter_id": matterID}).json, "id")
	if v := d.staff.must(http.StatusOK, "GET", matter+"/making", nil).json["picture"].(map[string]any); v["ready"] != false || !strings.Contains(v["why"].(string), "may not read client files") {
		t.Errorf("%v", v)
	}
	if v := d.staff.must(http.StatusOK, "GET", chat+"/making?matter_id="+matterID, nil).json["picture"].(map[string]any); v["ready"] != false {
		t.Errorf("%v", v)
	}
	d.staff.must(http.StatusNotFound, "GET", chat+"/making?matter_id=nothing-here", nil)
	d.staff.must(http.StatusNotFound, "GET", chat+"/making?bot_id=nothing-here", nil)
	d.staff.must(http.StatusConflict, "POST", matter+"/making", map[string]any{"kind": "picture", "text": "x"})
	d.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/"+id, map[string]any{"client_files": true})
	made := d.staff.must(http.StatusCreated, "POST", matter+"/making", map[string]any{"kind": "picture", "text": "Timeline cover"}).json
	picID := str(t, made["assistant"].(map[string]any), "id")
	if pic := waitMade(t, d.staff, matter, picID); pic["state"] != "complete" {
		t.Fatalf("%v", pic)
	}
	saved := d.staff.must(http.StatusCreated, "POST", chat+"/messages/"+picID+"/media/filing", map[string]any{"destination": "matter", "matter_id": matterID}).json
	if f := d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+str(t, saved, "file_id"), nil).json; f["matter_id"] != matterID || f["source"] != "pasu_made" {
		t.Errorf("%v", f)
	}
	// Nobody can send it through document processing either, by hand or through the API.
	d.staff.must(http.StatusBadRequest, "POST", "/api/v1/files/"+str(t, saved, "file_id")+"/doc-tender-reprocess", nil)
}
