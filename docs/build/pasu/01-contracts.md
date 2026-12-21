# PASU-01: Native Pasu architecture and scope

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
None

## Scope
Approve the native Pasu scope as an addition to the core PRD; record service boundaries and acceptance IDs. Core owns one canonical task/inbox service. Workflows remains optional for templates and milestones; reuse owned code under the core Apache-2.0 license with required third-party notices. Early alpha: fresh schema is sufficient, no legacy upgrade compatibility program. Back up actual firm data before any cutover; no destructive change in this PR. Preserve current core roles (no matter walls); enforce scoped bot/user access, no body text or secrets in logs. Record UI/API/MCP contracts and stage dependencies. Define three independent switches and shared inference policy. No standalone app or module.


Adopt a hybrid ICM (Interpretable Context Methodology) context architecture: Togavsu's database remains authoritative for tasks, approvals, scope and run state; scoped logical firm/user/matter/run folders provide portable context. Use small AGENTS.md routing catalogs, CONTEXT.md stage contracts, versioned references to existing documents, numbered stages where sequential, working outputs and explicit review gates. Reuse centralized navigation/layout registry; Pasu immediately below Home; one default personal assistant per user, additional user-owned bots within admin policy, admin-published workers. ICM Architect (https://github.com/RinDig/icm-architect, MIT) and paper https://arxiv.org/abs/2603.16021 are design references; preserve notices for any selected code. No upstream runtime or dependency required.

## Acceptance criteria
Decision record and contract review accepted; no feature claimed implemented; all subsequent work uses the same ownership and authorization boundaries.


ADR documents folder namespace, canonical ownership, role and bot scope, checkpoint and review semantics, no duplicate document store, no independent layout engine, and no dependency on full automatic plan generation for initial cutover.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
