package modulekit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// TestGetFileShareLink is the kit side of CORE-44 (CU3-05): the helper sends the
// module's bearer and optional context token to the share-link route, returns the
// address, and passes the core's refusal code through without any address in it.
func TestGetFileShareLink(t *testing.T) {
	if !modulekit.KnownScope(modulekit.FileShareScope) {
		t.Fatal("files:share is not a known scope")
	}
	const fileID = "01890000-0000-7000-8000-000000000001"
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/files/"+fileID+"/share-link" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer module-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Togavsu-Context-Token") == "unreadable-file" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "not_found", "message": "file not found", "status": 404})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "https://firm.example/share/f/synthetic", "expires_at": "2026-12-09T13:00:00Z"})
	}))
	defer core.Close()
	ctx := context.Background()

	got, err := modulekit.GetFileShareLink(ctx, core.Client(), core.URL+"/", "module-token", "", fileID)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://firm.example/share/f/synthetic" || got.ExpiresAt != "2026-12-09T13:00:00Z" {
		t.Fatalf("link: %+v", got)
	}
	_, err = modulekit.GetFileShareLink(ctx, core.Client(), core.URL, "module-token", "unreadable-file", fileID)
	if modulekit.Code(err) != "not_found" || strings.Contains(err.Error(), "/share/f/") {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := modulekit.GetFileShareLink(ctx, core.Client(), core.URL, "module-token", "", ""); err == nil {
		t.Fatal("an empty file id was sent")
	}
}
