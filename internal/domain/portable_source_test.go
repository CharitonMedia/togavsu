package domain

import (
	"strings"
	"testing"
)

// One rule decides a portable source system or dataset name at registration,
// staging, approval, and commit. Names that are opaque and safe to store are
// accepted byte for byte; names PostgreSQL text or a sealed JSON record could
// not keep exactly, or that registration refuses, are refused.
func TestPortableSourceLabel(t *testing.T) {
	for _, ok := range []string{
		"synthetic", "Legacy DMS", "Smith Firm 2019 export", "Smith/2019", `Legacy\DMS`,
		".", "..", "../x", "Smith & Jones, 2019 (export)", "Ünïcode Système", strings.Repeat("a", 1<<8),
	} {
		if !PortableSourceLabel(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{
		"", " ", " Legacy DMS", "Legacy DMS ", "\tLegacy", "Legacy\tDMS", "Legacy\nDMS", "Legacy\rDMS",
		"Legacy\x00DMS", "Legacy\x7fDMS", "Legacy\xffDMS", strings.Repeat("a", 1<<8+1),
	} {
		if PortableSourceLabel(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}
