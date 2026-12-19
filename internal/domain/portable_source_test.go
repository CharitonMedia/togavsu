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

// One rule decides a portable source file or version id at planning, staging,
// approval, both writers, and replay. The bound is the writer's 255 bytes; the
// syntax is the archive member path segment.
func TestPortableSourceID(t *testing.T) {
	for _, ok := range []string{
		"file-1", "ver-1", "a", "A.b_c-9", "...", ".x", "x.", "0", strings.Repeat("a", 255), strings.Repeat("9", 255),
	} {
		if !PortableSourceID(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{
		"", ".", "..", strings.Repeat("a", 256), strings.Repeat("a", 1<<10), "file 1", "file/1", `file\1`, "file\x001",
		"file\t1", "file\n1", "fïle", "file:1", "file#1", "file+1", "file%2F1", " file", "file ", "\xff",
	} {
		if PortableSourceID(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

// One rule decides a portable original's declared media type at approval,
// import, and both writers.
func TestPortableMediaType(t *testing.T) {
	bound := "application/pdf; x=" + strings.Repeat("a", 255-len("application/pdf; x="))
	for _, ok := range []string{"application/pdf", "text/plain; charset=utf-8", "text/plain;charset=utf-8", "Application/PDF", bound} {
		if !PortableMediaType(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{
		"", "text", "attachment; filename=x", "text / plain", "text/plain\nbad", "text/plain; charset",
		"text/plain;\tcharset=utf-8", "text/plain; name=\"a\x01b\"", "text/plain; name=\"\xff\"", bound + "a",
	} {
		if PortableMediaType(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}
