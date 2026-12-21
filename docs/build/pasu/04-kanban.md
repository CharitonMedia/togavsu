# PASU-04: Firm board, personal boards and inbox

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03

## Scope
Create native Pasu navigation, firm and user boards, matter-linked card views, personal inbox with accept/delegate/direct assign, notifications, filters and accessible move controls. Admin view all boards/inboxes. Apply existing core roles and private inbox visibility; no matter walls. Use underlying canonical service, not copied rows; task list stays available when board off.


Place Pasu immediately below Home in default native sidebar. Single Pasu page with My Board, Firm Board, Inbox, Bots and Chat surfaces as enabled. Reuse centralized user-page layout/panel registry, existing preset and default mechanisms (user and role defaults), not a separate layout engine. Support per-user panel order/size/visibility, presets, columns mapping to canonical states, filters, preferred firm view and bot activity. Layout is presentation only; admin views all boards/inboxes without changing another user's preferences.

## Acceptance criteria
Two synthetic staff accounts can hand off, accept, reassign and view the same task once. Board movement, filters, concurrency, permissions, narrow screen/keyboard, screenshots and console checks.


Two staff accounts independently customize/persist/reset layouts and defaults, including column/filter/panel changes and switching presets; the shared task ID/status stays canonical, peers' layouts stay unchanged. Test sidebar near top, enabled tabs with all switch combinations, accessible responsive UI and admin viewing.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
