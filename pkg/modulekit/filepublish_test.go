package modulekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestPublishFileRecord is REC-01 for the kit: PublishFile stages the bytes in the
// chunks the core asks for, completes the upload and publishes it with "record": true
// when Record is set (and leaves the field out otherwise), sending the bearer and the
// context token on every call. A core that answers without record true is an error, and
// a refusal keeps the core's problem code.
func TestPublishFileRecord(t *testing.T) {
	data := []byte("From: +15555550100\nReceived: 2026-12-09T15:04:05Z\n\nSynthetic text.\n")
	var mu sync.Mutex
	var got []byte
	var publish map[string]any
	keep, refuse := true, false
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer mod-token" || r.Header.Get(modules.ContextHeader) != "ctx-token" {
			t.Errorf("%s %s: headers %v", r.Method, r.URL.Path, r.Header)
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/file-uploads":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			sum := sha256.Sum256(data)
			if in["sha256"] != hex.EncodeToString(sum[:]) || in["matter_id"] != "m1" || in[FileRecordField] != nil {
				t.Errorf("start: %v", in)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"up1","chunk_size_bytes":10,"next_offset":0}`)
		case r.Method == "PUT" && r.URL.Path == "/api/v1/file-uploads/up1":
			b, _ := io.ReadAll(r.Body)
			want := fmt.Sprintf("bytes %d-%d/%d", len(got), len(got)+len(b)-1, len(data))
			if r.Header.Get("Content-Range") != want {
				t.Errorf("range %q, want %q", r.Header.Get("Content-Range"), want)
			}
			got = append(got, b...)
			fmt.Fprintf(w, `{"next_offset":%d}`, len(got))
		case r.Method == "POST" && r.URL.Path == "/api/v1/file-uploads/up1/complete":
			fmt.Fprint(w, `{"status":"completed"}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/files":
			publish = nil
			_ = json.NewDecoder(r.Body).Decode(&publish)
			if refuse {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"code":"conflict","message":"This file is kept as a record and can't be changed or deleted."}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"f1","name":"text.txt","matter_id":"m1","current_version_id":"v1","record":%t}`, keep && publish[FileRecordField] == true)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer core.Close()
	ctx := context.Background()
	in := PublishFileRequest{Name: "text.txt", MatterID: "m1", MediaType: "text/plain", Origin: "received", Record: true, Data: data}

	f, err := PublishFile(ctx, core.Client(), core.URL, "mod-token", "ctx-token", in)
	if err != nil || f.ID != "f1" || !f.Record {
		t.Fatalf("record publish = %+v %v", f, err)
	}
	if string(got) != string(data) {
		t.Fatalf("staged %q", got)
	}
	if publish[FileRecordField] != true || publish["origin"] != "received" || publish["upload_id"] != "up1" {
		t.Fatalf("publish body %v", publish)
	}

	got = nil
	in.Record = false
	if f, err := PublishFile(ctx, core.Client(), core.URL, "mod-token", "ctx-token", in); err != nil || f.Record {
		t.Fatalf("plain publish = %+v %v", f, err)
	}
	if _, ok := publish[FileRecordField]; ok {
		t.Fatalf("a plain publish sent the record field: %v", publish)
	}

	// A core that doesn't keep the record is not a success.
	got = nil
	keep = false
	in.Record = true
	if _, err := PublishFile(ctx, core.Client(), core.URL, "mod-token", "ctx-token", in); err == nil || !strings.Contains(err.Error(), "did not keep the file as a record") {
		t.Fatalf("unkept record: %v", err)
	}
	got = nil
	refuse = true
	if _, err := PublishFile(ctx, core.Client(), core.URL, "mod-token", "ctx-token", in); Code(err) != "conflict" {
		t.Fatalf("refusal code = %q (%v)", Code(err), err)
	}
	if _, err := PublishFile(ctx, core.Client(), core.URL, "mod-token", "ctx-token", PublishFileRequest{Name: "x"}); err == nil {
		t.Fatal("no bytes was accepted")
	}
}
