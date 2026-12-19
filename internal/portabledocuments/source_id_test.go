package portabledocuments

import (
	"strings"
	"testing"
)

// The planner reads a document's member path with the one source id rule the
// writer uses: a 255-byte file or version id is a document, one byte more is
// an unsafe path and never becomes a planned original.
func TestMemberPathsUseTheSourceIDRule(t *testing.T) {
	bound, long := strings.Repeat("a", 255), strings.Repeat("a", 256)
	if _, ok := originalPath(bound, bound); !ok {
		t.Fatal("a 255-byte id was refused")
	}
	if got := classify("documents/" + bound + "/" + bound + "/original"); got.kind != "original" || got.fileID != bound || got.versionID != bound {
		t.Fatalf("255-byte member: %+v", got)
	}
	for _, ids := range [][2]string{{long, "ver-1"}, {"file-1", long}, {"file:1", "ver-1"}, {"file-1", ".."}} {
		if _, ok := originalPath(ids[0], ids[1]); ok {
			t.Errorf("original path for %q %q", ids[0], ids[1])
		}
		if _, ok := renditionPath(ids[0], ids[1], "pdf"); ok {
			t.Errorf("rendition path for %q %q", ids[0], ids[1])
		}
		if got := classify("documents/" + ids[0] + "/" + ids[1] + "/original"); got.kind != "unsafe" {
			t.Errorf("member for %q %q: %+v", ids[0], ids[1], got)
		}
	}
}
