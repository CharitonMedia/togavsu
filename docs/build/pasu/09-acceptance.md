# PASU-09: Integrated Pasu acceptance and release readiness

Status: integrated acceptance suite implemented for `build/pasu`; release and `main` promotion remain separate decisions.

Target: `build/pasu` in Togavsu core.

## Dependencies
PASU-01 through PASU-08 (all merged into `build/pasu`):
- PASU-01: Contracts and shared Pasu architecture (`docs/build/pasu/01-contracts.md`)
- PASU-02: Independent per-surface feature switches (`pasu.kanban_inbox_enabled`, `pasu.bots_enabled`, `pasu.chat_enabled`) (`docs/build/pasu/02-settings.md`)
- PASU-03: Canonical task core and inbox handoffs (`docs/build/pasu/03-task-core.md`, migration `2470_pasu_tasks.sql`)
- PASU-04: Kanban board, inbox UI, centralized per-user layouts/presets, and near-top Pasu navigation (`docs/build/pasu/04-kanban.md`)
- PASU-05: Inference registry, route approvals, attested evidence, and catalog discovery (`docs/build/pasu/05-inference.md`)
- PASU-06: Native Pasu chat, effort picker, keyset pagination, and private/matter filing (`docs/build/pasu/06-chat.md`)
- PASU-07: Resource-light assistant & worker runtime, virtual ICM namespaces, bounded queue, human approval gates, and checkpoints (`docs/build/pasu/07-bot-runtime.md`)
- PASU-08: Objective-driven assistant plans, specialist stage execution, review gates, and versioned artifacts (`docs/build/pasu/08-assistant-ui.md`, migration `2480_pasu_assistant.sql`)

## Scope and Integrated Acceptance Matrix

Executable Postgres integration coverage on the exact `build/pasu` revision lives in `internal/core/pasu_acceptance_pg_test.go`, alongside the per-stage suites (`pasu_settings_pg_test.go`, `pasu_tasks_pg_test.go`, `pasu_workspace_pg_test.go`, `pasu_workspace_contract_pg_test.go`, `pasu_inference_pg_test.go`, `pasu_chat_filing_test.go`, `pasu_bots_test.go`, `pasu_assistant_pg_test.go`). All tests use strictly synthetic data; no client data enters CI.

| Acceptance Area | Executable Test Coverage | Verified Guarantee |
| --- | --- | --- |
| All 8 (`2^3`) feature-switch combinations & near-top navigation | `TestPGPasu09AllSwitchCombinationsAndNavigation` | Every `(kanban_inbox, bots, chat)` mask cleanly toggles `/pasu` tabs, sidebar placement ahead of `matters`, and fail-closed (`403`) API admission while preserving existing canonical tasks, chat threads, bots, and plans across restart. |
| Two-user layout independence & shared canonical tasks | `TestPGPasu09TwoUserLayoutIndependenceAndSharedCanonicalTasks` | Two staff users keep isolated `/pasu` layouts & private presets across restart while handing off, accepting, commenting on, and completing one single canonical `pasu_tasks` row without duplicate records or stale-write corruption. |
| Modest-host bot scale, governance, queue pressure & archive | `TestPGPasu09IntegratedBotScalePermissionsAndNegativeSecurity` | Auto-provisioned default personal assistants; staff blocked from firm workers, policy edits, and tool/scope elevation; 12+ logical bots with `idle_bot_workers == 0`, sizing warning, and simulated memory pressure warning; `max_concurrent_jobs = 1` queueing; archive preserves bot definition and run history while refusing new runs. |
| Negative security, isolation & privacy regressions | `TestPGPasu09IntegratedBotScalePermissionsAndNegativeSecurity` | Non-staff (`accountant`) denied on every Pasu surface; private personal bots, private user ICM, private chat threads, and private office transcripts hidden from peers and admins (including `/api/v1/events` and `/api/v1/audit-log`); cross-matter artifact pinning refused; ICM traversal/symlink/encoded-slash paths rejected; untrusted elevation output fails closed; revoked routes block with zero inference and zero silent fallback. |
| End-to-end fresh-mind walk, checkpoints & failed review gate | `TestPGPasu09IntegratedFreshMindWalkCheckpointsAndReviewGate` | Synthetic matter workflow spanning Chat (send with effort + idempotent matter folder filing) -> Bot runtime (versioned `firm/AGENTS.md` + `user/CONTEXT.md`, outage checkpoint, explicit model-switch resume, human approval gate before `icm_write`) -> Objective-driven Assistant Plan (propose -> edit -> one-time accept creating canonical Kanban tasks -> fresh-mind stage orientation -> attorney review rejection pausing run -> model-switch resume creating artifact v2 while preserving v1 and original source file -> approval completing linked Kanban task and unlocking dependent stage). |
| Schema, upgrade, backup/restore & API/UI contracts | `Product CI` (`Core tests`, `Core settings checks`, `API contract tests`, `Backup integration`, `QA harness tests`, `Supervisor tests`, `Supervisor image`), `Setup checks` | Fresh install and existing-firm upgrade across migrations `2470` and `2480`; `TOGAVBK1` backup/restore integration; OpenAPI, MCP tool, and Stage-1 inventory parity; UI QC checks. |

## Backup, Restore, and Rollback Procedure

### Backup and Restore
- Pasu data resides entirely inside Togavsu's native PostgreSQL database (`pasu_tasks`, `pasu_task_comments`, `pasu_inbox`, `pasu_assistant_plans`, `pasu_assistant_plan_stages`, `pasu_assistant_stage_deps`, `pasu_assistant_runs`, `pasu_assistant_stage_states`, `pasu_assistant_checkpoints`, plus sealed `core.settings` entries under `pasu.*` and `pasu.private.*`) and native immutable file storage (`files` / `file_versions` for filed chat transcripts and stage artifacts).
- Standard encrypted `TOGAVBK1` backups (`docs/platform/backup-format.md`) capture both `db/dump.sql` (including all Pasu tables and `core.audit_log`) and `files/bytes.tar` (all immutable file versions), plus the sealed `field_key` required to reopen `pasu.private.*` secrets and AI connection credentials after restore.
- Verify backup/restore end-to-end with the `Backup integration` CI job and before any production rollout by taking a verified backup and testing restore on a non-production copy.

### Rollback Strategy
1. **Immediate feature-surface rollback (zero data loss, no restart required):**
   - Administrators can disable any combination of `pasu.kanban_inbox_enabled`, `pasu.bots_enabled`, and `pasu.chat_enabled` via `PATCH /api/v1/settings/{key}` (`{"value": false}`) or the Administrative > AI tab.
   - Disabled surfaces fail closed (`403`) immediately while preserving existing canonical tasks, chat threads, bot definitions, assistant plans, filed documents, and audit logs.
2. **Failed fresh-install schema rollback (empty Pasu tables only):**
   - Both `internal/db/migrations/2470_pasu_tasks.sql` and `internal/db/migrations/2480_pasu_assistant.sql` enforce `ACCESS EXCLUSIVE` empty-table checks in their `-- +goose Down` blocks. Down-migration succeeds only when no Pasu task or assistant plan records exist; if any firm records exist, down-migration aborts intentionally to protect firm data and audit ledgers.
3. **Full image/schema rollback for an active firm:**
   - Do **not** run destructive down-migrations on a firm with live records.
   - Restore the pre-upgrade encrypted `TOGAVBK1` snapshot using Togavsu's verified supervisor restore flow (which takes an automatic safety backup before swapping the database and restores `core.core_field_key` alongside the database), then pin the prior signed core image tag.

## Deferred, Out-of-Scope, and Follow-On Items (Reported Honestly)

The following items are intentionally **not** part of this PASU-09 acceptance revision and remain deferred or follow-on work:
1. **Full automatic ICM plan generator:** PASU-08 provides bounded objective-driven plans (`document_summary`, `scheduling_proposal`, `draft`, up to 6 stages) and PASU-07 provides safe virtual ICM namespaces (`firm`, `user`, `matter`, `run`). Autonomous multi-agent plan synthesis and unconstrained self-modifying ICM planners remain follow-on work.
2. **Optional AI, voice, RAG, and external agent adapters:** Unready voice, retrieval-augmented generation (RAG), and third-party external agent adapters remain deferred; no unverified adapter is enabled in `build/pasu`.
3. **Tattletail integration:** Treated strictly as an optional future opportunity, not a dependency of Pasu core acceptance.
4. **Production deployment and `main` promotion:** Code acceptance on `build/pasu` is separate from release/deployment sign-off. Promoting `build/pasu` to `main`, building signed release images, and deploying to any firm host require explicit owner approval and human user acceptance sign-off.

## Validation

CI validation runs on the exact `pasu/09-acceptance` commit via GitHub Actions (`Product CI`, `Core settings checks`, `Setup checks`):
- Integrated Go/Postgres acceptance tests: `go test ./internal/core -run 'TestPGPasu09'` (executed inside `Core tests` sharded Postgres suite along with all `TestPGPasu*` and `TestPasu*` suites).
- Core settings & literal cleanliness check: `Core settings checks` (`TestModuleClean`).
- Contract & schema parity: `API contract tests`.
- Backup/restore verification: `Backup integration`.
- End-to-end QA & supervisor verification: `QA harness tests`, `Supervisor tests`, `Supervisor image`, `Setup checks`.
