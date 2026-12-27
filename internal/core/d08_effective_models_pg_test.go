package core

import (
	"net/http"
	"strings"
	"testing"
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
