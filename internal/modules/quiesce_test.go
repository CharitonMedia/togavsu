package modules_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// quiesceModule is a fake module's quiesce path: it checks the core's signature and
// body, then runs hold before it answers status.
type quiesceModule struct {
	t      *testing.T
	secret string
	status int
	answer string
	hold   func()
	calls  atomic.Int32
	got    atomic.Value // the last body's action
	backup atomic.Value
}

func (m *quiesceModule) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.calls.Add(1)
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || r.URL.Path != "/quiesce" || r.Header.Get("Content-Type") != "application/json" {
		m.t.Errorf("call: %s %s %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
	}
	if r.Header.Get(modules.SignatureHeader) == "" || r.Header.Get(modules.TimestampHeader) == "" {
		m.t.Errorf("unsigned call: %v", r.Header)
	}
	sender, err := modules.VerifyWebhookSender(m.secret, r.Header, body, time.Now(), 0)
	if err != nil || sender != marketplace.CoreSenderID {
		m.t.Errorf("signature: %q %v", sender, err)
	}
	var in struct {
		Action string `json:"action"`
		Backup string `json:"backup"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		m.t.Errorf("body %s: %v", body, err)
	}
	m.got.Store(in.Action)
	m.backup.Store(in.Backup)
	if m.hold != nil {
		m.hold()
	}
	if m.status == 0 {
		m.status = http.StatusOK
	}
	w.WriteHeader(m.status)
	_, _ = io.WriteString(w, m.answer)
}

func quiesceServer(t *testing.T, m *quiesceModule) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return srv
}

// The case the contract exists for: a module part way through writing a file holds
// the quiesce call until the file is written, and Quiesce waits for it.
func TestQuiesceWaitsForTheWriteUnderWay(t *testing.T) {
	entered := make(chan struct{})
	writeDone := make(chan struct{})
	var wrote atomic.Bool
	m := &quiesceModule{t: t, secret: "synthetic-secret-a", hold: func() {
		close(entered)
		<-writeDone
		wrote.Store(true)
	}}
	srv := quiesceServer(t, m)
	var returned atomic.Bool
	done := make(chan []modules.QuiesceResult)
	go func() {
		got := modules.SendQuiesce(context.Background(), http.DefaultClient, time.Now, modules.QuiesceActionQuiesce, "bk-2026:01",
			[]modules.QuiesceTarget{{Module: "docs", URL: srv.URL + "/quiesce", Secret: m.secret}})
		returned.Store(true)
		done <- got
	}()
	<-entered
	// Give a wrong Quiesce the chance to come back early.
	time.Sleep(50 * time.Millisecond)
	if returned.Load() {
		t.Fatal("Quiesce returned while the module was still writing")
	}
	close(writeDone)
	got := <-done
	if !wrote.Load() {
		t.Fatal("Quiesce returned before the write finished")
	}
	if len(got) != 1 || got[0] != (modules.QuiesceResult{Module: "docs", State: modules.QuiesceQuiet}) {
		t.Fatalf("results: %+v", got)
	}
	if m.got.Load() != "quiesce" || m.backup.Load() != "bk-2026:01" {
		t.Fatalf("body: %v %v", m.got.Load(), m.backup.Load())
	}
}

// Every module is asked at once: two modules that each wait for the other to be
// called both answer.
func TestQuiesceAsksModulesAtTheSameTime(t *testing.T) {
	var aIn, bIn sync.WaitGroup
	aIn.Add(1)
	bIn.Add(1)
	wait := func(wg *sync.WaitGroup) bool {
		ch := make(chan struct{})
		go func() { wg.Wait(); close(ch) }()
		select {
		case <-ch:
			return true
		case <-time.After(20 * time.Second):
			return false
		}
	}
	a := &quiesceModule{t: t, secret: "secret-a"}
	b := &quiesceModule{t: t, secret: "secret-b"}
	a.hold = func() {
		aIn.Done()
		if !wait(&bIn) {
			t.Error("b was not called while a was in flight")
		}
	}
	b.hold = func() {
		bIn.Done()
		if !wait(&aIn) {
			t.Error("a was not called while b was in flight")
		}
	}
	sa, sb := quiesceServer(t, a), quiesceServer(t, b)
	got := modules.SendQuiesce(context.Background(), nil, time.Now, modules.QuiesceActionQuiesce, "bk1", []modules.QuiesceTarget{
		{Module: "a", URL: sa.URL + "/quiesce", Secret: a.secret},
		{Module: "b", URL: sb.URL + "/quiesce", Secret: b.secret},
	})
	for _, r := range got {
		if r.State != modules.QuiesceQuiet {
			t.Fatalf("results: %+v", got)
		}
	}
}

// A module that fails is reported failed, with its answer and with the secret
// scrubbed, and the others still go quiet; skipped and unreadable modules are not
// called.
func TestQuiesceFailureSkipAndScrub(t *testing.T) {
	good := &quiesceModule{t: t, secret: "secret-good"}
	bad := &quiesceModule{t: t, secret: "secret-bad", status: http.StatusInternalServerError, answer: "disk full; secret-bad"}
	sg, sbad := quiesceServer(t, good), quiesceServer(t, bad)
	got := modules.SendQuiesce(context.Background(), http.DefaultClient, time.Now, modules.QuiesceActionQuiesce, "bk1", []modules.QuiesceTarget{
		{Module: "bad", URL: sbad.URL + "/quiesce", Secret: bad.secret},
		{Module: "skipped", Skip: true},
		{Module: "unreadable", Err: errors.New("record unreadable")},
		{Module: "good", URL: sg.URL + "/quiesce", Secret: good.secret},
		{Module: "gone", URL: "http://127.0.0.1:1/quiesce", Secret: "secret-gone"},
	})
	if len(got) != 5 {
		t.Fatalf("results: %+v", got)
	}
	if got[0].Module != "bad" || got[0].State != modules.QuiesceFailed || !strings.Contains(got[0].Error, "500") ||
		!strings.Contains(got[0].Error, "disk full") || strings.Contains(got[0].Error, "secret-bad") || !strings.Contains(got[0].Error, "[redacted]") {
		t.Fatalf("bad: %+v", got[0])
	}
	if got[1] != (modules.QuiesceResult{Module: "skipped", State: modules.QuiesceSkipped}) {
		t.Fatalf("skipped: %+v", got[1])
	}
	if got[2] != (modules.QuiesceResult{Module: "unreadable", State: modules.QuiesceFailed, Error: "record unreadable"}) {
		t.Fatalf("unreadable: %+v", got[2])
	}
	if got[3] != (modules.QuiesceResult{Module: "good", State: modules.QuiesceQuiet}) {
		t.Fatalf("good: %+v", got[3])
	}
	if got[4].State != modules.QuiesceFailed || got[4].Error == "" {
		t.Fatalf("unreachable: %+v", got[4])
	}
	if good.calls.Load() != 1 || bad.calls.Load() != 1 {
		t.Fatalf("calls: good %d bad %d", good.calls.Load(), bad.calls.Load())
	}
}

// Resume answers resumed. The call has no time limit, even when the service's
// client has one.
func TestQuiesceResumeHasNoTimeLimit(t *testing.T) {
	m := &quiesceModule{t: t, secret: "secret-r", hold: func() { time.Sleep(200 * time.Millisecond) }}
	srv := quiesceServer(t, m)
	limited := &http.Client{Timeout: 20 * time.Millisecond}
	got := modules.SendQuiesce(context.Background(), limited, time.Now, modules.QuiesceActionResume, "",
		[]modules.QuiesceTarget{{Module: "docs", URL: srv.URL + "/quiesce", Secret: m.secret}})
	if len(got) != 1 || got[0] != (modules.QuiesceResult{Module: "docs", State: modules.QuiesceResumed}) {
		t.Fatalf("results: %+v", got)
	}
	if m.got.Load() != "resume" || m.backup.Load() != "" {
		t.Fatalf("body: %v %v", m.got.Load(), m.backup.Load())
	}
	if limited.Timeout != 20*time.Millisecond {
		t.Fatal("the service's client was changed")
	}
}

func TestValidateQuiesce(t *testing.T) {
	ok := []struct {
		action, backup string
		mods           []string
	}{
		{"quiesce", "bk1", []string{"docs", "matter-clock"}},
		{"quiesce", "2026-12-11T10:00:00Z", nil},
		{"resume", "", nil},
		{"resume", "bk_1", []string{"docs"}},
		{"quiesce", strings.Repeat("a", 128), nil},
	}
	for _, c := range ok {
		if err := modules.ValidateQuiesce(c.action, c.backup, c.mods); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []struct {
		action, backup string
		mods           []string
		field          string
	}{
		{"pause", "bk1", nil, "action"},
		{"", "bk1", nil, "action"},
		{"quiesce", "", nil, "backup"},
		{"quiesce", "bk 1", nil, "backup"},
		{"quiesce", "bk/1", nil, "backup"},
		{"quiesce", strings.Repeat("a", 129), nil, "backup"},
		{"resume", "bk?1", nil, "backup"},
		{"quiesce", "bk1", []string{"Docs"}, "modules[0]"},
		{"quiesce", "bk1", []string{"docs", "../x"}, "modules[1]"},
	}
	for _, c := range bad {
		var api *domain.APIError
		if err := modules.ValidateQuiesce(c.action, c.backup, c.mods); !errors.As(err, &api) || api.Field != c.field {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// A module that answers with a redirect has failed; the signed call goes nowhere
// else.
func TestQuiesceFollowsNoRedirect(t *testing.T) {
	elsewhere := &quiesceModule{t: t, secret: "secret-x"}
	other := quiesceServer(t, elsewhere)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/quiesce", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	followed := false
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { followed = true; return nil }}
	got := modules.SendQuiesce(context.Background(), c, time.Now, modules.QuiesceActionQuiesce, "bk1",
		[]modules.QuiesceTarget{{Module: "docs", URL: redirect.URL + "/quiesce", Secret: "secret-x"}})
	if len(got) != 1 || got[0].State != modules.QuiesceFailed || !strings.Contains(got[0].Error, "307") {
		t.Fatalf("results: %+v", got)
	}
	if elsewhere.calls.Load() != 0 || followed {
		t.Fatal("the call followed the redirect")
	}
}

// The core reads the module's answer, not only its status: a quiesce answered
// not quiet failed, a resume answered still quiet failed unless the module names
// another backup (which quieted it and resumes it), and an answer that isn't the
// contract's JSON failed. An empty 2xx answer is done.
func TestQuiesceReadsTheModulesAnswer(t *testing.T) {
	for _, c := range []struct {
		name, action, answer, state, err string
	}{
		{"quiet", modules.QuiesceActionQuiesce, `{"quiet":true,"backup":"bk1"}`, modules.QuiesceQuiet, ""},
		{"quiet for stale hold", modules.QuiesceActionQuiesce, `{"quiet":true,"backup":"bk2"}`, modules.QuiesceFailed, "a different backup holds"},
		{"empty", modules.QuiesceActionQuiesce, ``, modules.QuiesceQuiet, ""},
		{"no quiet field", modules.QuiesceActionQuiesce, `{}`, modules.QuiesceFailed, "boolean quiet field"},
		{"null quiet", modules.QuiesceActionQuiesce, `{"quiet":null}`, modules.QuiesceFailed, "boolean quiet field"},
		{"null answer", modules.QuiesceActionQuiesce, `null`, modules.QuiesceFailed, "boolean quiet field"},
		{"whitespace answer", modules.QuiesceActionQuiesce, " ", modules.QuiesceFailed, "isn't the JSON"},
		{"resume no quiet field", modules.QuiesceActionResume, `{}`, modules.QuiesceFailed, "boolean quiet field"},
		{"not quiet", modules.QuiesceActionQuiesce, `{"quiet":false}`, modules.QuiesceFailed, "isn't holding its writes"},
		{"not json", modules.QuiesceActionQuiesce, `ok`, modules.QuiesceFailed, "isn't the JSON"},
		{"resumed", modules.QuiesceActionResume, `{"quiet":false}`, modules.QuiesceResumed, ""},
		{"still quiet", modules.QuiesceActionResume, `{"quiet":true,"backup":"bk1"}`, modules.QuiesceFailed, "still holds its writes"},
		{"quiet for another backup", modules.QuiesceActionResume, `{"quiet":true,"backup":"bk2"}`, modules.QuiesceSkipped, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &quiesceModule{t: t, secret: "secret-a", answer: c.answer}
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				m.ServeHTTP(response, r)
				return response.Result(), nil
			})}
			got := modules.SendQuiesce(context.Background(), client, time.Now, c.action, "bk1",
				[]modules.QuiesceTarget{{Module: "docs", URL: "http://module.invalid/quiesce", Secret: m.secret}})
			if len(got) != 1 || got[0].State != c.state || !strings.Contains(got[0].Error, c.err) || (c.err == "" && got[0].Error != "") {
				t.Fatalf("results: %+v", got)
			}
		})
	}
}
