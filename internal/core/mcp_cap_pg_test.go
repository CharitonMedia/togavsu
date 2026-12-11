package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestMCPFileDownloadsAreCappedAndReadInParts(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Cap v. Limit", "", nil)
	rng := rand.New(rand.NewPCG(3, 4))
	data := make([]byte, mcpBinaryLimit+4096)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	versionArgs := func(f map[string]any) map[string]any {
		return map[string]any{"path": map[string]any{
			"file_id": str(t, f, "id"), "version_id": str(t, f, "current_version_id"),
		}}
	}
	call := func(tool string, args map[string]any, rg string) (bool, map[string]any) {
		t.Helper()
		if rg != "" {
			args["headers"] = map[string]any{"Range": rg}
		} else {
			delete(args, "headers")
		}
		return mcpResult(t, mcpCall(d.atty, tool, args))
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
	checkParts := func(tool string, args map[string]any, want []byte) {
		t.Helper()
		if isErr, out := call(tool, args, ""); !isErr || out["code"] != "response_too_large" ||
			!strings.Contains(fmt.Sprint(out["message"]), "Range") || out["body_base64"] != nil {
			t.Fatalf("%s whole over the limit: %v", tool, out)
		}
		if isErr, out := call(tool, args, "bytes=0-"); !isErr || out["code"] != "response_too_large" {
			t.Fatalf("%s range over the limit: %v", tool, out)
		}
		const chunk = 6 << 20
		for start := 0; start < len(want); start += chunk {
			end := min(start+chunk, len(want)) - 1
			rg := fmt.Sprintf("bytes=%d-%d", start, end)
			isErr, out := call(tool, args, rg)
			if isErr || out["total_bytes"] != float64(len(want)) ||
				out["content_range"] != fmt.Sprintf("bytes %d-%d/%d", start, end, len(want)) {
				t.Fatalf("%s %s: %v", tool, rg, out)
			}
			if raw := body(out); !bytes.Equal(raw, want[start:end+1]) {
				t.Fatalf("%s %s returned different bytes", tool, rg)
			}
			if tool == "createFileArchive" && out["checksum"] != sha(want) {
				t.Fatalf("archive checksum: %v", out["checksum"])
			}
		}
		if isErr, out := call(tool, args, fmt.Sprintf("bytes=%d-", len(want))); !isErr || out["code"] != "range_not_satisfiable" {
			t.Fatalf("%s range past the end: %v", tool, out)
		}
	}

	large := d.upload(d.atty, matter, "large-exhibit.bin", "application/octet-stream", data, nil)
	checkParts("downloadFileVersion", versionArgs(large), data)

	fileID, versionID := str(t, large, "id"), str(t, large, "current_version_id")

	// A share link to a file over the limit is refused over /mcp before the
	// link is used, so it still downloads outside /mcp.
	linkURL, err := url.Parse(str(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/share-link", nil).json, "url"))
	if err != nil {
		t.Fatal(err)
	}
	shareToken := strings.TrimPrefix(linkURL.Path, shareLinkPath)
	shareArgs := map[string]any{"path": map[string]any{"share_token": shareToken}}
	if isErr, out := mcpResult(t, mcpCall(d.atty, "downloadFileShareLink", shareArgs)); !isErr || out["code"] != "response_too_large" || out["body_base64"] != nil {
		t.Fatalf("share link over the limit on /mcp: %v", out)
	}
	res, err := http.Get(d.srv.URL + linkURL.Path)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(shared, data) {
		t.Fatalf("share link after a refused /mcp call: %d, %d bytes, %v", res.StatusCode, len(shared), err)
	}
	entry := map[string]any{"file_id": fileID, "version_id": versionID, "path": "exhibit.bin"}
	archiveArgs := map[string]any{"entries": []any{entry}}
	zip := d.atty.must(http.StatusOK, "POST", "/api/v1/file-archives", archiveArgs)
	checkParts("createFileArchive", map[string]any{"body": archiveArgs}, []byte(zip.body))

	doc := []byte("{\"exhibit\": 7,\n  \"note\": \"kept as stored\"}\n")
	j := d.upload(d.atty, matter, "exhibit-7.json", "application/json", doc, nil)
	isErr, out := call("downloadFileVersion", versionArgs(j), "")
	if isErr || out["total_bytes"] != float64(len(doc)) || !bytes.Equal(body(out), doc) {
		t.Fatalf("small file download: %v", out)
	}
	if mt, _ := out["media_type"].(string); !strings.HasPrefix(mt, "application/json") {
		t.Fatalf("JSON file media_type %q", mt)
	}
	if _, parsed := out["exhibit"]; parsed {
		t.Fatalf("JSON file came back parsed: %v", out)
	}

	staff := domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	const markdown = "# Exhibit\n"
	rendition, err := d.app.Files.AddRendition(context.Background(), staff, domain.ID(fileID), domain.ID(versionID),
		"markdown", strings.NewReader(markdown), int64(len(markdown)))
	if err != nil {
		t.Fatal(err)
	}
	isErr, out = call("downloadFileRendition", map[string]any{"path": map[string]any{
		"file_id": fileID, "rendition_id": string(rendition.ID),
	}}, "bytes=2-")
	if isErr || out["total_bytes"] != float64(len(markdown)) || string(body(out)) != markdown[2:] {
		t.Fatalf("rendition range: %v", out)
	}
}
