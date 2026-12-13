package identity

import (
	"context"
	"testing"
	"time"
)

// A passive read (the staff shell polling the restore notice) proves the session
// is live but leaves its idle deadline where it was, so polling every 30 seconds
// can't keep an unattended screen signed in past security.idle_timeout. An
// ordinary read slides the deadline, and a passive read of a session already
// idle past its deadline is refused.
func TestPassiveAuthenticateDoesNotSlideIdleTime(t *testing.T) {
	ctx := context.Background()
	b := newBox(t)
	started, _ := b.enrollAdmin(t)
	idle := func() time.Time {
		t.Helper()
		row, err := b.mem.Sessions().Get(ctx, started.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		return row.IdleExpiresAt
	}
	before := idle()

	b.clk.t = b.clk.t.Add(5 * time.Minute)
	c, err := b.svc.Authenticate(ctx, Presented{SessionToken: started.SessionToken, Passive: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.Principal.SessionID != started.SessionID || c.Principal.UserID.IsZero() || c.CSRFToken == "" {
		t.Fatalf("passive caller = %+v", c)
	}
	if got := idle(); !got.Equal(before) {
		t.Fatalf("passive read moved idle expiry from %s to %s", before, got)
	}

	if _, err := b.svc.Authenticate(ctx, Presented{SessionToken: started.SessionToken}); err != nil {
		t.Fatal(err)
	}
	slid := idle()
	if !slid.After(before) {
		t.Fatalf("ordinary read left idle expiry at %s (was %s)", slid, before)
	}

	// Passive polling past the idle deadline does not revive the session.
	b.clk.t = slid.Add(time.Second)
	if _, err := b.svc.Authenticate(ctx, Presented{SessionToken: started.SessionToken, Passive: true}); codeOf(err) != "unauthenticated" {
		t.Fatalf("passive read of an idle session: %v", err)
	}
}
