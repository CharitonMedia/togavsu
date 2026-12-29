# PASU-04: Firm board, personal boards and inbox

Status: native implementation is staged; historical notice behavior below is required for acceptance and not yet verified.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03

## Scope
Create native Pasu navigation, firm and user boards, matter-linked card views, personal inbox with accept/delegate/direct assign, notifications, filters and accessible move controls. Admin view all boards/inboxes. Use existing core role and matter rules for live records. The recipient retains their historical notice; administrators can inspect all Pasu history. Use underlying canonical service, not copied rows; task list stays available when board off.


Place Pasu immediately below Home in default native sidebar. Single Pasu page with My Board, Firm Board, Inbox, Bots and Chat surfaces as enabled. Reuse centralized user-page layout/panel registry, existing preset and default mechanisms (user and role defaults), not a separate layout engine. Support per-user panel order/size/visibility, presets, columns mapping to canonical states, filters, preferred firm view and bot activity. Layout is presentation only; admin views all boards/inboxes without changing another user's preferences.

## Acceptance criteria
Two synthetic staff accounts can hand off, accept, reassign and view the same task once. Board movement, filters, concurrency, permissions, narrow screen/keyboard, screenshots and console checks.


Two staff accounts independently customize/persist/reset layouts and defaults, including column/filter/panel changes and switching presets; the shared task ID/status stays canonical, peers' layouts stay unchanged. Test sidebar near top, enabled tabs with all switch combinations, accessible responsive UI and admin viewing.

## Implementation

Pasu uses the main shell and the shared layout registry; it creates no separate
record store, user identity, migration or React bundle. Firm and personal rows
use the canonical task service, and filters are applied before cursor pagination.
Moving a card or accepting an Inbox item works with the existing task version.
REST and MCP expose the same task filters and receipt-owned forwarding, with
server-side role and receipt checks. Native matter pickers search beyond the
initial page through the existing authorized lookup. Filters include readable
historical matters. Canonical creation (native, REST and MCP) uses the practice
pickable policy and locks the current matter before refusing closed, archived,
or Conflict No-Go records. Retained tasks remain readable.

### In progress column

The board shows Open, In progress, Done and Waived. In progress is a mark on an
open task (`in_progress`, migration 2640), not a fourth state: the task's `state`
stays `open` until it is done or waived, and closing it clears the mark. Every
reader that knows only the three states therefore keeps treating started work as
unfinished, handoffs still work on it, and an edit that sends back `state: open`
leaves it in place. REST and MCP clients read `in_progress` on the task, set it on
the ordinary task update under the same scopes, and can filter by it. The board's
Open filter includes started work.

A saved column order still names the three states; In progress always follows
Open, so setups saved before it keep their order and names.

### What the board looks like and how it is used

`internal/core/pasu_board.go` prepares the cards, `web/static/pasu-board.css` holds the
colors, and `web/static/pasu-board.js` drives the page.

- **Color has one meaning each.** A column's color says where a task stands: blue is
  open, purple in progress, green done, gray waived. Red and orange are kept for work
  that needs attention: late, due today or tomorrow, urgent, high. Words or an icon
  always say the same thing. Initials are colored by the order people joined, so the
  first eight people never share a color and a new hire changes nobody's.
- **Order.** Unfinished columns show what is due first, then what is most urgent, then
  undated work. Finished ones show the latest change first. Each state is read on its
  own, up to `api.max_page_size` open tasks and `api.page_size` finished ones, so
  finished work can't push open work off the board.
- **Changing a task.** A card opens in a box (`GET /pasu/task`, the box alone) that saves
  the name, column, person, due date, priority, details, lane and a comment as one
  change with one version check (`POST /pasu/actions/save`). A refused change is shown
  again with everything that was typed.
- **Moving a card.** Drag it, press the circle for done, or use Move, which works by
  keyboard and on a phone. All of them submit the card's own form with the same version
  check. The message afterwards offers Undo, which is another move.
- **Finding.** Search, people, Late and Due this week work on the cards already on
  the page. Filter asks the server, as before, and keeps its saved defaults.
- **Clearing.** Finished cards have Clear, and Done and Waived have Clear all. A cleared
  task leaves the boards for everyone, because the boards show one shared record. It is a
  time on the task (`cleared_at`, migration 2641), not a state: the task's state, version,
  comments, history and API answers stay as they are, each clearing is in the audit log,
  and moving the task to another state puts it back. Clear all asks first, takes what the
  column's filters select, and leaves tasks that changed after the page was drawn. One mark
  covers everything it took, so Undo puts back exactly that. `cleared=1` shows a board's
  cleared tasks, where they can be searched, opened and put back. REST and MCP clients go
  on seeing a cleared task as done or waived.
- **Narrow boards.** A phone, or a board made narrow in Customize, shows one column at a
  time with a colored button for each.
- **The Board guide panels** start hidden. A saved setup that shows them still does.

Going back: an older core ignores the column and shows started cards under Open.
Migration 2640's down step drops the column and keeps every task, and so does
2641's, after which cleared tasks are back on the boards. A setup saved
with an In progress name or default filter has to be reset before an older core
will save changes to it.

### Durable notice and firm history

- Administrators may inspect all Pasu boards, tasks, Inbox items, notices, and
  related firm events. Inspection does not impersonate a recipient, change
  someone else's read state, or accept a handoff on their behalf.
- Assignment and handoff notices are delivered to the appropriate recipient's
  bell. Delivery is not a separate permission boundary for administrators.
  For the active recipient, the existing notice and its historical link
  remain readable after moves, reassignment, completion, archiving, or a
  change in live board availability. Clearing an alert must not erase its
  historical entry.
- Open the historical notice at /pasu/notices/{notice ID}, independent of a live card
  or receipt lookup. Show what was recorded at the time, with the reason,
  time and related record where available. Reuse existing retained evidence;
  older entries with only a generic notice must not be presented as full
  historical task snapshots. A separately offered link to the current item
  still enforces its current permissions and may show newer content only to
  users authorized for it. The recipient and administrator use a separate
  archive. This is the firm owner's Dec. 21 Pasu acceptance rule, not an
  expansion of the core PRD §8.9 bell or ordinary notification APIs. The
  recipient alone reads or dismisses a live notification; viewing the
  retained archive does not acknowledge it. Clients see only material
  explicitly put in the client portal. The live bell, acknowledgement,
  and ordinary event feed keep
  their current source, role, and switch checks. A legacy shared link that
  matches more than one notice opens the archive rather than picking a notice.
  Recovered rows without provable native provenance do not gain archive access.
- Pasu actions append actor, timestamp, action and safe record references to the
  existing firm's event log. Do not copy sensitive contents into that log.
  Corrections, acknowledgement and dismissal add events rather than replacing
  the original. Administrators can inspect events after the live item or
  notice display state changes. Existing notice and task audit provenance
  remains useful after backup recovery.
- Legacy ordinary matter and native financial notifications retain their
  accepted access and behavior. Keyed bulk acknowledgement retains bounded,
  private, ID-only receipts; a replay does not acknowledge newer arrivals.
  The existing unkeyed mark-all behavior remains unchanged.

The layout engine keeps independent working setups, named presets, user and role
defaults, panel order/dimensions, bounded presentation filters, and column names
and order. Layout saves do not grant record authority or alter canonical state.
When a surface is turned off, its page panels and tabs disappear without deleting
saved preferences. Conventional staff task access stays independent. Bots and
Chat each honor their own switch, but no runtime worker, model call, or chat
history is introduced by this stage.

## Firm activity

Staff see their own handoff receipts and acceptances in regular activity. Under
the firm owner's December 21 decision, administrators also see other
employees' handoff events in regular firm activity and matter timelines, not
just in the archive. Personal API tokens retain the usual event and
`pasu_inbox:read` requirements. That visibility does not authorize accepting
for another employee, delivery to modules, or any client portal access.

## Switch and transaction coverage

The writer takes the existing settings lock exclusively. Fresh actions take
its shared side after their canonical locks and before commit. A disable
committed while an action waits wins; a disable arriving after the shared
lock waits for that already authorized action. No action is promoted to a
different interface or retried through an OFF switch.

| Surface | Authorization and ordering | When Kanban/Inbox is OFF |
| --- | --- | --- |
| Native create | Early page gate; same core keyed transaction as canonical creation; shared gate after matter/assignee checks, before commit of task, notice or replay record | No fresh native task; an existing form replay has no effect or private body |
| Native move/assign | Early page gate; canonical task/version and assignee checks; shared gate before the action transaction commits | No card movement, reassignment or notice from a blocked native action |
| Native/REST/MCP Send and Delegate | Early Inbox gate and scoped source/recipient; shared gate after task and active recipient locks, before fresh receipt, audit, event or notice | No fresh handoff; existing sender-key and transport replay behavior is not changed |
| Native/REST/MCP Accept | Task and owned-receipt locks first; existing accepted replay remains a read; fresh assignment and active recipient check, then shared gate before committing the acceptance tuple | A blocked fresh acceptance rolls back assignment, version, audit, events and acceptance; recorded authorized replays never reassign |
| Conventional task REST/MCP | Existing staff/matter/version checks; not an Inbox admission or a native board action | Authorized task/list/comment/link operations remain available; they do not produce Pasu notices while OFF |
| Read paths | Live board and Inbox use current authorization; stable notice history is readable by its recipient and administrators | No live board UI; retained notice and firm event history remain available |
| Notice mutations and retries | Recipient-only read/dismiss state never removes the original notice or core event; matched key replay has no effect | The read-only archive remains available when the board is off; live acknowledgement still uses current source and feature permission |
| Presentation and sibling tabs | Native preferences are the viewer's own layout; the role-scoped layout registry grants no task authority. Bots/Chat keep independent switches and do not execute in this stage | Preserve layouts and presets; disabled panels hide; no canonical effect or sibling runtime |

## Validation

Mounted fixtures are named TestPGPasuWorkspaceSwitchesAndRoles,
TestPGPasuWorkspaceHandoffLayoutAndNotifications,
TestPGPasuBoardContractAndFocusedNotifications and
TestPGPasuHistoricalMatterFiltersCannotFileNewTasksAcrossInterfaces.
Historical acceptance must cover reassignment, completion, archive or disable, administrator inspection without impersonation, recipient isolation, and append-only event metadata.
They use synthetic staff and
cover all eight combinations, native nav and route authorization, independent
preset application, no foreign preference mutation, versioned actions, recipient
scope and idempotent notices. The hosted UI visual QC runs
TestPasuWorkspaceBrowser and archives the default desktop, phone and customized
narrow desktop main/side screenshots, plus pasu-qc.json. The touch test proves
its pointer hits above fixed navigation, and both narrow desktop layouts verify
usable select/button bounds, keyboard focus and no extra state change. A phone
Inbox case verifies actual wrapping and reachable controls for a long handoff. No product checks were run on a user's machine. Exact hosted
execution and independent review are required before readiness.

## Privacy-preserving rollback

1. Turn off the Kanban/Inbox setting on the guarded build. Retain canonical
   tasks, notices, and event history. Test that the workspace is disabled and
   Pasu notices/events are absent from account history and module deliveries
   while ordinary authorized task reads still work.
2. **Do not revert this whole change or boot an older binary after use.**
   Historical notices contain private links and the old event consumer does not
   recognize the new recipient-only record classes. Keep the trust notice
   scope checks, practice feed checks and module exclusions in any rollback
   build. A forward fix or a UI-only rollback can preserve them.
3. Before approving any previous binary, verify on an isolated copy that no
   native Pasu notice or private lifecycle event exists and that its consumers
   cannot expose retained data. If any are present, the guarded rollback
   build is mandatory; do not delete notice, task or audit records to pass the
   prerequisite. Stage 04 performs no production revert or cleanup.
