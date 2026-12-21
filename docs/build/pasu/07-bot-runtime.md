# PASU-07: Resource-light assistant and worker runtime

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03, PASU-05

## Scope
Native bot identities and bounded execution (5–10 logical bot definitions, 1–2 active jobs by default); persistent queue/run status, scoped grants and cancellation, actor attribution, resource limits. Shared inference and tool broker; no per-bot VM, always-on model or arbitrary shell access. User-initiated runs first; background work only under revocable grants. Model cannot grant itself permissions.


Provision one default personal assistant per user; user can create, configure and archive additional personal assistants/specialists within admin model/tool/scope and resource grants. Admin creates/configures/publishes firm workers and shared office assistants; users invoke approved profiles, not elevate grants. 5–10 definitions is sizing target, not hard-coded cap; default 1–2 concurrent active jobs, configurable admin CPU/RAM/VRAM/concurrency/token/time budgets, memory warning at creation, measured runtime pressure and queue admission; idle identities need no separate model/process. Archive identities without erasing history; cancel/revoke safely. Implement minimal ICM logical namespaces firm/user/matter/run using access-checked native storage, AGENTS.md catalogs, CONTEXT.md contracts, versioned references, stage outputs and durable DB-authoritative checkpoints. No raw arbitrary filesystem or shell access; prevent traversal, symlink escape and instruction injection; recheck access and route on resume.

## Acceptance criteria
Synthetic queue/restart, idempotency, disabled/revoked/cancelled runs, no unauthorized tool use or fallback, explicit human approval for consequential actions; measure idle/active resources on suitable test host.


Provision default and create/archive extra bots, enforce admin worker publishing vs user invocation, preserve history, queue excess work and measure idle/active footprint of 10+ logical identities. Cold restart or approved model switch resumes from scoped checkpoint with no duplicated side effect; deny traversal, unauthorized cross-scope read/write, untrusted instruction/tool elevation, disabled bots and revoked routes.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
