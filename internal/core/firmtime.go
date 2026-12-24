package core

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const settingTimeZone = "firm.time_zone"

// firmTime is t in the firm's time zone, or UTC when none is set.
func (a *App) firmTime(ctx context.Context, t time.Time) time.Time {
	if zone, err := a.Settings.Get(ctx, settingTimeZone); err == nil {
		if in, err := domain.InZone(t, zone); err == nil {
			return in
		}
	}
	return t.UTC()
}

// keepLogZone remembers the firm's time zone for code that can't read a setting: the
// process log and a caller holding a lock. It runs at start and when the setting changes.
func (a *App) keepLogZone(ctx context.Context) {
	a.logZone.Store(a.firmTime(ctx, a.now()).Location())
}

// inLogZone is t in the remembered zone.
func (a *App) inLogZone(t time.Time) time.Time {
	if a != nil {
		if loc := a.logZone.Load(); loc != nil {
			return t.In(loc)
		}
	}
	return t.UTC()
}

// FirmLog stamps each line written to w with the date and time in the firm's time zone,
// with the zone's offset, so a log line and a page name the same moment the same way.
func (a *App) FirmLog(w io.Writer) io.Writer { return &firmLog{app: a, w: w} }

type firmLog struct {
	app *App
	mu  sync.Mutex
	w   io.Writer
}

func (l *firmLog) Write(p []byte) (int, error) {
	line := append([]byte(l.app.inLogZone(l.app.now()).Format(time.RFC3339)+" "), p...)
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := l.w.Write(line); err != nil {
		return 0, err
	}
	return len(p), nil
}
