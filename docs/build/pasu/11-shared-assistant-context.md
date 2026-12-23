# PASU-11: Authorized assistant context and collaboration acceptance

Status: implemented on `pasu/11-shared-assistant-context` targeting `build/pasu` after protected merges of `#366` (`8bd6b73e`) and `#394` (`53e0f43c`) and trusted-main acceptance lock `#397`.

## Scope

Connects assistants and project-launched chats to the firm-owned shared project workspace (PASU-10) through existing revocable bot grants, approved inference routes, and native file/task/audit services. The shared project defines selected native file revisions, versioned instructions, and shared conversation/task references, and grants no extra authority.

## Implementation summary

- **Project context builder & exact version manifest (`internal/core/pasu_projects_assistant.go`, `internal/core/pasu_projects_store.go`)**:
  - `pasuProjectBuildContext` revalidates live project/matter access and per-source file authorization (`pasuProjectAuthorizeFile` + bounded text `Files.OpenForProcessing`), never reading unrelated private chats, and records an exact `pasuProjectContextManifest` (`project_id`, `project_version`, `instruction_revision`, `instruction_sha256`, `sources: [{source_id, file_id, version_id, file_name, sha256}]`, `captured_at`).
  - Elevates inference classification to `Protected` for matter projects or whenever any explicitly linked related-matter source is included.
- **Project-launched native chats (`POST /api/v1/pasu/projects/{project_id}/chats`, `internal/core/pasu_chat_store.go`, `internal/core/pasu_chat.go`, `internal/core/pasu_chat_send.go`)**:
  - Launches a new private-by-default native Pasu chat bound to `project_id` (and optional `project_source_ids`).
  - On every send and retry, revalidates live project and selected source authorization, injects only authorized project instructions and selected permitted source versions (never unrelated private conversations), and records `project_manifest` on the assistant reply receipt.
- **Authorized assistant runs & model-switch resume (`POST /api/v1/pasu/projects/{project_id}/runs`, `GET .../drafts`, `POST .../drafts/{draft_id}/resume`)**:
  - Validates `pasu.Bots` enabled, active non-archived bot grant and `matter` scope ceiling, and exact approved `BotStage` route `(connection_id, connection_revision, model, effort)` with zero unapproved provider fallback.
  - Refuses model output attempting tool or grant elevation (`pasuBotOutputAttemptsElevation`).
  - Produces separately attributable immutable draft versions (`pasuProjectDraftRecord` / `pasuProjectDraftVersion`) carrying `author_id`, `bot_id`, route/provider/marker receipts, and the exact consumed `manifest`, without modifying original source files or silently filing.
  - Resuming after chat closure, restart, source revision update, or approved model switch revalidates live authorization and appends a new immutable draft version (`v2`, `v3`, ...) while preserving all prior draft versions intact.
- **Explicit human promotion (`POST /api/v1/pasu/projects/{project_id}/drafts/{draft_id}/promote`)**:
  - Requires an authorized human staff principal (`p.Source != domain.SourceModule`, `pasu_projects:write`, `files:write`) and current optimistic project `version` (`409 Conflict` on stale writes).
  - Creates a new immutable native file (or appends a new immutable version to this draft's previously promoted file) without ever overwriting original source files, links the promoted version into canonical project sources, optionally pins the promoted artifact onto a linked canonical task, and records actor-attributed `core.audit_log` rows.
- **API & MCP contract (`api/contract/pasu_projects.py`, `api/contract/pasu_chat.py`, `api/contract/metadata.py`, `api/tests/test_contract.py`, OpenAPI/MCP/Stage-1 artifacts)**: 5 new operations (`635` total).

## Acceptance mapping

- **COLLAB-03 & COLLAB-04B**:
  - `TestPGPasu11ProjectAssistantContextManifestModelSwitchAndHumanPromotion`: extends PASU-10's two-user synthetic workflow with a project-launched chat, an authorized assistant run on `collab-model-a`, a source file update (`v1` -> `v2`) + shared instruction update (`rev 1` -> `rev 2`), a full core restart (`d.restart()`), approved model-switch resume onto `collab-model-b` preserving immutable draft `v1` alongside `v2` (with exact consumed manifests), explicit optimistic-locked human promotion into canonical matter files & canonical handed-off task without altering original `v1`/`v2` source files, private chat isolation verification, and `core.audit_log` actor attribution.
  - `TestPGPasu11DenialsRevocationAndSecurityBoundaries`: verifies zero-provider-call fail-closed denials for attorney-only source access by staff, revoked/unapproved routes (no silent fallback), disabled `pasu.bots_enabled` switch, trashed/revoked source on resume and project chat send, untrusted elevation output refusal, cross-matter folder promotion refusal, under-scoped tokens, and client/accountant role denials.

## Scope boundaries

No new provider, external connector/storage, broad RAG, real-time editor, matter walls, automatic cross-matter aggregation, autonomous filing, migration/export branch work, `main` promotion, release, or deployment. Personal boards, Inbox, private chats, and existing role restrictions remain intact.

## Validation

- Python contract build & stage-1 parity: `PYTHONPATH=api python -m contract.build --write` and `PYTHONPATH=api python -m contract.stage1_check`.
- Executable Go/Postgres tests (via native CI `Core tests`, `Core settings checks`, `API contract tests`, `Backup integration`, `Supervisor tests`, `QA harness tests`, `Setup checks`): `go test ./internal/core -run 'TestPGPasu1[01]'`.
