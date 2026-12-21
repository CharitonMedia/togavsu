# PASU-02: Independent Pasu switches

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01

## Scope
Add settings registry entries and admin UI for Kanban & Inbox, Bots, and AI Chat, all ON by default. Each switch independent: preserve data, stop new actions on disabled surface, cancel/revoke disabled bot or chat operations safely; no automatic bot runs upon enable. Existing core functionality remains accessible. Use existing design system, event/audit and API/MCP contracts.

## Acceptance criteria
Test all eight combinations at service and route boundaries, admin-only setting writes, audit/default/reset, and disable/re-enable without data loss. UI QC required.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
