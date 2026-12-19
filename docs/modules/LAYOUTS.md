# Screen layouts for module screens

Every person in a firm can arrange the screens they use. Core screens do this with a
setup bar and Customize buttons on each panel. A module screen gets the same tools: the
core keeps each person's arrangement and saved setups, and the module draws its screen
in that order. Staff, paralegals, attorneys, and admins all arrange screens the same way.
A layout never changes who can see what; the module still asks the core for data as the
viewer.

## 1. Declare the screen in the manifest

List each arrangeable screen under `layout_pages`, with its panels in the order the
screen draws them before anyone changes it.

```yaml
layout_pages:
  - id: review              # slug, starts with a letter, up to 32 characters
    title: Review queue     # one line, up to 80 characters
    tabs:                   # optional, up to 12
      - id: open
        title: Open
    panels:                 # 1 to 40
      - id: filters
        title: Filters
      - id: queue
        title: Waiting list
        tab: open           # optional; on a page with tabs, empty means the first tab
      - id: help
        title: Help
        side: true          # optional: starts in the side column
        hidden: true        # optional: starts hidden
```

Page, tab, and panel ids are unique within their list. A module declares up to 20 pages.
The limits are `domain.ModuleLayout*`; the install check refuses a manifest past them
with the field that is wrong, such as `layout_pages[0].panels[2].id`.

The core keeps the page's layouts under the id `m.<module>.<page>`, such as
`m.case-review.review` (`modulekit.LayoutPageID`). That id can't match a core page or
another module's page. While the module is enabled, `GET /api/v1/layout-pages` lists the
page, and agents read and write a person's arrangement with
`GET` and `PUT /api/v1/me/layout?page=m.case-review.review`, like any core screen. When
the module is disabled or removed, the page leaves the list; saved arrangements come
back when it is enabled again. An update that adds a panel shows it after the panels a
person already placed.

## 2. Draw the screen and mount the form handler

`pkg/modulekit` gives you a client for the core's layout calls, a view that draws the
setup bar and Customize buttons as plain forms, and a handler for those forms. The
frame posts the forms to the module; the handler calls the core as the viewer and sends
the frame back to the screen.

```go
lc := modulekit.LayoutClient{Core: coreURL, Token: apiToken, Module: "case-review"}
mux.Handle("/layout/", modulekit.LayoutFormHandler(lc))
mux.HandleFunc("GET /review", func(w http.ResponseWriter, r *http.Request) {
	v, err := modulekit.LayoutViewFor(r, lc, "review", "/m/case-review/layout")
	if err != nil {
		http.Error(w, "Togavsu couldn't load this screen. Reload the page.", http.StatusBadGateway)
		return
	}
	fmt.Fprintf(w, `<link rel="stylesheet" href="%s">%s<div class="matter-grid">`, modulekit.CoreStylesheet, v.Bar())
	for _, side := range []bool{false, true} {
		fmt.Fprintf(w, `<div class="%s">`, map[bool]string{false: "matter-main", true: "matter-side"}[side])
		for _, p := range v.Column("open", side) {
			fmt.Fprintf(w, `<section class="card panel" id="panel-%s"><div class="panel-head"><h2>%s</h2>%s</div>`,
				p.ID, template.HTMLEscapeString(p.Title), v.Buttons(p.ID))
			drawPanel(w, r, p.ID) // your panel body, read from the core as the viewer
			fmt.Fprint(w, `</section>`)
		}
		fmt.Fprint(w, `</div>`)
	}
	fmt.Fprintf(w, `</div>%s`, v.HiddenPanels("open"))
})
```

What each piece does:

- `LayoutViewFor(r, client, page, action)` reads the frame's context token (`?context=`),
  Customize mode (`?edit=1`), and the notice a change left (`?layout_notice=`) from the
  screen's address, and asks the core for the viewer's arrangement. `action` is the frame
  address where the handler is mounted: `/m/<module>/` plus the handler's path.
- `v.Bar()` is the setup bar: setup picker, Customize or Done, Save as, Reset, and Manage
  setups (Open, Make default, Overwrite, Rename, Delete). While an admin customizes, it
  also offers Set starting layout. It shows the notice and, in Customize, a short hint.
  `LayoutViewFor` copies `X-Togavsu-Session-CSRF` into each form when the core supplied it.
- `v.Column(tab, side)` lists the shown panels of a tab ("" on a page without tabs) and
  column, in the viewer's order. The example above declares the `open` tab, so it passes
  `"open"`. `v.Visible(id)` tells you whether a panel is shown, so you can skip loading
  data for a hidden one.
- `v.Buttons(id)` is a panel's Customize buttons (Move up, Move down, Move to the other
  column, Hide). Each move names the shown panel it passes, so hidden panels don't get
  in the way. Outside Customize it draws nothing.
- `v.HiddenPanels(tab)` lists hidden panels with Show buttons, in Customize only. Pass the
  same tab id as `Column`.
- `LayoutFormHandler(client)` takes the forms' posts, makes the change, and sends the
  frame back with a short notice. A refused change, such as a setup name already in
  use, comes back as the notice. The return address must be a path on this site.

The markup uses the core's class names (`page-setups`, `panel-ops`, `hidden-panels`,
`customize-hint`), so a frame that links `modulekit.CoreStylesheet` looks like the
core's screens.

## 3. Calling the core yourself

Each `LayoutClient` call takes the frame's context token and answers the arrangement as
it stands after the call:

| Func | Core call |
| --- | --- |
| `Arrangement(ctx, contextToken, page)` | `GET /api/v1/modules/{module}/layout-pages/{page}` |
| `PanelOp(ctx, contextToken, page, panel, op, past)` | `POST .../panels/{panel}/{op}` with `{"past": ...}` |
| `SaveSetup(ctx, contextToken, page, name, makeDefault)` | `POST .../setups` with `{"name": ..., "default": ...}` |
| `ApplySetup(ctx, contextToken, page, setupID)` | `POST .../setups/{setup_id}/apply` |
| `DefaultSetup(ctx, contextToken, page, setupID)` | `POST .../setups/{setup_id}/default` |
| `DeleteSetup(ctx, contextToken, page, setupID)` | `DELETE .../setups/{setup_id}` |
| `Reset(ctx, contextToken, page, setupID)` | `POST .../reset` with `{"setup_id": ...}` |
| `RenameSetup(ctx, contextToken, page, name, setupID)` | `POST .../setups/{setup_id}/rename` with `{"name": ...}` |
| `OverwriteSetup(ctx, contextToken, page, setupID)` | `POST .../setups/{setup_id}/overwrite` |
| `SetRoleLayout(ctx, contextToken, page, role)` | `POST .../role-layout` with `{"role": ...}` |

`op` is `PanelHide`, `PanelShow`, `PanelUp`, `PanelDown`, `PanelSide`, or `PanelMain`.
`LayoutStandard` is the setup id of the page as the manifest declares it; `Reset` with
an empty id opens the viewer's default setup, else the standard layout.

The calls use the module's API token and the context token in
`X-Togavsu-Context-Token`, so they act for the person looking at the frame. A module
reaches only the pages it declares: another module's page answers `forbidden`, a page
the manifest doesn't list answers `not_found`, a call with no context token answers
`validation`, and a full set of saved setups answers `layout_limit`. Match on
`modulekit.Code(err)`, never on the message.

Declare `layouts:read` to read an arrangement and `layouts:write` to change one,
including a role's starting layout. A token needs both to receive the arrangement
after a change. A token with only `layouts:write` can still make the change; the
answer is `{"acknowledged": true}` and does not include panels, saved setups, or
their names. A token with only `layouts:read` can read and cannot change. A token
with neither is refused. The same ownership rule applies when the module calls the
shared layout API: it can read and write only `m.<its id>.<page>`, not another
module's page, a core page, or home.

The arrangement (`LayoutArrangement`) holds:

- `panels`: every panel in display order, main column first, then side, hidden ones in
  their place. Each has `id`, `title`, `tab`, `column` (`main` or `side`), `side`,
  `hidden`, and `order` (its place in its column).
- `setups`: the viewer's saved setups (`id`, `name`, `default`, `current`).
- `reset_options`: the Reset choices: the default setup first, the other setups, then
  the standard layout.
- `current`: the name of the setup the screen shows now, empty for unsaved changes.
- `setup_limit` and `can_save`: how many setups a person may keep on each page, and
  whether there is room for one more.
