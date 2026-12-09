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
