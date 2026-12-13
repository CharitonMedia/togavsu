package files

import (
	"context"
	"testing"
	"time"
)

type zoneSettings string

func (z zoneSettings) Get(_ context.Context, key string) (string, error) {
	if key == "firm.time_zone" {
		return string(z), nil
	}
	return "", nil
}

func TestFirmTimeShowsStorageMovesInFirmZone(t *testing.T) {
	at := time.Date(2026, 7, 4, 2, 0, 0, 0, time.UTC)
	s := &Service{settings: zoneSettings("America/Chicago")}
	if got := s.firmTime(context.Background(), at).Format("2006-01-02 15:04 MST"); got != "2026-07-03 21:00 CDT" {
		t.Fatalf("got %s", got)
	}
	s.settings = zoneSettings("")
	if got := s.firmTime(context.Background(), at).Format("15:04 MST"); got != "02:00 UTC" {
		t.Fatalf("blank zone: %s", got)
	}
}
