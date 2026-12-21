package dashboard

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

type notificationLimitProbe struct {
	Notifier
	asked  int
	viewer domain.ID
}

func (n *notificationLimitProbe) Notifications(_ context.Context, p domain.Principal, _ *bool, _ string, limit int) (NotificationPage, error) {
	n.asked, n.viewer = limit, p.UserID
	return NotificationPage{Items: []Notification{{ID: "notice", Title: "Task handoff"}}}, nil
}

func TestRecentNotificationsRespectsAPIMaxPageSize(t *testing.T) {
	ctx := context.Background()
	store := settings.NewMemory()
	reg, err := settings.New(store, &nopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	notifier := &notificationLimitProbe{}
	svc, err := New(Deps{Store: NewMemory(), Settings: reg, Notifier: notifier})
	if err != nil {
		t.Fatal(err)
	}
	const key = "api.max_page_size"
	for _, tt := range []struct{ max, want int }{
		{domain.APIPageSizeMin, domain.APIPageSizeMin},
		{fixed.RecentNotifications + 1, fixed.RecentNotifications},
	} {
		if _, err := reg.Set(ctx, key, strconv.Itoa(tt.max), adminP); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Notifications(ctx, staffP, false, "")
		if err != nil || len(got.Items) != 1 || got.Items[0].ID != "notice" || notifier.asked != tt.want || notifier.viewer != staffP.UserID {
			t.Fatalf("max=%d: requested %d for %s, rows %+v, error %v", tt.max, notifier.asked, notifier.viewer, got, err)
		}
	}
	// The registry prevents these writes; bypass it to simulate a damaged override.
	for _, malformed := range []string{"not-a-number", "0"} {
		if err := store.Put(ctx, key, malformed, time.Now(), adminP.UserID); err != nil {
			t.Fatal(err)
		}
		notifier.asked = -1
		got, err := svc.Notifications(ctx, staffP, false, "")
		if err == nil || got.Items != nil || notifier.asked != -1 {
			t.Fatalf("invalid cap %q reached the notifier: asked %d, rows %+v, error %v", malformed, notifier.asked, got, err)
		}
		if malformed == "not-a-number" {
			var parseErr *strconv.NumError
			if !errors.As(err, &parseErr) {
				t.Fatalf("parse error was replaced: %v", err)
			}
		}
	}
}
