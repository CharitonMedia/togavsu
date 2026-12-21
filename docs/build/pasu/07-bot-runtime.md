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

### Model and effort picker

- Display **Model · Effort** in the compact bot header. A Thinking control changes supported effort independently without requiring model reselection.
- Reuse #363’s shared picker and view model, including catalog refresh, exact selection identity, provider browsing, effort capability rules, responsive layout, accessibility and visible states. Chat-specific behavior introduces no runtime dependency.
- Apply changes only to the next newly submitted turn permitted by existing grants. Capture its exact selection at admission. Subsequent picker changes cannot retarget queued or running work, including after restart.
- Keep unavailable saved choices visible and blocked. Preserve unsent input, issue no inference request, enqueue no work and never fall back.
- Verify that selection changes leave admin worker defaults, published profiles, grants, resource limits and existing checkpoint/resume authorization unchanged.

**Comparison references** — [OpenMausBot](https://github.com/milind-soni/OpenMausBot/blob/a227aaf37b518e173c0a81a146ed89b6ae01c901/src/components/ModelPicker.tsx#L465-L492) · [T3 Code](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/apps/web/src/components/chat/ProviderModelPicker.tsx#L145-L161)

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
