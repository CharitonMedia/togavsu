package modules

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A bot's call is sent only to the deployment its operation was read from. A
// redeploy or stop doesn't wait for a held call: it cuts the call off through its
// context, so a module that never answers can't hold up its own update or disable.
func TestDeployGateBindsCallsToADeployment(t *testing.T) {
	s := &Service{}
	ctx := context.Background()
	call, release, ok := s.HoldDeploy(ctx, "m", 0)
	if !ok {
		t.Fatal("a call on the current deployment was refused")
	}
	finished := make(chan struct{})
	go func() {
		s.beginDeploy("m")
		s.deployed("m")
		s.endDeploy("m")
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the redeploy waited for a call the module never answered")
	}
	select {
	case <-call.Done():
	default:
		t.Fatal("the redeploy left the held call running")
	}
	if !errors.Is(context.Cause(call), ErrRedeployed) {
		t.Fatalf("the cut-off call's cause: %v", context.Cause(call))
	}
	release()
	release() // a release after the cut changes nothing
	if _, _, ok := s.HoldDeploy(ctx, "m", 0); ok {
		t.Fatal("a call read from the old deployment was let through after the redeploy")
	}
	call, release, ok = s.HoldDeploy(ctx, "m", 1)
	if !ok {
		t.Fatal("a call read from the new deployment was refused")
	}
	// A call the module started to answer is no longer held, so a redeploy leaves it.
	release()
	s.beginDeploy("m")
	if call.Err() != nil {
		t.Fatal("a redeploy cut off a call the module had started to answer")
	}
	if _, _, ok := s.HoldDeploy(ctx, "m", 1); ok {
		t.Fatal("a call was let through while a redeploy was under way")
	}
	s.deployed("m")
	s.endDeploy("m")
}

// One module's held calls don't touch another module's: its redeploy neither cuts
// them off nor is held up by them.
func TestDeployGateKeepsModulesApart(t *testing.T) {
	s := &Service{}
	ctx := context.Background()
	stuck, releaseStuck, ok := s.HoldDeploy(ctx, "stuck", 0)
	if !ok {
		t.Fatal("a call was refused")
	}
	defer releaseStuck()
	s.beginDeploy("other")
	s.deployed("other")
	s.endDeploy("other")
	if stuck.Err() != nil {
		t.Fatal("another module's redeploy cut off this module's call")
	}
	if _, release, ok := s.HoldDeploy(ctx, "other", 1); !ok {
		t.Fatal("the other module's new deployment refused a call")
	} else {
		release()
	}
}
