# PASU-03: Core tasks and inbox foundation

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01; coordinate with PASU-02

## Scope
Create canonical native task, comment, handoff/inbox and assignment records and service/REST/MCP; reuse useful Workflows logic. Office tasks without a matter; matter links where relevant. Preserve standard open/done/waived semantics; board lane/priority/due date/source/assignee, version checks, idempotent inbox acceptance and direct assignment. Keep legal workflow templates/milestones optional; no duplicate writable task store. Fresh alpha schema; simple safe handling of existing firm data, no historical compatibility program.


Keep canonical task IDs and states across custom board layouts and ICM runs; add stable links to run/stage/checkpoint and versioned artifact references, without making Markdown a writable task authority. Enforce scoped reads/writes and server-side optimistic concurrency; stage completion or external effect requires authorized task service operation.

## Acceptance criteria
Synthetic contacts/matters/users: office and matter tasks, same ID across views, assignments and comments, atomic inbox acceptance, concurrent update, role/actor/audit checks. Add migration tests for new install and ordinary current core upgrade.


Test multiple user layouts on one task, stage link/idempotent handoff, simultaneous updates and unauthorized cross-scope references; editing a working Markdown file cannot alter the authoritative task status or approval.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
