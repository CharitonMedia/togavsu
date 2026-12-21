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

The layout engine keeps independent working setups, named presets, user and role
defaults, panel order/dimensions, bounded presentation filters, and column names
and order. Layout saves do not grant record authority or alter canonical state.
When a surface is turned off, its page panels and tabs disappear without deleting
saved preferences. Conventional staff task access stays independent. Bots and
Chat each honor their own switch, but no runtime worker, model call, or chat
history is introduced by this stage.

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
