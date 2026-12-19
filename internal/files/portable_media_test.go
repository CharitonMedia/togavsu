package files

import "testing"

func TestPortableMediaAcceptsParameterWhitespace(t *testing.T) {
	if !validMediaType("text/plain; charset=utf-8") || !validMediaType("application/pdf") {
		t.Fatal("declared media type rejected")
	}
	for _, bad := range []string{"", "text", "attachment; filename=x", "text / plain", "text/plain\nbad", "text/plain; charset"} {
		if validMediaType(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
}
