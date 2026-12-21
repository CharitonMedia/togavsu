package core

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func pasuTestTrust(servers ...*httptest.Server) func(*Config) {
	return func(c *Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		for _, server := range servers {
			c.PasuTLSRoots.AddCert(server.Certificate())
		}
	}
}

func TestPGPasuNamedConnections(t *testing.T) {
	var checks atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	f := newFin(t, pasuTestTrust(server))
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
	create := f.admin.do("PUT", path, req, "Idempotency-Key", "synthetic-registry-write")
	if create.code != http.StatusOK {
		t.Fatalf("expected accepted registry write: %v", create.json)
	}
	replayed := f.admin.do("PUT", path, req, "Idempotency-Key", "synthetic-registry-write")
	if replayed.code != http.StatusOK || replayed.json["revision"] != float64(2) {
		t.Fatal("same keyed write did not replay")
	}
	req["revision"] = 3
	if changed := f.admin.do("PUT", path, req, "Idempotency-Key", "synthetic-registry-write"); changed.code != http.StatusConflict ||
		changed.json["code"] != domain.CodeIdempotencyConflict {
		t.Fatal("changed keyed write did not conflict")
	}
	req["revision"] = 2
	var requestHash, idemResponse string
	if err := f.app.Pool.QueryRow("SELECT request_hash,response FROM core_idempotency WHERE operation='putPasuAiConnections'").Scan(&requestHash, &idemResponse); err != nil ||
		strings.Contains(requestHash, "synthetic-key-one") || strings.TrimSpace(idemResponse) != "2" {
		t.Fatal("idempotency did not retain only the opaque registry revision")
	}
	for _, body := range []string{create.body, f.admin.must(http.StatusOK, "GET", path, nil).body,
		f.admin.must(http.StatusOK, "GET", "/api/v1/settings", nil).body} {
		if strings.Contains(body, "synthetic-key-one") || strings.Contains(body, "credential_ref") {
			t.Fatal("an admin response exposed a secret or storage ref")
		}
	}
	adminTool := mcpCall(f.admin, "getPasuAiRegistry", map[string]any{})
	if failed, out := mcpResult(t, adminTool); failed || out["revision"] != float64(2) ||
		strings.Contains(adminTool.body, "synthetic-key-one") || strings.Contains(adminTool.body, "credential_ref") {
		t.Fatal("Admin MCP read did not match the secret-free REST response.")
	}
	staffTool := mcpCall(f.staff, "getPasuAiRegistry", map[string]any{})
	if staffTool.json["error"] == nil {
		if failed, _ := mcpResult(t, staffTool); !failed {
			t.Fatal("Non-admin MCP read was not denied.")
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
	oldMax := f.app.Pool.Stats().MaxOpenConnections
	f.app.Pool.SetMaxOpenConns(1)
	defer f.app.Pool.SetMaxOpenConns(oldMax)
	checkBody := map[string]any{"connection_id": c.ID, "revision": 1}
	before := f.admin.do("POST", path+"/check", checkBody, "Idempotency-Key", "synthetic-catalog-check")
	repeated := f.admin.do("POST", path+"/check", checkBody, "Idempotency-Key", "synthetic-catalog-check")
	if before.code != http.StatusOK || repeated.code != http.StatusOK || repeated.json["ok"] != true {
		t.Fatal("keyed check did not succeed and replay")
	}
	if checks.Load() != 1 || before.json["ok"] != true || !strings.Contains(before.body, "fixture-model") {
		t.Fatalf("discovery failed: %v", before.json)
	}
	var observed int
	if err := f.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity='setting' AND entity_id=$1 AND new_value::jsonb->>'models'='1'`,
		"pasu.private.inference.catalog."+c.ID).Scan(&observed); err != nil || observed != 1 {
		t.Fatalf("expected one sanitized catalog audit entry for original check and replay: %d, %v", observed, err)
	}
	checked := inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: "fixture-model", Operation: inference.Chat}
	if got := f.app.pasuModelCatalog.Availability(checked); got != inference.ModelAvailable {
		t.Fatalf("server did not retain the recognized model: %s", got)
	}
	checked.Model = "not-in-fixture-catalog"
	if got := f.app.pasuModelCatalog.Availability(checked); got != inference.ModelUnavailable {
		t.Fatalf("confirmed catalog did not mark a missing model: %s", got)
	}
	// A newly opened store has no process-local catalog state.
	reopened, err := f.app.inferenceStore()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.CatalogAvailability(t.Context(), checked); err != nil || got != inference.ModelUnavailable {
		t.Fatalf("reopened core store lost confirmed unavailability: %s, %v", got, err)
	}
	checked.ConnectionRevision++
	if got, err := reopened.CatalogAvailability(t.Context(), checked); err != nil || got != inference.ModelUnknown {
		t.Fatalf("reopened core store reused an old catalog: %s, %v", got, err)
	}
	if got := f.app.pasuModelCatalog.Availability(checked); got != inference.ModelUnknown {
		t.Fatalf("a new revision inherited an old catalog: %s", got)
	}
	f.admin.must(http.StatusConflict, "PUT", path, req)
	c.Enabled = false
	c.Revision++
	c.HasCredential = false
	f.admin.must(http.StatusOK, "PUT", path, map[string]any{"expected_revision": 2, "revision": 3, "connections": []pasuConnectionView{c},
		"approvals": []inference.Approval{}})
	if replay := f.admin.do("PUT", path, req, "Idempotency-Key", "synthetic-registry-write"); replay.code != http.StatusConflict {
		t.Fatal("superseded PUT replay disclosed a stale registry")
	}
	if repeated := f.admin.do("POST", path+"/check", checkBody, "Idempotency-Key", "synthetic-catalog-check"); repeated.code != http.StatusForbidden {
		t.Fatal("revoked connection replayed catalog status")
	}
	if checks.Load() != 1 {
		t.Fatalf("stale/revoked check reached provider: %d", checks.Load())
	}
	var remain int
	if err := f.app.Pool.QueryRow("SELECT count(*) FROM settings WHERE key LIKE 'pasu.private.inference.credential.%'").Scan(&remain); err != nil || remain != 0 {
		t.Fatalf("disconnect left sealed key row: %d %v", remain, err)
	}
}

func TestPGPasuDiscoveryRechecksCapturedRevokedAdminToken(t *testing.T) {
	var wire atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		wire.Add(1)
		_, _ = io.WriteString(w, "{\"data\":[{\"id\":\"synthetic-model\"}]}")
	}))
	defer provider.Close()
	f := newFin(t, pasuTestTrust(provider))
	const base = "/api/v1/ai/connections"
	connection := pasuConnectionView{ID: "queued", Revision: 1, Provider: inference.Local, EndpointID: "fixture",
		BaseURL: provider.URL + "/v1", AccountID: "synthetic", Mode: "local", Enabled: true, HasCredential: true}
	f.admin.must(http.StatusOK, "PUT", base, map[string]any{
		"expected_revision": 1, "revision": 2, "connections": []pasuConnectionView{connection},
		"approvals": []inference.Approval{}, "credentials": map[string]string{"queued": "synthetic-bearer"},
	})
	token := f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "synthetic discovery admin", "scopes": []string{"ai:admin"},
	})
	r := httptest.NewRequest(http.MethodPost, base+"/check", strings.NewReader("{\"connection_id\":\"queued\",\"revision\":1}"))
	r.Header.Set("Authorization", "Bearer "+str(t, token.json, "secret"))
	r = memoCaller(r)
	actor, err := f.app.admin(r)
	if err != nil || actor.TokenID.IsZero() {
		t.Fatalf("fixture did not capture an authenticated admin: %v", err)
	}
	f.admin.must(http.StatusNoContent, "DELETE", "/api/v1/api-tokens/"+string(actor.TokenID), nil)
	rec := httptest.NewRecorder()
	f.app.checkPasuConnection(rec, r)
	if rec.Code != http.StatusForbidden || wire.Load() != 0 {
		t.Fatalf("authorization captured earlier outlived token revocation: status %d, provider requests %d", rec.Code, wire.Load())
	}
}

func TestPasuAttestationAttributesCurrentAdmin(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	a := domain.Principal{UserID: domain.ID("synthetic-admin"), Roles: []domain.Role{domain.RoleAdmin}}
	c := pasuConnectionView{ID: "fixture", Revision: 1, Provider: inference.Local, EndpointID: "fixture-endpoint", BaseURL: "https://127.0.0.1:19091/v1", AccountID: "fixture-account", Mode: "local", Enabled: true}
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
	for _, malformed := range []func(*inference.Evidence){
		func(v *inference.Evidence) { v.Revision = 0 },
		func(v *inference.Evidence) { v.EndpointID = "" },
		func(v *inference.Evidence) { v.AccountID = "wrong-account" },
		func(v *inference.Evidence) { v.ReferenceID = "" },
		func(v *inference.Evidence) { v.Conditions.Training = "not-a-policy" },
		func(v *inference.Evidence) { v.Conditions.Retention = "limited" },
		func(v *inference.Evidence) { v.Conditions.RetentionDays = 7 },
		func(v *inference.Evidence) { v.Conditions.Retention = "not-a-policy" },
	} {
		bad := *e
		malformed(&bad)
		approval := a1
		approval.Evidence = &bad
		if _, _, err := preparePasuRegistry(inference.Registry{Revision: 1}, pasuRegistryView{Revision: 2, Connections: []pasuConnectionView{c}, Approvals: []inference.Approval{approval}}, nil, a, now); !errors.Is(err, inference.ErrConfig) {
			t.Fatalf("malformed evidence was admitted: %#v", bad)
		}
	}
}

func TestPGPasuRegistryDoesNotChangeLegacyRouting(t *testing.T) {
	var namedCalls atomic.Int32
	named := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		namedCalls.Add(1)
		http.Error(w, "legacy requests must not use the Pasu route", http.StatusServiceUnavailable)
	}))
	defer named.Close()
	legacy := NewProvider()
	defer legacy.Close()
	d := newDocs(t, func(c *Config) {
		pasuTestTrust(named)(c)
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

func TestPGPasuGatewayConsumesActualPolicyAndReceipt(t *testing.T) {
	var primaryCalls, secondaryCalls, catalogCalls atomic.Int32
	var secondModelMissing atomic.Bool
	var revokeWhilePrimary, omitUsage, pricedPrimary, stallPrimary atomic.Bool
	var revoked atomic.Bool
	stalled := make(chan struct{})
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, incoming *http.Request) {
		primaryCalls.Add(1)
		if stallPrimary.Load() {
			_, _ = io.Copy(io.Discard, incoming.Body)
			<-stalled
			return
		}
		if pricedPrimary.Load() {
			_, _ = w.Write([]byte("{\"choices\":[{\"message\":{\"content\":\"\"}}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}"))
			return
		}
		if revokeWhilePrimary.Load() {
			revoked.Store(true)
		}
		http.Error(w, "synthetic provider-only diagnostic", http.StatusTooManyRequests)
	}))
	defer first.Close()
	defer close(stalled)
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			catalogCalls.Add(1)
			if secondModelMissing.Load() {
				_, _ = io.WriteString(w, `{"data":[]}`)
			} else {
				_, _ = io.WriteString(w, `{"data":[{"id":"synthetic-model-b"},{"id":"not-approved"}]}`)
			}
			return
		}
		secondaryCalls.Add(1)
		if omitUsage.Load() {
			_, _ = w.Write([]byte("{\"choices\":[{\"message\":{\"content\":\"synthetic unmetered response\"}}]}"))
			return
		}
		_, _ = w.Write([]byte("{\"choices\":[{\"message\":{\"content\":\"synthetic second response\"}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4}}"))
	}))
	defer second.Close()
	f := newFin(t, pasuTestTrust(first, second))
	actor := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	var connections []pasuConnectionView
	var approvals []inference.Approval
	now := f.app.now().UTC()
	for i, item := range []struct{ id, endpoint string }{{"route-first", first.URL}, {"route-second", second.URL}} {
		c := pasuConnectionView{ID: item.id, Revision: 1, Provider: inference.Local, EndpointID: item.id + "-endpoint",
			BaseURL: item.endpoint + "/v1", AccountID: item.id + "-account", Mode: "local", Enabled: true}
		k := inference.Key{ConnectionID: c.ID, ConnectionRevision: 1, Model: "synthetic-model-" + string(rune('a'+i)), Operation: inference.BotStage}
		conditions := inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}
		e := &inference.Evidence{Route: k, EndpointID: c.EndpointID, AccountID: c.AccountID, Revision: 1, ReferenceID: "audit-reference",
			EffectiveAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), Conditions: conditions}
		connections = append(connections, c)
		approvals = append(approvals, inference.Approval{Route: k, Revision: 1, Approved: true, AllowProtected: true, Evidence: e})
	}
	f.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": connections, "approvals": approvals})
	a, b := approvals[0].Route, approvals[1].Route
	req := inference.Request{Primary: a, Fallback: &b, Class: inference.Protected}
	prompt := doctender.Request{Parts: []doctender.Part{{Text: "synthetic stage packet"}}}
	grant := func(_ context.Context, k inference.Key, class inference.DataClass) error {
		if class != inference.Protected || k == b && revoked.Load() {
			return inference.ErrDenied
		}
		return nil
	}
	answer, attempts, err := f.app.callPasuInference(context.Background(), actor, req, prompt, grant)
	if err != nil || answer.Text != "synthetic second response" || answer.PromptTokens != 3 || answer.CompletionTokens != 4 ||
		primaryCalls.Load() != 1 || secondaryCalls.Load() != 1 || len(attempts) != 2 {
		t.Fatalf("approved fallback: primary %d secondary %d attempts %d, %v", primaryCalls.Load(), secondaryCalls.Load(), len(attempts), err)
	}
	if !answer.FellBack {
		t.Fatal("response did not mark fallback")
	}
	var tokens int
	var logUser string
	if err := f.app.Pool.QueryRow("SELECT prompt_tokens,user_id FROM ai_call_log WHERE task='pasu.bot_stage'").Scan(&tokens, &logUser); err != nil || tokens != 3 || logUser != f.adminID {
		t.Fatalf("native usage log lost token count or attribution: %d %q %v", tokens, logUser, err)
	}
	if !attempts[1].Receipt.FellBack || attempts[1].Receipt.ConnectionID != b.ConnectionID ||
		attempts[1].Receipt.AccountID != connections[1].AccountID ||
		attempts[1].Receipt.Marker != inference.Private {
		t.Fatalf("receipt did not identify actual allowed fallback: %#v", attempts[1].Receipt)
	}
	checkpoint := inference.Checkpoint{RunID: "synthetic-run", StageID: "draft", ScopeID: "synthetic-matter", ContractRevision: "contract-v2",
		Previous: a, Inputs: []inference.PinnedInput{{RecordID: "synthetic-record", VersionID: "record-v3"}}}
	storedVersion := "record-v3"
	verify := func(_ context.Context, cp inference.Checkpoint, k inference.Key, class inference.DataClass) error {
		if cp.RunID != checkpoint.RunID || cp.ContractRevision != checkpoint.ContractRevision || cp.ScopeID != checkpoint.ScopeID ||
			len(cp.Inputs) != 1 || cp.Inputs[0].RecordID != "synthetic-record" || cp.Inputs[0].VersionID != storedVersion || k != b || class != inference.Protected {
			return inference.ErrDenied
		}
		return nil
	}
	resumed, resumeEvidence, err := f.app.resumePasuInference(context.Background(), actor, checkpoint, b, inference.Protected, prompt, verify)
	if err != nil || resumed.Model != b.Model || len(resumeEvidence) != 1 || resumeEvidence[0].Receipt.FellBack || secondaryCalls.Load() != 2 {
		t.Fatalf("authorized alternate checkpoint resume did not land on the pinned route: %v", err)
	}
	storedVersion = "record-v4"
	if _, _, err := f.app.resumePasuInference(context.Background(), actor, checkpoint, b, inference.Protected, prompt, verify); !errors.Is(err, inference.ErrDenied) || secondaryCalls.Load() != 2 {
		t.Fatalf("changed pinned source resumed: %v", err)
	}
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": false})
	if _, attempts, err := f.app.callPasuInference(context.Background(), actor, req, prompt, grant); !errors.Is(err, inference.ErrDenied) ||
		len(attempts) != 0 || primaryCalls.Load() != 1 || secondaryCalls.Load() != 2 {
		t.Fatalf("disabled bot inference reached transport or produced an attempt: %d/%d, %d, %v", primaryCalls.Load(), secondaryCalls.Load(), len(attempts), err)
	}
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.chat_enabled", map[string]any{"value": false})
	revokeWhilePrimary.Store(true)
	_, attempts, err = f.app.callPasuInference(context.Background(), actor, req, prompt, grant)
	if !errors.Is(err, inference.ErrDenied) || primaryCalls.Load() != 2 || secondaryCalls.Load() != 2 || len(attempts) != 1 {
		t.Fatalf("fallback after scope revoked: primary %d secondary %d attempts %d, %v", primaryCalls.Load(), secondaryCalls.Load(), len(attempts), err)
	}
	_, attempts, err = f.app.callPasuInference(context.Background(), actor, inference.Request{Primary: b, Class: inference.Protected}, prompt, grant)
	if !errors.Is(err, inference.ErrDenied) || secondaryCalls.Load() != 2 || len(attempts) != 0 {
		t.Fatalf("resuming revoked alternative reached transport: secondary %d attempts %d, %v", secondaryCalls.Load(), len(attempts), err)
	}
	// Owning data must commit before dispatch. An open caller transaction
	// must not hold the only pool connection while the provider check starts.
	revoked.Store(false)
	var before, after int
	const observed = `SELECT count(*) FROM audit_log WHERE entity = 'pasu_ai_attempt' AND field IN ('intent','outcome')`
	if err := f.app.Pool.QueryRow(observed).Scan(&before); err != nil {
		t.Fatal(err)
	}
	nestedCalls := secondaryCalls.Load()
	err = audit.WithTx(context.Background(), f.app.Pool, func(ctx context.Context) error {
		_, _, err := f.app.callPasuInference(ctx, actor, inference.Request{Primary: b, Class: inference.Protected}, prompt, grant)
		return err
	})
	if !errors.Is(err, inference.ErrConfig) || secondaryCalls.Load() != nestedCalls {
		t.Fatalf("open caller transaction reached the provider: %v", err)
	}
	if err := f.app.Pool.QueryRow(observed).Scan(&after); err != nil || after != before {
		t.Fatalf("unsent turn logged an attempt: %d to %d, %v", before, after, err)
	}
	if _, _, err := f.app.callPasuInference(context.Background(), actor, inference.Request{Primary: b, Class: inference.Protected}, prompt, grant); err != nil {
		t.Fatalf("could not dispatch after caller transaction closed: %v", err)
	}
	if err := f.app.Pool.QueryRow(observed).Scan(&after); err != nil || after != before+2 {
		t.Fatalf("completed attempt was not recorded: %d to %d, %v", before, after, err)
	}
	omitUsage.Store(true)
	if _, _, err := f.app.callPasuInference(context.Background(), actor, inference.Request{Primary: b, Class: inference.Protected}, prompt, grant); err != nil {
		t.Fatalf("a response with unreported usage should still succeed: %v", err)
	}
	omitUsage.Store(false)
	pricedPrimary.Store(true)
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{"value": map[string]any{
		a.Model: map[string]any{"input": 1e6, "output": 1e6}, b.Model: map[string]any{"input": 1e6, "output": 1e6},
	}})
	secondaryBeforeRefusal := secondaryCalls.Load()
	_, refusedAttempts, err := f.app.callPasuInference(context.Background(), actor, req, prompt, grant)
	if !errors.Is(err, inference.ErrProvider) || len(refusedAttempts) != 1 || secondaryCalls.Load() != secondaryBeforeRefusal {
		t.Fatalf("metered empty answer should be terminal: %v, attempts %d", err, len(refusedAttempts))
	}
	all := items(t, f.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=pasu.bot_stage", nil))
	var known, unknown bool
	var meteredFailure int
	for _, row := range all {
		switch row["usage_reported"] {
		case true:
			known = known || row["tokens_in"] == float64(3)
			if row["model"] != a.Model || row["fell_back"] != false || row["tokens_in"] != float64(2) ||
				row["tokens_out"] != float64(1) || row["cost_micro_usd"] != float64(30000) {
				continue
			}
			meteredFailure++
			logged, ok := row["attempts"].([]any)
			if !ok || len(logged) != 1 {
				t.Fatal("metered refusal should have exactly one attempt")
			}
			one, ok := logged[0].(map[string]any)
			if !ok || one["status"] != "failed" || one["tokens_in"] != float64(2) || one["tokens_out"] != float64(1) {
				t.Fatal("history did not preserve the terminal metered failure")
			}
		case false:
			for _, field := range []string{"tokens_in", "tokens_out", "cost_micro_usd"} {
				if value, present := row[field]; !present || value != nil {
					t.Fatalf("unknown usage exposed misleading %s: %v (%v)", field, value, present)
				}
			}
			unknown = true
		}
	}
	if !known || !unknown || meteredFailure != 1 {
		t.Fatal("mounted AI history lost measured failure or unknown usage")
	}

	assertPicker := func(expect inference.ModelAvailability) {
		t.Helper()
		options, err := f.app.pasuApprovedModels(t.Context(), actor, inference.BotStage, inference.Protected, grant)
		if err != nil || len(options) != len(approvals) {
			t.Fatalf("unexpected approved picker projection: %+v, %v", options, err)
		}
		if options[1].Key != b || options[1].Availability != expect {
			t.Fatalf("picker failed to preserve exact route and availability: %+v", options)
		}
	}
	assertPicker(inference.ModelUnknown)
	if err := f.app.refreshPasuApprovedModelsForRoute(t.Context(), actor, b, inference.Protected, grant); err != nil {
		t.Fatalf("approved metadata refresh: %v", err)
	}
	assertPicker(inference.ModelAvailable)
	secondModelMissing.Store(true)
	if err := f.app.refreshPasuApprovedModelsForRoute(t.Context(), actor, b, inference.Protected, grant); err != nil {
		t.Fatalf("catalog could not load the provider's confirmed empty list: %v", err)
	}
	assertPicker(inference.ModelUnavailable)
	beforeBlocked := secondaryCalls.Load()
	if _, attempts, err := f.app.callPasuInference(t.Context(), actor, inference.Request{Primary: b, Class: inference.Protected}, prompt, grant); !errors.Is(err, inference.ErrDenied) ||
		len(attempts) != 0 || secondaryCalls.Load() != beforeBlocked || catalogCalls.Load() != 2 {
		t.Fatalf("known missing model reached transport or triggered Send-time discovery: %v, %d attempts", err, len(attempts))
	}

	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.timeout", map[string]any{"value": "1s"})
	priorCalls, laterCalls := primaryCalls.Load(), secondaryCalls.Load()
	stallPrimary.Store(true)
	_, attempts, err = f.app.callPasuInference(context.Background(), actor, req, prompt, grant)
	if !errors.Is(err, inference.ErrProvider) || len(attempts) != 1 || primaryCalls.Load() != priorCalls+1 || secondaryCalls.Load() != laterCalls {
		t.Fatalf("written request with no response silently fell back: %v (%d/%d calls)", err, primaryCalls.Load(), secondaryCalls.Load())
	}
	var outcome string
	if err := f.app.Pool.QueryRow("SELECT new_value FROM audit_log WHERE entity='pasu_ai_attempt' AND field='outcome' ORDER BY created_at DESC LIMIT 1").Scan(&outcome); err != nil ||
		!strings.Contains(outcome, `"wire_state":"request_written"`) || strings.Contains(outcome, "synthetic stage packet") {
		t.Fatalf("missing or unsafe timeout receipt: %v", err)
	}
	var exposed int
	if err := f.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity='pasu_ai_attempt' AND field IN ('intent','outcome')
		AND (new_value LIKE '%audit-reference%' OR new_value LIKE '%route-first-endpoint%' OR new_value LIKE '%route-first-account%'
		OR new_value LIKE '%route-second-endpoint%' OR new_value LIKE '%route-second-account%')`).Scan(&exposed); err != nil || exposed != 0 {
		t.Fatalf("private connection metadata reached attempt history: %d, %v", exposed, err)
	}
}

func TestPGPasuModelRecordEditRetainsOldAndNewTerms(t *testing.T) {
	f := newFin(t)
	const path = "/api/v1/ai/connections"
	c := pasuConnectionView{ID: "history-fixture", Revision: 1, Provider: inference.Local, EndpointID: "unused-endpoint", BaseURL: "https://127.0.0.1:19091/v1",
		AccountID: "private-history-account", Mode: "local", Enabled: true, HasCredential: true}
	route := inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: "fixture-model", Operation: inference.Chat}
	now := f.app.now().UTC().Truncate(time.Second)
	e := &inference.Evidence{Route: route, EndpointID: c.EndpointID, AccountID: c.AccountID, Revision: 1,
		ReferenceID: "synthetic-private-reference", EffectiveAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		Conditions: inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"}}
	approval := inference.Approval{Route: route, Revision: 1, Approved: true, AllowGeneral: true, Evidence: e}
	body := func(revision int) map[string]any {
		return map[string]any{"expected_revision": revision - 1, "revision": revision, "connections": []pasuConnectionView{c},
			"approvals": []inference.Approval{approval}}
	}
	first := body(2)
	first["credentials"] = map[string]string{c.ID: "fixture-secret-history"}
	f.admin.must(http.StatusOK, "PUT", path, first)
	e.Revision++
	e.Conditions = inference.Conditions{Training: "not_allowed", Retention: "limited", RetentionDays: 7, Exclusion: true}
	approval.Revision++
	f.admin.must(http.StatusOK, "PUT", path, body(3))
	var before, after string
	err := f.app.Pool.QueryRow(`SELECT old_value,new_value FROM audit_log
		WHERE entity='setting' AND entity_id='pasu.private.inference.registry' AND new_value::jsonb->>'revision'='3'`).Scan(&before, &after)
	if err != nil {
		t.Fatal(err)
	}
	for field, values := range map[string][2]string{
		"training": {"unknown", "not_allowed"}, "retention": {"unknown", "limited"},
	} {
		if !strings.Contains(before, `"`+field+`":"`+values[0]+`"`) || !strings.Contains(after, `"`+field+`":"`+values[1]+`"`) {
			t.Fatalf("old and new %s not recorded", field)
		}
	}
	if !strings.Contains(before, `"exclusion":false`) || !strings.Contains(after, `"exclusion":true`) ||
		!strings.Contains(after, `"retention_days":7`) || !strings.Contains(before, e.EffectiveAt.Format(time.RFC3339)) ||
		!strings.Contains(after, e.EffectiveAt.Format(time.RFC3339)) {
		t.Fatal("audit omitted contract terms or changed effective date")
	}
	for _, private := range []string{c.AccountID, c.EndpointID, c.BaseURL, e.ReferenceID, "fixture-secret-history"} {
		if strings.Contains(before, private) || strings.Contains(after, private) {
			t.Fatal("private contract or connection details leaked into the audit")
		}
	}
	c.Revision++
	rotated := map[string]any{"expected_revision": 3, "revision": 4, "connections": []pasuConnectionView{c},
		"approvals": []inference.Approval{}, "credentials": map[string]string{c.ID: "fixture-rotated-key"}}
	view := f.admin.must(http.StatusOK, "PUT", path, rotated)
	var response pasuRegistryView
	if err := json.Unmarshal([]byte(view.body), &response); err != nil || len(response.Approvals) != 1 ||
		response.Approvals[0].Approved || response.Approvals[0].Evidence == nil ||
		response.Approvals[0].Evidence.ReferenceID != e.ReferenceID || len(response.Markers) != 0 {
		t.Fatal("rotation did not retain historical contract without dispatch authority")
	}
}
