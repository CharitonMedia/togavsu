package core

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
)

func TestMCPBinaryCapRetainsOnlyRange(t *testing.T) {
	var tool tool
	tool.Transfer.Result.Encoding = "base64"
	rec := newToolRecorder(tool)
	rec.limit = 5
	rec.requested = &byteRange{first: 3, last: 7}
	for _, piece := range []string{"ab", "cdef", "ghi", "jklmn"} {
		if n, err := rec.WriteString(piece); n != len(piece) || err != nil {
			t.Fatalf("streaming %q wrote %d bytes, %v", piece, n, err)
		}
	}
	if rec.written != 14 || string(rec.data) != "defgh" || cap(rec.data) > rec.limit {
		t.Fatalf("stream length %d, gathered %q in capacity %d", rec.written, rec.data, cap(rec.data))
	}

	whole := newToolRecorder(tool)
	whole.limit = 5
	if _, err := whole.WriteString("12345"); err != nil {
		t.Fatal(err)
	}
	if _, err := whole.WriteString("6"); !errors.Is(err, errResponseTooLarge) || len(whole.data) != 5 {
		t.Fatalf("extra byte: %v, buffer %d", err, len(whole.data))
	}

	out := httptest.NewRecorder()
	rpcBinaryReply(out, json.RawMessage(`"<17>"`), rec.data, map[string]any{"total_bytes": rec.written})
	var rpc struct {
		ID     string
		Result struct {
			Content           []struct{ Text string }
			StructuredContent struct {
				Body  string `json:"body_base64"`
				Total int    `json:"total_bytes"`
			} `json:"structuredContent"`
		}
	}
	if err := json.Unmarshal(out.Body.Bytes(), &rpc); err != nil || out.Code != http.StatusOK || rpc.ID != "<17>" {
		t.Fatalf("binary response: %v, %s", err, out.Body)
	}
	raw, err := base64.StdEncoding.DecodeString(rpc.Result.StructuredContent.Body)
	if err != nil || !bytes.Equal(raw, rec.data) || rpc.Result.StructuredContent.Total != 14 ||
		len(rpc.Result.Content) != 1 || rpc.Result.Content[0].Text != rpc.Result.StructuredContent.Body {
		t.Fatalf("binary response fields: %v, %s", err, out.Body)
	}
}

// TestMCPWebhookRepliesKeepTextAndJSON checks the contract's tools: a webhook's
// text or JSON reply comes back as it was, other bytes as base64, and a file
// download as base64 whatever its stored label.
func TestMCPWebhookRepliesKeepTextAndJSON(t *testing.T) {
	tools, err := loadTools(api.MCPTools)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}
	hook, file := byName["postInboundWebhook"], byName["downloadFileVersion"]
	for media, want := range map[string]bool{
		"text/plain; charset=utf-8": false, "text/csv": false, "application/json": false,
		"application/problem+json": false, "application/octet-stream": true, "image/png": true,
	} {
		if got := hook.binaryResult(media); got != want {
			t.Errorf("webhook reply %s: base64 %v, want %v", media, got, want)
		}
	}
	for _, media := range []string{"text/plain", "application/json", "application/pdf"} {
		if !file.binaryResult(media) {
			t.Errorf("file download labeled %s was not base64", media)
		}
	}
}

// When the handler sends only the range asked for, as a file already checked
// on this core does, the recorder keeps those bytes as they are.
func TestMCPRecorderKeepsAServedPart(t *testing.T) {
	var tool tool
	tool.Transfer.Result.Encoding = "base64"
	rec := newToolRecorder(tool)
	rec.requested = &byteRange{first: 4, last: 7}
	rec.Header().Set("Content-Type", "application/octet-stream")
	rec.Header().Set("Content-Length", "4")
	rec.Header().Set("Content-Range", "bytes 4-7/20")
	rec.WriteHeader(http.StatusPartialContent)
	if _, err := rec.WriteString("efgh"); err != nil {
		t.Fatal(err)
	}
	if rec.requested != nil || string(rec.data) != "efgh" || rec.incomplete() {
		t.Fatalf("served part: requested %v, data %q, incomplete %v", rec.requested, rec.data, rec.incomplete())
	}
}
