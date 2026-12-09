package pagelayout

import (
	"strings"
	"testing"
)

// The module part of a panel id follows the manifest module-id rule, not the page-id rule.
func TestIsModulePanelUsesManifestModuleID(t *testing.T) {
	for id, want := range map[string]bool{
		"module.alternate-pay.summary":                   true,
		"module." + "a" + strings.Repeat("b", 41) + ".x": true,
		"module." + "a" + strings.Repeat("b", 42) + ".x": false,
		"module.9pay.summary":                            false,
		"module.pay-.summary":                            false,
		"module.p.summary":                               false,
		"module.Pay.summary":                             false,
	} {
		if got := IsModulePanel(id); got != want {
			t.Errorf("IsModulePanel(%q) = %v, want %v", id, got, want)
		}
	}
}
