package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// contractSettings returns every settings catalog entry in the published contract,
// keyed by setting key.
func contractSettings(t *testing.T) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi", "v1", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			key, okKey := x["key"].(string)
			_, okType := x["type"].(string)
			_, okTab := x["tab"].(string)
			if okKey && okType && okTab {
				out[key] = x
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(doc)
	return out
}

// TestNewSettingsMatchTheContract checks that each setting this integration adds has
// one key, type, default and range in the runtime registry and the published contract.
func TestNewSettingsMatchTheContract(t *testing.T) {
	contract := contractSettings(t)
	defs := map[string]settings.Definition{}
	for _, d := range settings.Definitions() {
		defs[d.Key] = d
	}
	for _, key := range []string{"mail.smtp_timeout_seconds", "api.bulk_batch_max"} {
		d, ok := defs[key]
		if !ok {
			t.Fatalf("%s is not in the settings registry", key)
		}
		c, ok := contract[key]
		if !ok {
			t.Fatalf("%s is not in the published settings contract", key)
		}
		if d.Kind != settings.KindInt || c["type"] != "integer" {
			t.Fatalf("%s: registry kind %s, contract type %v, want int and integer", key, d.Kind, c["type"])
		}
		want, err := strconv.ParseFloat(d.Default, 64)
		if err != nil {
			t.Fatal(err)
		}
		if c["default"] != want {
			t.Fatalf("%s: registry default %s, contract default %v", key, d.Default, c["default"])
		}
		_, cMin := c["minimum"]
		_, cMax := c["maximum"]
		if d.HasMin != cMin || (cMin && c["minimum"] != float64(d.Min)) || d.HasMax != cMax || (cMax && c["maximum"] != float64(d.Max)) {
			t.Fatalf("%s: registry range %d (set %v) to %d (set %v), contract range %v to %v", key, d.Min, d.HasMin, d.Max, d.HasMax, c["minimum"], c["maximum"])
		}
	}
}

// Opus checkpoint P1: mail.smtp_starttls is registered under the contract's key, as a
// boolean that defaults to on.
func TestSTARTTLSSettingMatchesTheContract(t *testing.T) {
	contract := contractSettings(t)
	var d settings.Definition
	for _, def := range settings.Definitions() {
		if def.Key == "mail.smtp_starttls" {
			d = def
		}
	}
	c, ok := contract["mail.smtp_starttls"]
	if d.Key == "" || !ok {
		t.Fatalf("mail.smtp_starttls registered %v, in the contract %v", d.Key != "", ok)
	}
	if d.Kind != settings.KindBool || c["type"] != "boolean" || d.Default != "true" || c["default"] != true {
		t.Fatalf("registry %s default %q, contract %v default %v; want a boolean defaulting to true", d.Kind, d.Default, c["type"], c["default"])
	}
}

// TestMailSecuritySettingMatchesTheContract: mail.smtp_security is one enum on the Mail
// tab with the same default and choices in the runtime registry and the published
// contract, so a value set from the contract is one the core accepts.
func TestMailSecuritySettingMatchesTheContract(t *testing.T) {
	c, ok := contractSettings(t)["mail.smtp_security"]
	var d settings.Definition
	for _, def := range settings.Definitions() {
		if def.Key == "mail.smtp_security" {
			d = def
		}
	}
	if d.Key == "" || !ok {
		t.Fatalf("mail.smtp_security registered %v, in the contract %v", d.Key != "", ok)
	}
	if d.Kind != settings.KindEnum || c["type"] != "string" || d.Default != domain.MailSecurityAuto || c["default"] != domain.MailSecurityAuto || d.Tab != settings.TabMail || c["tab"] != settings.TabMail {
		t.Fatalf("registry %s %q %s, contract %v %v %v; want an enum defaulting to auto on the Mail tab", d.Kind, d.Default, d.Tab, c["type"], c["default"], c["tab"])
	}
	allowed, _ := c["allowed"].([]any)
	if len(allowed) != len(d.Allowed) {
		t.Fatalf("registry allows %v, contract %v", d.Allowed, c["allowed"])
	}
	for i, v := range d.Allowed {
		if allowed[i] != v {
			t.Fatalf("registry allows %v, contract %v", d.Allowed, c["allowed"])
		}
	}
}

// TestModelPricesMatchTheContract checks ai.model_prices is one JSON setting on the AI
// tab, default {}, in the runtime registry and the published contract. Its write check
// is TestDocumentsDocTenderTokensAndMCP.
func TestModelPricesMatchTheContract(t *testing.T) {
	c, ok := contractSettings(t)["ai.model_prices"]
	if !ok {
		t.Fatal("ai.model_prices is not in the published settings contract")
	}
	var def settings.Definition
	for _, d := range settings.Definitions() {
		if d.Key == "ai.model_prices" {
			def = d
		}
	}
	if def.Key == "" {
		t.Fatal("ai.model_prices is not in the settings registry")
	}
	if def.Kind != settings.KindJSON || c["type"] != "json" || def.Default != "{}" || c["tab"] != settings.TabAI || def.Tab != settings.TabAI {
		t.Fatalf("registry %s %q %s, contract %v %v %v", def.Kind, def.Default, def.Tab, c["type"], c["default"], c["tab"])
	}
	if m, ok := c["default"].(map[string]any); !ok || len(m) != 0 {
		t.Fatalf("contract default %v, want {}", c["default"])
	}
}

// TestExpenseMarkupSettingsMatchTheContract: the expense markup settings (decision
// 2026-12-08) carry one key, type and default in the runtime registry and the published
// contract. The contract once named the percent billing.default_expense_markup_percent.
func TestExpenseMarkupSettingsMatchTheContract(t *testing.T) {
	contract := contractSettings(t)
	defs := map[string]settings.Definition{}
	for _, d := range settings.Definitions() {
		defs[d.Key] = d
	}
	if _, ok := contract["billing.default_expense_markup_percent"]; ok {
		t.Fatal("the contract still publishes billing.default_expense_markup_percent, which the runtime does not read")
	}
	for key, want := range map[string]struct {
		kind, typ string
		def       any
	}{
		"billing.expense_markup_enabled":         {settings.KindBool, "boolean", false},
		"billing.expense_markup_percent":         {settings.KindInt, "integer", float64(0)},
		"billing.expense_markup_show_on_invoice": {settings.KindBool, "boolean", false},
	} {
		d, ok := defs[key]
		c, inContract := contract[key]
		if !ok || !inContract {
			t.Fatalf("%s: in the registry %v, in the contract %v", key, ok, inContract)
		}
		if d.Kind != want.kind || c["type"] != want.typ || c["default"] != want.def || c["tab"] != settings.TabBilling || d.Tab != settings.TabBilling {
			t.Fatalf("%s: registry %s %q %s, contract %v %v %v", key, d.Kind, d.Default, d.Tab, c["type"], c["default"], c["tab"])
		}
		if d.Kind == settings.KindInt && (c["minimum"] != float64(d.Min) || c["maximum"] != float64(d.Max)) {
			t.Fatalf("%s: registry range %d to %d, contract %v to %v", key, d.Min, d.Max, c["minimum"], c["maximum"])
		}
	}
}

// TestSettingTabsMatchTheContract: every registry setting is in the published contract
// with the registry's tab id, so a ?tab= filter written from the contract finds its rows,
// and a secret setting is marked secret there too.
func TestSettingTabsMatchTheContract(t *testing.T) {
	contract := contractSettings(t)
	for _, d := range settings.Definitions() {
		c, ok := contract[d.Key]
		if !ok {
			t.Errorf("%s is in the settings registry but not in the published contract", d.Key)
			continue
		}
		if c["tab"] != d.Tab {
			t.Errorf("%s: registry tab %s, contract tab %v", d.Key, d.Tab, c["tab"])
		}
		if c["secret"] != d.Secret {
			t.Errorf("%s: registry secret %v, contract secret %v", d.Key, d.Secret, c["secret"])
		}
	}
}
