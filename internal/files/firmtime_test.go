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

func TestSourceDayKeepsADateAndShowsATimestampInFirmZone(t *testing.T) {
	s := &Service{settings: zoneSettings("America/Chicago")}
	for raw, want := range map[string]string{"2021-08-19": "Aug 19, 2021", "2021-08-19T02:30:00Z": "Aug 18, 2021 9:30 PM CDT"} {
		if got := s.sourceDay(context.Background(), &ImportMetadata{SourceDate: &raw}); got != want {
			t.Fatalf("%s shows as %s, want %s", raw, got, want)
		}
	}
	if got := s.sourceDay(context.Background(), &ImportMetadata{}); got != "" {
		t.Fatalf("no source date shows as %s", got)
	}
}
