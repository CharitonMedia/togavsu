# PASU-10: Shared project workspace

Status: implemented on `pasu/10-shared-project` targeting `build/pasu` after protected merge of `#366` (`8bd6b73e`) and trusted-main acceptance lock `#397`.

## Problem and goal

An attorney and staff need to work on the same engagement without creating individual copies of AI project folders. A matter has one firm-owned Pasu workspace; general office work can have shared office workspaces too. Humans maintain one canonical context that survives chat closure and restarts.

## Implementation summary

- **Sealed transactional persistence (`internal/core/pasu_projects_store.go`)**: stores firm-owned shared projects under `pasu.private.projects.*` using Togavsu's native `settings.SealingStore` with deterministic index-before-record lock ordering inside `audit.WithTx`, zero new database migrations, and atomic `core.audit_log` (`entity='pasu_project'`) actor attribution.
- **Shared project API (`internal/core/pasu_projects.go`, `api/contract/pasu_projects.py`)**:
  - `GET /api/v1/pasu/projects`, `POST /api/v1/pasu/projects` (enforces at most one active canonical workspace per matter; supports `scope_kind: "office"` for general office work)
  - `GET /api/v1/pasu/projects/{project_id}`, `PATCH /api/v1/pasu/projects/{project_id}` (optimistic `version` lock returning `409 Conflict` on stale concurrent writes; versioned `instructions` with immutable `instruction_history`)
  - `POST /api/v1/pasu/projects/{project_id}/entities` (entity organization groups optionally bound to verified native matter folders)
  - `POST /api/v1/pasu/projects/{project_id}/related-matters`, `DELETE /api/v1/pasu/projects/{project_id}/related-matters/{matter_id}?version=<n>` (explicit, authorized related-matter links; no automatic cross-matter aggregation)
  - `POST /api/v1/pasu/projects/{project_id}/sources`, `DELETE /api/v1/pasu/projects/{project_id}/sources/{source_id}?version=<n>` (selected native file/version references with per-source version history and authors; live authorization revalidated on every read; unlinked cross-matter files denied `403`; attorney-only files stay hidden from non-attorneys)
  - `GET /api/v1/pasu/projects/{project_id}/messages`, `POST /api/v1/pasu/projects/{project_id}/messages` (cursor-paginated shared workspace conversation completely isolated from private `pasu.private.chat.*` threads)
  - `POST /api/v1/pasu/projects/{project_id}/tasks`, `POST /api/v1/pasu/projects/{project_id}/tasks/{task_id}/handoff` (creates/links canonical `pasu_tasks` records and delegates handoffs directly to native `pasu_inbox` while keeping personal Inbox and My Board independent)
- **Bearer scopes (`internal/identity/scopes.go`, `api/contract/scopes.py`)**: `pasu_projects:read` and `pasu_projects:write` granted to Admin, Attorney, and Staff only (denied to Client and Accountant).

## Acceptance mapping

- **COLLAB-01**: Verified by `TestPGPasu10SharedMatterAndOfficeWorkspacePersistence` — two authorized staff accounts open the same canonical matter workspace, add/update native documents with full version history and authors, update shared instructions, organize multi-entity work with native folders, exercise general-office scope, and persist cleanly across restart.
- **COLLAB-02**: Verified by `TestPGPasu10SharedConversationCanonicalTaskHandoffAndPrivateIsolation` — staff contribute to the shared project conversation, create/link and hand off a canonical task to a colleague's independent Inbox and My Board without duplicating tasks/sources or exposing unrelated private chats.
- **COLLAB-04A**: Verified by `TestPGPasu10ConcurrencyAuditRelatedMattersAndNegativeAuth` — stale concurrent writes return `409 Conflict`, every mutation records actor-attributed `core.audit_log` rows, unlinked cross-matter attachments/folders are denied, explicit related-matter links grant and revoke cleanly, attorney-only documents stay hidden from staff, and client/accountant roles and under-scoped tokens are denied.

## Scope boundaries

No real-time editing, independent document store, external connector, provider changes, RAG rollout, new matter walls, migration/export branch work, `main` promotion, or deployment. Assistant context inheritance and execution are implemented next in PASU-11 (`#395`).

## Validation

- Python contract build & stage-1 parity: `PYTHONPATH=api python -m contract.build --write` and `PYTHONPATH=api python -m contract.stage1_check`.
- Executable Go/Postgres tests (via native CI `Core tests`, `Core settings checks`, `API contract tests`, `Backup integration`, `Supervisor tests`, `QA harness tests`, `Setup checks`): `go test ./internal/core -run 'TestPGPasu10'`.
