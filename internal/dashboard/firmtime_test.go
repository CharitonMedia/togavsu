package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// twoNotes answers every viewer with the same two notifications.
type twoNotes struct{}

func (twoNotes) UnreadCount(context.Context, domain.Principal) (int, error) { return 2, nil }
func (twoNotes) Notifications(context.Context, domain.Principal, *bool, string, int) (NotificationPage, error) {
	return NotificationPage{Items: []Notification{
		{ID: "n-1", Title: "Filed", At: time.Date(2026, 1, 15, 3, 30, 0, 0, time.UTC)},
		{ID: "n-2", Title: "Served", At: time.Date(2026, 1, 16, 3, 30, 0, 0, time.UTC)},
	}}, nil
}
func (twoNotes) MarkRead(context.Context, domain.Principal, domain.ID) (Notification, error) {
	return Notification{}, nil
}
func (twoNotes) MarkAllRead(context.Context, domain.Principal) (int, error) { return 0, nil }

// notesServer serves the dashboard routes to an admin, with two notifications.
func notesServer(t *testing.T) (*httptest.Server, func(zone string)) {
	t.Helper()
	svc, reg, _ := newTestService(t, nil)
	svc.d.Notifier = twoNotes{}
	h, err := NewHandler(svc, nil, func(*http.Request) (domain.Principal, error) { return adminP, nil }, nil, nil, os.DirFS("../../web/templates/shell"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	set := func(zone string) {
		if _, err := reg.Set(context.Background(), "firm.time_zone", zone, adminP); err != nil {
			t.Error(err)
		}
	}
	return srv, set
}

func getNotes(t *testing.T, srv *httptest.Server) string {
	res, err := http.Get(srv.URL + "/ui/notifications")
	if err != nil {
		t.Error(err)
		return ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET /ui/notifications: %d %s", res.StatusCode, b)
	}
	return string(b)
}

// "when" on the notifications list shows the firm's time zone, read for each request.
func TestWhenShowsFirmZone(t *testing.T) {
	srv, set := notesServer(t)
	for _, tc := range []struct{ zone, want string }{
		{"", "Jan 15, 2026 03:30 UTC"},
		{"America/Chicago", "Jan 14, 2026 21:30 CST"},
		{"America/New_York", "Jan 14, 2026 22:30 EST"},
		{"America/Chicago", "Jan 14, 2026 21:30 CST"},
		{"", "Jan 15, 2026 03:30 UTC"},
	} {
		set(tc.zone)
		if got := getNotes(t, srv); !strings.Contains(got, tc.want) {
			t.Fatalf("zone %q should show %s: %s", tc.zone, tc.want, got)
		}
	}
}

// Each page shows every time in the one zone its own request read, while other requests
// run under another zone.
func TestWhenZoneStaysWithItsRequest(t *testing.T) {
	srv, set := notesServer(t)
	abbr := regexp.MustCompile(`\d\d:\d\d ([A-Z]{3})</span>`)
	stop := make(chan struct{})
	var flip sync.WaitGroup
	flip.Add(1)
	go func() {
		defer flip.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			set([]string{"America/Chicago", "America/New_York", ""}[i%3])
		}
	}()
	var readers sync.WaitGroup
	for g := 0; g < 8; g++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for i := 0; i < 40; i++ {
				got := abbr.FindAllStringSubmatch(getNotes(t, srv), -1)
				if len(got) != 2 || got[0][1] != got[1][1] {
					t.Errorf("one page mixed zones: %v", got)
					return
				}
			}
		}()
	}
	readers.Wait()
	close(stop)
	flip.Wait()
}
