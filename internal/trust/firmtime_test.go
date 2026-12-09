package trust

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

type noAudit struct{}

func (noAudit) SettingChanged(context.Context, settings.Change) error { return nil }

// Trust screens date an entry by the firm's calendar day, not UTC's.
func TestTrustDatesShowInFirmZone(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 3, 30, 0, 0, time.UTC)
	mem := settings.NewMemory()
	reg, err := settings.New(mem, noAudit{})
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{settings: reg}
	if got := svc.zone(ctx); got != time.UTC {
		t.Fatalf("blank zone is %v, want UTC", got)
	}
	if err := mem.Put(ctx, "firm.time_zone", "America/Chicago", at, ""); err != nil {
		t.Fatal(err)
	}
	chicago := svc.zone(ctx)
	if chicago.String() != "America/Chicago" {
		t.Fatalf("zone %v", chicago)
	}

	h := templatesForTest(t)
	v := sampleView()
	v.Entries[0].CreatedAt = at
	v.Notes = []Notification{{ID: "n-1", CreatedAt: at, Kind: "trust_flag", Title: "Flag raised"}}
	draw := func(name string, loc *time.Location) string {
		t.Helper()
		v.Zone = loc
		var buf bytes.Buffer
		if err := h.Templates.ExecuteTemplate(&buf, name, v); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	for _, name := range []string{"entries", "notifications.html"} {
		if got := draw(name, nil); !strings.Contains(got, "2026-03-04") {
			t.Fatalf("%s with no zone should show the UTC date: %s", name, got)
		}
		got := draw(name, chicago)
		if !strings.Contains(got, "2026-03-03") || strings.Contains(got, "2026-03-04") {
			t.Fatalf("%s should show the Chicago date 2026-03-03: %s", name, got)
		}
	}
}

// A zone that skips midnight starts the day at the jump, so no hour falls between days.
func TestDayBoundsWhenMidnightIsSkipped(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	jump := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC) // 00:00 CST becomes 01:00 CDT
	if local := jump.In(havana); local.Hour() != 1 || local.Day() != 8 {
		t.Skipf("zone data has no midnight jump on 2026-03-08: %v", local)
	}
	if got := dayStart("2026-03-08", havana); got != micro(jump) {
		t.Fatalf("day start %v, want %v", fromMicro(got), jump)
	}
	if got := dayEnd("2026-03-07", havana); got != micro(jump) {
		t.Fatalf("day before ends %v, want %v", fromMicro(got), jump)
	}
	if got, want := dayEnd("2026-03-08", havana), micro(time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC)); got != want {
		t.Fatalf("day end %v, want %v", fromMicro(got), fromMicro(want))
	}
	chicago, _ := time.LoadLocation("America/Chicago")
	if got, want := dayStart("2026-03-08", chicago), micro(time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)); got != want {
		t.Fatalf("chicago start %v", fromMicro(got))
	}
}

// Reading a reconciliation checks matters up to the latest end of its date in any zone.
func TestLatestDayEndCoversEveryZone(t *testing.T) {
	end := latestDayEnd("2026-03-03")
	for _, name := range []string{"UTC", "America/Chicago", "Pacific/Honolulu", "Pacific/Pago_Pago", "Etc/GMT+12", "Pacific/Kiritimati"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			continue
		}
		if dayEnd("2026-03-03", loc) > end {
			t.Fatalf("%s ends the day after the latest end", name)
		}
	}
}
