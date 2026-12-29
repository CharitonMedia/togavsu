package pagelayout

// The Administrative pages (web/templates/admin, drawn by internal/dashboard). Only
// admins open them, so only admins keep layouts and setups of them (Page.Admin).

// Admin page layout keys.
const (
	// AdminPageID is the Administrative page (/admin). Its layout tabs are the admin
	// tabs that hold panels; a settings-only tab has none.
	AdminPageID = "admin"
	// AdminUserPageID is the page that edits one user (/admin/users/{user_id}).
	AdminUserPageID = "admin-user"
)

// Admin tabs that hold panels. Each id is the admin page's own ?tab= value.
const (
	AdminTabUsers      = "users_roles"
	AdminTabSystem     = "system"
	AdminTabAPI        = "agents_api"
	AdminTabModules    = "modules"
	AdminTabMigration  = "migration"
	AdminTabHelp       = "help"
	AdminTabHome       = "home_screen"
	AdminTabAppearance = "appearance"
	AdminTabAI         = "ai"
	AdminTabBackups    = "backups"
	AdminTabUpdates    = "updates"
)

// Admin page panels.
const (
	AdminPanelUserSeats      = "user-seats"
	AdminPanelUsers          = "users"
	AdminPanelAddUser        = "add-user"
	AdminPanelSystemSeats    = "system-seats"
	AdminPanelProblems       = "problem-reports"
	AdminPanelAudit          = "audit-log"
	AdminPanelTokens         = "api-tokens"
	AdminPanelIssueToken     = "issue-token"
	AdminPanelMarketplace    = "marketplace"
	AdminPanelModuleAlerts   = "module-alerts"
	AdminPanelInstalled      = "installed-modules"
	AdminPanelInstallFile    = "install-module"
	AdminPanelReplaced       = "replaced-domains"
	AdminPanelContracts      = "contract-links"
	AdminPanelBannerOrder    = "banner-order"
	AdminPanelTrustedKeys    = "trusted-keys"
	AdminPanelOpeningInvoice = "opening-invoices"
	AdminPanelOpeningCSV     = "opening-csv"
	AdminPanelHelpSections   = "help-sections"
	AdminPanelRoleLayouts    = "role-layouts"
	AdminPanelAppearance     = "appearance"
	AdminPanelAICalls        = "ai-call-log"
	AdminPanelBackups        = "backup-list"
	AdminPanelDestinations   = "backup-destinations"
	AdminPanelRestore        = "backup-restore"
	AdminPanelCarryover      = "backup-carryover"
	AdminPanelUpdates        = "update-history"
)

// Admin user page panels.
const (
	AdminPanelUserDetails    = "user-details"
	AdminPanelUserSignIn     = "user-sign-in"
	AdminPanelUserDeactivate = "user-deactivate"
)

// AdminLayout declares the Administrative page's panel tabs and panels in their
// default arrangement: one column, in the order the page has always drawn them.
func AdminLayout() Page {
	tab := func(id, title string) Tab { return Tab{ID: id, Title: title} }
	panel := func(id, title, tab string) Panel { return Panel{ID: id, Title: title, Tab: tab} }
	return Page{
		ID: AdminPageID, Title: "Administrative", Admin: true,
		Tabs: []Tab{
			tab(AdminTabUsers, "Users and roles"), tab(AdminTabHome, "Home screen"), tab(AdminTabAppearance, "Appearance"),
			tab(AdminTabAI, "AI and inference"), tab(AdminTabHelp, "Help"), tab(AdminTabModules, "Modules and marketplace"),
			tab(AdminTabAPI, "Agents and API"), tab(AdminTabMigration, "Migration import"), tab(AdminTabSystem, "System"),
			tab(AdminTabBackups, "Backups and logs"), tab(AdminTabUpdates, "Updates"),
		},
		Panels: []Panel{
			panel(AdminPanelUserSeats, "Seats", AdminTabUsers),
			panel(AdminPanelUsers, "Users", AdminTabUsers),
			panel(AdminPanelAddUser, "Add a user", AdminTabUsers),
			panel(AdminPanelRoleLayouts, "Role default layouts", AdminTabHome),
			panel(AdminPanelAppearance, "Appearance", AdminTabAppearance),
			panel(AdminPanelAICalls, "AI call log", AdminTabAI),
			panel(AdminPanelHelpSections, "Firm help sections", AdminTabHelp),
			panel(AdminPanelMarketplace, "Marketplace", AdminTabModules),
			panel(AdminPanelModuleAlerts, "Marketplace alerts", AdminTabModules),
			panel(AdminPanelInstalled, "Installed modules", AdminTabModules),
			panel(AdminPanelInstallFile, "Install from a file", AdminTabModules),
			panel(AdminPanelReplaced, "Replaced domains", AdminTabModules),
			panel(AdminPanelContracts, "Module service contracts", AdminTabModules),
			panel(AdminPanelBannerOrder, "Staff banner order", AdminTabModules),
			panel(AdminPanelTrustedKeys, "Trusted signing keys", AdminTabModules),
			panel(AdminPanelTokens, "API tokens", AdminTabAPI),
			panel(AdminPanelIssueToken, "Issue a token", AdminTabAPI),
			panel(AdminPanelOpeningInvoice, "Opening invoices", AdminTabMigration),
			panel(AdminPanelOpeningCSV, "CSV upload", AdminTabMigration),
			panel(AdminPanelSystemSeats, "Seats", AdminTabSystem),
			panel(AdminPanelProblems, "Problem reports", AdminTabSystem),
			panel(AdminPanelAudit, "Audit log", AdminTabSystem),
			panel(AdminPanelBackups, "Backups", AdminTabBackups),
			panel(AdminPanelDestinations, "Backup destinations", AdminTabBackups),
			panel(AdminPanelRestore, "Restore a backup", AdminTabBackups),
			panel(AdminPanelCarryover, "Work saved after a restore", AdminTabBackups),
			panel(AdminPanelUpdates, "Update history", AdminTabUpdates),
		},
	}
}

// AdminUserLayout declares the user edit page's panels in their default arrangement.
func AdminUserLayout() Page {
	return Page{
		ID: AdminUserPageID, Title: "Administrative user", Admin: true,
		Panels: []Panel{
			{ID: AdminPanelUserDetails, Title: "Account"},
			{ID: AdminPanelUserSignIn, Title: "Help them sign in"},
			{ID: AdminPanelUserDeactivate, Title: "Deactivate"},
		},
	}
}

// OfTab lists the page's panels on one tab, in their declared order.
func (pg Page) OfTab(tab string) []Panel {
	var out []Panel
	for _, p := range pg.Panels {
		if p.Tab == tab {
			out = append(out, p)
		}
	}
	return out
}
