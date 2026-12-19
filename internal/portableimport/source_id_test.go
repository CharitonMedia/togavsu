package portableimport

import (
	"strings"
	"testing"
)

// Staging links a file version to its archive member with the one source id
// rule the planner, approval, and writer use. A 255-byte id links; a longer
// id does not.
func TestDocumentPathUsesTheSourceIDRule(t *testing.T) {
	bound := strings.Repeat("a", 255)
	if got, ok := documentPath(bound, bound); !ok || got != "documents/"+bound+"/"+bound+"/original" {
		t.Fatalf("255-byte ids: %q %v", got, ok)
	}
	for _, ids := range [][2]string{
		{strings.Repeat("a", 256), "ver-1"}, {"file-1", strings.Repeat("a", 1<<10)}, {"file 1", "ver-1"}, {"file-1", "."},
	} {
		if _, ok := documentPath(ids[0], ids[1]); ok {
			t.Errorf("linked %q %q", ids[0], ids[1])
		}
	}
}
