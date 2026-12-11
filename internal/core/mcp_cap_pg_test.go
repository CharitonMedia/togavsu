package core

import (
	"bytes"
	"encoding/base64"
	"math/rand/v2"
	"strings"
	"testing"
)

// The 16 MiB /mcp cap is for downloadBackup, which takes a Range header. A file
// version has no range, so one over 16 MiB still comes back whole, byte for byte,
// through the real file-download handler. A file stored as application/json is a
// download like any other: its bytes come back as body_base64, not as parsed JSON.
func TestMCPFileDownloadsComeBackWholeAsBase64(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Cap v. Limit", "", nil)
	rng := rand.New(rand.NewPCG(3, 4))
	data := make([]byte, mcpBinaryLimit+4096)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	download := func(f map[string]any) map[string]any {
		t.Helper()
		isErr, out := mcpResult(t, mcpCall(d.atty, "downloadFileVersion", map[string]any{"path": map[string]any{
			"file_id": str(t, f, "id"), "version_id": str(t, f, "current_version_id")}}))
		if isErr {
			t.Fatalf("download over MCP: %v", out)
		}
		return out
	}
	body := func(out map[string]any) []byte {
		t.Helper()
		encoded, ok := out["body_base64"].(string)
		if !ok {
			t.Fatalf("no body_base64 in %v", out)
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || out["bytes"] != float64(len(raw)) {
			t.Fatalf("body_base64: %v, bytes %v for %d", err, out["bytes"], len(raw))
		}
		return raw
	}

	large := d.upload(d.atty, matter, "large-exhibit.bin", "application/octet-stream", data, nil)
	if got := body(download(large)); !bytes.Equal(got, data) {
		t.Fatalf("file over 16 MiB came back as %d bytes that differ from the %d stored", len(got), len(data))
	}

	small := []byte("a short exhibit\n")
	g := d.upload(d.atty, matter, "short-exhibit.txt", "text/plain", small, nil)
	if got := body(download(g)); !bytes.Equal(got, small) {
		t.Fatalf("small file body: %q", got)
	}

	doc := []byte("{\"exhibit\": 7,\n  \"note\": \"kept as stored\"}\n")
	j := d.upload(d.atty, matter, "exhibit-7.json", "application/json", doc, nil)
	out := download(j)
	if mt, _ := out["media_type"].(string); !strings.HasPrefix(mt, "application/json") {
		t.Fatalf("JSON file media_type %q", mt)
	}
	if _, parsed := out["exhibit"]; parsed {
		t.Fatalf("JSON file came back parsed: %v", out)
	}
	if got := body(out); !bytes.Equal(got, doc) {
		t.Fatalf("JSON file came back as %q", got)
	}
}
