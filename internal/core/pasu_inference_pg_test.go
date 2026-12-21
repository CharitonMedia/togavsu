package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestPGPasuNamedConnections(t *testing.T) {
	var checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checks.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.ContentLength > 0 {
			t.Error("discovery unexpectedly sent payload or used wrong endpoint")
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-key-one" {
			t.Error("discovery did not select the bound key")
		}
		_, _ = w.Write([]byte("{\"data\":[{\"id\":\"fixture-model\"}]}"))
	}))
	defer server.Close()
	f := newFin(t)
	const path = "/api/v1/ai/connections"
	f.staff.must(http.StatusForbidden, "GET", path, nil)
	f.staff.must(http.StatusForbidden, "PUT", path, map[string]any{})
	f.staff.must(http.StatusForbidden, "POST", path+"/check", map[string]any{})
	initial := f.admin.must(http.StatusOK, "GET", path, nil)
	if initial.json["revision"] != float64(1) {
		t.Fatalf("unexpected initial registry revision: %v", initial.json["revision"])
	}
	c := pasuConnectionView{ID: "fixture-one", Revision: 1, Provider: inference.Local, EndpointID: "local-endpoint", BaseURL: server.URL + "/v1", AccountID: "local-account", Mode: "local", Enabled: true, HasCredential: true}
	req := map[string]any{"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{c},
		"approvals": []inference.Approval{}, "credentials": map[string]string{c.ID: "synthetic-key-one"}}
	create := f.admin.must(http.StatusOK, "PUT", path, req)
	for _, body := range []string{create.body, f.admin.must(http.StatusOK, "GET", path, nil).body,
		f.admin.must(http.StatusOK, "GET", "/api/v1/settings", nil).body} {
		if strings.Contains(body, "synthetic-key-one") || strings.Contains(body, "credential_ref") {
			t.Fatal("an admin response exposed a secret or storage ref")
		}
	}
	stored := []string{}
	rows, err := f.app.Pool.Query("SELECT value FROM settings WHERE key LIKE 'pasu.private.inference.%'")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(stored) != 2 {
		t.Fatalf("want sealed config and key rows; got %d", len(stored))
	}
	for _, row := range stored {
		if !strings.HasPrefix(row, "enc:v1:") || strings.Contains(row, "fixture-one") || strings.Contains(row, "synthetic-key-one") {
			t.Fatal("stored inference material was not sealed")
		}
	}
	before := f.admin.must(http.StatusOK, "POST", path+"/check", map[string]any{"connection_id": c.ID, "revision": 1})
	if checks.Load() != 1 || before.json["ok"] != true || !strings.Contains(before.body, "fixture-model") {
		t.Fatalf("discovery failed: %v", before.json)
	}
	f.admin.must(http.StatusConflict, "PUT", path, req)
	c.Enabled = false
	c.Revision++
	c.HasCredential = false
	f.admin.must(http.StatusOK, "PUT", path, map[string]any{"expected_revision": 2, "revision": 3, "connections": []pasuConnectionView{c},
		"approvals": []inference.Approval{}})
	f.admin.must(http.StatusForbidden, "POST", path+"/check", map[string]any{"connection_id": c.ID, "revision": 1})
	if checks.Load() != 1 {
		t.Fatalf("stale/revoked check reached provider: %d", checks.Load())
	}
	var remain int
	if err := f.app.Pool.QueryRow("SELECT count(*) FROM settings WHERE key LIKE 'pasu.private.inference.credential.%'").Scan(&remain); err != nil || remain != 0 {
		t.Fatalf("disconnect left sealed key row: %d %v", remain, err)
	}
}

func TestPasuAttestationAttributesCurrentAdmin(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	a := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}}
	c := pasuConnectionView{ID: "fixture", Revision: 1, Provider: inference.Local, EndpointID: "fixture-endpoint", BaseURL: "http://127.0.0.1:19091/v1", AccountID: "fixture-account", Mode: "local", Enabled: true}
	k := inference.Key{ConnectionID: c.ID, ConnectionRevision: 1, Model: "fixture-model", Operation: inference.Chat}
	e := &inference.Evidence{Route: k, EndpointID: c.EndpointID, AccountID: c.AccountID, Revision: 1, Source: "untrusted", Verifier: "untrusted",
		ReferenceID: "synthetic-reference", CheckedAt: now.Add(-time.Hour), EffectiveAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		Conditions: inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}}
	a1 := inference.Approval{Route: k, Revision: 1, Approved: true, AllowProtected: true, Evidence: e}
	desired, cred, err := preparePasuRegistry(inference.Registry{Revision: 1}, pasuRegistryView{Revision: 2, Connections: []pasuConnectionView{c}, Approvals: []inference.Approval{a1}}, nil, a, now)
	if err != nil || len(cred) != 0 {
		t.Fatalf("prepare registry: %v", err)
	}
	ui := viewPasuRegistry(desired, now)
	if len(ui.Markers) != 1 || ui.Markers[0].Marker != inference.Private || ui.Approvals[0].Evidence.Verifier != a.UserID || ui.Approvals[0].Evidence.Source != "admin" {
		t.Fatalf("attestation attribution was not monotonic and server-owned: %v", ui)
	}
	rendered, err := json.Marshal(ui)
	if err != nil || strings.Contains(string(rendered), "untrusted") {
		t.Fatal("unverified claimant retained in evidence")
	}
}

func TestPGPasuRegistryDoesNotChangeLegacyRouting(t *testing.T) {
	var namedCalls atomic.Int32
	named := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		namedCalls.Add(1)
		http.Error(w, "legacy requests must not use the Pasu route", http.StatusServiceUnavailable)
	}))
	defer named.Close()
	legacy := NewProvider()
	defer legacy.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": legacy.URL()}
		c.NoBackground = true
	})
	d.useProvider()
	const endpoint = "/api/v1/ai/connections"
	connection := pasuConnectionView{ID: "separate", Revision: 1, Provider: inference.Local,
		EndpointID: "separate-endpoint", BaseURL: named.URL + "/v1", AccountID: "separate-account",
		Mode: "local", Enabled: true}
	route := inference.Key{ConnectionID: connection.ID, ConnectionRevision: 1, Model: "different-model", Operation: inference.Chat}
	d.admin.must(http.StatusOK, "PUT", endpoint, map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []pasuConnectionView{connection},
		"approvals":   []inference.Approval{{Route: route, Revision: 1, Approved: true, AllowGeneral: true}},
	})
	matter, _ := d.matter("Synthetic legacy routing isolation", "", nil)
	file := str(t, d.upload(d.staff, matter, "legacy-motion.txt", "text/plain", []byte(motionText), nil), "id")
	d.drain()
	if status := d.dtStatus(d.atty, file); status["status"] != "published" || namedCalls.Load() != 0 {
		t.Fatalf("legacy Doc Tender changed: status %v, requests to unrelated named connection %d", status, namedCalls.Load())
	}
}
