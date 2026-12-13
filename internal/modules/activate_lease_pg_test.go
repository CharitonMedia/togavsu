package modules_test

import (
	"net/http"
	"strings"
	"testing"
)

// A first install waits for a running backup before it creates anything, and makes
// the schema, its rows and the new container under one lease, so the backup never
// catches the install halfway.
func TestPGInstallWaitsForARunningBackup(t *testing.T) {
	e := newEnv(t)
	r := e.do("POST", "/api/v1/modules", e.build(nil), e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	leases := e.rt.Leases()
	busy := 0
	e.rt.LeaseBusy = 2
	e.rt.WhileBusy = func() {
		busy++
		if e.schemaExists("matter-clock") {
			t.Error("the schema was created while a backup held the modules")
		}
	}
	e.approveAll("matter-clock")
	e.rt.WhileBusy = nil
	if busy != 2 {
		t.Fatalf("the install asked for the lease while busy %d times", busy)
	}
	if e.rt.Leases() != leases+1 {
		t.Fatalf("leases %d, want %d", e.rt.Leases(), leases+1)
	}
	if !e.schemaExists("matter-clock") {
		t.Fatal("the install didn't create the schema")
	}
	// The container started under the install's lease, carrying it.
	var started bool
	for _, step := range e.rt.UnderLease() {
		if strings.HasPrefix(step, "!") {
			t.Fatalf("a call under the lease didn't carry it: %v", e.rt.UnderLease())
		}
		started = started || strings.HasPrefix(step, "deploy matter-clock")
	}
	if !started {
		t.Fatalf("the container didn't start under the install's lease: %v", e.rt.UnderLease())
	}
}
