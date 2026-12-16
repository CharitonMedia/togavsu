package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// leaseKept checks that each lifecycle call made while a lease was held carried it,
// and that one of them was want.
func leaseKept(t *testing.T, e *env, want string) {
	t.Helper()
	found := false
	for _, step := range e.rt.UnderLease() {
		if strings.HasPrefix(step, "!") {
			t.Fatalf("a module step ran outside the lease it was meant to use: %v", e.rt.UnderLease())
		}
		if step == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("%q didn't run under a lease: %v", want, e.rt.UnderLease())
	}
}

// An update, a disable and an uninstall each hold the supervisor's module lock
// for all of their steps, so no backup or restore starts partway through. Each
// waits while a backup or restore holds the modules, then goes ahead.
func TestPGModuleChangesHoldALease(t *testing.T) {
	e := newEnv(t)
	e.installSample()

	// The update waits out a backup that holds the modules, then migrates and
	// starts the new version under one lease.
	before := e.rt.Leases()
	e.rt.LeaseBusy = 2
	good := e.build(func(f map[string][]byte) {
		withVersion(f, "1.1.0")
		f["migrations/0002_target_reviews.sql"] = []byte("ALTER TABLE matter_targets ADD COLUMN reviewed_on TEXT NOT NULL DEFAULT '';")
	})
	r := e.do("POST", "/api/v1/modules/matter-clock/update", good, e.as("admin")...)
	mod, _ := r.json["module"].(map[string]any)
	if r.code != http.StatusAccepted || r.json["outcome"] != "updated" || mod["version"] != "1.1.0" {
		t.Fatalf("update: %d %s", r.code, r.body)
	}
	if e.rt.LeaseBusy != 0 || e.rt.Leases() != before+1 {
		t.Fatalf("the update didn't wait for its lease: %d busy answers left, %d leases", e.rt.LeaseBusy, e.rt.Leases()-before)
	}
	leaseKept(t, e, "deploy matter-clock")

	// The disable waits out a busy lease and a busy stop, then stops the container
	// under its lease.
	before = e.rt.Leases()
	e.rt.LeaseBusy, e.rt.StopBusy = 1, 2
	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}
	if e.rt.LeaseBusy != 0 || e.rt.StopBusy != 0 || e.rt.Leases() != before+1 {
		t.Fatalf("the disable didn't wait: %d lease and %d stop answers left", e.rt.LeaseBusy, e.rt.StopBusy)
	}
	leaseKept(t, e, "stop matter-clock")

	// The uninstall holds a lease for its removals, and lets go of it after.
	before = e.rt.Leases()
	r = e.do("POST", "/api/v1/modules/matter-clock/uninstall", map[string]any{"data": "keep", "confirmation": "matter-clock"}, e.as("admin")...)
	if r.code != http.StatusOK {
		t.Fatalf("uninstall: %d %s", r.code, r.body)
	}
	if e.rt.Leases() != before+1 {
		t.Fatalf("the uninstall took %d leases", e.rt.Leases()-before)
	}
	leaseKept(t, e, "stop matter-clock")
	if _, end, err := e.rt.Lease(e.ctx); err != nil {
		t.Fatalf("a lease was left held: %v", err)
	} else {
		end()
	}
	var _ modules.Leaser = e.rt
}
