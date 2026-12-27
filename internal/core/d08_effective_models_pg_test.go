package core

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// D08: the AI tab shows the effective Doc Tender models, and the call log distinguishes
// unpriced work from a priced or free call. Local provider doubles only.
func TestD08AITabShowsEffectiveModelsAndSpend(t *testing.T) {
	prov := NewProvider()
	defer prov.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": prov.URL()}
		c.NoBackground = true
	})
	d.useProvider()
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.primary_fast_model", map[string]any{"value": "fix-fast"})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.primary_strong_model", map[string]any{"value": "fix-strong"})

	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	if !strings.Contains(tab, `id="effective-models"`) || !strings.Contains(tab, "fix-strong") || !strings.Contains(tab, "gpt-6.1-sol") {
		t.Fatalf("AI tab missing effective models:\n%s", tab)
	}
	if !strings.Contains(tab, "inherited") {
		t.Fatalf("AI tab does not mark inherited choices:\n%s", tab)
	}

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.primary_strong_model", map[string]any{"value": "fix-strong-2"})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.labeling_model", map[string]any{"value": "fix-label"})
	tab = d.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	if !strings.Contains(tab, "fix-strong-2") || !strings.Contains(tab, "fix-label") || !strings.Contains(tab, "override") {
		t.Fatalf("AI tab after override:\n%s", tab)
	}

	d.admin.must(http.StatusOK, "POST", "/api/v1/settings/ai.labeling_model/reset", nil)
	tab = d.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	if !strings.Contains(tab, "gpt-6.1-sol") {
		t.Fatalf("AI tab after labeling reset:\n%s", tab)
	}

	matter, _ := d.matter("D08 Matter", "", nil)
	file := str(t, d.upload(d.staff, matter, "d08.txt", "text/plain", []byte(motionText), nil), "id")
	d.drain()
	if st := d.dtStatus(d.atty, file); st["status"] != "published" {
		t.Fatalf("file status %v", st)
	}
	logged := d.admin.must(http.StatusOK, "GET", "/api/v1/ai/calls?task=labeling", nil)
	if !strings.Contains(logged.body, "gpt-6.1-sol") {
		t.Fatalf("labeling call log: %s", logged.body)
	}
	tab = d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=labeling", nil).body
	if !strings.Contains(tab, "unpriced") {
		t.Fatalf("call log does not mark unpriced labeling:\n%s", tab)
	}

	if n := d.count(`SELECT COUNT(*) FROM ai_call_log WHERE file_id = $1 AND task = 'labeling' AND cost_cents = 0`, file); n == 0 {
		t.Fatal("unpriced labeling call was not persisted at 0 cents")
	}

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{
		"value": map[string]any{"gpt-6.1-sol": map[string]any{"input": 0, "output": 0}},
	})
	if n := d.count(`SELECT COUNT(*) FROM ai_call_log WHERE file_id = $1 AND task = 'labeling' AND cost_cents = 0`, file); n == 0 {
		t.Fatal("adding zero rates rewrote the historical unpriced labeling cost")
	}
	tab = d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=labeling", nil).body
	if !strings.Contains(tab, "<td>unpriced</td>") || strings.Contains(tab, "<td>free</td>") {
		t.Fatalf("adding zero rates rewrote the historical unpriced labeling label:\n%s", tab)
	}

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{
		"value": map[string]any{"gpt-6.1-sol": map[string]any{"input": 1000000, "output": 2000000}},
	})
	if n := d.count(`SELECT COUNT(*) FROM ai_call_log WHERE file_id = $1 AND task = 'labeling' AND cost_cents = 0`, file); n == 0 {
		t.Fatal("adding prices rewrote the historical unpriced labeling cost")
	}
	file2 := str(t, d.upload(d.staff, matter, "d08-priced.txt", "text/plain", []byte(motionText), nil), "id")
	d.drain()
	if n := d.count(`SELECT COUNT(*) FROM ai_call_log WHERE file_id = $1 AND task = 'labeling' AND cost_cents > 0`, file2); n == 0 {
		t.Fatal("priced labeling call logged 0 cost")
	}
	spend := d.admin.must(http.StatusOK, "GET", "/admin/doc-tender", nil).body
	if !strings.Contains(spend, `id="effective-models"`) {
		t.Fatalf("Doc Tender admin missing effective models:\n%s", spend)
	}
	if !strings.Contains(spend, "priced") && !strings.Contains(spend, "mixed, includes unpriced") {
		t.Fatalf("Doc Tender spend page hid priced work:\n%s", spend)
	}
}

func TestD08LegacyPricingAgreesOnSpendAndCallLog(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	insertLegacyAICall(t, d, "legacy-priced", 7)
	insertLegacyAICall(t, d, "legacy-zero", 0)

	assertLegacyPricingPages(t, d)

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{
		"value": map[string]any{
			"legacy-priced": map[string]any{"input": 0, "output": 0},
			"legacy-zero":   map[string]any{"input": 0, "output": 0},
		},
	})
	assertLegacyPricingPages(t, d)
}

func TestD08StalledLayaHealthDoesNotBlockAdminPages(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				<-hold
				_ = c.Close()
			}(conn)
		}
	}()
	t.Cleanup(func() {
		close(hold)
		_ = ln.Close()
	})

	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.timeout", map[string]any{"value": "30s"})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/doctender.laya_url", map[string]any{"value": "http://" + ln.Addr().String()})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.categorizing_model", map[string]any{"value": "review-categorizing-fallback"})

	started := time.Now()
	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	spend := d.admin.must(http.StatusOK, "GET", "/admin/doc-tender", nil).body
	elapsed := time.Since(started)
	if elapsed > 8*time.Second {
		t.Fatalf("admin pages waited %s for a stalled Laya health probe", elapsed)
	}
	if !strings.Contains(tab, "<code>laya</code>") {
		t.Fatalf("AI tab did not fall back to laya after a stalled health probe:\n%s", tab)
	}
	if !strings.Contains(spend, "<code>laya</code>") {
		t.Fatalf("Doc Tender admin page did not fall back to laya after a stalled health probe:\n%s", spend)
	}
}

func TestD08CallLogKeepsFreeAndUnpricedCostLabels(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	insertAICall(t, d, "call-free", 0, "free")
	insertAICall(t, d, "call-unpriced", 0, "unpriced")
	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=labeling", nil).body
	if !callLogRowHas(tab, "call-free", "free") {
		t.Fatalf("AI call log did not keep the free call labeled free:\n%s", tab)
	}
	if !callLogRowHas(tab, "call-unpriced", "unpriced") || callLogRowHas(tab, "call-unpriced", "free") {
		t.Fatalf("AI call log did not keep the unpriced call labeled unpriced:\n%s", tab)
	}
}

func TestD08AdminPagesShowLoadedLayaModelFromHealth(t *testing.T) {
	const loaded = "laya/doc-categories-v4"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "model": loaded, "device": "cpu"})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/categorize" {
			var in struct{ Text string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.TrimSpace(in.Text) == "" {
				http.Error(w, "no text", http.StatusUnprocessableEntity)
				return
			}
			http.Error(w, "unused", http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/doctender.laya_url", map[string]any{"value": srv.URL})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.categorizing_model", map[string]any{"value": "review-categorizing-fallback"})

	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	if !strings.Contains(tab, "<code>"+loaded+"</code>") {
		t.Fatalf("AI tab did not show the loaded Laya model:\n%s", tab)
	}
	spend := d.admin.must(http.StatusOK, "GET", "/admin/doc-tender", nil).body
	if !strings.Contains(spend, "<code>"+loaded+"</code>") {
		t.Fatalf("Doc Tender admin page did not show the loaded Laya model:\n%s", spend)
	}
}

func insertLegacyAICall(t *testing.T, d *docs, model string, cost int64) {
	t.Helper()
	insertAICall(t, d, model, cost, "")
}

func insertAICall(t *testing.T, d *docs, model string, cost int64, pricing string) {
	t.Helper()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UnixMicro()
	if _, err := d.app.Pool.Exec(`INSERT INTO ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens, cost_cents, pricing, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id)
VALUES ($1,$2,$2,$3,'labeling','openai',$4,10,20,$5,$6,0,'','',NULL,'',NULL,NULL)`, string(id), at, d.adminID, model, cost, pricing); err != nil {
		t.Fatal(err)
	}
}

func assertLegacyPricingPages(t *testing.T, d *docs) {
	t.Helper()
	tab := d.admin.must(http.StatusOK, "GET", "/admin?tab=ai&task=labeling", nil).body
	if !callLogRowHas(tab, "legacy-priced", "priced") {
		t.Fatalf("AI call log did not mark the legacy 7-cent row priced:\n%s", tab)
	}
	if !callLogRowHas(tab, "legacy-priced", "7 cents") || callLogRowHas(tab, "legacy-priced", "70000") {
		t.Fatalf("AI call log did not label the legacy 7-cent cost in cents:\n%s", tab)
	}
	if !callLogRowHas(tab, "legacy-zero", "unpriced") || callLogRowHas(tab, "legacy-zero", "free") {
		t.Fatalf("AI call log did not keep the legacy zero-cost row unpriced:\n%s", tab)
	}
	spend := d.admin.must(http.StatusOK, "GET", "/admin/doc-tender", nil).body
	if !strings.Contains(spend, "mixed, includes unpriced") && !(strings.Contains(spend, "priced") && strings.Contains(spend, "unpriced")) {
		t.Fatalf("Doc Tender spend page did not keep legacy priced and unpriced work:\n%s", spend)
	}
	if strings.Contains(spend, ">free<") {
		t.Fatalf("Doc Tender spend page treated a legacy zero-cost row as free:\n%s", spend)
	}
}

func callLogRowHas(page, model, pricing string) bool {
	i := strings.Index(page, "<code>"+model+"</code>")
	if i < 0 {
		return false
	}
	rest := page[i:]
	end := strings.Index(rest, "</tr>")
	if end < 0 {
		return false
	}
	return strings.Contains(rest[:end], ">"+pricing+"<")
}
