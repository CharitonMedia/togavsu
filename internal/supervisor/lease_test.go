package supervisor

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// leaseAPI is the local API over a fake engine, with the runtime it serves.
func leaseAPI(t *testing.T) (*httptest.Server, *DockerRuntime, *Store) {
	t.Helper()
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	store := testStore(t)
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&strings.Builder{}, nil)})
	srv := httptest.NewServer(NewMux("local-token", &Operations{Runtime: rt, Store: store, Gate: &Gate{}}, log))
	t.Cleanup(srv.Close)
	return srv, rt, store
}

// takeLease opens a lease and returns its id and the function that ends it.
func takeLease(t *testing.T, base string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/modules/lease", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("lease %d", res.StatusCode)
	}
	var got struct {
		Lease string `json:"lease"`
	}
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil || got.Lease == "" {
		t.Fatalf("lease answer %v %+v", err, got)
	}
	return got.Lease, func() {
		cancel()
		res.Body.Close()
	}
}

func leaseCall(t *testing.T, base, method, path, lease string) int {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-token")
	if lease != "" {
		req.Header.Set(leaseHeader, lease)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// A lease holds the module lifecycle lock while its request stays open: calls
// under it go ahead, other changes and backups wait, and closing it lets go.
func TestModuleLeaseHoldsTheLifecycleLockUntilItCloses(t *testing.T) {
	srv, rt, store := leaseAPI(t)
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	lease, end := takeLease(t, srv.URL)
	if code := leaseCall(t, srv.URL, http.MethodPost, "/v1/modules/matter-clock/stop", ""); code != http.StatusConflict {
		t.Fatalf("a stop outside the lease went ahead: %d", code)
	}
	if code := leaseCall(t, srv.URL, http.MethodPost, "/v1/modules/matter-clock/stop", lease); code == http.StatusConflict {
		t.Fatal("a stop under the lease was refused as busy")
	}
	if code := leaseCall(t, srv.URL, http.MethodPost, "/v1/modules/matter-clock/stop", "not-a-lease"); code != http.StatusConflict {
		t.Fatalf("a stop under an unknown lease went ahead: %d", code)
	}
	if res, _ := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/lease", ""); res.StatusCode != http.StatusConflict {
		t.Fatalf("a second lease was granted: %d", res.StatusCode)
	}
	// A backup delete waits for the lease: an uninstall's delete may rely on it.
	deleted := make(chan int, 1)
	go func() {
		res, _ := authJSON(t, srv.URL, http.MethodDelete, "/v1/backups/"+meta.ID, "")
		deleted <- res.StatusCode
	}()
	select {
	case code := <-deleted:
		t.Fatalf("a backup was deleted under a lease: %d", code)
	case <-time.After(200 * time.Millisecond):
	}
	end()
	select {
	case code := <-deleted:
		if code != http.StatusNoContent {
			t.Fatalf("delete after the lease %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the delete still waits after the lease closed")
	}
	done, ok := rt.TryChangeModules()
	if !ok {
		t.Fatal("the lease still holds the lock after it closed")
	}
	done()
	// A lease isn't granted while a backup or restore holds the modules.
	unshare := rt.ShareModules()
	defer unshare()
	res, body := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/lease", "")
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "operation_in_progress") {
		t.Fatalf("lease during a backup %d %s", res.StatusCode, body)
	}
}
