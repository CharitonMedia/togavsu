# lay-admin notes (delete before hand-back)

Plan: admin page (page id "admin", tabs = admin tab ids) and admin user page ("admin-user")
declared in internal/pagelayout/pages_admin.go; Page.Admin keeps them admin-only (pageOK,
layout-pages list). Panels drawn by web/templates/admin/admin_panels.html with the matter
page's markup (panel-head, panel-ops, matter-grid, hidden-panels). Settings tab content
(PR 130) left alone.

Done: pages_admin.go, Page.Admin check, dashboard wiring, admin_panels.html, admin.html and admin_user.html use the grid.
Next: run tests, add tests (registry, setups on admin, render), guide text, previews, PR.
