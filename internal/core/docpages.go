package core

import "github.com/CharitonMedia/togavsu/internal/pagelayout"

// wireLayouts gives the document pages (a matter's Files tab and the storage page)
// each user's arrangement and named setups, kept in the dashboard's layout store as the
// matter page's are. Each page is registered at start so a layout form posted before
// the page is first drawn still validates.
func (d *documents) wireLayouts(ui *UI) error {
	if d.filesH == nil || ui == nil || ui.Dashboard == nil || ui.dashH == nil {
		return nil
	}
	for _, pg := range pagelayout.DocumentPages() {
		if err := ui.Dashboard.RegisterPage(pg); err != nil {
			return err
		}
	}
	d.filesH.Layouts = ui.dashH
	return nil
}
