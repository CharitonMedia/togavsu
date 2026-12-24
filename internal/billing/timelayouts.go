package billing

import "github.com/CharitonMedia/togavsu/internal/pagelayout"

// The time screens, the one time entry and one expense, and the types screen, as
// arrangeable billing screens (layouts.go). Each declares its panels in the order the
// screen drew its sections before it had panels. The time page keeps its section ids
// (time-summary, time-filters, time-log, time-review, time-entries, time-bulk) inside
// the panels, and its grid keeps the entries table's phone layout. The Timers and Log
// time popouts the shell loads (/billing/ui/timers, /billing/ui/log-time) are not
// arranged; their full pages are.

// Layout page ids of the time screens, as /api/v1/layout-pages lists them.
const (
	LayoutTime      = "billing-time"
	LayoutTimeLog   = "billing-time-log"
	LayoutTimers    = "billing-timers"
	LayoutTimeEntry = "billing-time-entry"
	LayoutTypes     = "billing-types"
	LayoutExpense   = "billing-expense"
)

var timeDecl = screenDecl{
	Page: pagelayout.Page{ID: LayoutTime, Title: "Time Entries", Panels: []pagelayout.Panel{
		panel("summary", "Summary"),
		panel("filters", "Filters"),
		panel("log", "Log time"),
		panel("review", "Timer entries to review"),
		panel("entries", "Time entries"),
		panel("bulk", "Bulk entry"),
	}},
	tpl: "time.html",
	// The same conditions the page used for each section.
	has: func(pg *page, id string) bool {
		switch id {
		case "log", "bulk":
			return pg.CanWrite
		case "review":
			return pg.CanWrite && len(pg.TimeView.Drafts) > 0
		}
		return true
	},
	fold: map[string]bool{"bulk": true},
	// The entries table keeps its phone layout (app.css, .time-table), which the
	// billing grid's phone table rules would replace.
	grid: "time-grid",
}

var timeLogDecl = screenDecl{
	Page: pagelayout.Page{ID: LayoutTimeLog, Title: "Log time", Panels: []pagelayout.Panel{
		panel("log", "Log time"),
	}},
	tpl: "time_log.html", has: always, grid: "billing-grid popout-grid",
}

var timersDecl = screenDecl{
	Page: pagelayout.Page{ID: LayoutTimers, Title: "Timers", Panels: []pagelayout.Panel{
		panel("timers", "Your timers"),
		panel("add", "Add a timer"),
	}},
	tpl: "timers.html",
	// Add a timer shows as it did: to a user who can log time, and not while a save
	// review is open.
	has: func(pg *page, id string) bool {
		return id != "add" || (pg.TimerPanel.CanWrite && pg.TimerPanel.Review == nil)
	},
	grid: "billing-grid popout-grid",
}

var timeEntryDecl = screenDecl{
	Page: pagelayout.Page{ID: LayoutTimeEntry, Title: "Time entry", Panels: []pagelayout.Panel{
		panel("summary", "Time entry"),
		panel("edit", "Edit time entry"),
		panel("delete", "Delete time entry"),
		panel("history", "Edit history"),
	}},
	tpl: "time_entry.html",
	// Edit and delete show only on an unbilled entry the viewer may write, as before.
	has: func(pg *page, id string) bool {
		if id == "edit" || id == "delete" {
			return pg.CanWrite && pg.Entry.InvoiceID.IsZero()
		}
		return true
	},
	fold: map[string]bool{"history": true},
}

var expenseDecl = screenDecl{
	Page: pagelayout.Page{ID: LayoutExpense, Title: "Expense", Panels: []pagelayout.Panel{
		panel("summary", "Expense"),
		panel("edit", "Edit expense"),
		panel("receipt", "Upload a receipt"),
		panel("history", "Edit history"),
	}},
	tpl: "expense.html",
	// Edit and the receipt upload show only on an unbilled expense the viewer may
	// write, the upload only while receipts are on, as before.
	has: func(pg *page, id string) bool {
		switch id {
		case "edit":
			return pg.CanWrite && pg.Cost.InvoiceID.IsZero()
		case "receipt":
			return pg.CanWrite && pg.Cost.InvoiceID.IsZero() && pg.ReceiptsOn
		}
		return true
	},
	fold: map[string]bool{"history": true},
}

var typesDecl = screenDecl{
	// The screen is admins only (typesPage checks settings write), so its layout is too.
	Page: pagelayout.Page{ID: LayoutTypes, Title: "Activity, expense, and fee types", Admin: true, Panels: []pagelayout.Panel{
		panel("about", "How types work"),
		panel("activity", "Activity types"),
		panel("expense", "Expense types"),
		panel("fee", "Fee items"),
	}},
	tpl: "types.html", has: always,
}

// typeCell is one type list and its screen, for the bp-type-list template.
type typeCell struct {
	L  typeList
	Pg *page
}

// TypeList pairs the type list named slug (activity or expense) with the screen.
func (pg *page) TypeList(slug string) typeCell {
	for _, l := range pg.TypeLists {
		if l.Slug == slug {
			return typeCell{L: l, Pg: pg}
		}
	}
	return typeCell{L: typeList{Slug: slug}, Pg: pg}
}
