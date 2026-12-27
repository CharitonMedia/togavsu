package modules

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVolumeMismatchDoesNotRetryAsBusy(t *testing.T) {
	var puts atomic.Int32
	recovery := "module client-portal still stores data in volume togavsu_mod_client-portal_data, not firm-a_mod_client-portal_data; set TOGAVSU_MODULE_VOLUME_PREFIX=togavsu_mod_ or migrate the volume before redeploying"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/modules/client-portal" {
			puts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":   "module_volume_mismatch",
				"message": recovery,
			})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start") {
			t.Errorf("start ran after a volume mismatch: %s", r.URL.Path)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	s := &Service{d: Deps{Runtime: &Supervisor{URL: srv.URL, Secret: "local-secret"}}}
	done := make(chan error, 1)
	go func() {
		done <- s.deployWhenFree(context.Background(), Deployment{
			Module:  "client-portal",
			DataDir: "/var/lib/client-portal",
			Digest:  "sha256:x",
		})
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("volume mismatch deploy succeeded")
		}
		if errors.Is(err, ErrSupervisorBusy) {
			t.Fatalf("volume mismatch treated as a transient lock: %v", err)
		}
		if !errors.Is(err, ErrModuleVolumeMismatch) {
			t.Fatalf("volume mismatch was not a distinct conflict: %v", err)
		}
		if !strings.Contains(err.Error(), "TOGAVSU_MODULE_VOLUME_PREFIX=togavsu_mod_") {
			t.Fatalf("recovery instructions missing: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("volume mismatch retried as operation_in_progress")
	}
	if got := puts.Load(); got != 1 {
		t.Fatalf("supervisor deploy attempts %d, want 1", got)
	}
}
