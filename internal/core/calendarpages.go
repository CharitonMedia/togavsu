package core

import "github.com/CharitonMedia/togavsu/internal/calendar"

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
