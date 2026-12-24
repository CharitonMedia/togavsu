package identity

import (
	"context"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPortalCreationDoesNotRefreshExistingAccount(t *testing.T) {
	b := newBox(t)
	ctx := context.Background()
	actor := domain.Principal{Source: domain.SourceService, ModuleID: "intake"}
	contact := domain.SystemUserID
	type result struct {
		user domain.User
		err  error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, email := range []string{"first@example.com", "second@example.com"} {
		wg.Add(1)
		go func(email string) {
			defer wg.Done()
			<-start
			u, err := b.svc.CreateClientPortalUser(ctx, actor, "Synthetic Client", email, contact, "synthetic-first-password")
			results <- result{u, err}
		}(email)
	}
	close(start)
	wg.Wait()
	close(results)
	var winner domain.User
	conflicts := 0
	for r := range results {
		if r.err == nil {
			winner = r.user
		} else if codeOf(r.err) == "conflict" {
			conflicts++
		} else {
			t.Fatal(r.err)
		}
	}
	if winner.ID.IsZero() || conflicts != 1 {
		t.Fatalf("winner %s conflicts %d", winner.ID, conflicts)
	}
	before, err := b.mem.Passwords().GetByUser(ctx, winner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.svc.SetUserActive(ctx, actor, winner.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := b.svc.CreateClientPortalUser(ctx, actor, "Other Name", "third@example.com", contact, "synthetic-second-password"); codeOf(err) != "conflict" {
		t.Fatalf("inactive retry: %v", err)
	}
	after, err := b.mem.Passwords().GetByUser(ctx, winner.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.svc.GetUser(ctx, winner.ID)
	if err != nil || got.Active || got.Email != winner.Email || before.Argon2Hash != after.Argon2Hash {
		t.Fatal("retry changed existing account")
	}
}

// Reactivating a client's portal access doesn't bring back a session from before the
// deactivation: the client signs in again.
func TestReactivatedPortalAccessEndsOldSessions(t *testing.T) {
	b := newBox(t)
	ctx := context.Background()
	actor := domain.Principal{Source: domain.SourceService, ModuleID: "intake"}
	const email, password = "returning@example.com", "synthetic-portal-password"
	u, err := b.svc.CreateClientPortalUser(ctx, actor, "Synthetic Client", email, domain.SystemUserID, password)
	if err != nil {
		t.Fatal(err)
	}
	old, err := b.svc.Login(ctx, email, password)
	if err != nil || old.SessionToken == "" {
		t.Fatalf("sign in: %+v %v", old, err)
	}
	works := func(token string) bool {
		_, err := b.svc.Authenticate(ctx, Presented{SessionToken: token})
		return err == nil
	}
	if !works(old.SessionToken) {
		t.Fatal("the session doesn't work before the deactivation")
	}
	if err := b.svc.SetUserActive(ctx, actor, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if works(old.SessionToken) {
		t.Fatal("the session works while the user is off")
	}
	if err := b.svc.SetUserActive(ctx, actor, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if works(old.SessionToken) {
		t.Fatal("reactivating brought the old session back")
	}
	fresh, err := b.svc.Login(ctx, email, password)
	if err != nil || fresh.SessionToken == "" || !works(fresh.SessionToken) {
		t.Fatalf("sign in after reactivation: %+v %v", fresh, err)
	}
	// Turning on a user who is already on ends nothing.
	if err := b.svc.SetUserActive(ctx, actor, u.ID, true); err != nil || !works(fresh.SessionToken) {
		t.Fatalf("reactivating an active user ended their session: %v", err)
	}
}
