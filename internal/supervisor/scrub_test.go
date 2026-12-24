package supervisor

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestScrubDatabaseURL(t *testing.T) {
	in := "pg_dump: postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/togavsu?sslmode=disable failed"
	got := Scrub(in)
	if strings.Contains(got, "synthetic-postgres-password") {
		t.Fatalf("password leaked: %s", got)
	}
	if !strings.Contains(got, "togavsu:***@127.0.0.1") {
		t.Fatalf("got %s", got)
	}
}

func TestScrubHandlerDropsToken(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&buf, nil)})
	log.Info("request", "authorization", "Bearer super-secret-token", "path", "/v1/backups")
	if strings.Contains(buf.String(), "super-secret-token") {
		t.Fatalf("token leaked: %s", buf.String())
	}
}

// Log lines carry the time zone set on the admin page, from the next read on.
func TestLogLinesUseTheFirmTimeZone(t *testing.T) {
	saved := map[string]string{"firm.time_zone": "America/Chicago"}
	live := NewLiveSettings(ScheduleSettings{}, fixedReader(saved, nil))
	var buf bytes.Buffer
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&buf, nil), Zone: live.Zone}).With("part", "backup")
	line := func(want string) {
		t.Helper()
		buf.Reset()
		if err := log.Handler().Handle(context.Background(), slog.NewRecord(time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC), slog.LevelInfo, "saved", 0)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "time="+want) {
			t.Fatalf("got %s, want time=%s", buf.String(), want)
		}
	}
	line("2026-12-25T03:00:00")
	if _, err := live.Current(context.Background()); err != nil {
		t.Fatal(err)
	}
	line("2026-12-24T21:00:00.000-06:00")
	saved["firm.time_zone"] = "Asia/Tokyo"
	if _, err := live.Current(context.Background()); err != nil {
		t.Fatal(err)
	}
	line("2026-12-25T12:00:00.000+09:00")
}
