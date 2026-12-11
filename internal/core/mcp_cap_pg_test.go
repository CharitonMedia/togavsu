package core

import (
	"bytes"
	"encoding/base64"
	"math/rand/v2"
	"net/http"
	"testing"
)

// A file over the /mcp limit, read through the real file-download handler: the
// handler aborts when the cap stops its copy, and /mcp still answers with a
// response_too_large tool result on a live connection. The next call on the same
// client still returns a small file as base64.
func TestMCPFileDownloadOverTheCapAnswersTooLarge(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Cap v. Limit", "", nil)
	rng := rand.New(rand.NewPCG(3, 4))
	data := make([]byte, mcpBinaryLimit+4096)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	f := d.upload(d.atty, matter, "large-exhibit.bin", "application/octet-stream", data, nil)
	path := map[string]any{"file_id": str(t, f, "id"), "version_id": str(t, f, "current_version_id")}

	isErr, problem := mcpResult(t, mcpCall(d.atty, "downloadFileVersion", map[string]any{"path": path}))
	if !isErr || problem["code"] != "response_too_large" || problem["status"] != float64(http.StatusRequestEntityTooLarge) {
		t.Fatalf("whole file over MCP: %v %v", isErr, problem)
	}

	small := []byte("a short exhibit under the cap\n")
	g := d.upload(d.atty, matter, "short-exhibit.txt", "text/plain", small, nil)
	isErr, out := mcpResult(t, mcpCall(d.atty, "downloadFileVersion", map[string]any{"path": map[string]any{
		"file_id": str(t, g, "id"), "version_id": str(t, g, "current_version_id")}}))
	if isErr {
		t.Fatalf("small file after the capped one: %v", out)
	}
	raw, err := base64.StdEncoding.DecodeString(out["body_base64"].(string))
	if err != nil || !bytes.Equal(raw, small) {
		t.Fatalf("small file body: %v, %q", err, raw)
	}
}
