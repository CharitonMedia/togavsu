package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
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
	// REST passes the supervisor's size along with a range past the end.
	pastEnd, err := http.NewRequest(http.MethodGet, bot.base+"/api/v1/backups/"+heldID+"/download", nil)
	if err != nil {
		t.Fatal(err)
	}
	pastEnd.Header.Set("Authorization", "Bearer "+bot.bearer)
	pastEnd.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(held)))
	if res, err := bot.http.Do(pastEnd); err != nil {
		t.Fatal(err)
	} else {
		_ = res.Body.Close()
		if res.StatusCode != http.StatusRequestedRangeNotSatisfiable || res.Header.Get("Content-Range") != fmt.Sprintf("bytes */%d", len(held)) {
			t.Fatalf("REST range past the end: %d, Content-Range %q", res.StatusCode, res.Header.Get("Content-Range"))
		}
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
	if isErr, out := mcpResult(t, mcpCall(bot, "createRestore", map[string]any{"body": map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0}})); !isErr ||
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
	isErr, started := mcpResult(t, mcpCall(bot, "createRestore", map[string]any{"body": map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0}}))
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
	bot.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"upload_token": restToken, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0})

	// A part for a token that doesn't exist is refused.
	ghost := strings.Repeat("ab", 32)
	if r := bot.kit().Raw("POST", "/api/v1/backup-uploads?upload_token="+ghost, held[:10], "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 10-19/%d", len(held))); r.Code != http.StatusNotFound {
		t.Fatalf("unknown upload token: %d %s", r.Code, r.Body)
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

// backupBot opens a core in front of the supervisor at supURL and returns it with
// the dsn, the signed-in admin, and a client holding a backups:admin token.
func backupBot(t *testing.T, supURL string) (*App, string, *client, *client) {
	t.Helper()
	dsn := testDSN(t)
	passFile := filepath.Join(t.TempDir(), "backup_passphrase")
	if err := os.WriteFile(passFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		SupervisorURL: supURL, SupervisorSecret: supSecret, BackupPassphraseFile: passFile, NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() { srv.Close(); _ = app.Close() })
	admin := firstRun(t, srv.URL)
	bot := newClient(t, srv.URL)
	bot.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "backup bot", "scopes": []string{"backups:admin"}}).json, "secret")
	return app, dsn, admin, bot
}

// rawGet is a REST GET as bot with one header pair, keeping the response headers
// and any error reading the body.
func rawGet(t *testing.T, bot *client, path, name, value string) (*http.Response, []byte, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, bot.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bot.bearer)
	if name != "" {
		req.Header.Set(name, value)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res, body, err
}

// The old supervisor can serve a small range through one whole response. Large
// archives need a supervisor update, and a short transfer never returns bytes.
func TestBackupRangesFromAnOlderOrShortSupervisor(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	held := make([]byte, mcpBinaryLimit+1234)
	for i := range held {
		held[i] = byte(rng.Uint32())
	}
	heldID := "20261112T090000Z-0123456789abcdef"
	small := held[:4096]
	var mode atomic.Value
	mode.Store("old-small")
	rangeHdr := regexp.MustCompile(`^bytes=([0-9]+)-([0-9]*)$`)
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+supSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized", "message": "token"})
			return
		}
		current := mode.Load().(string)
		data := small
		if strings.HasPrefix(current, "old-large") {
			data = held
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/backups/"+heldID+"/archive" {
			w.Header().Set("Content-Type", "application/octet-stream")
			if strings.HasPrefix(current, "old-") {
				if current == "old-large-length" {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				if current == "old-short" {
					data = data[:len(data)/2]
				}
				_, _ = w.Write(data)
				return
			}
			// short: headers for the full answer, then half its bytes.
			start, end := 0, len(data)-1
			if m := rangeHdr.FindStringSubmatch(r.Header.Get("Range")); m != nil {
				start, _ = strconv.Atoi(m[1])
				if m[2] != "" {
					end, _ = strconv.Atoi(m[2])
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
				w.WriteHeader(http.StatusPartialContent)
			} else {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write(data[start : start+(end-start+1)/2])
			return
		}
		meta := map[string]any{"id": heldID, "created_at": "2026-11-12T09:00:00Z", "reason": "manual", "sha256": sha(data), "bytes": len(data), "files": true}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/backups/"+heldID:
			writeJSON(w, http.StatusOK, meta)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/restores/hold":
			writeJSON(w, http.StatusOK, map[string]bool{"hold": false})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/backups/"+heldID:
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": r.URL.Path})
		}
	}))
	defer supSrv.Close()
	app, _, admin, bot := backupBot(t, supSrv.URL)
	var read, archives atomic.Int64
	app.backups.client.Transport = backupDownloadTransport{read: &read, archives: &archives}
	rangeCall := func(rg string) (bool, map[string]any) {
		t.Helper()
		return mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID}, "headers": map[string]any{"Range": rg}}))
	}

	isErr, out := rangeCall("bytes=10-19")
	if isErr || out["content_range"] != "bytes 10-19/4096" || out["total_bytes"] != float64(len(small)) ||
		out["body_base64"] != base64.StdEncoding.EncodeToString(small[10:20]) {
		t.Fatalf("small range from an older supervisor: %v", out)
	}
	if n, requests := read.Load(), archives.Load(); n != int64(len(small)) || requests != 1 {
		t.Fatalf("small range used %d bytes over %d responses", n, requests)
	}
	if isErr, out := rangeCall("bytes=4096-"); !isErr || out["code"] != "range_not_satisfiable" {
		t.Fatalf("range past the end from an older supervisor: %v", out)
	}
	if rows := auditFields(t, admin, "backup", heldID); !strings.Contains(rows, `"new_value":"bytes 10-19/4096"`) {
		t.Fatalf("range from an older supervisor was not audited: %s", rows)
	}
	// A large archive from an older supervisor is read once into a kept copy.
	// Later ranges come from the copy, and the range that reaches the end
	// removes it.
	kept := app.backups.legacyCopyPath(heldID)
	for _, encoding := range []string{"old-large-length", "old-large-stream"} {
		mode.Store(encoding)
		read.Store(0)
		archives.Store(0)
		isErr, out := rangeCall("bytes=0-9")
		if isErr || out["content_range"] != fmt.Sprintf("bytes 0-9/%d", len(held)) ||
			out["body_base64"] != base64.StdEncoding.EncodeToString(held[:10]) {
			t.Fatalf("large range from an older supervisor (%s): %v", encoding, out)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("no kept copy (%s): %v", encoding, err)
		}
		isErr, out = rangeCall(fmt.Sprintf("bytes=%d-", mcpBinaryLimit))
		if isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[mcpBinaryLimit:]) {
			t.Fatalf("last range from the kept copy (%s): %v", encoding, out)
		}
		if n, requests := read.Load(), archives.Load(); n != int64(len(held)) || requests != 1 {
			t.Fatalf("two ranges (%s) read %d bytes over %d responses", encoding, n, requests)
		}
		if _, err := os.Stat(kept); !os.IsNotExist(err) {
			t.Fatalf("kept copy stayed after the last range (%s): %v", encoding, err)
		}
	}
	// A kept copy is locked read-only once it is saved: a finished backup
	// never changes. Damage below first makes the copy writable again, as only
	// a test or an outside hand could.
	const piece = storage.BlockSize
	damage := func(at int64) {
		t.Helper()
		if err := os.Chmod(kept, 0o600); err != nil {
			t.Fatal(err)
		}
		damaged, err := os.OpenFile(kept, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := damaged.WriteAt([]byte{held[at] ^ 0xff}, at); err != nil {
			t.Fatal(err)
		}
		if err := damaged.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// A kept copy that no longer matches the backup's SHA-256 is never served,
	// even at the same size. The core reads the archive again.
	mode.Store("old-large-stream")
	read.Store(0)
	archives.Store(0)
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	if st, err := os.Stat(kept); err != nil || st.Mode().Perm() != 0o400 {
		t.Fatalf("the kept copy is not locked read-only: %v, %v", st.Mode(), err)
	}
	damage(20)
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(kept, later, later); err != nil {
		t.Fatal(err)
	}
	isErr, out = rangeCall("bytes=20-29")
	if isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[20:30]) {
		t.Fatalf("range after the kept copy was damaged: %v", out)
	}
	if requests := archives.Load(); requests != 2 {
		t.Fatalf("a damaged copy was served: the archive was read %d times", requests)
	}
	if st, err := os.Stat(kept); err != nil || st.Mode().Perm() != 0o400 {
		t.Fatalf("the fetched-again copy is not locked read-only: %v", err)
	}
	if isErr, out := rangeCall(fmt.Sprintf("bytes=%d-", mcpBinaryLimit)); isErr {
		t.Fatalf("last range after a damaged copy: %v", out)
	}
	// A range that starts at byte 0 hashes the copy again, so damage that kept
	// the copy's size and time is not served from its start either.
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	before, err := os.Stat(kept)
	if err != nil {
		t.Fatal(err)
	}
	damage(20)
	if err := os.Chtimes(kept, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(kept); err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("damaged copy changed size or time: %v", err)
	}
	isErr, out = rangeCall("bytes=0-29")
	if isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[:30]) {
		t.Fatalf("range from byte 0 after same-size damage: %v", out)
	}
	if requests := archives.Load(); requests != 4 {
		t.Fatalf("a damaged copy was served from byte 0: the archive was read %d times", requests)
	}
	if isErr, out := rangeCall(fmt.Sprintf("bytes=%d-", mcpBinaryLimit)); isErr {
		t.Fatalf("last range after a damaged copy: %v", out)
	}
	// Later ranges read only the whole pieces that hold them from the copy, and
	// check each one. Serving a range never rewrites the copy's time; last use
	// goes in a marker beside it.
	var copyRead atomic.Int64
	app.backups.readCopy = func(n int) { copyRead.Add(int64(n)) }
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	checked, err := os.Stat(kept)
	if err != nil {
		t.Fatal(err)
	}
	archives.Store(0)
	for _, rg := range []struct{ first, last, read int64 }{
		{10, 19, piece},
		{5*piece + 7, 5*piece + 16, piece},
		{2*piece - 5, 2*piece + 4, 2 * piece},
	} {
		copyRead.Store(0)
		isErr, out := rangeCall(fmt.Sprintf("bytes=%d-%d", rg.first, rg.last))
		if isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[rg.first:rg.last+1]) {
			t.Fatalf("range %d-%d from the kept copy: %v", rg.first, rg.last, out)
		}
		if n := copyRead.Load(); n != rg.read {
			t.Fatalf("range %d-%d read %d bytes of the kept copy, want %d", rg.first, rg.last, n, rg.read)
		}
	}
	if requests := archives.Load(); requests != 0 {
		t.Fatalf("ranges from a checked copy read the archive %d times", requests)
	}
	if st, err := os.Stat(kept); err != nil || !st.ModTime().Equal(checked.ModTime()) {
		t.Fatalf("serving a range changed the kept copy's time: %v", err)
	}
	if _, err := os.Stat(kept + usedMarkerSuffix); err != nil {
		t.Fatalf("serving a range left no last-use marker: %v", err)
	}
	// After a restart, or once its checksums are dropped, the next range hashes
	// the whole copy again before it is served, without asking the supervisor.
	keptCopySums.ForgetIf(func(keptCopyKey) bool { return true })
	copyRead.Store(0)
	if isErr, out := rangeCall("bytes=30-39"); isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[30:40]) {
		t.Fatalf("range after the checksums were dropped: %v", out)
	}
	if n := copyRead.Load(); n != int64(len(held))+piece || archives.Load() != 0 {
		t.Fatalf("range after the checksums were dropped read %d bytes of the copy, %d archives", n, archives.Load())
	}

	// A change made to the open copy in place, with the same length, is caught
	// by the next range that covers the changed piece. Ranges in other pieces
	// are still served from checked pieces.
	system := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	serve := func(f *os.File, sums []storage.BlockSum, first, last int64) (*httptest.ResponseRecorder, bool, any) {
		t.Helper()
		served := httptest.NewRecorder()
		var ok bool
		var aborted any
		func() {
			defer func() { aborted = recover() }()
			ok = app.backups.serveCopyRange(served, httptest.NewRequest(http.MethodGet, "/", nil), system, heldID, f, kept, byteRange{first: first, last: last}, sums)
		}()
		return served, ok, aborted
	}
	inFlight, err := os.Open(kept)
	if err != nil {
		t.Fatal(err)
	}
	st, err := inFlight.Stat()
	if err != nil {
		t.Fatal(err)
	}
	sums, ok := keptCopySums.Get(copyKey(kept, st, sha(held)))
	if !ok {
		t.Fatal("no checksums kept for a checked copy")
	}
	damage(3*piece + 40)
	if served, ok, aborted := serve(inFlight, sums, 30, 39); !ok || aborted != nil || served.Code != http.StatusPartialContent || !bytes.Equal(served.Body.Bytes(), held[30:40]) {
		t.Fatalf("range away from the change: %v %v %d", ok, aborted, served.Code)
	}
	if served, ok, aborted := serve(inFlight, sums, 3*piece+1000, 3*piece+1009); ok || aborted != nil || served.Body.Len() != 0 {
		t.Fatalf("a changed piece was served: %v %v %d bytes", ok, aborted, served.Body.Len())
	}
	_ = inFlight.Close()
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("a changed copy stayed: %v", err)
	}
	// The same change through the download route: the copy is dropped and the
	// range comes from the supervisor again.
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	damage(3*piece + 40)
	archives.Store(0)
	isErr, out = rangeCall(fmt.Sprintf("bytes=%d-%d", 3*piece+30, 3*piece+49))
	if isErr || out["body_base64"] != base64.StdEncoding.EncodeToString(held[3*piece+30:3*piece+50]) {
		t.Fatalf("range over a changed piece: %v", out)
	}
	if requests := archives.Load(); requests != 1 {
		t.Fatalf("a changed copy was trusted: the archive was read %d times", requests)
	}
	// A change in a later piece of a range fails the stream before any byte of
	// that piece is sent.
	inFlight, err = os.Open(kept)
	if err != nil {
		t.Fatal(err)
	}
	if st, err = inFlight.Stat(); err != nil {
		t.Fatal(err)
	}
	if sums, ok = keptCopySums.Get(copyKey(kept, st, sha(held))); !ok {
		t.Fatal("no checksums kept for a checked copy")
	}
	damage(piece + 3)
	served, _, aborted := serve(inFlight, sums, piece-10, piece+9)
	_ = inFlight.Close()
	if aborted != http.ErrAbortHandler || !bytes.Equal(served.Body.Bytes(), held[piece-10:piece]) {
		t.Fatalf("range over a changed second piece: %v %v %d bytes", ok, aborted, served.Body.Len())
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("a copy changed mid-range stayed: %v", err)
	}
	if _, err := os.Stat(kept + usedMarkerSuffix); !os.IsNotExist(err) {
		t.Fatalf("the last-use marker stayed after the copy was dropped: %v", err)
	}
	app.backups.readCopy = nil
	// A range past the end is refused before any copy is saved.
	mode.Store("old-large-stream")
	if isErr, out := rangeCall(fmt.Sprintf("bytes=%d-", len(held))); !isErr || out["code"] != "range_not_satisfiable" {
		t.Fatalf("range past the end of a large archive from an older supervisor: %v", out)
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("a range past the end saved a copy: %v", err)
	}
	// A copy goes with its backup, and an unused copy goes on the hourly sweep
	// whether or not anyone downloads again.
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	admin.must(http.StatusNoContent, "DELETE", "/api/v1/backups/"+heldID, nil)
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("kept copy stayed after its backup was deleted: %v", err)
	}
	if isErr, out := rangeCall("bytes=0-9"); isErr {
		t.Fatalf("range that keeps a copy: %v", out)
	}
	if isErr, out := rangeCall("bytes=10-19"); isErr {
		t.Fatalf("range from the kept copy: %v", out)
	}
	// The sweep goes by last use: an old copy served from recently stays.
	old := time.Now().Add(-1000 * time.Hour)
	if err := os.Chtimes(kept, old, old); err != nil {
		t.Fatal(err)
	}
	app.backups.sweepLegacyCopies(context.Background())
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the sweep removed a copy used recently: %v", err)
	}
	if err := os.Chtimes(kept+usedMarkerSuffix, old, old); err != nil {
		t.Fatal(err)
	}
	app.backups.sweepLegacyCopies(context.Background())
	for _, path := range []string{kept, kept + usedMarkerSuffix} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("an unused copy stayed after the sweep (%s): %v", filepath.Base(path), err)
		}
	}

	mode.Store("old-short")
	if isErr, out := rangeCall("bytes=10-19"); !isErr || out["code"] != "response_incomplete" || out["body_base64"] != nil {
		t.Fatalf("small legacy range from a short archive: %v", out)
	}
	// A whole download from an older supervisor that sends no length is held to
	// the backup's recorded size, so a short archive never passes as whole.
	if res, body, err := rawGet(t, bot, "/api/v1/backups/"+heldID+"/download", "", ""); err == nil {
		t.Fatalf("short whole archive from an older supervisor over REST read whole: %d, %d bytes", res.StatusCode, len(body))
	}
	if isErr, out := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID}})); !isErr || out["body_base64"] != nil {
		t.Fatalf("short whole archive from an older supervisor over MCP: %v", out)
	}

	// Short supervisor stream: never a successful answer.
	mode.Store("short")
	if isErr, out := rangeCall("bytes=0-1023"); !isErr || out["code"] != "response_incomplete" || out["status"] != float64(http.StatusBadGateway) || out["body_base64"] != nil {
		t.Fatalf("short range over MCP: %v %v", isErr, out)
	}
	if res, body, err := rawGet(t, bot, "/api/v1/backups/"+heldID+"/download", "Range", "bytes=0-1023"); err == nil {
		t.Fatalf("short range over REST read whole: %d, %d bytes", res.StatusCode, len(body))
	}
	if res, body, err := rawGet(t, bot, "/api/v1/backups/"+heldID+"/download", "", ""); err == nil {
		t.Fatalf("short whole archive over REST read whole: %d, %d bytes", res.StatusCode, len(body))
	}
	if isErr, out := mcpResult(t, mcpCall(bot, "downloadBackup", map[string]any{"path": map[string]any{"backup_id": heldID}})); !isErr || out["code"] != "response_incomplete" || out["body_base64"] != nil {
		t.Fatalf("short whole archive over MCP: %v", out)
	}
}

type backupDownloadTransport struct {
	read, archives *atomic.Int64
}

func (t backupDownloadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && strings.HasSuffix(r.URL.Path, "/archive") {
		t.archives.Add(1)
		res.Body = countedArchiveBody{ReadCloser: res.Body, read: t.read}
	}
	return res, err
}

type countedArchiveBody struct {
	io.ReadCloser
	read *atomic.Int64
}

func (b countedArchiveBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func TestBackupUploadRestorableOnlyOnceAudited(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, dsn, admin, bot := backupBot(t, supSrv.URL)
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if first.Code != http.StatusCreated {
		t.Fatalf("first part: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")
	base := filepath.Join(app.backups.uploads, token)
	last := func() testkit.Resp { return sendBackupPart(bot, token, "bytes 3-5/6", "def") }
	restore := func(want int) {
		t.Helper()
		bot.must(want, "POST", "/api/v1/restores", map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0})
	}

	// A real filesystem error during rename must leave the complete part
	// available for retry and create a failed outcome with the cause.
	if err := os.Mkdir(base+publishingArchiveSuffix, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := last(); r.Code != http.StatusInternalServerError {
		t.Fatalf("failed rename: %d %s", r.Code, r.Body)
	}
	meta, err := readChunkMeta(base + ".part.json")
	if err != nil {
		t.Fatal(err)
	}
	rows := auditFields(t, admin, "backup_upload", meta.AuditID)
	if !strings.Contains(rows, `"field":"requested"`) || !strings.Contains(rows, `"field":"failed"`) ||
		!strings.Contains(rows, "rename archive:") || strings.Contains(rows, `"field":"uploaded"`) || strings.Contains(rows, token) {
		t.Fatalf("failed rename audit: %s", rows)
	}
	if part, err := os.ReadFile(base + ".part"); err != nil || string(part) != "abcdef" || meta.Offset != 6 {
		t.Fatalf("part after the failed rename: %q, offset %d, %v", part, meta.Offset, err)
	}
	restore(http.StatusUnprocessableEntity)
	if err := os.Remove(base + publishingArchiveSuffix); err != nil {
		t.Fatal(err)
	}

	// The outcome insert fails after rename. The archive is present, but
	// restore must still refuse it until a retry records the outcome.
	exec(`CREATE FUNCTION test_refuse_upload() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.entity = 'backup_upload' AND NEW.field = 'uploaded' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_refuse_upload BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION test_refuse_upload()`)
	if r := last(); r.Code != http.StatusInternalServerError {
		t.Fatalf("upload with outcome refused: %d %s", r.Code, r.Body)
	}
	exec(`DROP TRIGGER test_refuse_upload ON audit_log`)
	// The intent was saved before the transaction that failed, as it is when a
	// core stops between the rename and its commit.
	if rows := auditFields(t, admin, "backup_upload", meta.AuditID); strings.Count(rows, `"field":"requested"`) < len("ab") {
		t.Fatalf("intent after a rolled-back publish: %s", rows)
	}
	if data, err := os.ReadFile(base + publishingArchiveSuffix); err != nil || string(data) != "abcdef" {
		t.Fatalf("archive waiting for the outcome row: %q, %v", data, err)
	}
	// Only a committed upload carries the finished name an admin renames for
	// an older core.
	if _, err := os.Stat(base + uploadedArchiveSuffix); !os.IsNotExist(err) {
		t.Fatalf("pending archive has the finished name: %v", err)
	}
	restore(http.StatusUnprocessableEntity)
	if _, err := os.Stat(base + ".tgbk"); !os.IsNotExist(err) {
		t.Fatalf("pending archive is visible to an older core: %v", err)
	}

	// Repeating the last part reuses the renamed bytes and finishes the
	// outstanding audit outcome.
	if r := last(); r.Code != http.StatusOK || r.JSON["checksum"] != sha([]byte("abcdef")) || r.JSON["complete"] != true {
		t.Fatalf("last part retry: %d %s", r.Code, r.Body)
	}
	if rows := auditFields(t, admin, "backup_upload", meta.AuditID); strings.Count(rows, `"field":"uploaded"`) != 1 || !strings.Contains(rows, `"field":"requested"`) {
		t.Fatalf("successful upload audit: %s", rows)
	}
	if _, err := os.Stat(base + publishingArchiveSuffix); !os.IsNotExist(err) {
		t.Fatalf("committed archive kept its interim name: %v", err)
	}
	if data, err := os.ReadFile(base + uploadedArchiveSuffix); err != nil || string(data) != "abcdef" {
		t.Fatalf("committed archive: %q, %v", data, err)
	}
	restore(http.StatusCreated)
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if sup.uploadBody != "abcdef" {
		t.Fatalf("restore got %q", sup.uploadBody)
	}
}

// TestBackupUploadFinishedNameOnlyAfterCommit: an upload takes the finished
// name, the one an admin renames for an older core, only once its uploaded row
// has committed. A commit that fails after the publish leaves the archive under
// its interim name, which restore refuses and cleanup removes once idle. A
// committed upload whose rename was cut short is finished by cleanup or by
// restore.
func TestBackupUploadFinishedNameOnlyAfterCommit(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, dsn, _, bot := backupBot(t, supSrv.URL)
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(path string) bool {
		t.Helper()
		_, err := os.Stat(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	start := func() (string, string) {
		t.Helper()
		first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
		if first.Code != http.StatusCreated {
			t.Fatalf("first part: %d %s", first.Code, first.Body)
		}
		token := str(t, first.JSON, "upload_token")
		return token, filepath.Join(app.backups.uploads, token)
	}
	failCommits := func(send func() testkit.Resp) testkit.Resp {
		t.Helper()
		exec(`CREATE FUNCTION test_fail_uploaded() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN IF NEW.entity = 'backup_upload' AND NEW.field = 'uploaded' THEN
				RAISE EXCEPTION 'synthetic late failure'; END IF; RETURN NEW; END $$`)
		exec(`CREATE CONSTRAINT TRIGGER test_fail_uploaded AFTER INSERT ON audit_log DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_fail_uploaded()`)
		defer exec(`DROP FUNCTION test_fail_uploaded()`)
		defer exec(`DROP TRIGGER test_fail_uploaded ON audit_log`)
		return send()
	}

	// Chunked: the commit fails after the archive was moved.
	token, base := start()
	if r := failCommits(func() testkit.Resp { return sendBackupPart(bot, token, "bytes 3-5/6", "def") }); r.Code == http.StatusOK {
		t.Fatalf("last part whose commit failed: %d %s", r.Code, r.Body)
	}
	if exists(base + uploadedArchiveSuffix) {
		t.Fatal("an upload whose commit failed has the finished name")
	}
	if data, err := os.ReadFile(base + publishingArchiveSuffix); err != nil || string(data) != "abcdef" {
		t.Fatalf("archive under its interim name: %q, %v", data, err)
	}
	bot.must(http.StatusUnprocessableEntity, "POST", "/api/v1/restores", map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0})
	// Cleanup before the cutoff keeps the upload, so it can be sent again.
	app.backups.sweepHourly(ctx)
	if !exists(base+publishingArchiveSuffix) || exists(base+uploadedArchiveSuffix) {
		t.Fatal("cleanup changed an upload with no committed outcome before its time")
	}
	// The retry publishes from the interim name and finishes the rename.
	if r := sendBackupPart(bot, token, "bytes 3-5/6", "def"); r.Code != http.StatusOK || r.JSON["checksum"] != sha([]byte("abcdef")) {
		t.Fatalf("last part retry: %d %s", r.Code, r.Body)
	}
	if exists(base+publishingArchiveSuffix) || exists(base+".part.json") || !exists(base+uploadedArchiveSuffix) {
		t.Fatal("a committed upload kept its interim name or its sidecar")
	}

	// Whole: the commit fails, and idle cleanup removes the interim archive.
	whole := func() testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("jkl"),
			"Content-Type", "application/octet-stream")
	}
	before, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*"+publishingArchiveSuffix))
	if r := failCommits(whole); r.Code < http.StatusInternalServerError {
		t.Fatalf("whole upload whose commit failed: %d %s", r.Code, r.Body)
	}
	if names, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*"+uploadedArchiveSuffix)); len(names) != len("x") {
		t.Fatalf("finished archives after a failed whole upload: %v", names)
	}
	pending, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*"+publishingArchiveSuffix))
	if len(pending) != len(before)+len("x") {
		t.Fatalf("interim archives after a failed whole upload: %v", pending)
	}
	app.backups.sweepIdleChunks(ctx, time.Now().Add(time.Hour))
	if names, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*"+publishingArchiveSuffix)); len(names) != len("") {
		t.Fatalf("idle cleanup kept interim archives with no committed outcome: %v", names)
	}
	if !exists(base + uploadedArchiveSuffix) {
		t.Fatal("idle cleanup removed a committed upload")
	}

	// A committed upload whose core stopped before the rename: its sidecar
	// and interim name are still there.
	token, base = start()
	meta, err := readChunkMeta(base + ".part.json")
	if err != nil {
		t.Fatal(err)
	}
	if r := sendBackupPart(bot, token, "bytes 3-5/6", "def"); r.Code != http.StatusOK {
		t.Fatalf("last part: %d %s", r.Code, r.Body)
	}
	interrupt := func() {
		t.Helper()
		if err := os.Rename(base+uploadedArchiveSuffix, base+publishingArchiveSuffix); err != nil {
			t.Fatal(err)
		}
		meta.Offset, meta.Checksum, meta.Pending = meta.Total, sha([]byte("abcdef")), nil
		if err := saveChunkMeta(base+".part.json", meta); err != nil {
			t.Fatal(err)
		}
	}
	interrupt()
	app.backups.sweepHourly(ctx)
	if exists(base+publishingArchiveSuffix) || exists(base+".part.json") || !exists(base+uploadedArchiveSuffix) {
		t.Fatal("cleanup did not finish the rename of a committed upload")
	}
	interrupt()
	bot.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"upload_token": token, "passphrase": "synthetic-backup-passphrase", "warning_minutes": 0})
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if sup.uploadBody != "abcdef" {
		t.Fatalf("restore got %q", sup.uploadBody)
	}
}

func sendBackupPart(bot *client, token, header, body string) testkit.Resp {
	path := "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc"
	if token != "" {
		path = "/api/v1/backup-uploads?upload_token=" + token
	}
	return bot.kit().Raw("POST", path, []byte(body), "Content-Type", "application/octet-stream", "Content-Range", header)
}

func TestBackupUploadIdempotency(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	srv := httptest.NewServer(sup.handler(t))
	defer srv.Close()
	app, _, _, bot := backupBot(t, srv.URL)
	send := func(key, token, header, data string) (bool, map[string]any) {
		t.Helper()
		query := map[string]any{"backup_id": "20261101T000000Z-00000000000000cc"}
		if token != "" {
			query = map[string]any{"upload_token": token}
		}
		return mcpResult(t, mcpCall(bot, "createBackupUpload", map[string]any{
			"query": query, "idempotency_key": key,
			"headers": map[string]any{"Content-Range": header}, "body_base64": base64.StdEncoding.EncodeToString([]byte(data)),
		}))
	}
	isErr, first := send("first", "", "bytes 0-2/6", "abc")
	if isErr || first["complete"] != false {
		t.Fatalf("first chunk: %v", first)
	}
	token := str(t, first, "upload_token")
	if isErr, out := send("first", "", "bytes 0-2/6", "abc"); isErr || !reflect.DeepEqual(first, out) {
		t.Fatalf("first chunk replay: %v", out)
	}
	if parts, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*.part")); len(parts) != 1 {
		t.Fatalf("first chunk retry created %d uploads", len(parts))
	}
	if isErr, out := send("first", "", "bytes 0-2/6", "xyz"); !isErr || out["code"] != "idempotency_conflict" {
		t.Fatalf("same key with different bytes: %v", out)
	}
	if isErr, out := send("first", token, "bytes 3-5/6", "abc"); !isErr || out["code"] != "idempotency_conflict" {
		t.Fatalf("same key at a different offset: %v", out)
	}
	isErr, last := send("last", token, "bytes 3-5/6", "def")
	if isErr || last["checksum"] != sha([]byte("abcdef")) || last["complete"] != true {
		t.Fatalf("last chunk: %v", last)
	}
	if isErr, out := send("last", token, "bytes 3-5/6", "def"); isErr || !reflect.DeepEqual(last, out) {
		t.Fatalf("last chunk replay: %v", out)
	}
	if isErr, out := send("last", token, "bytes 3-5/6", "xyz"); !isErr || out["code"] != "idempotency_conflict" {
		t.Fatalf("last key reused with different bytes: %v", out)
	}
}

func TestBackupUploadLockAndResume(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	srv := httptest.NewServer(sup.handler(t))
	defer srv.Close()
	app, dsn, _, bot := backupBot(t, srv.URL)
	first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if first.Code != http.StatusCreated {
		t.Fatalf("first part: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")
	base := filepath.Join(app.backups.uploads, token)

	restarted, err := Open(context.Background(), Config{
		SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example",
		DataDir: dataDir(t, dsn), SupervisorURL: srv.URL, SupervisorSecret: supSecret,
		BackupPassphraseFile: app.backups.passFile, NoBackground: true, MailEvery: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restartSrv := httptest.NewServer(restarted.Handler())
	defer restartSrv.Close()
	other := newClient(t, restartSrv.URL)
	other.bearer = bot.bearer

	err = audit.WithTx(context.Background(), app.Pool, func(ctx context.Context) error {
		locked, err := app.backups.tryUploadLock(ctx, token)
		if err != nil || !locked {
			return fmt.Errorf("writer lock: %v, %w", locked, err)
		}
		// The first core appends the final bytes while holding the lock. A
		// second core with a separate pool cannot append or publish them.
		if err := writeChunk(base+".part", uploadChunk{Start: 3, End: 5}, stagedBody(t, t.TempDir(), "def")); err != nil {
			return err
		}
		if r := sendBackupPart(other, token, "bytes 3-5/6", "def"); r.Code != http.StatusConflict ||
			!strings.Contains(r.Body, "another chunk") {
			t.Errorf("other core during the write: %d %s", r.Code, r.Body)
		}
		meta, err := readChunkMeta(base + ".part.json")
		if err != nil {
			return err
		}
		meta.Offset, meta.LastFrom, meta.LastSHA = 6, 3, sha([]byte("def"))
		return saveChunkMeta(base+".part.json", meta)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the first writer exiting after the last offset was saved, before
	// publishing or replying. The other core can finish from the saved bytes.
	for _, name := range []string{base + uploadedArchiveSuffix, base + publishingArchiveSuffix} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("archive was published before finishing: %v", err)
		}
	}
	if r := sendBackupPart(other, token, "bytes 3-5/6", "xyz"); r.Code != http.StatusConflict {
		t.Fatalf("different final chunk on restart: %d %s", r.Code, r.Body)
	}
	if r := sendBackupPart(other, token, "bytes 3-5/6", "def"); r.Code != http.StatusOK || r.JSON["checksum"] != sha([]byte("abcdef")) {
		t.Fatalf("same final chunk on restart: %d %s", r.Code, r.Body)
	}
	if data, err := os.ReadFile(base + uploadedArchiveSuffix); err != nil || string(data) != "abcdef" {
		t.Fatalf("published archive: %q, %v", data, err)
	}
}

// TestBackupUploadFinishesWithOneConnection runs uploads on a pool of one
// connection. A request that holds its transaction while it waits for a
// second connection would hang here.
func TestBackupUploadFinishesWithOneConnection(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, _, admin, bot := backupBot(t, supSrv.URL)
	app.Pool.SetMaxOpenConns(len("x"))
	t.Cleanup(func() { app.Pool.SetMaxOpenConns(0) })

	// A first chunk sweeps old uploads, and a failed rename keeps its audit rows.
	first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if first.Code != http.StatusCreated {
		t.Fatalf("first part: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")
	base := filepath.Join(app.backups.uploads, token)
	if err := os.Mkdir(base+publishingArchiveSuffix, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := sendBackupPart(bot, token, "bytes 3-5/6", "def"); r.Code != http.StatusInternalServerError {
		t.Fatalf("failed rename: %d %s", r.Code, r.Body)
	}
	meta, err := readChunkMeta(base + ".part.json")
	if err != nil {
		t.Fatal(err)
	}
	if rows := auditFields(t, admin, "backup_upload", meta.AuditID); !strings.Contains(rows, `"field":"requested"`) || !strings.Contains(rows, `"field":"failed"`) {
		t.Fatalf("failed rename audit: %s", rows)
	}
	if err := os.Remove(base + publishingArchiveSuffix); err != nil {
		t.Fatal(err)
	}
	if r := sendBackupPart(bot, token, "bytes 3-5/6", "def"); r.Code != http.StatusOK || r.JSON["complete"] != true {
		t.Fatalf("last part: %d %s", r.Code, r.Body)
	}
	// The failed try moved the offset, so its part was audited. The retry that
	// finished moved nothing, so each part has one row.
	if rows := auditFields(t, admin, "backup_upload", meta.AuditID); strings.Count(rows, `"field":"received"`) != 2 ||
		!strings.Contains(rows, `"new_value":"bytes 3 to 5 of 6"`) {
		t.Fatalf("parts audited once each: %s", rows)
	}

	// A keyed chunk and a whole upload finish too.
	keyed := bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("ghi"),
		"Content-Type", "application/octet-stream", "Content-Range", "bytes 0-2/3", "Idempotency-Key", "one-connection")
	if keyed.Code != http.StatusCreated || keyed.JSON["complete"] != true {
		t.Fatalf("keyed upload: %d %s", keyed.Code, keyed.Body)
	}
	whole := bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("jkl"),
		"Content-Type", "application/octet-stream")
	if whole.Code != http.StatusCreated || whole.JSON["complete"] != true {
		t.Fatalf("whole upload: %d %s", whole.Code, whole.Body)
	}
}

// Every upload that publishes saves its intent before the publish, and a
// successful one keeps it beside the outcome: chunked, keyed and whole.
func TestBackupUploadSavesIntentBeforePublishing(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, dsn, _, bot := backupBot(t, supSrv.URL)
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	count := func(field string) int {
		t.Helper()
		var n int
		if err := super.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_log WHERE entity = 'backup_upload' AND field = $1`, field).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// pairs reports whether every uploaded row has a requested row for the same
	// upload, saved no later.
	pairs := func() bool {
		t.Helper()
		var orphans int
		if err := super.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_log u WHERE u.entity = 'backup_upload' AND u.field = 'uploaded'
			AND NOT EXISTS (SELECT 1 FROM audit_log r WHERE r.entity = 'backup_upload' AND r.field = 'requested' AND r.entity_id = u.entity_id AND r.created_at <= u.created_at)`).Scan(&orphans); err != nil {
			t.Fatal(err)
		}
		return orphans == 0
	}
	first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if first.Code != http.StatusCreated || count("requested") != 0 {
		t.Fatalf("a first part that doesn't finish saves no intent: %d %s", first.Code, first.Body)
	}
	if r := sendBackupPart(bot, str(t, first.JSON, "upload_token"), "bytes 3-5/6", "def"); r.Code != http.StatusOK || r.JSON["complete"] != true {
		t.Fatalf("last part: %d %s", r.Code, r.Body)
	}
	keyed := func() testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("ghi"),
			"Content-Type", "application/octet-stream", "Content-Range", "bytes 0-2/3", "Idempotency-Key", "intent-first")
	}
	if r := keyed(); r.Code != http.StatusCreated {
		t.Fatalf("keyed upload: %d %s", r.Code, r.Body)
	}
	whole := bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("jkl"),
		"Content-Type", "application/octet-stream")
	if whole.Code != http.StatusCreated {
		t.Fatalf("whole upload: %d %s", whole.Code, whole.Body)
	}
	if count("requested") != 3 || count("uploaded") != 3 || !pairs() {
		t.Fatalf("intents %d, outcomes %d, paired %v", count("requested"), count("uploaded"), pairs())
	}
	// A replay of a stored answer publishes nothing, so it saves no intent.
	if r := keyed(); r.Code != http.StatusCreated || count("requested") != 3 {
		t.Fatalf("keyed replay: %d %s, intents %d", r.Code, r.Body, count("requested"))
	}
	// Each part that moved an offset is audited once: two chunked parts and the
	// keyed one. The replay moved nothing, so it adds no row.
	if n := count("received"); n != 3 {
		t.Fatalf("received rows: %d", n)
	}

	// A whole upload whose intent can't be saved leaves no bytes behind.
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE OR REPLACE FUNCTION test_refuse_upload_intent() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.entity = 'backup_upload' AND NEW.field = 'requested' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_refuse_upload_intent BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION test_refuse_upload_intent()`)
	defer exec(`DROP TRIGGER IF EXISTS test_refuse_upload_intent ON audit_log`)
	staged := func() []string {
		t.Helper()
		names, err := filepath.Glob(filepath.Join(app.backups.uploads, "*.part*"))
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	before := staged()
	refused := bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("mno"),
		"Content-Type", "application/octet-stream")
	if refused.Code < http.StatusInternalServerError {
		t.Fatalf("whole upload with the intent refused: %d %s", refused.Code, refused.Body)
	}
	if after := staged(); len(after) != len(before) {
		t.Fatalf("a refused whole upload left its bytes: before %v, after %v", before, after)
	}
}

// TestBackupUploadAuditsAPartSavedBeforeACrash stops a part's audit row from
// committing after its bytes and offset are saved, as when a core stops
// between the two. The next request on the upload writes the missing row, and
// every part ends with exactly one row.
func TestBackupUploadAuditsAPartSavedBeforeACrash(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, dsn, admin, bot := backupBot(t, supSrv.URL)
	other := newClient(t, bot.base)
	other.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "second backup bot", "scopes": []string{"backups:admin"}}).json, "secret")
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// sender is the provenance of each received row with value, one per row.
	sender := func(value string) []string {
		t.Helper()
		rows, err := super.QueryContext(ctx, `SELECT reason FROM audit_log WHERE entity = 'backup_upload' AND field = 'received' AND new_value = $1`, value)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var reason string
			if err := rows.Scan(&reason); err != nil {
				t.Fatal(err)
			}
			out = append(out, reason)
		}
		return out
	}
	refuse := func() {
		exec(`CREATE FUNCTION test_refuse_received() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN IF NEW.entity = 'backup_upload' AND NEW.field = 'received' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
		exec(`CREATE TRIGGER test_refuse_received BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION test_refuse_received()`)
	}
	allow := func() {
		exec(`DROP TRIGGER test_refuse_received ON audit_log`)
		exec(`DROP FUNCTION test_refuse_received()`)
	}

	first := sendBackupPart(bot, "", "bytes 0-2/9", "abc")
	if first.Code != http.StatusCreated {
		t.Fatalf("first part: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")
	state := filepath.Join(app.backups.uploads, token+".part.json")
	botSender := sender("bytes 0 to 2 of 9")
	if len(botSender) != 1 || botSender[0] == "" {
		t.Fatalf("first part's row: %v", botSender)
	}

	refuse()
	if r := sendBackupPart(bot, token, "bytes 3-5/9", "def"); r.Code == http.StatusOK {
		t.Fatalf("part with its row refused: %d %s", r.Code, r.Body)
	}
	allow()
	meta, err := readChunkMeta(state)
	if err != nil {
		t.Fatal(err)
	}
	// The offset moved on disk, and the part is still pending with its sender.
	if meta.Offset != int64(len("abcdef")) || len(meta.Pending) != 1 || meta.Pending[0].Note != "bytes 3 to 5 of 9" || meta.Pending[0].By.TokenID.IsZero() {
		t.Fatalf("saved state after the refused row: offset %d, pending %+v", meta.Offset, meta.Pending)
	}
	if n := len(sender("bytes 3 to 5 of 9")); n != 0 {
		t.Fatalf("refused row committed %d times", n)
	}

	// Another bot sends the next part. The pending row is written under the
	// bot that sent the part, not the one whose request wrote it.
	if r := sendBackupPart(other, token, "bytes 6-8/9", "ghi"); r.Code != http.StatusOK || r.JSON["complete"] != true {
		t.Fatalf("last part: %d %s", r.Code, r.Body)
	}
	if got := sender("bytes 3 to 5 of 9"); !reflect.DeepEqual(got, botSender) {
		t.Fatalf("recovered row's sender %v, want %v", got, botSender)
	}
	if got := sender("bytes 6 to 8 of 9"); len(got) != 1 || got[0] == botSender[0] {
		t.Fatalf("second bot's row: %v", got)
	}
	for _, value := range []string{"bytes 0 to 2 of 9", "bytes 3 to 5 of 9", "bytes 6 to 8 of 9"} {
		if n := len(sender(value)); n != 1 {
			t.Fatalf("%q has %d rows", value, n)
		}
	}

	// A failed request writes its part's row itself once its transaction ends.
	second := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if second.Code != http.StatusCreated {
		t.Fatalf("second upload: %d %s", second.Code, second.Body)
	}
	token2 := str(t, second.JSON, "upload_token")
	exec(`CREATE FUNCTION test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.entity = 'backup_upload' AND NEW.field = 'received' AND NEW.new_value = 'bytes 3 to 5 of 6' THEN
			RAISE EXCEPTION 'synthetic late failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE CONSTRAINT TRIGGER test_fail_commit AFTER INSERT ON audit_log DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_fail_commit()`)
	r := sendBackupPart(bot, token2, "bytes 3-5/6", "def")
	exec(`DROP TRIGGER test_fail_commit ON audit_log`)
	exec(`DROP FUNCTION test_fail_commit()`)
	if r.Code == http.StatusOK {
		t.Fatalf("part whose commit failed: %d %s", r.Code, r.Body)
	}
	// The deferred trigger refused the recovery's commit too; the part is
	// still pending, so cleanup writes it, under its sender, before it
	// deletes the upload.
	if n := len(sender("bytes 3 to 5 of 6")); n != 0 {
		t.Fatalf("row committed %d times after a failed commit", n)
	}
	app.backups.sweepIdleChunks(ctx, time.Now().Add(time.Hour))
	if got := sender("bytes 3 to 5 of 6"); !reflect.DeepEqual(got, botSender) {
		t.Fatalf("swept row's sender %v, want %v", got, botSender)
	}
	if _, err := os.Stat(filepath.Join(app.backups.uploads, token2+".part.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("swept upload's state: %v", err)
	}
}

// TestBackupUploadSweptHourly clears an unfinished upload on the hourly
// sweep, with no new upload to start the cleanup.
func TestBackupUploadSweptHourly(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, _, _, bot := backupBot(t, supSrv.URL)
	first := sendBackupPart(bot, "", "bytes 0-2/6", "abc")
	if first.Code != http.StatusCreated {
		t.Fatalf("first part: %d %s", first.Code, first.Body)
	}
	base := filepath.Join(app.backups.uploads, str(t, first.JSON, "upload_token"))
	app.backups.sweepHourly(context.Background())
	if _, err := os.Stat(base + ".part"); err != nil {
		t.Fatalf("a fresh upload was swept: %v", err)
	}
	old := time.Now().Add(-25 * time.Hour)
	for _, name := range []string{base + ".part", base + ".part.json"} {
		if err := os.Chtimes(name, old, old); err != nil {
			t.Fatal(err)
		}
	}
	app.backups.sweepHourly(context.Background())
	for _, name := range []string{base + ".part", base + ".part.json"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("%s outlived the hourly sweep: %v", filepath.Base(name), err)
		}
	}
}
