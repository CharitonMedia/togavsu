package core

import "github.com/CharitonMedia/togavsu/internal/doctender"

// wireDocTenderLayouts registers the Doc Tender screens (the review queue, a review
// item, the guide and the admin settings page) with the dashboard's layout store and
// hands the Doc Tender handler the store, so each user arranges those screens and keeps
// named setups of them, as on the matter page. Without the dashboard the screens draw
// their declared arrangement.
func (d *documents) wireDocTenderLayouts(ui *UI) error {
	if d.tenderH == nil || ui == nil || ui.Dashboard == nil || ui.dashH == nil {
		return nil
	}
	for _, pg := range doctender.Layouts() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	d.tenderH.Layouts = ui.dashH
	return nil
}
