package modulekit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

const quiesceSecret = "quiesce-secret"

// store stands in for a module's database schema (rows) and data folder (files).
type store struct {
	mu    sync.Mutex
	rows  map[string]bool
	files map[string]bool
}

func (s *store) snapshot() (rows, files map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, files = map[string]bool{}, map[string]bool{}
	for k := range s.rows {
		rows[k] = true
	}
	for k := range s.files {
		files[k] = true
	}
	return rows, files
}

// writeModule is a module whose POST /write commits a row, reports it on rowDone, then
// waits on release before it writes the matching file.
type writeModule struct {
	q       *modulekit.Quiescer
	st      *store
	rowDone chan string
	release chan struct{}
	handler http.Handler
}

func newWriteModule() *writeModule {
	m := &writeModule{
		q:       modulekit.NewQuiescer(quiesceSecret),
		st:      &store{rows: map[string]bool{}, files: map[string]bool{}},
		rowDone: make(chan string, 8),
		release: make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.Handle("POST /quiesce", m.q.Handler())
	mux.HandleFunc("POST /write", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		m.st.mu.Lock()
		m.st.rows[id] = true
		m.st.mu.Unlock()
		m.rowDone <- id
		<-m.release
		m.st.mu.Lock()
		m.st.files[id] = true
		m.st.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /read", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	m.handler = m.q.Hold(mux)
	return m
}

func quiesceRequest(t *testing.T, ctx context.Context, url, secret, action string, sign func(string, time.Time, []byte) http.Header) *http.Request {
	t.Helper()
	return quiesceRequestFor(t, ctx, url, secret, action, "bk-1", sign)
}

func quiesceRequestFor(t *testing.T, ctx context.Context, url, secret, action, backup string, sign func(string, time.Time, []byte) http.Header) *http.Request {
	t.Helper()
	body, err := json.Marshal(modulekit.QuiesceRequest{Action: action, Backup: backup})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if sign == nil {
		sign = modulekit.SignCoreWebhookHeaders
	}
	for k, v := range sign(secret, time.Now(), body) {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

type result struct {
	status int
	quiet  bool
	err    error
}

func send(c *http.Client, req *http.Request) result {
	resp, err := c.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer resp.Body.Close()
	var a modulekit.QuiesceAnswer
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &a)
	return result{status: resp.StatusCode, quiet: a.Quiet}
}

func goSend(c *http.Client, req *http.Request) chan result {
	ch := make(chan result, 1)
	go func() { ch <- send(c, req) }()
	return ch
}

// pending fails the test if ch delivers within a short look. It cannot prove a call
// never returns; it shows the call is still waiting when the test moves on.
func pending[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s returned early: %+v", what, v)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestQuiesceWaitsForFileAfterRow(t *testing.T) {
	m := newWriteModule()
	srv := httptest.NewServer(m.handler)
	defer srv.Close()
	c := srv.Client()
	ctx := context.Background()

	write1 := goSend(c, mustReq(t, http.MethodPost, srv.URL+"/write?id=a"))
	if id := <-m.rowDone; id != "a" {
		t.Fatalf("row %q", id)
	}
	quiesce := goSend(c, quiesceRequest(t, ctx, srv.URL+"/quiesce", quiesceSecret, modulekit.QuiesceAction, nil))
	pending(t, quiesce, "quiesce with a file write in flight")
	if !m.q.Quiet() {
		t.Fatal("quiesce did not stop new writes while waiting")
	}

	close(m.release)
	if r := <-write1; r.err != nil || r.status != http.StatusNoContent {
		t.Fatalf("write: %+v", r)
	}
	r := <-quiesce
	if r.err != nil || r.status != http.StatusOK || !r.quiet {
		t.Fatalf("quiesce: %+v", r)
	}
	rows, files := m.st.snapshot()
	if !rows["a"] || !files["a"] {
		t.Fatalf("snapshot after quiesce: rows %v files %v", rows, files)
	}

	// A write sent while quiet waits; reads pass.
	write2 := goSend(c, mustReq(t, http.MethodPost, srv.URL+"/write?id=b"))
	pending(t, m.rowDone, "write while quiet")
	if got := send(c, mustReq(t, http.MethodGet, srv.URL+"/read")); got.status != http.StatusOK {
		t.Fatalf("read while quiet: %+v", got)
	}
	rows, files = m.st.snapshot()
	if rows["b"] || files["b"] {
		t.Fatal("a held write reached the store while quiet")
	}
	// Quiesce while already quiet answers again.
	if again := send(c, quiesceRequest(t, ctx, srv.URL+"/quiesce", quiesceSecret, modulekit.QuiesceAction, nil)); again.status != http.StatusOK || !again.quiet {
		t.Fatalf("second quiesce: %+v", again)
	}

	if res := send(c, quiesceRequest(t, ctx, srv.URL+"/quiesce", quiesceSecret, modulekit.ResumeAction, nil)); res.status != http.StatusOK || res.quiet {
		t.Fatalf("resume: %+v", res)
	}
	if id := <-m.rowDone; id != "b" {
		t.Fatalf("row %q", id)
	}
	if r := <-write2; r.err != nil || r.status != http.StatusNoContent {
		t.Fatalf("held write: %+v", r)
	}
	if res := send(c, quiesceRequest(t, ctx, srv.URL+"/quiesce", quiesceSecret, modulekit.ResumeAction, nil)); res.status != http.StatusOK || res.quiet {
		t.Fatalf("resume when not quiet: %+v", res)
	}
}

func mustReq(t *testing.T, method, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestQuiesceCanceledReturnsToNormal(t *testing.T) {
	m := newWriteModule()
	done, err := m.q.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	req := quiesceRequest(t, ctx, "http://module/quiesce", quiesceSecret, modulekit.QuiesceAction, nil)
	finished := make(chan struct{})
	go func() {
		m.handler.ServeHTTP(rec, req)
		close(finished)
	}()
	pending(t, finished, "quiesce with work in flight")
	cancel()
	<-finished
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("canceled quiesce status %d", rec.Code)
	}
	if m.q.Quiet() {
		t.Fatal("canceled quiesce left the module quiet")
	}
	done()
	done() // a second call does nothing
	again, err := m.q.Begin(context.Background())
	if err != nil {
		t.Fatalf("write after canceled quiesce: %v", err)
	}
	again()
}

func TestQuiesceBeginCanceledWhileQuiet(t *testing.T) {
	q := modulekit.NewQuiescer(quiesceSecret)
	if err := q.Quiesce(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		done, err := q.Begin(ctx)
		done()
		errs <- err
	}()
	pending(t, errs, "Begin while quiet")
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin: %v", err)
	}
	// Quiesce with nothing in flight answers at once, and stays quiet.
	if err := q.Quiesce(context.Background()); err != nil || !q.Quiet() {
		t.Fatalf("quiesce: %v quiet %v", err, q.Quiet())
	}
	q.Resume()
	done, err := q.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done()
}

func TestQuiesceRejectsBadCalls(t *testing.T) {
	m := newWriteModule()
	ctx := context.Background()
	moduleSigned := func(secret string, at time.Time, body []byte) http.Header {
		return modulekit.SignWebhookSenderHeaders(secret, at, "other-module", body)
	}
	unsigned := func(string, time.Time, []byte) http.Header { return http.Header{} }
	cases := []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"wrong secret", quiesceRequest(t, ctx, "http://module/quiesce", "not-the-secret", modulekit.QuiesceAction, nil), http.StatusUnauthorized},
		{"unsigned", quiesceRequest(t, ctx, "http://module/quiesce", quiesceSecret, modulekit.QuiesceAction, unsigned), http.StatusUnauthorized},
		{"not from the core", quiesceRequest(t, ctx, "http://module/quiesce", quiesceSecret, modulekit.QuiesceAction, moduleSigned), http.StatusUnauthorized},
		{"unknown action", quiesceRequest(t, ctx, "http://module/quiesce", quiesceSecret, "pause", nil), http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		m.handler.ServeHTTP(rec, tc.req)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
		}
	}
	// A body that is not JSON, signed correctly.
	body := []byte("not json")
	req := httptest.NewRequest(http.MethodPost, "http://module/quiesce", bytes.NewReader(body))
	for k, v := range modulekit.SignCoreWebhookHeaders(quiesceSecret, time.Now(), body) {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad JSON: status %d", rec.Code)
	}
	if m.q.Quiet() {
		t.Fatal("a refused call made the module quiet")
	}
}

// A resume left over from an earlier backup must not let writes run while a later
// backup copies the files; a resume naming no backup always resumes.
func TestQuiesceIgnoresAResumeForAnotherBackup(t *testing.T) {
	m := newWriteModule()
	call := func(action, backup string) (int, bool) {
		rec := httptest.NewRecorder()
		m.handler.ServeHTTP(rec, quiesceRequestFor(t, context.Background(), "http://module/quiesce", quiesceSecret, action, backup, nil))
		var a modulekit.QuiesceAnswer
		_ = json.Unmarshal(rec.Body.Bytes(), &a)
		return rec.Code, a.Quiet
	}
	if code, quiet := call(modulekit.QuiesceAction, "bk-2"); code != http.StatusOK || !quiet {
		t.Fatalf("quiesce %d %v", code, quiet)
	}
	if code, quiet := call(modulekit.ResumeAction, "bk-1"); code != http.StatusOK || !quiet || !m.q.Quiet() {
		t.Fatalf("a stale resume let the module write: %d %v", code, quiet)
	}
	if code, quiet := call(modulekit.ResumeAction, "bk-2"); code != http.StatusOK || quiet || m.q.Quiet() {
		t.Fatalf("resume for its backup %d %v", code, quiet)
	}
	call(modulekit.QuiesceAction, "bk-3")
	if code, quiet := call(modulekit.ResumeAction, ""); code != http.StatusOK || quiet || m.q.Quiet() {
		t.Fatalf("resume naming no backup %d %v", code, quiet)
	}
}

// An already-canceled request to an idle module must never leave a write hold.
func TestQuiesceAlreadyCanceledWhileIdle(t *testing.T) {
	m := newWriteModule()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := quiesceRequest(t, ctx, "http://module/quiesce", quiesceSecret, modulekit.QuiesceAction, nil)
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || m.q.Quiet() {
		t.Fatalf("canceled idle quiesce: status=%d quiet=%v", rec.Code, m.q.Quiet())
	}
	done, err := m.q.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done()
}

// Resume may arrive before a delayed pause. Neither a named resume nor a
// recovery resume without a name may leave a later-delivered old hold behind.
func TestQuiesceFencesDelayedPause(t *testing.T) {
	for _, resume := range []string{"bk-1", ""} {
		t.Run("resume="+resume, func(t *testing.T) {
			m := newWriteModule()
			at := time.Now().Truncate(time.Second)
			sign := func(secret string, _ time.Time, body []byte) http.Header {
				return modulekit.SignCoreWebhookHeaders(secret, at, body)
			}
			call := func(action, backup string, signer func(string, time.Time, []byte) http.Header) int {
				rec := httptest.NewRecorder()
				m.handler.ServeHTTP(rec, quiesceRequestFor(t, context.Background(), "http://module/quiesce", quiesceSecret, action, backup, signer))
				return rec.Code
			}
			if code := call(modulekit.ResumeAction, resume, sign); code != http.StatusOK {
				t.Fatalf("resume status %d", code)
			}
			if code := call(modulekit.QuiesceAction, "bk-1", sign); code != http.StatusServiceUnavailable || m.q.Quiet() {
				t.Fatalf("late pause: status=%d quiet=%v", code, m.q.Quiet())
			}
			newSign := func(secret string, _ time.Time, body []byte) http.Header {
				return modulekit.SignCoreWebhookHeaders(secret, at.Add(time.Second), body)
			}
			if code := call(modulekit.QuiesceAction, "bk-2", newSign); code != http.StatusOK || !m.q.Quiet() {
				t.Fatalf("new backup: status=%d quiet=%v", code, m.q.Quiet())
			}
			if code := call(modulekit.QuiesceAction, "bk-1", sign); code != http.StatusServiceUnavailable || !m.q.Quiet() {
				t.Fatalf("late pause during next backup: status=%d quiet=%v", code, m.q.Quiet())
			}
			if code := call(modulekit.ResumeAction, "bk-2", newSign); code != http.StatusOK || m.q.Quiet() {
				t.Fatalf("new backup resume: status=%d quiet=%v", code, m.q.Quiet())
			}
		})
	}
}

func TestQuiesceCannotAcknowledgeAfterResumeWhileDraining(t *testing.T) {
	m := newWriteModule()
	done, err := m.q.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	pause := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		m.handler.ServeHTTP(pause, quiesceRequest(t, context.Background(), "http://module/quiesce", quiesceSecret, modulekit.QuiesceAction, nil))
		close(finished)
	}()
	pending(t, finished, "quiesce with work in flight")
	if !m.q.Quiet() {
		t.Fatal("pause did not acquire the hold")
	}
	resume := httptest.NewRecorder()
	m.handler.ServeHTTP(resume, quiesceRequest(t, context.Background(), "http://module/quiesce", quiesceSecret, modulekit.ResumeAction, nil))
	done()
	<-finished
	if resume.Code != http.StatusOK || pause.Code != http.StatusServiceUnavailable || m.q.Quiet() {
		t.Fatalf("resume=%d pause=%d quiet=%v", resume.Code, pause.Code, m.q.Quiet())
	}
}
