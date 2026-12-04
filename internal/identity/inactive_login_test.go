package identity

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestInactiveLoginRecorderKeepsAnonymousFailures(t *testing.T) {
	b := newDefaultBox(t)
	ctx := context.Background()
	id, _ := domain.NewID()
	user := domain.User{Meta: domain.Meta{ID: id}, Name: "Inactive Client", Email: "inactive@example.test", Roles: `["client"]`, Active: false}
	if err := b.mem.Users().Insert(ctx, user); err != nil {
		t.Fatal(err)
	}
	count := 0
	b.svc.SetInactiveLoginRecorder(func(_ context.Context, got domain.User, at time.Time) error {
		count++
		if got.ID != id || !at.Equal(b.clk.Now()) {
			t.Fatalf("%+v %v", got, at)
		}
		return nil
	})
	// Inactive and unknown emails retain identical public outcomes, even at lockout.
	for i := 0; i < 7; i++ {
		_, inactive := b.svc.Login(ctx, "INACTIVE@example.test", "wrong password")
		_, unknown := b.svc.Login(ctx, "unknown@example.test", "wrong password")
		if inactive == nil || unknown == nil || inactive.Error() != unknown.Error() || codeOf(inactive) != codeOf(unknown) {
			t.Fatalf("inactive=%v unknown=%v", inactive, unknown)
		}
	}
	if count != 7 {
		t.Fatalf("appended %d attempts", count)
	}
}
