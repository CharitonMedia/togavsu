# PASU-07: Resource-light assistant and worker runtime

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03, PASU-05

## Scope
Native bot identities and bounded execution (5–10 logical bot definitions, 1–2 active jobs by default); persistent queue/run status, scoped grants and cancellation, actor attribution, resource limits. Shared inference and tool broker; no per-bot VM, always-on model or arbitrary shell access. User-initiated runs first; background work only under revocable grants. Model cannot grant itself permissions.

## Acceptance criteria
Synthetic queue/restart, idempotency, disabled/revoked/cancelled runs, no unauthorized tool use or fallback, explicit human approval for consequential actions; measure idle/active resources on suitable test host.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
