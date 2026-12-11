package modules

import (
	"context"
	"testing"
	"time"
)

// A bot's call is sent only to the deployment its operation was read from, and a
// redeploy waits until held calls are sent.
func TestDeployGateBindsCallsToADeployment(t *testing.T) {
	s := &Service{}
	ctx := context.Background()
	release, ok := s.HoldDeploy("m", 0)
	if !ok {
		t.Fatal("a call on the current deployment was refused")
	}
	started, finished := make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		s.beginDeploy(ctx, "m")
		s.deployed("m")
		s.endDeploy("m")
		close(finished)
	}()
	<-started
	select {
	case <-finished:
		t.Fatal("the redeploy didn't wait for a held call")
	case <-time.After(50 * time.Millisecond):
	}
	if _, ok := s.HoldDeploy("m", 0); ok {
		t.Fatal("a call was let through while a redeploy waited")
	}
	release()
	release() // a second release changes nothing
	<-finished
	if _, ok := s.HoldDeploy("m", 0); ok {
		t.Fatal("a call read from the old deployment was let through after the redeploy")
	}
	release, ok = s.HoldDeploy("m", 1)
	if !ok {
		t.Fatal("a call read from the new deployment was refused")
	}
	release()
}
