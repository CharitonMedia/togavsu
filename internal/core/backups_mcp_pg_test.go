package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// mcpResult is a tools/call result: isError and structuredContent.
func mcpResult(t *testing.T, call resp) (bool, map[string]any) {
	t.Helper()
	result, ok := call.json["result"].(map[string]any)
	if call.code != http.StatusOK || !ok {
		t.Fatalf("tools/call answered %d %s", call.code, call.body)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	return result["isError"] == true, structured
}

// A bot connected only to /mcp downloads a backup in byte ranges and uploads
// one in parts for a restore, through the same handlers, scope and audit log
// as the REST routes. The archive stays the encrypted bytes the supervisor holds.
func TestBackupFilesMoveOverMCPInParts(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	held := make([]byte, mcpBinaryLimit+1234)
	for i := range held {
		held[i] = byte(rng.Uint32())
	}
	heldID := "20261112T090000Z-0123456789abcdef"
	sum := sha256.Sum256(held)
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	base := sup.handler(t)
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/backups/"+heldID+"/archive" && r.Header.Get("Authorization") == "Bearer "+supSecret {
			// The supervisor answers ranges; ServeContent stands in for it here.
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(held))
			return
		}
		meta := map[string]any{"id": heldID, "created_at": "2026-11-12T09:00:00Z", "reason": "manual", "sha256": hex.EncodeToString(sum[:]), "bytes": len(held), "files": true}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/backups" {
			writeJSON(w, http.StatusOK, map[string]any{"backups": []any{meta}})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/backups/"+heldID {
			writeJSON(w, http.StatusOK, meta)
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer supSrv.Close()
	dsn := testDSN(t)
	passFile := filepath.Join(t.TempDir(), "backup_passphrase")
	if err := os.WriteFile(passFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		SupervisorURL: supSrv.URL, SupervisorSecret: supSecret, BackupPassphraseFile: passFile, NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	defer func() { srv.Close(); _ = app.Close() }()
	admin := firstRun(t, srv.URL)
	bot := newClient(t, srv.URL)
	bot.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "backup bot", "scopes": []string{"backups:admin"}}).json, "secret")

	// tools/list shows the range header and the base64 body.
	list := bot.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if !strings.Contains(list.body, `"Range":{"type":"string"}`) || !strings.Contains(list.body, `"Content-Range":{"type":"string"}`) ||
		!strings.Contains(list.body, `"body_base64":{"contentEncoding":"base64","type":"string"}`) {
		t.Fatalf("tools/list lacks the transfer arguments: %.400s", list.body)
	}

	// REST: the whole archive, and one range.
	whole := bot.do("GET", "/api/v1/backups/"+heldID+"/download", nil)
	if whole.code != http.StatusOK || whole.body != string(held) {
		t.Fatalf("REST download %d, %d bytes", whole.code, len(whole.body))
	}
	part := bot.do("GET", "/api/v1/backups/"+heldID+"/download", nil, "Range", "bytes=10-19")
	if part.code != http.StatusPartialContent || part.body != string(held[10:20]) {
		t.Fatalf("REST range %d %q", part.code, part.body)
	}

	// MCP: the whole archive is over the limit, so the bot reads it in ranges.
	isErr, problem := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID}}))
	if !isErr || problem["code"] != "response_too_large" {
		t.Fatalf("whole archive over MCP: %v", problem)
	}
	const chunk = 4 << 20
	var got []byte
	for start := 0; start < len(held); start += chunk {
		end := min(start+chunk, len(held)) - 1
		isErr, out := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID},
			"headers": map[string]any{"Range": fmt.Sprintf("bytes=%d-%d", start, end)}}))
		if isErr {
			t.Fatalf("range %d-%d: %v", start, end, out)
		}
		if want := fmt.Sprintf("bytes %d-%d/%d", start, end, len(held)); out["content_range"] != want || out["media_type"] != "application/octet-stream" {
			t.Fatalf("range %d-%d answered %v %v", start, end, out["content_range"], out["media_type"])
		}
		raw, err := base64.StdEncoding.DecodeString(out["body_base64"].(string))
		if err != nil || out["bytes"] != float64(len(raw)) {
			t.Fatalf("range %d-%d body: %v", start, end, err)
		}
		got = append(got, raw...)
	}
	if !bytes.Equal(got, []byte(whole.body)) {
		t.Fatalf("MCP ranges joined to %d bytes that differ from the REST download", len(got))
	}
	gotSum := sha256.Sum256(got)
	listed := bot.must(http.StatusOK, "GET", "/api/v1/backups/"+heldID, nil)
	if listed.json["checksum"] != hex.EncodeToString(gotSum[:]) {
		t.Fatalf("joined ranges don't match the backup's checksum %v", listed.json["checksum"])
	}
	if isErr, out := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID},
		"headers": map[string]any{"Range": fmt.Sprintf("bytes=%d-", len(held))}})); !isErr || out["status"] != float64(http.StatusRequestedRangeNotSatisfiable) || out["code"] != "range_not_satisfiable" {
		t.Fatalf("range past the end: %v", out)
	}
	if isErr, out := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID},
		"headers": map[string]any{"Range": "bytes=0-1,4-5"}})); !isErr || out["status"] != float64(http.StatusBadRequest) {
		t.Fatalf("two ranges: %v", out)
	}
	rows := auditFields(t, admin, "backup", heldID)
	if !strings.Contains(rows, `"new_value":"bytes 0-4194303/`) || !strings.Contains(rows, `"new_value":"bytes 10-19/`) || !strings.Contains(rows, `"source":"api_token"`) {
		t.Fatalf("ranged downloads not audited: %s", rows)
	}

	// Upload over MCP in parts: a foreign archive named by its backup id.
	foreign := make([]byte, 5<<20+77)
	for i := range foreign {
		foreign[i] = byte(rng.Uint32())
	}
	foreignSum := sha256.Sum256(foreign)
	const part2 = 2 << 20
	send := func(token string, start, end int, query map[string]any) (bool, map[string]any) {
		t.Helper()
		if query == nil {
			query = map[string]any{}
		}
		if token != "" {
			query["upload_token"] = token
		}
		return mcpResult(t, mcpCall(bot, "createBackupUpload", map[string]any{"query": query,
			"headers":     map[string]any{"Content-Range": fmt.Sprintf("bytes %d-%d/%d", start, end, len(foreign))},
			"body_base64": base64.StdEncoding.EncodeToString(foreign[start : end+1])}))
	}
	if call := mcpCall(bot, "createBackupUpload", map[string]any{"body_base64": "not base64!"}); call.json["error"] == nil {
		t.Fatalf("bad base64 was sent on: %s", call.body)
	}
	if call := mcpCall(bot, "createRestore", map[string]any{"body_base64": "AA=="}); call.json["error"] == nil {
		t.Fatalf("body_base64 reached an operation without it: %s", call.body)
	}
	if isErr, out := send("", part2, 2*part2-1, nil); !isErr || out["status"] != float64(http.StatusBadRequest) {
		t.Fatalf("a later part without a token: %v", out)
	}
	isErr, first := send("", 0, part2-1, map[string]any{"backup_id": "20261101T000000Z-00000000000000cc"})
	token, _ := first["upload_token"].(string)
	if isErr || token == "" || first["complete"] != false || first["next_offset"] != float64(part2) || first["checksum"] != nil {
		t.Fatalf("first part: %v", first)
	}
	if isErr, out := send(token, 2*part2, 2*part2+9, nil); !isErr || out["status"] != float64(http.StatusConflict) {
		t.Fatalf("a part out of order: %v", out)
	}
	if isErr, out := mcpResult(t, mcpCall(bot, "createRestore", map[string]any{"body": map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase"}})); !isErr ||
		out["status"] != float64(http.StatusUnprocessableEntity) || !strings.Contains(fmt.Sprint(out["message"]), "not finished") {
		t.Fatalf("restore of an unfinished upload: %v", out)
	}
	var last map[string]any
	for start := part2; start < len(foreign); start += part2 {
		end := min(start+part2, len(foreign)) - 1
		isErr, out := send(token, start, end, nil)
		if isErr || out["upload_token"] != token || out["next_offset"] != float64(end+1) {
			t.Fatalf("part %d-%d: %v", start, end, out)
		}
		last = out
	}
	if last["complete"] != true || last["checksum"] != hex.EncodeToString(foreignSum[:]) || last["bytes"] != float64(len(foreign)) {
		t.Fatalf("last part: %v", last)
	}
	isErr, started := mcpResult(t, mcpCall(bot, "createRestore", map[string]any{"body": map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase"}}))
	if isErr || started["status"] != "running" {
		t.Fatalf("restore over MCP: %v", started)
	}
	sup.mu.Lock()
	gotBody, gotSum2, gotName := sup.uploadBody, sup.uploadSum, sup.uploadName
	sup.mu.Unlock()
	if gotBody != string(foreign) || gotSum2 != hex.EncodeToString(foreignSum[:]) || gotName != "20261101T000000Z-00000000000000cc.tgbk" {
		t.Fatalf("the restore got %d bytes as %q, checksum %q", len(gotBody), gotName, gotSum2)
	}

	// REST takes the same parts: an archive downloaded from this install,
	// sent back in two parts, restores by its own id.
	half := len(held) / 2
	r1 := bot.kit().Raw("POST", "/api/v1/backup-uploads", held[:half], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-%d/%d", half-1, len(held)))
	if r1.Code != http.StatusCreated || r1.JSON["complete"] != false {
		t.Fatalf("REST first part %d %s", r1.Code, r1.Body)
	}
	restToken := str(t, r1.JSON, "upload_token")
	// A part shorter or longer than its Content-Range writes nothing, so it can be sent again.
	for _, body := range [][]byte{held[half : half+10], append(append([]byte{}, held[half:]...), 'x')} {
		if r := bot.kit().Raw("POST", "/api/v1/backup-uploads?upload_token="+restToken, body, "Content-Type", "application/octet-stream",
			"Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(held)-1, len(held))); r.Code != http.StatusBadRequest {
			t.Fatalf("a %d-byte part for %d bytes: %d %s", len(body), len(held)-half, r.Code, r.Body)
		}
	}
	r2 := bot.kit().Raw("POST", "/api/v1/backup-uploads?upload_token="+restToken, held[half:], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(held)-1, len(held)))
	if r2.Code != http.StatusOK || r2.JSON["complete"] != true || r2.JSON["checksum"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("REST last part %d %s", r2.Code, r2.Body)
	}
	bot.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"upload_token": restToken, "passphrase": "synthetic-backup-passphrase"})

	// A part for a token that doesn't exist leaves no lock behind.
	ghost := strings.Repeat("ab", 32)
	if r := bot.kit().Raw("POST", "/api/v1/backup-uploads?upload_token="+ghost, held[:10], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 10-19/%d", len(held))); r.Code != http.StatusNotFound {
		t.Fatalf("unknown upload token: %d %s", r.Code, r.Body)
	}
	if _, held := app.backups.chunks.Load(ghost); held {
		t.Fatal("an unknown upload token left a lock in the map")
	}

	// An upload left unfinished past backups.unfinished_upload_hours is deleted
	// when the next one starts, and a late part is told it's gone.
	r3 := bot.kit().Raw("POST", "/api/v1/backup-uploads", held[:half], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-%d/%d", half-1, len(held)))
	stale := str(t, r3.JSON, "upload_token")
	old := time.Now().Add(-25 * time.Hour)
	for _, f := range []string{stale + ".part", stale + ".part.json"} {
		if err := os.Chtimes(filepath.Join(app.backups.uploads, f), old, old); err != nil {
			t.Fatal(err)
		}
	}
	r4 := bot.kit().Raw("POST", "/api/v1/backup-uploads", held[:10], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-9/%d", len(held)))
	fresh := str(t, r4.JSON, "upload_token")
	for _, f := range []string{stale + ".part", stale + ".part.json"} {
		if _, err := os.Stat(filepath.Join(app.backups.uploads, f)); !os.IsNotExist(err) {
			t.Fatalf("%s is still there after the sweep: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(app.backups.uploads, fresh+".part")); err != nil {
		t.Fatalf("the new upload was swept: %v", err)
	}
	if r := bot.kit().Raw("POST", "/api/v1/backup-uploads?upload_token="+stale, held[half:], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(held)-1, len(held))); r.Code != http.StatusNotFound {
		t.Fatalf("a part for a swept upload: %d %s", r.Code, r.Body)
	}

	sup.mu.Lock()
	defer sup.mu.Unlock()
	if sup.restoredFrom != heldID {
		t.Fatalf("held archive restored as %q", sup.restoredFrom)
	}
}
