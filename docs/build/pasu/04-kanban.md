# PASU-04: Firm board, personal boards and inbox

Status: native implementation on the existing staged branch; exact hosted verification and independent review required.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03

## Scope
Create native Pasu navigation, firm and user boards, matter-linked card views, personal inbox with accept/delegate/direct assign, notifications, filters and accessible move controls. Admin view all boards/inboxes. Apply existing core roles and private inbox visibility; no matter walls. Use underlying canonical service, not copied rows; task list stays available when board off.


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
Admin inspection is bounded to the selected board or receipt owner's view; it
does not switch credentials, mutate another person's layout, or allow acceptance
as another user. Fresh assignment and handoff notices are in-app only, addressed
to the appropriate active user, committed in the same transaction, and never
reissued on request replay, a no-op assignment, or a failed write. Viewing Inbox
does not acknowledge a task; accepting does. Opening its notice acknowledges only
the notice through the shell's existing notification controls. Its deep link
opens only the currently accessible assigned task or addressed receipt, even
when the item falls outside the active layout or filters. Listing, counting,
opening and acknowledging notices revalidate recipient authority, the board
switch and the current task or inbox scope. The bell previews unread notices;
full history can page through currently authorized notices even at cap one.
The default in-app list includes Pasu; an existing explicit firm channel list
continues to take precedence. Notice creation, first acknowledgement and
deletion atomically write a minimal audit and a recipient-only lifecycle event. The event
names its actor and notification only, without a link, matter, title or handoff;
modules do not receive those events. Notification listing performs current
authorization in keyset batches; a single record is read by ID and recipient.
Native task creation uses the shared
idempotency store; repeat submissions do not create another task or notice.
Bulk acknowledgement applies the same current visibility rules as a single
notice read, including matter-scoped notices that predate Pasu. Notice
mutations hold shared locks on canonical Pasu task sources through commit,
so a concurrently reassigned task is rechecked before acknowledging its notice.
Notice mutations hold and revalidate the recipient's active identity and
authenticated roles; a client acknowledgement cannot span two linked
contacts. Native task actions also recheck the board switch after using
the canonical service, before committing any action, notice or receipt.
Legacy ordinary matter notices use matter access, not broader accountant
trust permissions. The named native financial notices retain the
accepted notification policy. Their originating billing and payer rules
are unchanged; this stage adds no billing reachability. Generic
creation has a distinct structured title audit even for bearer calls.
Client identity, access window, party membership and matter status come
from one committed query per authorized batch. The board switch orders
notice mutations and new handoffs across the browser, REST and MCP
after source locking, including when the setting still uses its default.
Within the configured key retention period, a keyed bulk notice acknowledgement
cannot acknowledge later arrivals on replay. Native creation and bulk reads
store private, ID-only receipts so selective restore carries replay protection
with the task or all the changed notice rows. Those receipts are never sent
to API or browser clients.

The layout engine keeps independent working setups, named presets, user and role
defaults, panel order/dimensions, bounded presentation filters, and column names
and order. Layout saves do not grant record authority or alter canonical state.
When a surface is turned off, its page panels and tabs disappear without deleting
saved preferences. Conventional staff task access stays independent. Bots and
Chat each honor their own switch, but no runtime worker, model call, or chat
history is introduced by this stage.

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
| Read paths | Board/inbox views and Pasu notices respect the live switch plus current ownership/matter scope; canonical retained Inbox reads keep the existing authorized history contract | No disabled board UI or private notice/event; only supported authorized historical and conventional reads |
| Notice mutations and retries | Current recipient and source locks, then shared gate for new Pasu acknowledgement or deletion; matched key replay has no effect | Pending Pasu acknowledgement or deletion is rejected or omits hidden rows; ordinary authorized notices remain independent |
| Presentation and sibling tabs | Native preferences are the viewer's own layout; the role-scoped layout registry grants no task authority. Bots/Chat keep independent switches and do not execute in this stage | Preserve layouts and presets; disabled panels hide; no canonical effect or sibling runtime |

## Validation

Mounted fixtures are named TestPGPasuWorkspaceSwitchesAndRoles,
TestPGPasuWorkspaceHandoffLayoutAndNotifications,
TestPGPasuBoardContractAndFocusedNotifications and
TestPGPasuHistoricalMatterFiltersCannotFileNewTasksAcrossInterfaces.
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
