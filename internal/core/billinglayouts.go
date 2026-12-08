package core

import "github.com/CharitonMedia/togavsu/internal/billing"

// wireBillingLayouts registers the billing screens whose panels users arrange and gives
// the billing handler the dashboard's layout store, as the matter page has it. Without
// the dashboard the screens draw their declared arrangement.
func wireBillingLayouts(ui *UI, fin *finance) error {
	if ui == nil || ui.Dashboard == nil || ui.dashH == nil || fin == nil || fin.bill == nil {
		return nil
	}
	for _, pg := range billing.Layouts() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	fin.bill.Layouts = ui.dashH
	return nil
}
