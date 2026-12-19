package core

import "github.com/CharitonMedia/togavsu/internal/practice"

// wirePracticeLayouts registers the practice list screens whose panels users arrange
// (matters, new matter, close matter, missing case numbers, notes, activity and search).
// The practice handler already holds the dashboard's layout store for the matter page,
// and these screens use it too. Without the dashboard they draw their declared
// arrangement.
func wirePracticeLayouts(ui *UI) error {
	if ui == nil || ui.Dashboard == nil || ui.dashH == nil {
		return nil
	}
	for _, pg := range practice.ScreenLayouts() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	return nil
}
