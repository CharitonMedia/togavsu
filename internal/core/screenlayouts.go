package core

import "github.com/CharitonMedia/togavsu/internal/dashboard"

// wireScreenLayouts registers the dashboard's arrangeable screens (notifications,
// Help & Training, a help topic, My profile, My settings, Quick create, Search and
// Timers) at start, so GET /api/v1/layout-pages lists them and a layout form posted
// before a screen is first drawn still validates.
func wireScreenLayouts(ui *UI) error {
	if ui == nil || ui.Dashboard == nil {
		return nil
	}
	for _, pg := range dashboard.ScreenPages() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	return nil
}
