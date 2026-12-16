package supervisor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A backup an unfinished uninstall relies on stays: retention leaves it and its
// delete is refused, until the uninstall unpins it.
func TestPinnedBackupOutlivesRetentionAndDelete(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	meta, err := s.Create(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Pin(meta.ID, "uninstall:billing"); err != nil {
		t.Fatal(err)
	}
	// Pinning twice for one holder is one pin.
	if err := s.Pin(meta.ID, "uninstall:billing"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.lookup(meta.ID); err != nil || len(got.Pins) != 1 || got.Pins[0] != "uninstall:billing" {
		t.Fatalf("pins = %v, %v", got.Pins, err)
	}
	later := s.Now().Add(72 * time.Hour)
	s.Now = func() time.Time { return later }
	if n, err := s.Prune(ctx, 24*time.Hour); err != nil || n != 0 {
		t.Fatalf("prune of a pinned backup = %d, %v", n, err)
	}
	err = s.Delete(ctx, meta.ID)
	if !errors.Is(err, ErrPinned) {
		t.Fatalf("delete of a pinned backup = %v", err)
	}
	if code, status := PublicCode(err); code != "backup_pinned" || status != http.StatusConflict {
		t.Fatalf("code = %s %d", code, status)
	}
	if kept, err := s.lookup(meta.ID); err != nil || kept.Deleting {
		t.Fatalf("a refused delete changed the backup: %+v, %v", kept, err)
	}
	if err := s.Unpin(meta.ID, "uninstall:billing"); err != nil {
		t.Fatal(err)
	}
	// Unpinning again, or a holder that never pinned it, is unpinned.
	if err := s.Unpin(meta.ID, "uninstall:billing"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Prune(ctx, 24*time.Hour); err != nil || n != 1 {
		t.Fatalf("prune after unpin = %d, %v", n, err)
	}
	for _, suffix := range []string{".tgbk", ".json", ".pins"} {
		if _, err := os.Stat(filepath.Join(s.Dir, meta.ID+suffix)); !os.IsNotExist(err) {
			t.Fatalf("%s left after prune: %v", suffix, err)
		}
	}
	if err := s.Unpin(meta.ID, "uninstall:billing"); err != nil {
		t.Fatalf("unpin of a backup that is gone = %v", err)
	}
}

func TestPinRefusesBadHoldersAndBackupsFromElsewhere(t *testing.T) {
	s := testStore(t)
	meta, err := s.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"", "../x", "Uninstall:Billing", "a/b"} {
		if err := s.Pin(meta.ID, h); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("pin holder %q = %v", h, err)
		}
	}
	if err := s.Pin("20260304T050607Z-0000000000000000", "uninstall:billing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pin of a missing backup = %v", err)
	}
}

// The core pins, checks and unpins a backup over the API. The check opens the
// archive with the passphrase from the secret file and refuses one that is damaged.
func TestBackupPinAndCheckRoutes(t *testing.T) {
	store := testStore(t)
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	pass := store.Passphrase
	store.Passphrase = ""
	ops := &Operations{Store: store, Gate: &Gate{}, Passphrase: func() (string, error) { return pass, nil }}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	t.Cleanup(srv.Close)
	do := func(method, path string) int {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer local-token")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := do(http.MethodGet, "/v1/backups/"+meta.ID+"/check"); got != http.StatusNoContent {
		t.Fatalf("check = %d", got)
	}
	if got := do(http.MethodPut, "/v1/backups/"+meta.ID+"/pins/uninstall:billing"); got != http.StatusNoContent {
		t.Fatalf("pin = %d", got)
	}
	if got := do(http.MethodDelete, "/v1/backups/"+meta.ID); got != http.StatusConflict {
		t.Fatalf("delete of a pinned backup = %d", got)
	}
	if got := do(http.MethodPut, "/v1/backups/"+meta.ID+"/pins/Bad%20Holder"); got != http.StatusBadRequest {
		t.Fatalf("pin with a bad holder = %d", got)
	}
	// A damaged archive fails the check and nothing else changes.
	path := filepath.Join(store.Dir, meta.ID+".tgbk")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := append([]byte(nil), raw...)
	broken[len(broken)/2] ^= 0xff
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := do(http.MethodGet, "/v1/backups/"+meta.ID+"/check"); got != http.StatusConflict {
		t.Fatalf("check of a damaged archive = %d", got)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := do(http.MethodGet, "/v1/backups/20260304T050607Z-0000000000000000/check"); got != http.StatusConflict {
		t.Fatalf("check of a missing backup = %d", got)
	}
	if got := do(http.MethodDelete, "/v1/backups/"+meta.ID+"/pins/uninstall:billing"); got != http.StatusNoContent {
		t.Fatalf("unpin = %d", got)
	}
	if got := do(http.MethodDelete, "/v1/backups/"+meta.ID); got != http.StatusNoContent {
		t.Fatalf("delete after unpin = %d", got)
	}
}
