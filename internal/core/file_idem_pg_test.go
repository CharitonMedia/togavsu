package core

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// saveStep is one request of a keyed file save.
type saveStep struct {
	name, method, path string
	json               map[string]any
	chunk              []byte
	rng                string
	key                string
}

// send sends the step as c with its Idempotency-Key.
func (s saveStep) send(c *client) resp {
	c.t.Helper()
	if s.chunk != nil {
		return c.raw(s.method, s.path, s.chunk, "Content-Type", "application/octet-stream", "Content-Range", s.rng, "Idempotency-Key", s.key)
	}
	return c.do(s.method, s.path, s.json, "Idempotency-Key", s.key)
}

// keyedSave is one file saved the way a module saves it: createFileUpload, a
// putFileChunk for each chunk, completeFileUpload and publishFile, each with an
// Idempotency-Key made from key and the step. left, when it is set, is the number of
// requests the client may still send before it is interrupted; each request sent takes
// one. It returns the upload and the file the save has reached.
func (d *docs) keyedSave(c *client, key, matter, name, mediaType string, data []byte, left *int) (upload, file string) {
	d.t.Helper()
	step := func(s saveStep, want int) (resp, bool) {
		d.t.Helper()
		if left != nil {
			if *left == 0 {
				return resp{}, false
			}
			*left--
		}
		r := s.send(c)
		if r.code != want {
			d.t.Fatalf("%s %s (key %s): %d %s", s.name, s.path, s.key, r.code, r.body)
		}
		return r, true
	}
	up, ok := step(saveStep{name: "createFileUpload", method: "POST", path: "/api/v1/file-uploads", key: key + "/create",
		json: map[string]any{"file_name": name, "matter_id": matter, "size_bytes": len(data), "media_type": mediaType, "sha256": sha(data)}}, http.StatusCreated)
	if !ok {
		return "", ""
	}
	upload = str(d.t, up.json, "id")
	chunk := int(num(d.t, up.json, "chunk_size_bytes"))
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		if _, ok := step(saveStep{name: "putFileChunk", method: "PUT", path: "/api/v1/file-uploads/" + upload, key: fmt.Sprintf("%s/chunk/%d", key, off),
			chunk: data[off:end], rng: fmt.Sprintf("bytes %d-%d/%d", off, end-1, len(data))}, http.StatusOK); !ok {
			return upload, ""
		}
	}
	if _, ok := step(saveStep{name: "completeFileUpload", method: "POST", path: "/api/v1/file-uploads/" + upload + "/complete", key: key + "/complete",
		json: map[string]any{}}, http.StatusOK); !ok {
		return upload, ""
	}
	pub, ok := step(saveStep{name: "publishFile", method: "POST", path: "/api/v1/files", key: key + "/publish",
		json: map[string]any{"upload_id": upload, "matter_id": matter, "name": name}}, http.StatusCreated)
	if !ok {
		return upload, ""
	}
	return upload, str(d.t, pub.json, "id")
}

// count is one number from the core's database.
func (d *docs) count(query string, args ...any) int {
	d.t.Helper()
	var n int
	if err := d.app.Pool.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

// TestFileSaveRepeatedWithTheSameKeysMakesOneFile repeats every request of a file save
// (createFileUpload, putFileChunk, completeFileUpload, publishFile) with the same
// Idempotency-Keys, as a client does after an interrupted save: the repeat gets the
// first save's upload and file, and the core holds one upload and one file.
func TestFileSaveRepeatedWithTheSameKeysMakesOneFile(t *testing.T) {
	d := newDocs(t)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.upload_chunk_bytes", map[string]any{"value": 16})
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	data := []byte("A synthetic letter saved twice by a client that lost its connection.\n")

	upload, file := d.keyedSave(d.staff, "save-1", matter, "letter.txt", "text/plain", data, nil)
	again, fileAgain := d.keyedSave(d.staff, "save-1", matter, "letter.txt", "text/plain", data, nil)
	if again != upload {
		t.Errorf("the repeated createFileUpload made upload %s, want the first upload %s", again, upload)
	}
	if fileAgain != file {
		t.Errorf("the repeated publishFile made file %s, want the first file %s", fileAgain, file)
	}
	if n := d.count(`SELECT count(*) FROM file_uploads WHERE matter_id = $1`, matter); n != 1 {
		t.Errorf("uploads on the matter = %d, want 1", n)
	}
	if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != 1 {
		t.Errorf("files on the matter = %d, want 1", n)
	}
	if code, got := d.download(d.staff, file, str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+file, nil).json, "current_version_id")); code != http.StatusOK || string(got) != string(data) {
		t.Errorf("download = %d %q, want the saved bytes", code, got)
	}
}

// idemRows is the number of stored answers whose operation starts with op.
func (d *docs) idemRows(op string) int {
	d.t.Helper()
	return d.count(`SELECT count(*) FROM core_idempotency WHERE operation LIKE $1`, op+"%")
}

// TestFileWriteKeyReusedWithAnotherBodyConflicts: the same Idempotency-Key with a
// different body is idempotency_conflict and changes nothing, for a JSON write and for
// an upload chunk with other bytes.
func TestFileWriteKeyReusedWithAnotherBodyConflicts(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	file := str(t, d.upload(d.staff, matter, "draft.txt", "text/plain", []byte("draft\n"), nil), "id")
	path := "/api/v1/files/" + file

	first := d.staff.do("POST", path+"/rename", map[string]any{"name": "first.txt"}, "Idempotency-Key", "rename-1")
	if first.code != http.StatusOK || first.json["name"] != "first.txt" {
		t.Fatalf("rename: %d %s", first.code, first.body)
	}
	other := d.staff.do("POST", path+"/rename", map[string]any{"name": "second.txt"}, "Idempotency-Key", "rename-1")
	if other.code != http.StatusConflict || other.json["code"] != "idempotency_conflict" {
		t.Fatalf("same key, another name = %d %s, want idempotency_conflict", other.code, other.body)
	}
	if got := d.staff.must(http.StatusOK, "GET", path, nil).json["name"]; got != "first.txt" {
		t.Fatalf("name after the conflict = %v, want first.txt", got)
	}
	// The same key on another file is another request.
	second := str(t, d.upload(d.staff, matter, "other.txt", "text/plain", []byte("other\n"), nil), "id")
	if r := d.staff.do("POST", "/api/v1/files/"+second+"/rename", map[string]any{"name": "second.txt"}, "Idempotency-Key", "rename-1"); r.code != http.StatusOK || r.json["name"] != "second.txt" {
		t.Fatalf("same key on another file: %d %s", r.code, r.body)
	}
	// A repeat changes nothing: the name set since stays, and no second audit row.
	d.staff.must(http.StatusOK, "POST", path+"/rename", map[string]any{"name": "later.txt"})
	again := d.staff.do("POST", path+"/rename", map[string]any{"name": "first.txt"}, "Idempotency-Key", "rename-1")
	if again.code != http.StatusOK || again.json["name"] != "first.txt" {
		t.Fatalf("repeat = %d %s, want the first answer", again.code, again.body)
	}
	if got := d.staff.must(http.StatusOK, "GET", path, nil).json["name"]; got != "later.txt" {
		t.Fatalf("name after the repeat = %v, want later.txt", got)
	}

	body := []byte("0123456789abcdef")
	up := d.staff.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": "c.bin", "matter_id": matter, "size_bytes": len(body), "media_type": "application/octet-stream"})
	chunk := "/api/v1/file-uploads/" + str(t, up.json, "id")
	put := func(b []byte) resp {
		return d.staff.raw("PUT", chunk, b, "Content-Type", "application/octet-stream", "Content-Range", "bytes 0-15/16", "Idempotency-Key", "chunk-1")
	}
	if r := put(body); r.code != http.StatusOK || num(t, r.json, "next_offset") != 16 {
		t.Fatalf("chunk: %d %s", r.code, r.body)
	}
	if r := put([]byte("ffffffffffffffff")); r.code != http.StatusConflict || r.json["code"] != "idempotency_conflict" {
		t.Fatalf("same key, other bytes = %d %s, want idempotency_conflict", r.code, r.body)
	}
	if r := put(body); r.code != http.StatusOK || num(t, r.json, "next_offset") != 16 {
		t.Fatalf("repeated chunk: %d %s", r.code, r.body)
	}
	if r := d.staff.do("POST", chunk+"/complete", map[string]any{}, "Idempotency-Key", strings.Repeat("k", 201)); r.code != http.StatusBadRequest {
		t.Fatalf("a 201-character key = %d %s, want 400", r.code, r.body)
	}
	done := d.staff.must(http.StatusOK, "POST", chunk+"/complete", map[string]any{})
	if done.json["sha256"] != sha(body) {
		t.Fatalf("completed sha256 = %v, want the first chunk's bytes", done.json["sha256"])
	}
}

// TestFileWriteRepeatChecksAccessAgain: a caller who can no longer reach the file gets
// the refusal a new request would get, not the stored answer. A module's own token
// cannot read an attorney-only file, so the file its save made is hidden from it once
// an attorney marks it attorney-only.
func TestFileWriteRepeatChecksAccessAgain(t *testing.T) {
	x := newExt(t)
	d := x.docs
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	mod := x.emailModule(matter)
	data := []byte("A synthetic letter.\n")
	_, file := d.keyedSave(mod, "save-1", matter, "letter.txt", "text/plain", data, nil)
	path := "/api/v1/files/" + file
	mark := func() resp {
		return mod.do("POST", path+"/status", map[string]any{"status": "final"}, "Idempotency-Key", "status-1")
	}
	if r := mark(); r.code != http.StatusOK || r.json["status"] != "final" {
		t.Fatalf("markFileStatus: %d %s", r.code, r.body)
	}
	if r := mark(); r.code != http.StatusOK || r.json["id"] != file {
		t.Fatalf("repeated markFileStatus with access: %d %s", r.code, r.body)
	}
	d.atty.must(http.StatusOK, "PATCH", path, map[string]any{"attorney_only": true})

	if r := mark(); r.code != http.StatusNotFound || strings.Contains(r.body, file) {
		t.Fatalf("repeated markFileStatus after losing access = %d %s, want 404 and no file", r.code, r.body)
	}
	if up, f := d.keyedSaveAllowing(mod, "save-1", matter, "letter.txt", "text/plain", data); up != "refused" {
		t.Fatalf("repeated publishFile after losing access answered file %s, want 404", f)
	}
	if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != 1 {
		t.Fatalf("files on the matter = %d, want 1", n)
	}
	// Access back: the repeat gets the first answer again.
	d.atty.must(http.StatusOK, "PATCH", path, map[string]any{"attorney_only": false})
	if _, again := d.keyedSave(mod, "save-1", matter, "letter.txt", "text/plain", data, nil); again != file {
		t.Fatalf("repeated save = file %s, want %s", again, file)
	}
}

// keyedSaveAllowing is keyedSave for a save whose publishFile may be refused with 404:
// it then returns "refused" as the upload.
func (d *docs) keyedSaveAllowing(c *client, key, matter, name, mediaType string, data []byte) (upload, file string) {
	d.t.Helper()
	up := c.do("POST", "/api/v1/file-uploads", map[string]any{"file_name": name, "matter_id": matter, "size_bytes": len(data), "media_type": mediaType, "sha256": sha(data)},
		"Idempotency-Key", key+"/create")
	if up.code != http.StatusCreated {
		d.t.Fatalf("createFileUpload: %d %s", up.code, up.body)
	}
	upload = str(d.t, up.json, "id")
	pub := c.do("POST", "/api/v1/files", map[string]any{"upload_id": upload, "matter_id": matter, "name": name}, "Idempotency-Key", key+"/publish")
	switch pub.code {
	case http.StatusNotFound:
		return "refused", ""
	case http.StatusCreated:
		return upload, str(d.t, pub.json, "id")
	}
	d.t.Fatalf("publishFile: %d %s", pub.code, pub.body)
	return "", ""
}

// TestFileWritesAtOnceMakeOneRecord: identical keyed requests sent together all get one
// answer, and the core holds one upload, one counted chunk and one stored answer each.
func TestFileWritesAtOnceMakeOneRecord(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	body := []byte("0123456789abcdef")
	const callers = 6
	together := func(send func() resp) []resp {
		out := make([]resp, callers)
		var wg sync.WaitGroup
		for i := range out {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out[i] = send()
			}()
		}
		wg.Wait()
		return out
	}
	one := func(what string, want int, rs []resp, field string) string {
		t.Helper()
		for _, r := range rs {
			if r.code != want {
				t.Fatalf("%s: %d %s", what, r.code, r.body)
			}
			if got, first := fmt.Sprint(r.json[field]), fmt.Sprint(rs[0].json[field]); got != first {
				t.Fatalf("%s answered %s %s and %s", what, field, first, got)
			}
		}
		return fmt.Sprint(rs[0].json[field])
	}
	upload := one("createFileUpload", http.StatusCreated, together(func() resp {
		return d.staff.do("POST", "/api/v1/file-uploads", map[string]any{"file_name": "c.bin", "matter_id": matter, "size_bytes": len(body), "media_type": "application/octet-stream"},
			"Idempotency-Key", "at-once/create")
	}), "id")
	one("putFileChunk", http.StatusOK, together(func() resp {
		return d.staff.raw("PUT", "/api/v1/file-uploads/"+upload, body, "Content-Type", "application/octet-stream", "Content-Range", "bytes 0-15/16", "Idempotency-Key", "at-once/chunk")
	}), "next_offset")
	one("completeFileUpload", http.StatusOK, together(func() resp {
		return d.staff.do("POST", "/api/v1/file-uploads/"+upload+"/complete", map[string]any{}, "Idempotency-Key", "at-once/complete")
	}), "sha256")
	file := one("publishFile", http.StatusCreated, together(func() resp {
		return d.staff.do("POST", "/api/v1/files", map[string]any{"upload_id": upload}, "Idempotency-Key", "at-once/publish")
	}), "id")
	if n := d.count(`SELECT count(*) FROM file_uploads WHERE matter_id = $1`, matter); n != 1 {
		t.Errorf("uploads = %d, want 1", n)
	}
	if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != 1 {
		t.Errorf("files = %d, want 1", n)
	}
	if n := d.count(`SELECT count(*) FROM file_versions WHERE file_id = $1`, file); n != 1 {
		t.Errorf("versions = %d, want 1", n)
	}
	for _, op := range []string{"createFileUpload", "putFileChunk/" + upload, "completeFileUpload/" + upload, "publishFile"} {
		if n := d.idemRows(op); n != 1 {
			t.Errorf("stored answers for %s = %d, want 1", op, n)
		}
	}
}

// TestFileUploadReplayedAfterPublishStillFinishes: a client that repeats
// createFileUpload after its file was published gets the first upload back, and the
// steps it then sends under keys the core has never seen all succeed and end at that
// file.
func TestFileUploadReplayedAfterPublishStillFinishes(t *testing.T) {
	d := newDocs(t)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.upload_chunk_bytes", map[string]any{"value": 16})
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	data := []byte("A synthetic letter whose save finished before the client heard.\n")
	upload, file := d.keyedSave(d.staff, "save-1", matter, "letter.txt", "text/plain", data, nil)

	up := d.staff.do("POST", "/api/v1/file-uploads", map[string]any{"file_name": "letter.txt", "matter_id": matter, "size_bytes": len(data), "media_type": "text/plain", "sha256": sha(data)},
		"Idempotency-Key", "save-1/create")
	if up.code != http.StatusCreated || up.json["id"] != upload {
		t.Fatalf("repeated createFileUpload: %d %s", up.code, up.body)
	}
	for off := 0; off < len(data); off += 16 {
		end := min(off+16, len(data))
		r := d.staff.raw("PUT", "/api/v1/file-uploads/"+upload, data[off:end], "Content-Type", "application/octet-stream",
			"Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, end-1, len(data)), "Idempotency-Key", fmt.Sprintf("second-try/chunk/%d", off))
		if r.code != http.StatusOK || num(t, r.json, "next_offset") != int64(len(data)) || r.json["file_id"] != file {
			t.Fatalf("chunk at %d of the published upload: %d %s", off, r.code, r.body)
		}
	}
	if r := d.staff.do("POST", "/api/v1/file-uploads/"+upload+"/complete", map[string]any{}, "Idempotency-Key", "second-try/complete"); r.code != http.StatusOK || r.json["status"] != "published" {
		t.Fatalf("complete of the published upload: %d %s", r.code, r.body)
	}
	pub := d.staff.do("POST", "/api/v1/files", map[string]any{"upload_id": upload, "matter_id": matter, "name": "letter.txt"}, "Idempotency-Key", "second-try/publish")
	if pub.code != http.StatusCreated || pub.json["id"] != file {
		t.Fatalf("publish of the published upload: %d %s, want file %s", pub.code, pub.body, file)
	}
	if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != 1 {
		t.Fatalf("files on the matter = %d, want 1", n)
	}
	// Without a key a chunk for a finished upload is refused, as before.
	if r := d.staff.raw("PUT", "/api/v1/file-uploads/"+upload, data[:16], "Content-Type", "application/octet-stream", "Content-Range", fmt.Sprintf("bytes 0-15/%d", len(data))); r.code != http.StatusConflict {
		t.Fatalf("chunk with no key for a published upload = %d %s, want 409", r.code, r.body)
	}
}

// TestFileChunkWithKeyStreamsOutsideATransaction: while a keyed chunk's bytes are still
// arriving the upload's row is not locked, and what is stored for the key is the
// range and a hash, not the bytes.
func TestFileChunkWithKeyStreamsOutsideATransaction(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	body := []byte("SYNTHETIC-CHUNK-BYTES-0123456789")
	bot := d.token(map[string]any{"name": "chunk sender", "owner_user_id": d.staffID, "scopes": []string{"files:read", "files:write"}})
	up := bot.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": "c.bin", "matter_id": matter, "size_bytes": len(body), "media_type": "application/octet-stream"})
	upload := str(t, up.json, "id")

	send := func(key string) (write func([]byte), finish func() (int, string)) {
		pr, pw := io.Pipe()
		req, err := http.NewRequest("PUT", d.srv.URL+"/api/v1/file-uploads/"+upload, pr)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = int64(len(body))
		req.Header.Set("Authorization", "Bearer "+bot.bearer)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		type answer struct {
			code int
			body string
		}
		got := make(chan answer, 1)
		go func() {
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				got <- answer{0, err.Error()}
				return
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			got <- answer{res.StatusCode, string(b)}
		}()
		return func(b []byte) { _, _ = pw.Write(b) }, func() (int, string) {
			_ = pw.Close()
			a := <-got
			return a.code, a.body
		}
	}
	// rowFree reports whether another connection can lock the upload's row now.
	rowFree := func() bool {
		ctx := context.Background()
		tx, err := d.app.Pool.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		var id string
		return tx.QueryRowContext(ctx, `SELECT id FROM file_uploads WHERE id = $1 FOR UPDATE NOWAIT`, upload).Scan(&id) == nil
	}
	// halfway waits until the first half of the chunk is on the staged file.
	staged := filepath.Join(d.cfg.DataDir, "staging", upload+".part")
	halfway := func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if b, err := os.ReadFile(staged); err == nil && len(b) >= len(body)/2 {
				return
			}
		}
		t.Fatal("the first half of the chunk never reached the staged file")
	}

	write, finish := send("stream-1")
	write(body[:len(body)/2])
	halfway()
	if !rowFree() {
		t.Error("the upload's row is locked while a keyed chunk is still arriving")
	}
	write(body[len(body)/2:])
	if code, answer := finish(); code != http.StatusOK {
		t.Fatalf("keyed chunk: %d %s", code, answer)
	}
	if n := d.count(`SELECT count(*) FROM core_idempotency WHERE operation = $1 AND (response LIKE $2 OR request_hash LIKE $2)`, "putFileChunk/"+upload, "%SYNTHETIC-CHUNK%"); n != 0 {
		t.Error("the stored answer holds the chunk's bytes")
	}
	if n := d.idemRows("putFileChunk/" + upload); n != 1 {
		t.Errorf("stored answers for the chunk = %d, want 1", n)
	}
	if r := bot.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+upload+"/complete", map[string]any{}); r.json["sha256"] != sha(body) {
		t.Fatalf("completed sha256 = %v", r.json["sha256"])
	}
}

// TestFileChunkKeysAreFreeAfterAMismatch: when completeFileUpload discards bytes that
// do not match the declared SHA-256, the refusal is not kept for the key and the
// chunk keys work again, so the same save can send the right bytes and finish.
func TestFileChunkKeysAreFreeAfterAMismatch(t *testing.T) {
	t.Run("complete with a key", func(t *testing.T) { chunkKeysFreeAfterMismatch(t, true) })
	// The chunks were sent with keys and the completion that discards them was not.
	t.Run("complete with no key", func(t *testing.T) { chunkKeysFreeAfterMismatch(t, false) })
}

func chunkKeysFreeAfterMismatch(t *testing.T, keyedComplete bool) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	good, bad := []byte("0123456789abcdef"), []byte("0123456789abcdeX")
	up := d.staff.do("POST", "/api/v1/file-uploads", map[string]any{"file_name": "c.bin", "matter_id": matter, "size_bytes": len(good), "media_type": "application/octet-stream", "sha256": sha(good)},
		"Idempotency-Key", "mismatch/create")
	if up.code != http.StatusCreated {
		t.Fatalf("create: %d %s", up.code, up.body)
	}
	path := "/api/v1/file-uploads/" + str(t, up.json, "id")
	put := func(b []byte) resp {
		return d.staff.raw("PUT", path, b, "Content-Type", "application/octet-stream", "Content-Range", "bytes 0-15/16", "Idempotency-Key", "mismatch/chunk")
	}
	complete := func() resp {
		if !keyedComplete {
			return d.staff.do("POST", path+"/complete", map[string]any{})
		}
		return d.staff.do("POST", path+"/complete", map[string]any{}, "Idempotency-Key", "mismatch/complete")
	}
	if r := put(bad); r.code != http.StatusOK {
		t.Fatalf("damaged chunk: %d %s", r.code, r.body)
	}
	if r := complete(); r.code != http.StatusConflict || r.json["code"] != "conflict" || !strings.Contains(r.body, "byte 0") {
		t.Fatalf("complete with damaged bytes = %d %s, want the send-again refusal", r.code, r.body)
	}
	if got := d.staff.must(http.StatusOK, "GET", path, nil); num(t, got.json, "next_offset") != 0 {
		t.Fatalf("after the mismatch next_offset = %v, want 0", got.json["next_offset"])
	}
	if r := put(good); r.code != http.StatusOK || num(t, r.json, "next_offset") != 16 {
		t.Fatalf("the right bytes under the same chunk key: %d %s", r.code, r.body)
	}
	if r := complete(); r.code != http.StatusOK || r.json["status"] != "staged" || r.json["sha256"] != sha(good) {
		t.Fatalf("complete with the right bytes: %d %s", r.code, r.body)
	}
	if r := complete(); r.code != http.StatusOK || r.json["status"] != "staged" {
		t.Fatalf("repeated complete: %d %s", r.code, r.body)
	}
}

// TestFileWritesWithNoKeyAreUnchanged: without the header every request is its own
// write and nothing is stored.
func TestFileWritesWithNoKeyAreUnchanged(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	before := d.idemRows("")
	a := str(t, d.upload(d.staff, matter, "same.txt", "text/plain", []byte("same\n"), nil), "id")
	b := str(t, d.upload(d.staff, matter, "same.txt", "text/plain", []byte("same\n"), nil), "id")
	if a == b {
		t.Fatal("two saves with no key made one file")
	}
	if n := d.count(`SELECT count(*) FROM file_uploads WHERE matter_id = $1`, matter); n != 2 {
		t.Errorf("uploads = %d, want 2", n)
	}
	if after := d.idemRows(""); after != before {
		t.Errorf("stored answers went from %d to %d with no key sent", before, after)
	}
}

// emailManifest is a mail module that files each message it reads.
func emailManifest(id string) string {
	return `id: ` + id + `
name: Synthetic Email ` + id + `
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/` + id + `
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
permissions:
  - scope: files:read
  - scope: files:write
`
}

// emailModule installs the mail module and returns a client with its own token, which
// holds a publication grant for matter.
func (x *ext) emailModule(matter string) *client {
	x.t.Helper()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("email", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(emailManifest("email")))); problem != "" {
		x.t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("email")
	mod := newClient(x.t, x.srv.URL)
	mod.bearer = x.rt.Last("email").Secrets["togavsu_api_token"]
	mod.must(http.StatusCreated, "POST", "/api/v1/files/publication-grants", map[string]any{"assignment": "matter", "matter_id": matter, "source": "importer"})
	return mod
}

// TestEmailFilingInterruptedAfterEveryStepFilesEachPartOnce files one message the way
// a mail module does, with its own token: the HTML copy, the original message and each
// attachment are saved in turn (createFileUpload, putFileChunk, completeFileUpload,
// publishFile), and each attachment is linked to the HTML copy (createFileLink). Every
// request carries an Idempotency-Key made from the message and the step. The filing is
// cut off after one request, started again and cut off after two, and so on until it
// finishes, then run once more. The matter ends with one HTML copy, one original and
// one of each attachment, and one link per attachment.
func TestEmailFilingInterruptedAfterEveryStepFilesEachPartOnce(t *testing.T) {
	x := newExt(t)
	d := x.docs
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.upload_chunk_bytes", map[string]any{"value": 64})
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	mod := x.emailModule(matter)

	type part struct {
		name, media string
		data        []byte
		attachment  bool
	}
	parts := []part{
		{"message-0001.html", "text/html", []byte("<html><body><p>Synthetic message about the hearing on the motion.</p><p>Two attachments follow.</p></body></html>\n"), false},
		{"message-0001.eml", "message/rfc822", []byte("From: sender@client.example\r\nTo: firm@firm.example\r\nSubject: Synthetic hearing notice\r\nMessage-ID: <synthetic-0001@client.example>\r\n\r\nSynthetic message about the hearing on the motion.\r\n"), false},
		{"notice.pdf", "application/pdf", []byte("%PDF-1.4 synthetic notice of hearing, long enough to need more than one chunk of sixty-four bytes.\n"), true},
		{"exhibit.txt", "text/plain", []byte("Synthetic exhibit A.\n"), true},
	}
	const message = "mail/synthetic-0001"
	// file runs the filing until it finishes or the client has no requests left, and
	// reports whether it finished.
	file := func(left *int) bool {
		var html string
		for _, p := range parts {
			_, id := d.keyedSave(mod, message+"/"+p.name, matter, p.name, p.media, p.data, left)
			if id == "" {
				return false
			}
			if !p.attachment {
				if html == "" {
					html = id
				}
				continue
			}
			if left != nil {
				if *left == 0 {
					return false
				}
				*left--
			}
			if r := mod.do("POST", "/api/v1/files/"+html+"/links", map[string]any{"to_file_id": id, "relationship": "attachment"},
				"Idempotency-Key", message+"/"+p.name+"/link"); r.code != http.StatusCreated {
				t.Fatalf("link %s: %d %s", p.name, r.code, r.body)
			}
		}
		return true
	}
	tries := 0
	for budget := 1; ; budget++ {
		left := budget
		tries++
		if file(&left) {
			break
		}
		if budget > 100 {
			t.Fatal("the filing never finished")
		}
	}
	if tries < 20 {
		t.Fatalf("the filing finished after %d tries; it should be cut off after every request", tries)
	}
	if !file(nil) {
		t.Fatal("the last whole run did not finish")
	}

	for _, p := range parts {
		if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1 AND name = $2`, matter, p.name); n != 1 {
			t.Errorf("files named %s = %d, want 1", p.name, n)
		}
		if n := d.count(`SELECT count(*) FROM file_uploads WHERE matter_id = $1 AND file_name = $2`, matter, p.name); n != 1 {
			t.Errorf("uploads of %s = %d, want 1", p.name, n)
		}
	}
	if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != len(parts) {
		t.Errorf("files on the matter = %d, want %d", n, len(parts))
	}
	if n := d.count(`SELECT count(*) FROM file_versions v JOIN files f ON f.id = v.file_id WHERE f.matter_id = $1`, matter); n != len(parts) {
		t.Errorf("versions on the matter = %d, want %d", n, len(parts))
	}
	if n := d.count(`SELECT count(*) FROM file_links l JOIN files f ON f.id = l.from_file_id WHERE f.matter_id = $1`, matter); n != 2 {
		t.Errorf("attachment links = %d, want 2", n)
	}
	list := d.admin.must(http.StatusOK, "GET", "/api/v1/files?matter_id="+matter, nil)
	rows, _ := list.json["data"].([]any)
	for _, p := range parts {
		for _, row := range rows {
			f, _ := row.(map[string]any)
			if f["name"] != p.name {
				continue
			}
			if code, got := d.download(d.admin, fmt.Sprint(f["id"]), fmt.Sprint(f["current_version_id"])); code != http.StatusOK || string(got) != string(p.data) {
				t.Errorf("%s downloads as %d %q", p.name, code, got)
			}
		}
	}
}

// staged is an upload of data on the matter that is complete and not yet published.
func (d *docs) staged(c *client, matter, name string, data []byte) string {
	d.t.Helper()
	up := c.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": name, "matter_id": matter, "size_bytes": len(data), "media_type": "text/plain", "sha256": sha(data)})
	upload := str(d.t, up.json, "id")
	if r := c.raw("PUT", "/api/v1/file-uploads/"+upload, data, "Content-Type", "application/octet-stream", "Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data))); r.code != http.StatusOK {
		d.t.Fatalf("chunk: %d %s", r.code, r.body)
	}
	c.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+upload+"/complete", map[string]any{})
	return upload
}

// publishRaceRounds is how many uploads each race test publishes twice at once. One
// round does not always interleave the two publishes.
const publishRaceRounds = 12

// bothAtOnce sends the same request twice together, once under each key; an empty key
// sends no Idempotency-Key. Both must answer 201 with the same id, which it returns.
func (d *docs) bothAtOnce(method, path string, body map[string]any, keys [2]string) string {
	d.t.Helper()
	var out [2]resp
	var wg sync.WaitGroup
	for i, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if key == "" {
				out[i] = d.staff.do(method, path, body)
				return
			}
			out[i] = d.staff.do(method, path, body, "Idempotency-Key", key)
		}()
	}
	wg.Wait()
	for i, r := range out {
		if r.code != http.StatusCreated {
			d.t.Fatalf("%s %s with key %q: %d %s", method, path, keys[i], r.code, r.body)
		}
	}
	first, second := str(d.t, out[0].json, "id"), str(d.t, out[1].json, "id")
	if first != second {
		d.t.Fatalf("%s %s answered %s under key %q and %s under key %q", method, path, first, keys[0], second, keys[1])
	}
	return first
}

// publishRaceKeys are the pairs of callers that publish one upload at once: two
// different keys, and one key against no key.
func publishRaceKeys(round int) map[string][2]string {
	return map[string][2]string{
		"two keys":         {fmt.Sprintf("race-%d/a", round), fmt.Sprintf("race-%d/b", round)},
		"a key and no key": {fmt.Sprintf("race-%d/c", round), ""},
		"no key and a key": {"", fmt.Sprintf("race-%d/d", round)},
	}
}

// TestPublishFileOfOneUploadAtOnceMakesOneReadableFile: one staged upload published by
// two requests at once, at least one of them with an Idempotency-Key, makes one file
// with one version whose bytes download, and both requests get that file.
func TestPublishFileOfOneUploadAtOnceMakesOneReadableFile(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	files := 0
	for round := range publishRaceRounds {
		for name, keys := range publishRaceKeys(round) {
			data := []byte(fmt.Sprintf("A synthetic letter published twice at once, round %d, %s.\n", round, name))
			upload := d.staged(d.staff, matter, "letter.txt", data)
			file := d.bothAtOnce("POST", "/api/v1/files", map[string]any{"upload_id": upload, "matter_id": matter, "name": "letter.txt"}, keys)
			files++
			if n := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); n != files {
				t.Fatalf("round %d, %s: files on the matter = %d, want %d", round, name, n, files)
			}
			if n := d.count(`SELECT count(*) FROM file_versions WHERE file_id = $1`, file); n != 1 {
				t.Fatalf("round %d, %s: versions of the file = %d, want 1", round, name, n)
			}
			version := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+file, nil).json, "current_version_id")
			if code, got := d.download(d.staff, file, version); code != http.StatusOK || string(got) != string(data) {
				t.Fatalf("round %d, %s: download = %d %q, want the published bytes", round, name, code, got)
			}
		}
	}
}

// TestAddFileVersionOfOneUploadAtOnceMakesOneReadableVersion is the same race on
// addFileVersion: one new version whose bytes download, and both requests get it.
func TestAddFileVersionOfOneUploadAtOnceMakesOneReadableVersion(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	file := str(t, d.upload(d.staff, matter, "letter.txt", "text/plain", []byte("The first version.\n"), nil), "id")
	versions := 1
	for round := range publishRaceRounds {
		for name, keys := range publishRaceKeys(round) {
			data := []byte(fmt.Sprintf("A synthetic version added twice at once, round %d, %s.\n", round, name))
			upload := d.staged(d.staff, matter, "letter.txt", data)
			version := d.bothAtOnce("POST", "/api/v1/files/"+file+"/versions", map[string]any{"upload_id": upload}, keys)
			versions++
			if n := d.count(`SELECT count(*) FROM file_versions WHERE file_id = $1`, file); n != versions {
				t.Fatalf("round %d, %s: versions of the file = %d, want %d", round, name, n, versions)
			}
			if code, got := d.download(d.staff, file, version); code != http.StatusOK || string(got) != string(data) {
				t.Fatalf("round %d, %s: download = %d %q, want the added bytes", round, name, code, got)
			}
		}
	}
}
