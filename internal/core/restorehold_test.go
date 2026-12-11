package core

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// An update's new core asks the supervisor by its container name, stays held while
// the answer is hold, and starts its background workers only once released.
func TestUpdateCandidateAsksByNameAndWaits(t *testing.T) {
	var hold atomic.Bool
	hold.Store(true)
	var asked atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer supervisor-secret" || r.URL.Path != "/v1/restores/hold" {
			http.NotFound(w, r)
			return
		}
		asked.Store(r.URL.Query().Get("candidate"))
		writeJSON(w, http.StatusOK, map[string]bool{"hold": hold.Load()})
	}))
	defer srv.Close()
	h := newRestoreHold(&backups{url: srv.URL, secret: "supervisor-secret", client: srv.Client()}, "togavsu-core-abc")
	var opened atomic.Bool
	h.watch(time.Millisecond, func() { opened.Store(true) })
	defer h.close()
	if got, _ := asked.Load().(string); got != "togavsu-core-abc" {
		t.Fatalf("asked with candidate %q", got)
	}
	time.Sleep(20 * time.Millisecond)
	if opened.Load() || !h.held.Load() {
		t.Fatal("the new core opened while the supervisor held it")
	}
	hold.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for !opened.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !opened.Load() || h.held.Load() {
		t.Fatal("the new core stayed held after the supervisor released it")
	}
}

// Module traffic through the egress proxy is refused while the core is held,
// since a denied request is written to the audit log.
func TestHeldCoreRefusesModuleEgress(t *testing.T) {
	h := &restoreHold{}
	h.held.Store(true)
	a := &App{hold: h}
	reached := false
	proxy := a.HoldEgress(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, httptest.NewRequest(http.MethodConnect, "http://api.example.com:443", nil))
	if w.Code != http.StatusServiceUnavailable || reached {
		t.Fatalf("held core passed module egress: %d", w.Code)
	}
	h.held.Store(false)
	proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodConnect, "http://api.example.com:443", nil))
	if !reached {
		t.Fatal("an open core refused module egress")
	}
}

// A request that reaches a held update candidate asks the supervisor at once, so
// the first requests Caddy sends after the switch are served instead of waiting
// for the next poll. The workers start once, and a held answer still refuses.
func TestHeldCandidateAsksAgainForARequest(t *testing.T) {
	var hold atomic.Bool
	hold.Store(true)
	var asks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		writeJSON(w, http.StatusOK, map[string]bool{"hold": hold.Load()})
	}))
	defer srv.Close()
	h := newRestoreHold(&backups{url: srv.URL, secret: "supervisor-secret", client: srv.Client()}, "togavsu-core-abc")
	var opens atomic.Int32
	h.watch(time.Hour, func() { opens.Add(1) })
	defer h.close()
	a := &App{hold: h}
	served := 0
	gate := a.holdGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	w := httptest.NewRecorder()
	gate.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/matters", nil))
	if w.Code != http.StatusServiceUnavailable || served != 0 || asks.Load() != 2 {
		t.Fatalf("held candidate answered %d, served %d, asks %d", w.Code, served, asks.Load())
	}
	hold.Store(false)
	time.Sleep(250 * time.Millisecond)
	w = httptest.NewRecorder()
	gate.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/matters", nil))
	gate.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/matters", nil))
	if served != 2 || opens.Load() != 1 || h.held.Load() {
		t.Fatalf("released candidate served %d, opened %d times, held %v", served, opens.Load(), h.held.Load())
	}
}
