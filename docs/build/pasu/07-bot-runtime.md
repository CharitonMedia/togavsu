# PASU-07: Resource-light assistant and worker runtime

Status: implemented on `pasu/07-bot-runtime`; validated through CI.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-03, PASU-05, PASU-06 (`PasuPicker`)

## Implemented architecture
- **Sealed storage (no schema migrations):** `internal/core/pasu_bots_store.go` stores firm runtime policy/budgets, logical bot definitions, per-user picker selections, durable runs/stages/checkpoints, idempotency records, and versioned ICM namespaces under `pasu.private.bots.*` via `settings.SealingStore`. Idle logical identities are lightweight metadata records with zero per-bot processes, VMs, or always-on models.
- **Identity & governance (`P07-01`):** `internal/core/pasu_bots.go` lazily provisions one default personal assistant per staff user, allows users to create/configure/archive additional personal assistants within admin tool/scope/resource ceilings (with soft sizing and memory warnings rather than a hard 5–10 cap), and restricts creating/configuring/publishing firm workers to firm administrators. Archiving preserves bot definitions, runs, checkpoints, and ICM history.
- **Bounded persistent queue & approval gates (`P07-02`):** `internal/core/pasu_bots_runs.go` enforces configurable admin concurrency/CPU/RAM/VRAM/token/time budgets (default 2 active jobs), queues excess runs durably, honors idempotency keys, supports safe cancellation/revocation, pauses consequential actions (`icm_write`) in `awaiting_approval` until explicit human approval, and measures runtime footprint via `GET /api/v1/pasu/bots/runtime`.
- **Minimal ICM namespaces & checkpoint resume (`P07-03`):** `internal/core/pasu_bots_icm.go` implements access-checked `firm`, `user`, `matter`, and `run` virtual namespaces with `AGENTS.md` catalogs, `CONTEXT.md` contracts, versioned references, strict traversal/symlink denial, untrusted context framing, and elevation refusal. `POST /api/v1/pasu/bots/runs/{run_id}/resume` resumes from DB-authoritative checkpoints (including after cold restart or approved model switch) without duplicating completed effects and rechecks live access/routes. `PasuTasks.VerifyStage` is wired to `verifyPasuBotStage`.
- **Shared Model · Effort picker (`P07-04`):** `web/templates/pasu/page.html`, `web/static/pasu-bots.js`, and `web/static/pasu-bots.css` mount `#363`'s `web/static/pasu-picker.js` directly in the compact bot header (`GET /api/v1/pasu/bots/models` for `inference.BotStage`). Changes persist per user (`PUT /api/v1/pasu/bots/{bot_id}/selection`), bind only the next newly admitted turn, leave admin worker defaults/profiles/grants/budgets and queued/running runs unchanged, and block unavailable choices before queueing or inference without fallback.
- **API/MCP contract parity:** `api/contract/pasu_bots.py`, `api/contract/scopes.py`, `internal/identity/scopes.go`, `api/openapi/v1/openapi.json`, `api/openapi/v1/mcp-tools.json`, `docs/api/coverage.md`, `docs/api/scenario-manifest.json`, and `docs/api/stage1-inventory.json`.
