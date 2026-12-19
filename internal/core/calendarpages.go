package core

import (
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/courtcal"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// wireCalendarLayouts registers the calendar pages with the dashboard's layout store
// and hands the calendar handler the store, so each user arranges the calendar,
// deadlines, available dates and feeds pages and keeps named setups of them, as on the
// matter page.
func wireCalendarLayouts(ui *UI, ch *calendar.Handler) error {
	for _, pg := range calendar.Layouts() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	if ch != nil {
		ch.Layouts = ui.dashH
	}
	return nil
}

// wireCalendarMoreLayouts registers the court dates and connected calendars pages
// (court proposals, one proposal, connected calendars, deleted outside events, and
// linking an outside event) and hands their handlers the layout store, so each user
// arranges those screens too.
func wireCalendarMoreLayouts(ui *UI, court *courtcal.Handler, sync *calsync.Handler) error {
	pages := append(courtcal.Layouts(), calsync.Layouts()...)
	for _, pg := range pages {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	var store pagelayout.Layouts = ui.dashH
	if court != nil {
		court.Layouts = store
	}
	if sync != nil {
		sync.Layouts = store
	}
	return nil
}
