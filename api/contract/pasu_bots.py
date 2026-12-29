"""PASU-07 resource-light assistant and worker runtime routes."""

from contract.schemas import _dt, _null, _obj, _uuid

_ID = _uuid()
_STAMP = _dt()
_AVAILABILITY = {"type": "string", "enum": ["available", "unavailable", "unknown"]}
_EFFORT = {"type": "string", "description": "Provider-advertised effort option, or empty to omit the effort override."}

_SELECTION = _obj({
    "connection_id": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"},
    "effort": _EFFORT,
    "connection_name": {"type": "string"},
    "model_name": {"type": "string"},
    "blocked": {"type": "boolean"},
}, ["blocked"])

_SHAPE = {"type": "string", "enum": ["inkwell", "envelope", "bell", "book", "mug", "seal", "folder", "stamp"]}
_COLOR = {"type": "string", "enum": ["teal", "orange", "rose", "blue", "violet", "green", "red", "gold", "slate"]}
FACE = _obj({
    "shape": _SHAPE, "color": _COLOR,
    "picture": {"type": "string", "description": "Where the picture is read that takes the drawing's place. Left out while the drawing is the face."},
}, ["shape", "color"])
_FACE_IN = _obj({"shape": _SHAPE, "color": _COLOR})
_PICTURE_IN = {"type": "string", "maxLength": 349528, "description": "A PNG or JPEG picture of at most 512 by 512 and 256 KB, in base64. It takes the place of the drawing. Empty takes the picture away."}

_BOT = _obj({
    "id": _ID,
    "version": {"type": "integer", "minimum": 1},
    "kind": {"type": "string", "enum": ["personal", "firm"]},
    "is_default": {"type": "boolean"},
    "owner_id": _ID,
    "name": {"type": "string", "maxLength": 120},
    "role": {"type": "string", "maxLength": 120},
    "description": {"type": "string", "maxLength": 1000},
    "instructions": {"type": "string", "maxLength": 8000},
    "face": FACE,
    "published": {"type": "boolean"},
    "enabled": {"type": "boolean"},
    "archived": {"type": "boolean"},
    "archived_at": _STAMP,
    "default_connection_id": {"type": "string"},
    "default_connection_revision": {"type": "integer", "minimum": 0},
    "default_model": {"type": "string"},
    "default_effort": _EFFORT,
    "allowed_tools": {"type": "array", "items": {"type": "string"}},
    "allowed_scopes": {"type": "array", "items": {"type": "string"}},
    "effective_tools": {"type": "array", "items": {"type": "string"}},
    "effective_scopes": {"type": "array", "items": {"type": "string"}},
    "effective_read_namespaces": {"type": "array", "items": {"type": "string"}},
    "effective_write_namespaces": {"type": "array", "items": {"type": "string"}},
    "background_grant": {"type": "boolean"},
    "max_tokens": {"type": "integer", "minimum": 0},
    "max_run_seconds": {"type": "integer", "minimum": 0},
    "selection": _SELECTION,
    "created_at": _STAMP,
    "updated_at": _STAMP,
}, ["id", "version", "kind", "is_default", "owner_id", "name", "face", "published", "enabled", "archived", "allowed_tools", "allowed_scopes", "effective_tools", "effective_scopes", "effective_read_namespaces", "effective_write_namespaces", "background_grant", "max_tokens", "max_run_seconds", "created_at", "updated_at"])

_MODEL = _obj({
    "connection_id": {"type": "string"},
    "provider": {"type": "string"},
    "model": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "availability": _AVAILABILITY,
    "efforts": {"type": "array", "items": {"type": "string"}},
    "controls": {"type": "array", "items": {"type": "string", "enum": ["temperature", "top_p", "top_k", "max_tokens", "stop", "seed", "frequency_penalty", "presence_penalty"]}, "description": "The settings this connection takes for this model. An empty list means none."},
    "connection_name": {"type": "string", "description": "The connection's name, for people."},
    "model_name": {"type": "string", "description": "The model's name, for people."},
    "default": {"type": "boolean", "description": "The model that the administrator chose for this work."},
    "assigned": {"type": "boolean", "description": "The model does one of the firm's jobs."},
}, ["connection_id", "provider", "model", "connection_revision", "availability", "efforts", "controls", "connection_name", "model_name", "default", "assigned"])
_MISSING = _obj({
    "connection_name": {"type": "string"},
    "reason": {"type": "string", "enum": ["no_models", "not_for_this", "no_client_files"], "description": "no_models: the provider has listed none yet. not_for_this: an administrator hasn't opened the connection for this work. no_client_files: it may not read client files, and this work can hold them."},
}, ["connection_name", "reason"])

_POLICY = _obj({
    "version": {"type": "integer", "minimum": 1},
    "max_concurrent_jobs": {"type": "integer", "minimum": 1, "maximum": 16},
    "max_cpu_percent": {"type": "integer", "minimum": 10, "maximum": 100},
    "memory_budget_mb": {"type": "integer", "minimum": 64, "maximum": 65536},
    "memory_warn_mb": {"type": "integer", "minimum": 0, "maximum": 65536},
    "vram_budget_mb": {"type": "integer", "minimum": 0, "maximum": 131072},
    "max_tokens_per_run": {"type": "integer", "minimum": 256, "maximum": 128000},
    "max_run_seconds": {"type": "integer", "minimum": 5, "maximum": 3600},
    "max_personal_bots_warning": {"type": "integer", "minimum": 0, "maximum": 500},
    "allowed_tools": {"type": "array", "items": {"type": "string"}},
    "allowed_scopes": {"type": "array", "items": {"type": "string"}},
    "skill_learning": {"type": "string", "enum": ["automatic", "ask", "off"]},
    "allow_background": {"type": "boolean"},
    "updated_at": {"type": "integer", "minimum": 0},
}, ["version", "max_concurrent_jobs", "max_cpu_percent", "memory_budget_mb", "memory_warn_mb", "vram_budget_mb", "max_tokens_per_run", "max_run_seconds", "max_personal_bots_warning", "allowed_tools", "allowed_scopes", "allow_background"])

_STAGE = _obj({
    "id": _ID,
    "name": {"type": "string"},
    "status": {"type": "string"},
    "checkpoint_id": _ID,
    "started_at": _STAMP,
    "completed_at": _STAMP,
}, ["id", "name", "status"])

_CHECKPOINT = _obj({
    "id": _ID,
    "seq": {"type": "integer", "minimum": 1},
    "stage_id": _ID,
    "stage_name": {"type": "string"},
    "status": {"type": "string"},
    "output": {"type": "string"},
    "effect_applied": {"type": "boolean"},
    "effect_key": {"type": "string"},
    "connection_id": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"},
    "effort": _EFFORT,
    "provider": {"type": "string"},
    "marker": {"type": "string"},
    "created_at": _STAMP,
}, ["id", "seq", "stage_id", "stage_name", "status", "effect_applied", "created_at"])

_APPROVAL = _obj({
    "id": _ID,
    "action": {"type": "string"},
    "summary": {"type": "string"},
    "target_namespace": {"type": "string"},
    "target_path": {"type": "string"},
    "payload": {"type": "string"},
    "status": {"type": "string", "enum": ["pending", "approved", "denied"]},
    "decided_by": _ID,
    "decided_at": _STAMP,
    "reason": {"type": "string"},
}, ["id", "action", "summary", "status"])

_METRICS = _obj({
    "heap_alloc_bytes": {"type": "integer", "minimum": 0},
    "sys_bytes": {"type": "integer", "minimum": 0},
    "active_at_admission": {"type": "integer", "minimum": 0},
    "queued_at_admission": {"type": "integer", "minimum": 0},
    "duration_ms": {"type": "integer", "minimum": 0},
}, ["heap_alloc_bytes", "sys_bytes", "active_at_admission", "queued_at_admission"])

_SEES = {"type": "integer", "minimum": 0, "maximum": 31, "description": "How many days of the caller's open tasks, deadlines and calendar the bot sees, or of the matter's. It then runs only over a connection that may read client files, and an API token can't ask for it. 0 for none."}

_RUN = _obj({
    "id": _ID,
    "bot_id": _ID,
    "bot_kind": {"type": "string", "enum": ["personal", "firm"]},
    "bot_name": {"type": "string"},
    "actor_id": _ID,
    "initiator_source": {"type": "string", "enum": ["user", "background"]},
    "matter_id": _ID,
    "sees_days": _SEES,
    "shown": {"type": "string", "description": "The tasks and dates that the bot saw. Only for the person whose job it was, in a signed-in session."},
    "state": {"type": "string", "enum": ["queued", "running", "awaiting_approval", "complete", "cancelled", "failed"]},
    "input": {"type": "string", "maxLength": 16000},
    "connection_id": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"},
    "effort": _EFFORT,
    "provider": {"type": "string"},
    "marker": {"type": "string"},
    "allowed_tools": {"type": "array", "items": {"type": "string"}},
    "allowed_scopes": {"type": "array", "items": {"type": "string"}},
    "max_tokens": {"type": "integer", "minimum": 0},
    "max_run_seconds": {"type": "integer", "minimum": 0},
    "stages": {"type": "array", "items": _STAGE},
    "checkpoints": {"type": "array", "items": _CHECKPOINT},
    "pending_approval": _APPROVAL,
    "output": {"type": "string"},
    "error": {"type": "string"},
    "warnings": {"type": "array", "items": {"type": "string"}},
    "metrics": _METRICS,
    "effect_count": {"type": "integer", "minimum": 0},
    "created_at": _STAMP,
    "started_at": _STAMP,
    "updated_at": _STAMP,
    "completed_at": _STAMP,
}, ["id", "bot_id", "bot_kind", "bot_name", "actor_id", "initiator_source", "state", "input", "connection_id", "connection_revision", "model", "allowed_tools", "allowed_scopes", "max_tokens", "max_run_seconds", "stages", "checkpoints", "warnings", "metrics", "effect_count", "created_at", "updated_at"])

_SCHEDULE_SET = {
    "bot_id": _ID,
    "input": {"type": "string", "maxLength": 16000},
    "matter_id": {"type": "string"},
    "sees_days": _SEES,
    "connection_id": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"},
    "effort": _EFFORT,
    "requested_action": {"type": "string", "enum": ["", "icm_write"]},
    "action_namespace": {"type": "string", "enum": ["", "firm", "user", "matter"]},
    "action_path": {"type": "string", "maxLength": 180},
    "every": {"type": "string", "enum": ["day", "weekday", "week", "month"]},
    "weekday": {"type": "integer", "minimum": 0, "maximum": 6, "description": "With every week: 0 is Sunday."},
    "day": {"type": "integer", "minimum": 0, "maximum": 31, "description": "With every month: the day, or the last one of a shorter month."},
    "at": {"type": "string", "pattern": "^[0-2][0-9]:[0-5][0-9]$", "description": "The firm's time, such as 07:30."},
    "tell": {"type": "string", "enum": ["always", "needed"], "description": "Whether to notify each time, or only when there is something to know or do."},
    "paused": {"type": "boolean"},
}

_SCHEDULE = _obj({
    "id": _ID, "version": {"type": "integer", "minimum": 1}, **_SCHEDULE_SET,
    "next_at": {**_STAMP, "description": "Left out while it is paused."}, "last_at": _STAMP, "last_run_id": _ID,
    "problem": {"type": "string", "description": "Why the last time didn't work."},
}, ["id", "version", "bot_id", "input", "every", "at", "tell", "paused"])

_ICM_REF = _obj({
    "version": {"type": "integer", "minimum": 1},
    "sha256": {"type": "string"},
    "updated_by": _ID,
    "updated_at": {"type": "integer", "minimum": 0},
    "content": {"type": "string", "maxLength": 32000, "description": "What it said then. Kept for the five newest earlier versions, and given in a list only."},
}, ["version", "sha256", "updated_by", "updated_at"])

_ICM_DOC = _obj({
    "skill_bot_ids": {"type": "array", "items": _ID},
    "namespace": {"type": "string", "enum": ["firm", "user", "matter", "run"]},
    "scope_id": {"type": "string"},
    "path": {"type": "string", "maxLength": 180},
    "version": {"type": "integer", "minimum": 1},
    "sha256": {"type": "string"},
    "content": {"type": "string", "maxLength": 32000},
    "updated_by": _ID,
    "updated_at": _STAMP,
    "history": {"type": "array", "items": _ICM_REF},
}, ["namespace", "path", "version", "sha256", "content", "updated_by", "updated_at"])


_CURSOR = {
    "in": "query", "name": "cursor", "required": False, "schema": {"type": "string"},
    "description": "Opaque cursor returned by the previous page.",
}


def add_pasu_bots_routes(api) -> None:
    common = dict(tag="Pasu", features=["pasu-bots"], roles=["admin", "attorney", "staff"])
    read = {**common, "scopes": ["pasu_bots:read"], "writes": False}
    write = {**common, "scopes": ["pasu_bots:write"]}

    api.add("get", "/api/v1/pasu/bots", operation_id="listPasuBots",
            summary="List personal assistants and published firm workers",
            description="Auto-provisions one default personal assistant for the caller and lists the caller's personal assistants plus published firm workers (administrators also see unpublished firm workers).",
            response_schema=_obj({"bots": {"type": "array", "items": _BOT}}, ["bots"]),
            query=["limit"], extra_parameters=[_CURSOR, {
                "in": "query", "name": "include_archived", "required": False,
                "schema": {"type": "boolean"},
                "description": "Include archived bot identities whose history is preserved.",
            }], **read)

    api.add("post", "/api/v1/pasu/bots", operation_id="createPasuBot",
            summary="Create a personal assistant or firm worker",
            description="Staff may create personal assistants within admin-approved tool, scope, and resource budgets. Only firm administrators may create or publish firm workers. Returns memory and sizing warnings without hard-capping logical definitions.",
            body_schema=_obj({
                "kind": {"type": "string", "enum": ["personal", "firm"]},
                "name": {"type": "string", "maxLength": 120},
                "role": {"type": "string", "maxLength": 120},
                "description": {"type": "string", "maxLength": 1000},
                "instructions": {"type": "string", "maxLength": 8000},
                "face": {**_FACE_IN, "description": "Left out, a drawing and a color are chosen."},
                "picture": _PICTURE_IN,
                "published": {"type": "boolean"},
                "default_connection_id": {"type": "string"},
                "default_connection_revision": {"type": "integer", "minimum": 1},
                "default_model": {"type": "string"},
                "default_effort": _EFFORT,
                "allowed_tools": {"type": "array", "items": {"type": "string"}},
                "allowed_scopes": {"type": "array", "items": {"type": "string"}},
                "background_grant": {"type": "boolean"},
                "max_tokens": {"type": "integer", "minimum": 256},
                "max_run_seconds": {"type": "integer", "minimum": 5},
            }, ["name"]),
            response_schema=_obj({"bot": _BOT, "warnings": {"type": "array", "items": {"type": "string"}}}, ["bot", "warnings"]),
            success="201", **write)

    api.add("get", "/api/v1/pasu/bots/{bot_id}", operation_id="getPasuBot",
            summary="Read one bot definition and caller selection",
            description="Returns the bot identity, the caller's saved Model·Effort choice with its live blocked flag, and the effective tools and ICM namespaces after intersecting bot grants, firm policy, and live caller permission.",
            response_schema=_BOT, **read)

    api.add("patch", "/api/v1/pasu/bots/{bot_id}", operation_id="updatePasuBot",
            summary="Configure, publish, disable, or archive a bot",
            description="Owner updates personal assistants within admin grants; only administrators update or publish firm workers. Archiving preserves bot definitions and run history without erasing records.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "name": _null({"type": "string", "maxLength": 120}),
                "role": _null({"type": "string", "maxLength": 120}),
                "description": _null({"type": "string", "maxLength": 1000}),
                "instructions": _null({"type": "string", "maxLength": 8000}),
                "face": _FACE_IN,
                "picture": _PICTURE_IN,
                "published": _null({"type": "boolean"}),
                "enabled": _null({"type": "boolean"}),
                "archived": _null({"type": "boolean"}),
                "default_connection_id": _null({"type": "string"}),
                "default_connection_revision": _null({"type": "integer", "minimum": 0}),
                "default_model": _null({"type": "string"}),
                "default_effort": _null(_EFFORT),
                "allowed_tools": _null({"type": "array", "items": {"type": "string"}}),
                "allowed_scopes": _null({"type": "array", "items": {"type": "string"}}),
                "background_grant": _null({"type": "boolean"}),
                "max_tokens": _null({"type": "integer", "minimum": 256}),
                "max_run_seconds": _null({"type": "integer", "minimum": 5}),
            }, ["version"]),
            response_schema=_BOT, **write)

    api.add("get", "/api/v1/pasu/bots/pictures/{bot_id}", operation_id="getPasuBotPicture",
            summary="Read the picture that is a bot's face",
            description="A PNG or JPEG picture, for whoever can see the bot. A bot with a drawn face has none.",
            response_schema={"type": "string", "format": "binary"}, content_type="image/png", **read)

    api.add("put", "/api/v1/pasu/bots/{bot_id}/selection", operation_id="setPasuBotSelection",
            summary="Save caller next-turn Model·Effort selection for a bot",
            description="Persists the caller's next-turn Model·Effort picker choice for this bot without changing admin worker defaults, published profiles, grants, resource limits, or queued/running runs.",
            body_schema=_obj({
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 0},
                "model": {"type": "string"},
                "effort": _EFFORT,
            }),
            response_schema=_SELECTION, **write)

    api.add("get", "/api/v1/pasu/bots/models", operation_id="listPasuBotModels",
            summary="List approved BotStage Model·Effort picker options",
            description="Reuses PASU-06's refresh-on-open catalog projection for the bot_stage operation without polling, send-time health checks, or key exposure.",
            response_schema=_obj({
                "models": {"type": "array", "items": _MODEL}, "missing": {"type": "array", "items": _MISSING, "description": "Connected providers that offer no model here, and why."}, "refreshing": {"type": "boolean", "description": "Some providers are still being asked for their current models. Read the first page again shortly."}, "manage": {"type": "string", "description": "Where an administrator manages connections; empty for everyone else."},
                "page": _obj({"limit": {"type": "integer", "minimum": 1, "maximum": 200}, "next_cursor": _null({"type": "string"})}, ["limit", "next_cursor"]),
            }, ["models", "missing", "refreshing", "manage", "page"]),
            query=["limit"], extra_parameters=[{
                "in": "query", "name": "cursor", "required": False, "schema": {"type": "string"},
                "description": "Opaque cursor returned by the previous page.",
            }, {
                "in": "query", "name": "bot_id", "required": False, "schema": _ID,
                "description": "Ask for the effective classification of this bot (including any inherited protected ICM context) instead of general.",
            }, {
                "in": "query", "name": "sees_days", "required": False, "schema": {"type": "integer", "minimum": 0, "maximum": 31},
                "description": "More than 0 lists only models that may see the caller's tasks and dates.",
            }, {
                "in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "Ask for the protected classification of this matter instead of general.",
            }], **read)

    api.add("get", "/api/v1/pasu/bots/runtime", operation_id="getPasuBotRuntime",
            summary="Read bot runtime budgets, queue counts, and measured footprint",
            description="Reports active/queued job counts, caller-visible logical identity counts split into published, disabled, and archived, measured memory and goroutine footprint, and memory pressure warnings.",
            response_schema=_obj({
                "policy": _POLICY,
                "counts": _obj({
                    "total_bots": {"type": "integer", "minimum": 0},
                    "active_bots": {"type": "integer", "minimum": 0},
                    "disabled_bots": {"type": "integer", "minimum": 0},
                    "published_bots": {"type": "integer", "minimum": 0},
                    "archived_bots": {"type": "integer", "minimum": 0},
                    "active_runs": {"type": "integer", "minimum": 0},
                    "queued_runs": {"type": "integer", "minimum": 0},
                    "awaiting_approval": {"type": "integer", "minimum": 0},
                }, ["total_bots", "active_bots", "disabled_bots", "published_bots", "archived_bots", "active_runs", "queued_runs", "awaiting_approval"]),
                "footprint": _obj({
                    "heap_alloc_bytes": {"type": "integer", "minimum": 0},
                    "sys_bytes": {"type": "integer", "minimum": 0},
                    "goroutines": {"type": "integer", "minimum": 0},
                    "idle_bot_workers": {"type": "integer", "minimum": 0},
                }, ["heap_alloc_bytes", "sys_bytes", "goroutines", "idle_bot_workers"]),
                "memory_pressure": {"type": "boolean"},
                "warnings": {"type": "array", "items": {"type": "string"}},
            }, ["policy", "counts", "footprint", "memory_pressure", "warnings"]), **read)

    api.add("put", "/api/v1/pasu/bots/policy", operation_id="updatePasuBotPolicy",
            summary="Update firm bot runtime budgets and grant ceilings",
            description="Administrator only. Configures concurrency, CPU/RAM/VRAM/token/time budgets, soft sizing warning threshold, allowed tools, allowed scopes, and revocable background-run policy.",
            body_schema=_obj({
                "expected_version": {"type": "integer", "minimum": 1},
                "max_concurrent_jobs": {"type": "integer", "minimum": 1, "maximum": 16},
                "max_cpu_percent": {"type": "integer", "minimum": 10, "maximum": 100},
                "memory_budget_mb": {"type": "integer", "minimum": 64, "maximum": 65536},
                "memory_warn_mb": {"type": "integer", "minimum": 0, "maximum": 65536},
                "vram_budget_mb": {"type": "integer", "minimum": 0, "maximum": 131072},
                "max_tokens_per_run": {"type": "integer", "minimum": 256, "maximum": 128000},
                "max_run_seconds": {"type": "integer", "minimum": 5, "maximum": 3600},
                "max_personal_bots_warning": {"type": "integer", "minimum": 0, "maximum": 500},
                "allowed_tools": {"type": "array", "items": {"type": "string"}},
                "allowed_scopes": {"type": "array", "items": {"type": "string"}},
                "skill_learning": {"type": "string", "enum": ["automatic", "ask", "off"]},
                "allow_background": {"type": "boolean"},
            }, ["expected_version", "max_concurrent_jobs", "max_cpu_percent", "memory_budget_mb", "memory_warn_mb", "vram_budget_mb", "max_tokens_per_run", "max_run_seconds", "max_personal_bots_warning", "allowed_tools", "allowed_scopes", "allow_background"]),
            response_schema=_POLICY, **{**write, "roles": ["admin"]})

    api.add("get", "/api/v1/pasu/bots/runs", operation_id="listPasuBotRuns",
            summary="List visible bot runs and queue items",
            description="Lists runs visible to the caller (own runs plus firm worker runs for administrators), newest first.",
            response_schema=_obj({"runs": {"type": "array", "items": _RUN}, "more": {"type": "boolean", "description": "Whether older runs follow the last one."}}, ["runs", "more"]),
            query=["limit"], extra_parameters=[
                _CURSOR,
                {"in": "query", "name": "bot_id", "required": False, "schema": _ID},
                {"in": "query", "name": "state", "required": False, "schema": {"type": "string", "enum": ["queued", "running", "awaiting_approval", "complete", "cancelled", "failed"]}},
                {"in": "query", "name": "matter_id", "required": False, "schema": _ID},
            ], **read)

    api.add("post", "/api/v1/pasu/bots/{bot_id}/runs", operation_id="startPasuBotRun",
            summary="Admit a bot turn into the bounded persistent queue",
            description="Validates bot status, grants, matter visibility, and exact Model·Effort choice before queueing or inference. Captures the exact selection immutably at admission, honors idempotency keys, queues excess work behind active slots, and never falls back.",
            body_schema=_obj({
                "input": {"type": "string", "maxLength": 16000},
                "matter_id": {"type": "string"},
                "initiator_source": {"type": "string", "enum": ["user", "background"]},
                "idempotency_key": {"type": "string", "maxLength": 200},
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": _EFFORT,
                "requested_action": {"type": "string", "enum": ["", "icm_write"]},
                "action_namespace": {"type": "string", "enum": ["", "firm", "user", "matter"]},
                "action_path": {"type": "string", "maxLength": 180},
                "sees_days": _SEES,
            }, ["input"]),
            response_schema=_RUN, success="201",
            extra_responses={"200": {"description": "Idempotent replay of an already admitted run.", "content": {"application/json": {"schema": _RUN}}}},
            **write)

    api.add("get", "/api/v1/pasu/bots/runs/{run_id}", operation_id="getPasuBotRun",
            summary="Read one bot run, its stages, and checkpoints",
            description="Returns durable run status, captured route and receipts, DB-authoritative checkpoints, and any pending approval.",
            response_schema=_RUN, **read)

    api.add("post", "/api/v1/pasu/bots/runs/{run_id}/cancel", operation_id="cancelPasuBotRun",
            summary="Cancel a queued, running, or awaiting-approval bot run",
            description="Cancels in-flight execution and transitions the persistent run record to cancelled without losing receipts.",
            response_schema=_RUN, **write)

    api.add("post", "/api/v1/pasu/bots/runs/{run_id}/approve", operation_id="decidePasuBotApproval",
            summary="Approve or deny a consequential bot stage action",
            description="Explicit human decision gate for consequential actions. Approval rechecks live grants and executes the stage effect idempotently once.",
            body_schema=_obj({
                "decision": {"type": "string", "enum": ["approve", "deny"]},
                "reason": {"type": "string", "maxLength": 1000},
            }, ["decision"]),
            response_schema=_RUN, **write)

    api.add("post", "/api/v1/pasu/bots/runs/{run_id}/resume", operation_id="resumePasuBotRun",
            summary="Resume a bot run from its latest DB-authoritative checkpoint",
            description="Resumes after a cold restart, failure, or approved model switch while rechecking live actor, bot, matter, and route authorization and never duplicating completed effects. Resume requires a failed or paused run with an unfinished checkpoint. For cancelled runs, use Retry even when a checkpoint exists. A denied pending action blocks both operations.",
            body_schema=_obj({
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": _EFFORT,
            }),
            response_schema=_RUN, **write)

    api.add("post", "/api/v1/pasu/bots/runs/{run_id}/retry", operation_id="retryPasuBotRun",
            summary="Retry a cancelled run or a failed or paused run without an unfinished checkpoint",
            description="Restarts a cancelled run even when a checkpoint exists. For failed or paused runs with an unfinished checkpoint, use Resume instead. A denied pending action blocks both operations. Rechecks live actor, bot, matter, and route authorization.",
            body_schema=_obj({
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": _EFFORT,
            }),
            response_schema=_RUN, **write)

    api.add("get", "/api/v1/pasu/schedules", operation_id="listPasuSchedules",
            summary="List the caller's regular jobs",
            description="A regular job is one that a bot does every day, week or month. Each person sees only their own.",
            response_schema=_obj({"schedules": {"type": "array", "items": _SCHEDULE}}, ["schedules"]), **read)

    by_hand = "Only in a signed-in session: an API token is refused, because a regular job outlives whatever made it."
    api.add("post", "/api/v1/pasu/schedules", operation_id="createPasuSchedule",
            summary="Set up a regular job for a bot",
            description=by_hand + " The firm's bot policy and the bot itself must allow work on a schedule. Each time is an ordinary run with the caller's rights at that moment, and anything that it would save still waits for a yes. After three failures in a row it is paused.",
            body_schema=_obj(_SCHEDULE_SET, ["bot_id", "input", "connection_id", "connection_revision", "model", "every", "at"]),
            response_schema=_SCHEDULE, success="201", **write)

    api.add("put", "/api/v1/pasu/schedules/{schedule_id}", operation_id="updatePasuSchedule",
            summary="Change, pause or start a regular job again",
            description=by_hand + " Send the whole regular job with the version that was read; an older version answers 409.",
            body_schema=_obj({**_SCHEDULE_SET, "version": {"type": "integer", "minimum": 1}}, ["version", "bot_id", "input", "connection_id", "connection_revision", "model", "every", "at"]),
            response_schema=_SCHEDULE, **write)

    api.add("delete", "/api/v1/pasu/schedules/{schedule_id}", operation_id="deletePasuSchedule",
            summary="Delete a regular job",
            description=by_hand + " What it did before stays in the list of runs.",
            response_schema=_obj({"deleted": {"type": "boolean"}}, ["deleted"]), **write)

    api.add("post", "/api/v1/pasu/schedules/{schedule_id}/run", operation_id="runPasuSchedule",
            summary="Do a regular job once now",
            description=by_hand + " When it is due next stays as it was.",
            response_schema=_RUN, success="201", **write)

    learned = _obj({
        "namespace": {"type":"string","enum":["learned"]}, "scope_id": _ID,
        "documents": {"type":"array","items":_ICM_DOC},
        "learning": _obj({"version":{"type":"integer"}, "status":{"type":"string"},
            "skills":{"type":"object","additionalProperties":_obj({
                "text":{"type":"string"}, "pending":{"type":"string"},
                "history":{"type":"array","items":{"type":"string"}}})}}, ["version","skills"])
    }, ["namespace","scope_id","learning"])
    api.add("get", "/api/v1/pasu/bots/icm", operation_id="listPasuBotICM",
            summary="List versioned ICM documents in a logical namespace",
            description="Reads access-checked native ICM namespaces (firm, user, matter, run) including AGENTS.md catalogs and CONTEXT.md contracts. The learned namespace requires a signed-in user and bot ID in scope_id.",
            response_schema={"oneOf":[learned,_obj({
                "namespace": {"type": "string", "enum": ["firm", "user", "matter", "run", "learned"]},
                "scope_id": {"type": "string"},
                "documents": {"type": "array", "items": _ICM_DOC},
            }, ["namespace", "documents"])]},
            query=["limit"], extra_parameters=[
                _CURSOR,
                {"in": "query", "name": "namespace", "required": True, "schema": {"type": "string", "enum": ["firm", "user", "matter", "run", "learned"]}},
                {"in": "query", "name": "scope_id", "required": False, "schema": {"type": "string"}},
                {"in": "query", "name": "path", "required": False, "schema": {"type": "string", "maxLength": 180}},
            ], **read)

    api.add("put", "/api/v1/pasu/bots/icm", operation_id="putPasuBotICM",
            summary="Write a versioned ICM document in a logical namespace",
            description="Stores a versioned virtual document (such as AGENTS.md or CONTEXT.md) inside firm, user, matter, or run storage while denying traversal, symlinks, and unauthorized cross-scope writes. Administrators assign firm skills/name/SKILL.md documents with skill_bot_ids. Updates require expected_version. Missing or empty assignments disable the skill. For learned skills use scope_id as bot ID, path as skill name, expected_version from the private view and content as approve, reject, rollback or forget.",
            body_schema=_obj({
                "namespace": {"type": "string", "enum": ["firm", "user", "matter", "run", "learned"]},
                "scope_id": {"type": "string"},
                "path": {"type": "string", "maxLength": 180},
                "content": {"type": "string", "maxLength": 32000},
                "expected_version": {"type": "integer", "minimum": 0},
                "skill_bot_ids": {"type": "array", "uniqueItems": True, "items": _ID},
            }, ["namespace", "path", "content"]),
            response_schema={"oneOf":[learned,_ICM_DOC]}, **write)
