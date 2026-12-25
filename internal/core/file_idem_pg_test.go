package core

import (
	"context"
	"fmt"
	"net/http"
	"testing"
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
// Idempotency-Key made from key and the step. stop, when it is not negative, is the
// number of requests sent before the save is interrupted. It returns the upload and the
// file the save has reached.
func (d *docs) keyedSave(c *client, key, matter, name, mediaType string, data []byte, stop int) (upload, file string) {
	d.t.Helper()
	sent := 0
	step := func(s saveStep, want int) (resp, bool) {
		d.t.Helper()
		if stop >= 0 && sent >= stop {
			return resp{}, false
		}
		sent++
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

	upload, file := d.keyedSave(d.staff, "save-1", matter, "letter.txt", "text/plain", data, -1)
	again, fileAgain := d.keyedSave(d.staff, "save-1", matter, "letter.txt", "text/plain", data, -1)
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
