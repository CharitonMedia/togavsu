# PASU-03: Core tasks and inbox foundation

Status: native implementation; independent review and hosted validation required.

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
Before ready for review, verify the exact revision with hosted tests and independent review. Record failure-path results and a simplification/debt review. No UI changes are included.

## Implementation evidence

`2450_pasu_tasks.sql` adds canonical tasks, comments and addressed handoff receipts.
The same task identifier is used by the firm, assigned-to-me and matter reads.
Direct assignment and task edits take a current version. Accepting an inbox item
assigns an existing open task and records the accepted version atomically; it does
not mark the task done, duplicate a task, or reverse later deliberate assignments
on replay. Self-handoffs require ordinary task reassignment authority whenever
they would change ownership, checked against the current task at send and accept.
A send request key is scoped to the authenticated sender and bound to
both the task and recipient. All 7 write operations also honor the core REST/MCP
idempotency header. A content-free inbox event is visible only to the named
recipient in activity or timeline; modules do not receive it. Canonical task
events contain no task/comment text, file pins or private handoff IDs. The
append-only audit ledger records actor and changes. Audit access inherits the
underlying task or inbox read scope. Attachment history stores
only opaque old/new file-version references, with current task and exact file
authorization enforced again when an audit reader tries to retrieve them.

Pasu task/matter scopes preserve existing staff-wide matter access, excluding
client and accountant-only roles; changes returning an existing task need read
and write scopes for a bearer; the native service enforces operation scopes
independently of REST/MCP. An unchanged edit or direct assignment creates no
revision. All native rows carry shared ID/creation/modification metadata. Inbox
read/accept rules are distinct. Send and
new accept honor the PASU-02 admission guard, while retained reads, prior
acceptance receipts and ordinary task writes continue when Inbox is disabled.
Stage links have a native verifier interface but no public write endpoint. PASU-07
supplies the actual canonical run/stage/checkpoint adapter; supplied raw IDs and
Markdown do not authorize any transition. The tests exercise a synthetic adapter
without creating a second source of stage authority. File links reuse existing
file ACLs and pin exact versions. Losing file access removes the link from the
task response without removing the task or rewriting the file.

The migration is additive and ordinary upgrades preserve existing records. An
empty schema can be unwound; once tasks exist the down step refuses to drop data,
so rollback uses an approved, verified backup procedure instead.

Scoped check before hosted CI: Go format, whitespace, OpenAPI/MCP generation and
Stage 1 inventory generation. Composed tests cover fresh setup, ordinary upgrade,
matter and office tasks, actor restrictions, direct assignment, stale revision,
atomic concurrent accept, later assignment survival, undo/re-enable behavior,
immutable artifact revocation/restoration, private event receipts and REST/MCP parity. The hosted suite is required
to establish that they pass. No navigation, board UI, bot side effects or deployment
are in this PR; presentation and notification delivery are carried by later stages.
