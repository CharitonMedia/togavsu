package core

import "github.com/CharitonMedia/togavsu/internal/practice"

// wireContactLayouts registers the contact screens whose panels users arrange (the
// contacts list, the contact page and the new contact form). The practice handler
// already has the dashboard's layout store from the matter page's wiring.
func wireContactLayouts(ui *UI) error {
	if ui == nil || ui.Dashboard == nil {
		return nil
	}
	for _, pg := range practice.ContactLayouts() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	return nil
}
