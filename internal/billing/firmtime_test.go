package billing

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

type noAudit struct{}

func (noAudit) SettingChanged(context.Context, settings.Change) error { return nil }

func TestFirmTimeShowsHistoryInFirmZone(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 1, 15, 3, 30, 0, 0, time.UTC)
	svc := &Service{}
	if got := svc.firmTime(ctx, at); !got.Equal(at) || got.Location() != time.UTC {
		t.Fatalf("no registry: %v", got)
	}
	mem := settings.NewMemory()
	if err := mem.Put(ctx, "firm.time_zone", "America/Chicago", at, ""); err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(mem, noAudit{})
	if err != nil {
		t.Fatal(err)
	}
	svc.d.Settings = reg
	if got := svc.firmTime(ctx, at).Format("2006-01-02 15:04"); got != "2026-01-14 21:30" {
		t.Fatalf("history time %s, want the firm's 2026-01-14 21:30", got)
	}
}
