# lay-admin notes (delete before hand-back)

Plan: admin page (page id "admin", tabs = admin tab ids) and admin user page ("admin-user")
declared in internal/pagelayout/pages_admin.go; Page.Admin keeps them admin-only (pageOK,
layout-pages list). Panels drawn by web/templates/admin/admin_panels.html with the matter
page's markup (panel-head, panel-ops, matter-grid, hidden-panels). Settings tab content
(PR 130) left alone.

Done: worktree, plan.
Next: pages_admin.go, dashboard wiring, templates, tests, previews, PR.
