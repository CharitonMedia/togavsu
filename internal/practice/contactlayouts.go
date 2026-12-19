package practice

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The contact screens are arranged the way the matter page is (internal/pagelayout):
// each screen declares its panels, and each user shows, hides and reorders them, moves
// them between the main and side columns, and keeps named setups of the screen. Every
// signed-in firm user arranges them; which contacts and fields a person may read is
// still decided by the service, never here.

// Contact screen layout page ids, as /api/v1/layout-pages lists them.
const (
	ContactsPageID   = "practice-contacts"
	ContactPageID    = "practice-contact"
	ContactNewPageID = "practice-contact-new"
)

// Contacts list panels.
const (
	ContactsPanelNew  = "new"
	ContactsPanelList = "list"
)

// Contact page panels (ContactPanels lists them).
const (
	ContactPanelIdentity     = "contact.identity"
	ContactPanelInfo         = "contact.info"
	ContactPanelMatters      = "contact.matters"
	ContactPanelCustomFields = "contact.custom_fields"
	ContactPanelHistory      = "contact.history"
)

// New contact panels.
const (
	NewContactPanelCapture   = "capture"
	NewContactPanelForm      = "form"
	NewContactPanelTips      = "tips"
	NewContactPanelSensitive = "sensitive"
)

// ContactLayouts declares the contact screens in their standard arrangement: panels in
// the order each screen drew them before it had panels, so the standard setup looks
// like the screen did. The contact page's panel ids are ContactPanels.
func ContactLayouts() []pagelayout.Page {
	panel := func(id, title string, side bool) pagelayout.Panel {
		return pagelayout.Panel{ID: id, Title: title, Side: side}
	}
	const main, side = false, true
	return []pagelayout.Page{
		{ID: ContactsPageID, Title: "Contacts", Panels: []pagelayout.Panel{
			panel(ContactsPanelNew, "Add a contact", main),
			panel(ContactsPanelList, "Contacts", main),
		}},
		{ID: ContactPageID, Title: "Contact", Panels: []pagelayout.Panel{
			panel(ContactPanelIdentity, "Identity", main),
			panel(ContactPanelInfo, "Contact info", main),
			panel(ContactPanelCustomFields, "Custom fields", main),
			panel(ContactPanelMatters, "Matters", side),
			panel(ContactPanelHistory, "Edit history", side),
		}},
		{ID: ContactNewPageID, Title: "New contact", Panels: []pagelayout.Panel{
			panel(NewContactPanelCapture, "Fill from a signature or card", main),
			panel(NewContactPanelForm, "Contact details", main),
			panel(NewContactPanelTips, "Before you save", side),
			panel(NewContactPanelSensitive, "Sensitive fields", side),
		}},
	}
}

// contactLayout is one contact screen's declaration.
func contactLayout(id string) pagelayout.Page {
	for _, pg := range ContactLayouts() {
		if pg.ID == id {
			return pg
		}
	}
	return pagelayout.Page{ID: id}
}

// arrangeContact sets the screen's arrangement of page id, offering only the panels keep
// allows: the viewer's arrangement and setup bar, or the declared arrangement with no
// setup controls for a client or when no layout store is wired. back is the screen's
// address the layout forms return to.
func (h *Handler) arrangeContact(r *http.Request, p domain.Principal, screen *ContactScreen, id, back string, keep func(string) bool) error {
	decl := contactLayout(id)
	view := pagelayout.Page{ID: decl.ID, Title: decl.Title}
	for _, panel := range decl.Panels {
		if keep == nil || keep(panel.ID) {
			view.Panels = append(view.Panels, panel)
		}
	}
	screen.LayoutID = id
	if h.Layouts == nil || ClientOnly(p) {
		screen.Layout = pagelayout.Default(view, back)
		return nil
	}
	a, err := h.Layouts.Arrange(r, p, view, back)
	if err != nil {
		return err
	}
	a.Back = back
	screen.Layout = a
	return nil
}

// contactCell is one contact screen panel and the page it sits on. The page's fields
// read through it, so a panel's body reads .Contact, .ContactScreen and $.CSRF as it
// always has.
type contactCell struct {
	page
	P pagelayout.Placed
	pagelayout.Controls
}

// Key names the panel's body: the screen's layout id and the panel id.
func (c contactCell) Key() string { return c.ContactScreen.LayoutID + "/" + c.P.ID }

// Editing is true while the viewer customizes the screen.
func (c contactCell) Editing() bool { return c.ContactScreen.Layout.Editing }

// ContactCell pairs a contact screen panel with the page data and its Customize buttons.
func (pg page) ContactCell(p pagelayout.Placed, i int, col []pagelayout.Placed) contactCell {
	return contactCell{page: pg, P: p, Controls: pg.ContactScreen.Layout.Controls(p, i, col, pg.CSRF)}
}
