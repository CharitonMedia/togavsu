# PASU-09: Integrated Pasu acceptance and release readiness

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01 through PASU-08

## Scope
Integrated exact build with all enabled feature combinations; fresh install/current core upgrade, synthetic access and provider policy regressions, backup/restore, resource checks, UI QC. Verify no client data in CI. Protect actual firm records and preserve immutable file/audit ledgers. No special backwards compatibility for early alpha iterations. Defer unready optional AI/voice/RAG/agent adapters; Tattletail is an opportunity, not dependency. Release/deployment decision separate from code acceptance.

## Acceptance criteria
Passing executable tests on exact revision, all required independent checkpoints, user acceptance, backup/rollback documented; report pending items honestly. No deployment or main promotion by this draft.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
