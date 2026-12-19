package portableimport

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

// Canonical document records meet the media type and source id rules that
// approval and the file writers use, so a staged version can be approved.
func TestStageCanonicalDocumentsUseTheSharedSourceRules(t *testing.T) {
	const path = "documents/file-1/ver-1/original"
	sum := sha256.Sum256([]byte(documentBody))
	streams := func(media string) map[string]string {
		version := fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":"%x","size_bytes":%d,"media_type":%q,"number":1,"saved_at":"2026-01-01T00:00:00Z","quarantined":false,"member":%q}`,
			sum, len(documentBody), media, path)
		return map[string]string{
			"contacts":      jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
			"matters":       jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
			"files":         jsonl(`{"id":"file-1","arrived_name":"scan.txt","matter":{"entity":"matters","id":"matter-1"},"current_version":{"entity":"file_versions","id":"ver-1"}}`),
			"file_versions": jsonl(version),
		}
	}
	extra := map[string]string{path: documentBody}
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams("text/plain; charset=utf-8"), extra: extra}))
	if findRecord(t, preview, "file_versions", "ver-1").Disposition != "inserted" {
		t.Fatalf("a committable media type was held: %+v", preview.Findings)
	}
	for _, media := range []string{" text/plain", "application/" + strings.Repeat("x", 245)} {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams(media), extra: extra}))
		if !hasFinding(preview, "malformed_record", "file_versions", "ver-1") {
			t.Errorf("media type %q that approval refuses was staged: %+v", media, preview.Findings)
		}
	}
	exclusion := fmt.Sprintf(`[{"entity":"file_versions","id":%q,"reason":"quarantine"}]`, strings.Repeat("a", 256))
	raw := buildArchive(t, archiveOptions{streams: streams("text/plain"), extra: extra, completeness: "partial", exclusions: json.RawMessage(exclusion)})
	if _, err := stage(t, NewStore(), raw); err == nil || !strings.Contains(err.Error(), "invalid file version exclusion") {
		t.Fatalf("an exclusion naming an unlinkable version id was accepted: %v", err)
	}
}
