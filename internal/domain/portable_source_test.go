package domain

import (
	"strings"
	"testing"
)

// One rule holds for a source system or dataset name from the upload form
// through file placement: inner spaces and slashes are kept as entered; outer
// space, control characters, invalid UTF-8, and names longer than
// registration allows are refused.
func TestPortableSourceLabel(t *testing.T) {
	for _, value := range []string{"mycase", "Firm Export", "Smith/2019", `Legacy\DMS`, "Café Export", strings.Repeat("d", maxPortableSourceLabel)} {
		if !PortableSourceLabel(value) {
			t.Errorf("%q was refused", value)
		}
	}
	for _, value := range []string{"", " Firm Export", "Firm Export ", "Firm\tExport", "Firm\nExport", "Firm\x00Export", "Firm\u0085Export", "\xff", strings.Repeat("d", maxPortableSourceLabel+1)} {
		if PortableSourceLabel(value) {
			t.Errorf("%q was accepted", value)
		}
	}
}
