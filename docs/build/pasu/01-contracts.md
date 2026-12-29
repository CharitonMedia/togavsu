# PASU-01: Native Pasu architecture decision

**Status:** Architecture and contracts only; no Pasu behavior is introduced by this PR.
**Baseline:** Togavsu core `fc48fc36173ecdba1afdf87a9f2f7f6f2204337b` on `build/pasu`.

## Decision

Build Pasu in Togavsu core, not as an installable module, another app, another identity, or a second writable store. Core owns one task and inbox service. Workflows remains optional for established templates and milestones. Reuse Chariton Media's owned code under core's Apache-2.0 license where useful, retaining required third-party notices. Existing calendar deadlines and reminders are distinct; do not replace them. There is no historical task migration program for the early alpha. Test ordinary current-core upgrades, preserve real firm records, and verify backup/restore before any eventual firm cutover. This ADR authorizes no data deletion or production change.

[Pasu uses ICM as a design reference](https://arxiv.org/abs/2603.16021v2), not as its permission or orchestration engine. [ICM Architect](https://github.com/RinDig/icm-architect) is MIT-licensed reference material; this PR copies no upstream code or templates. There is no upstream runtime, arbitrary shell/filesystem capability, or requirement for fully automatic workspace generation.

## Native seams and owners

| Existing seam at baseline | Pasu contract and owner |
|---|---|
| `internal/dashboard/catalog.json`, `CoreNav` in `internal/dashboard/nav.go`, and `GET /api/v1/nav/context` | **04:** One native Pasu page, immediately below Home by default; hide the entry when all three surfaces are off. My Board, Firm Board and Inbox share the Kanban & Inbox switch; Bots and Chat use their own. A visible tab never grants access. |
| `internal/dashboard/pagelayouts.go` (`RegisterPage`, `Arrange`) and `internal/pagelayout` | **04/06:** Reuse centralized panels, role defaults and user presets. Reorder, resize, hide and filter without changing task identity, canonical state or another user's layout. Admin viewing another user's board or inbox does not alter their preset. |
| `internal/settings/definitions.go` and `internal/settings/registry.go` | **02:** One server-owned, audited settings contract. Admins control firm toggles, budgets, approved profiles and grants; user layout and bot preferences cannot override them. |
| `internal/access/gate.go`, `internal/core/http.go`, `internal/core/mcp.go`, and `api/contract` | **02–08:** Browser actions, REST operations and generated native MCP tools call the same service guards. Later PRs add matching mounted operations, scopes and contract tests as their features land. No Pasu routes or tools are mounted by 01. |
| `internal/files` (`Folders`, `Create`, `SaveVersion`) and `internal/audit` | **06–08:** Resolve immutable file versions through the existing storage and access service. Use structured attribution, preserve identifiers and versions, and never log prompts, document bodies, raw provider diagnostics or secrets. |
| `internal/doctender/ai.go` (`Route`, `Call`), and `internal/modules/ai.go` (`CallAI`, `ai_call_log`) | **05:** Reuse transport and accounting patterns as appropriate through one shared native inference policy. Existing module caller authority is not a Pasu worker grant. |

## Surface switches

The three firm settings default ON on a clean install and ordinary upgrade unless explicitly overridden. Apply the settings at server read/write and worker admission/dispatch boundaries, not just the sidebar. OFF preserves eligible records and access to supported read/export paths; ON makes a surface available but never launches or replays work.

| Switch | What OFF does |
|---|---|
| Kanban & Inbox | Hide both boards and inbox, reject their writable operations and new inbox admissions. Conventional task access and otherwise authorized bot task activity continue. |
| AI Assistants & Workers | Reject new runs, triggers and bot effects. Safely cancel or drain in-flight work without effects after revocation; keep definitions, history and artifacts. Human tasks and direct AI chat continue. |
| AI Chat | Reject new interactive turns and chat entry points, cancel in-flight turns and record their attributable partial status where applicable. Keep conversations and filed records. Bot inference used for other authorized operations is independent. |

## Canonical records and ownership

- **Tasks and inbox (03/04).** A task's stable ID and revision are shared across personal, firm and matter views. Office tasks need no matter. The service owns `open`, `done` and `waived` states, an in progress mark on open tasks, canonical lane, priority, assignee, due date and attribution; a view owns only presentation. Use optimistic versions for mutations. An inbox record belongs to its recipient and points to the canonical task. Acceptance and assignment are atomic, idempotent and audited. A persistent run/stage or versioned artifact link never makes Markdown a source of task state.
- **Roles and grants (02–08).** No new matter walls for admins, attorneys or staff. Preserve existing client, accountant and attorney-only restrictions; enforce ownership/participation on private inbox and chat records, with authorized firm-admin oversight. A bot uses the intersection of the principal's authority, a current revocable grant, scope and the requested operation; a model output cannot widen these. Recheck before access and writes.
- **Inference (05).** Chat and bots use named administrator-approved connections. Check data policy before dispatch and resume and separately before any fallback. Record the actual route (endpoint, account, model and operation) and policy/evidence revision, without credentials. Display route-specific locality and verified retention markers with evidence provenance. Missing, stale or contradictory evidence is unknown; fail closed where the data policy requires it. Local/no-training and verified zero retention are not interchangeable. No silent unapproved fallback or presumed sign-in entitlement.
- **Chat (06).** One canonical thread and immutable transcript snapshots linked to known message revisions. Leave drafts private to author, authorized participants and firm administration. File explicitly to a verified matter folder via native storage, or to general office conversation storage with participant/admin access unless explicitly shared. Do not widen a restricted thread, duplicate source documents, or infer a filing audience. Enforce current permissions on file/read/share/search/export and preserve filed versions.
- **Bots (07/08).** One default personal assistant, optional user-owned assistants within approved grants, and administrator-published workers. Archive denies new work, safely stops or drains active work, and preserves attributed history. Start with a durable, resource-bounded Postgres queue, 1–2 active jobs by default; five to ten definitions is a sizing target, not a limit. Budget, lease, timeout, cancellation, fair admission and idle cleanup are server-owned; warn about resource use rather than allocating a dedicated resident model per bot.

## ICM contract and resume

Use logical firm, user, matter and office namespaces with run scopes. Small `AGENTS.md` catalogs route to relevant context. Versioned `CONTEXT.md` stage artifacts describe numbered sequential stages, exact authorized inputs, purpose, capability IDs, expected outputs, checks and any human approval. Stable sources are separate from working outputs. References are typed scope, record and immutable version IDs resolved through authorized storage, not paths to host files. Generated working files can describe state but cannot approve, grant, transition or publish it.

A database checkpoint binds scope, task/run/stage IDs, approved contract revision, pinned input/output references, check and approval state, attempt/lease revision and durable effect keys. The database is authoritative for grants, tasks, queue, checkpoints, approvals, document versions, effects and audit. Revalidate current grant, data route and pinned inputs before each stage and on fresh-worker resume. A revoked grant or failed check pauses/denies work; material input or contract changes invalidate affected approvals. Require attributable human approval before consequential action. Acquire and fence a lease and bind idempotency to the approved effect; reconcile ambiguous outcomes instead of blindly repeating them. An approved alternate model may resume using only the same checkpoint, after the same checks.

## Acceptance and sequence

**PASU-01-AC:** Review this decision and trace its seams and negative requirements to the staged criteria below. This adds to core PRD §§2, 4, 5, 7, 8.7, 8.9 and 8.19. Existing AC-002 (API/MCP), AC-003 (roles) and AC-010 (saved-layout pattern) are baselines to preserve, not claims of new feature acceptance. Downstream evidence uses synthetic records.

| PR | Merge prerequisites | Later evidence |
|---|---|---|
| 02 · #359 | 01 | Eight combinations on UI and service surfaces, admin writes/audit, upgrade defaults, disable/re-enable without spontaneous launch or replay, revocation and data retention. |
| 03 · #360 | 01; coordinate with 02 | Same task ID across views, stale write rejected, per-recipient inbox and atomic repeat-safe acceptance, fresh and ordinary upgrade. |
| 04 · #361 | 02, 03 | Native sidebar and role visibility, two independent presets, reset, keyboard/responsive checks, shared canonical task unchanged by layout. |
| 05 · #362 | 01; 02 settings contract established | Approve actual route, revoke it at resume, deny prohibited/unknown fallback, show the approved actual route and evidence. |
| 06 · #363 | 02, 05 | Both filing destinations, author/participant/admin rights, versioned repeat-safe filing, unauthorized broader access denied. |
| 07 · #364 | 02, 03, 05 | Ten or more definitions, measured queue and resource bounds, archive/revocation, typed namespace denials, restart and no duplicate effect. |
| 08 · #365 | 04, 06, 07 | Synthetic objective, bounded staged plan, canonical card, fresh-worker approved-model resume, failed check/approval stop and repeat-safe effect handling. |
| 09 · #366 | 01–08 | Exact integrated build, upgrade/backup/restore and rollback evidence, staged acceptance and unresolved limits recorded. |

**Validation boundary.** PASU-01 validates the contract against the named core seams, dependencies and acceptance IDs. There is no schema/UI/runtime behavior to exercise in this documentation-only decision. Those checks remain required in the implementation PRs.

**Rollback.** Revert the ADR before dependent work integrates, or amend the affected contracts explicitly once consumers depend on them. This PR has no data, migration, settings, service, or UI rollback. Acceptance and merges in this campaign apply only to `build/pasu`; promotion, production deployment and binary publication require separate approval.
