package editor

import (
	"context"
	"testing"
	"time"
)

type zoneOnly string

func (z zoneOnly) Get(_ context.Context, key string) (string, error) {
	if key == "firm.time_zone" {
		return string(z), nil
	}
	return "", nil
}

func TestFirmTimeShowsLockHolderInFirmZone(t *testing.T) {
	since := time.Date(2026, 1, 15, 15, 4, 0, 0, time.UTC)
	s := &Service{settings: zoneOnly("America/New_York")}
	if got := s.firmTime(context.Background(), since).Format("Jan 2, 2006 at 15:04 MST"); got != "Jan 15, 2026 at 10:04 EST" {
		t.Fatalf("got %s", got)
	}
	s.settings = zoneOnly("Not/AZone")
	if got := s.firmTime(context.Background(), since).Format("15:04 MST"); got != "15:04 UTC" {
		t.Fatalf("bad zone: %s", got)
	}
}
