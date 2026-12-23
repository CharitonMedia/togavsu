"""PASU-10 firm-owned shared project workspace routes."""

from contract.schemas import _dt, _null, _obj, _uuid

_ID = _uuid()
_STAMP = _dt()

_CURSOR = {
    "in": "query",
    "name": "cursor",
    "required": False,
    "schema": {"type": "string"},
    "description": "Opaque cursor returned by the previous page.",
}

_VERSION_QUERY = {
    "in": "query",
    "name": "version",
    "required": True,
    "schema": {"type": "integer", "minimum": 1},
    "description": "Current optimistic project version required to prevent silent concurrent overwrites.",
}

_PAGE = _obj({
    "limit": {"type": "integer", "minimum": 1, "maximum": 200},
    "next_cursor": _null({"type": "string"}),
}, ["limit", "next_cursor"])

_SUMMARY = _obj({
    "id": _ID,
    "version": {"type": "integer", "minimum": 1},
    "scope_kind": {"type": "string", "enum": ["matter", "office"]},
    "matter_id": {"type": "string"},
    "title": {"type": "string", "maxLength": 160},
    "instruction_revision": {"type": "integer", "minimum": 0},
    "archived": {"type": "boolean"},
    "created_by": _ID,
    "updated_by": _ID,
    "created_at": _STAMP,
    "updated_at": _STAMP,
}, ["id", "version", "scope_kind", "title", "instruction_revision", "archived", "created_by", "updated_by", "created_at", "updated_at"])

_ENTITY = _obj({
    "id": _ID,
    "name": {"type": "string", "maxLength": 120},
    "folder_id": _ID,
    "notes": {"type": "string", "maxLength": 500},
    "created_by": _ID,
    "created_at": _STAMP,
}, ["id", "name", "created_by", "created_at"])

_INST_VERSION = _obj({
    "revision": {"type": "integer", "minimum": 1},
    "sha256": {"type": "string"},
    "content": {"type": "string", "maxLength": 16000},
    "note": {"type": "string", "maxLength": 500},
    "updated_by": _ID,
    "updated_at": _STAMP,
}, ["revision", "sha256", "content", "updated_by", "updated_at"])

_RELATED_MATTER = _obj({
    "matter_id": _ID,
    "reason": {"type": "string", "maxLength": 500},
    "linked_by": _ID,
    "linked_at": _STAMP,
}, ["matter_id", "linked_by", "linked_at"])

_SOURCE_VERSION = _obj({
    "version_id": _ID,
    "updated_by": _ID,
    "updated_at": _STAMP,
    "note": {"type": "string", "maxLength": 500},
}, ["version_id", "updated_by", "updated_at"])

_SOURCE = _obj({
    "id": _ID,
    "file_id": _ID,
    "version_id": _ID,
    "matter_id": {"type": "string"},
    "folder_id": _ID,
    "entity_group_id": _ID,
    "file_name": {"type": "string"},
    "media_type": {"type": "string"},
    "note": {"type": "string", "maxLength": 500},
    "selected_by": _ID,
    "selected_at": _STAMP,
    "updated_by": _ID,
    "updated_at": _STAMP,
    "history": {"type": "array", "items": _SOURCE_VERSION},
}, ["id", "file_id", "version_id", "file_name", "media_type", "selected_by", "selected_at", "updated_by", "updated_at", "history"])

_TASK_LINK = _obj({
    "task_id": _ID,
    "entity_group_id": _ID,
    "linked_by": _ID,
    "linked_at": _STAMP,
    "task": {"$ref": "#/components/schemas/PasuTask"},
}, ["task_id", "linked_by", "linked_at", "task"])

_MESSAGE = _obj({
    "id": _ID,
    "author_id": _ID,
    "body": {"type": "string", "maxLength": 16000},
    "entity_group_id": _ID,
    "source_ids": {"type": "array", "items": _ID},
    "task_id": _ID,
    "instruction_revision": {"type": "integer", "minimum": 0},
    "created_at": _STAMP,
}, ["id", "author_id", "body", "source_ids", "instruction_revision", "created_at"])

_MANIFEST_SOURCE = _obj({
    "source_id": _ID,
    "file_id": _ID,
    "version_id": _ID,
    "file_name": {"type": "string"},
    "sha256": {"type": "string"},
}, ["source_id", "file_id", "version_id", "file_name", "sha256"])

_MANIFEST = _obj({
    "project_id": _ID,
    "project_version": {"type": "integer", "minimum": 1},
    "instruction_revision": {"type": "integer", "minimum": 0},
    "instruction_sha256": {"type": "string"},
    "sources": {"type": "array", "items": _MANIFEST_SOURCE},
    "captured_at": _STAMP,
}, ["project_id", "project_version", "instruction_revision", "sources", "captured_at"])

_DRAFT_VERSION = _obj({
    "version": {"type": "integer", "minimum": 1},
    "content": {"type": "string"},
    "sha256": {"type": "string"},
    "author_id": _ID,
    "bot_id": _ID,
    "connection_id": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"},
    "effort": {"type": "string"},
    "provider": {"type": "string"},
    "marker": {"type": "string"},
    "manifest": _MANIFEST,
    "created_at": _STAMP,
}, ["version", "content", "sha256", "author_id", "connection_id", "connection_revision", "model", "manifest", "created_at"])

_DRAFT = _obj({
    "id": _ID,
    "title": {"type": "string", "maxLength": 160},
    "output_name": {"type": "string", "maxLength": 160},
    "entity_group_id": _ID,
    "task_id": _ID,
    "state": {"type": "string", "enum": ["draft", "promoted"]},
    "current_version": {"type": "integer", "minimum": 1},
    "versions": {"type": "array", "items": _DRAFT_VERSION},
    "promoted_file_id": _ID,
    "promoted_version_id": _ID,
    "promoted_by": _ID,
    "promoted_at": _STAMP,
    "created_by": _ID,
    "created_at": _STAMP,
    "updated_at": _STAMP,
}, ["id", "title", "output_name", "state", "current_version", "versions", "created_by", "created_at", "updated_at"])

_PROJECT = _obj({
    "id": _ID,
    "version": {"type": "integer", "minimum": 1},
    "scope_kind": {"type": "string", "enum": ["matter", "office"]},
    "matter_id": {"type": "string"},
    "title": {"type": "string", "maxLength": 160},
    "description": {"type": "string", "maxLength": 2000},
    "entity_groups": {"type": "array", "items": _ENTITY},
    "instructions": {"type": "string", "maxLength": 16000},
    "instruction_revision": {"type": "integer", "minimum": 0},
    "instruction_sha256": {"type": "string"},
    "instruction_updated_by": _ID,
    "instruction_updated_at": _STAMP,
    "instruction_history": {"type": "array", "items": _INST_VERSION},
    "related_matters": {"type": "array", "items": _RELATED_MATTER},
    "sources": {"type": "array", "items": _SOURCE},
    "tasks": {"type": "array", "items": _TASK_LINK},
    "drafts": {"type": "array", "items": _DRAFT},
    "message_count": {"type": "integer", "minimum": 0},
    "archived": {"type": "boolean"},
    "created_by": _ID,
    "updated_by": _ID,
    "created_at": _STAMP,
    "updated_at": _STAMP,
}, [
    "id", "version", "scope_kind", "title", "entity_groups", "instructions",
    "instruction_revision", "instruction_history", "related_matters",
    "sources", "tasks", "drafts", "message_count", "archived",
    "created_by", "updated_by", "created_at", "updated_at",
])


def add_pasu_projects_routes(api) -> None:
    """Register PASU-10 firm-owned shared project workspace endpoints."""
    base = {
        "tag": "Pasu",
        "features": ["pasu-projects"],
        "roles": ["admin", "attorney", "staff"],
        "extra_access": {"module_delegation": "denied"},
    }
    read = {**base, "scopes": ["pasu_projects:read"], "writes": False}
    write = {**base, "scopes": ["pasu_projects:write"], "writes": True}

    api.add("get", "/api/v1/pasu/projects", operation_id="listPasuProjects",
            summary="List visible firm-owned Pasu shared projects",
            description="Lists firm-owned matter and general-office Pasu shared project workspaces visible to the staff caller.",
            response_schema=_obj({"projects": {"type": "array", "items": _SUMMARY}, "page": _PAGE}, ["projects", "page"]),
            query=["limit"], extra_parameters=[
                _CURSOR,
                {"in": "query", "name": "scope_kind", "required": False, "schema": {"type": "string", "enum": ["matter", "office"]}},
                {"in": "query", "name": "matter_id", "required": False, "schema": _ID},
                {"in": "query", "name": "include_archived", "required": False, "schema": {"type": "boolean"}},
            ], **read)

    api.add("post", "/api/v1/pasu/projects", operation_id="createPasuProject",
            summary="Create a firm-owned Pasu shared project workspace",
            description="Creates one canonical firm-owned workspace for a matter (at most one active workspace per matter) or a general-office workspace.",
            body_schema=_obj({
                "scope_kind": {"type": "string", "enum": ["matter", "office"]},
                "matter_id": {"type": "string"},
                "title": {"type": "string", "maxLength": 160},
                "description": {"type": "string", "maxLength": 2000},
                "instructions": {"type": "string", "maxLength": 16000},
            }, ["title"]),
            response_schema=_PROJECT, success="201", **write)

    api.add("get", "/api/v1/pasu/projects/{project_id}", operation_id="getPasuProject",
            summary="Read one firm-owned Pasu shared project workspace",
            description="Returns hydrated project instructions, version history, entity groups, explicitly linked related matters, live-authorized native document references, and live canonical Pasu tasks.",
            response_schema=_PROJECT, **read)

    api.add("patch", "/api/v1/pasu/projects/{project_id}", operation_id="updatePasuProject",
            summary="Update shared project metadata or versioned instructions",
            description="Applies optimistic-locked updates to title, description, shared instructions (incrementing instruction_revision and recording immutable history), or archive state.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "title": _null({"type": "string", "maxLength": 160}),
                "description": _null({"type": "string", "maxLength": 2000}),
                "instructions": _null({"type": "string", "maxLength": 16000}),
                "instruction_note": {"type": "string", "maxLength": 500},
                "archived": _null({"type": "boolean"}),
            }, ["version"]),
            response_schema=_PROJECT, **write)

    api.add("post", "/api/v1/pasu/projects/{project_id}/entities", operation_id="addPasuProjectEntity",
            summary="Add an entity organization group to a shared project",
            description="Creates an entity group inside the workspace, optionally bound to an authorized native folder in the project's matter.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "name": {"type": "string", "maxLength": 120},
                "folder_id": _ID,
                "notes": {"type": "string", "maxLength": 500},
            }, ["version", "name"]),
            response_schema=_PROJECT, success="201", **write)

    api.add("post", "/api/v1/pasu/projects/{project_id}/related-matters", operation_id="linkPasuProjectRelatedMatter",
            summary="Explicitly link an authorized related matter to a shared project",
            description="Records an explicit, audited link to another authorized matter so selected native documents from that matter may be referenced without automatic cross-matter aggregation.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "matter_id": _ID,
                "reason": {"type": "string", "maxLength": 500},
            }, ["version", "matter_id"]),
            response_schema=_PROJECT, success="201", **write)

    api.add("delete", "/api/v1/pasu/projects/{project_id}/related-matters/{matter_id}", operation_id="unlinkPasuProjectRelatedMatter",
            summary="Remove an explicit related-matter link from a shared project",
            description="Unlinks a related matter under optimistic concurrency protection.",
            extra_parameters=[_VERSION_QUERY],
            response_schema=_PROJECT, **write)

    api.add("post", "/api/v1/pasu/projects/{project_id}/sources", operation_id="linkPasuProjectSource",
            summary="Attach or update an authorized native document version in a shared project",
            description="Pins an authorized native file version without duplicating file bytes. Re-linking the same file updates the selected version and appends to the source's version history.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "file_id": _ID,
                "version_id": _ID,
                "entity_group_id": _ID,
                "note": {"type": "string", "maxLength": 500},
            }, ["version", "file_id"]),
            response_schema=_PROJECT, success="201",
            extra_responses={"200": {"description": "Updated an existing source link to a new selected version.", "content": {"application/json": {"schema": _PROJECT}}}},
            **{**write, "scopes": ["pasu_projects:write", "files:read"]})

    api.add("delete", "/api/v1/pasu/projects/{project_id}/sources/{source_id}", operation_id="removePasuProjectSource",
            summary="Unlink a source document reference from a shared project",
            description="Removes the workspace reference under optimistic concurrency protection without altering or deleting the native file.",
            extra_parameters=[_VERSION_QUERY],
            response_schema=_PROJECT, **write)

    api.add("get", "/api/v1/pasu/projects/{project_id}/messages", operation_id="listPasuProjectMessages",
            summary="List shared project conversation messages",
            description="Lists firm-owned shared conversation messages for this workspace without exposing unrelated private chat threads.",
            response_schema=_obj({"messages": {"type": "array", "items": _MESSAGE}, "page": _PAGE}, ["messages", "page"]),
            query=["limit"], extra_parameters=[_CURSOR], **read)

    api.add("post", "/api/v1/pasu/projects/{project_id}/messages", operation_id="postPasuProjectMessage",
            summary="Post a message to the shared project conversation",
            description="Appends an attributed message referencing the current instruction revision and optional entity group, project sources, or linked task.",
            body_schema=_obj({
                "body": {"type": "string", "maxLength": 16000},
                "entity_group_id": _ID,
                "source_ids": {"type": "array", "items": _ID},
                "task_id": _ID,
            }, ["body"]),
            response_schema=_MESSAGE, success="201", **write)

    api.add("post", "/api/v1/pasu/projects/{project_id}/tasks", operation_id="linkPasuProjectTask",
            summary="Create or link a canonical Pasu task inside a shared project",
            description="Creates a canonical Pasu task (or links an existing authorized task) and optionally pins a selected project source version as the task artifact. An API token linking an existing task with pasu_tasks:write without pasu_tasks:read receives task_id without the preexisting task body.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "task_id": _ID,
                "title": {"type": "string", "maxLength": 200},
                "description": {"type": "string", "maxLength": 4000},
                "assignee_id": _null(_ID),
                "priority": {"type": "string", "enum": ["low", "normal", "high", "urgent"]},
                "due_on": {"type": "string"},
                "entity_group_id": _ID,
                "source_id": _ID,
            }, ["version"]),
            response_schema=_obj({"project": _PROJECT, "task_id": _ID, "task": {"$ref": "#/components/schemas/PasuTask"}}, ["project", "task_id"]),
            success="201",
            **{**write, "scopes": ["pasu_projects:write", "pasu_tasks:write"]})

    api.add("post", "/api/v1/pasu/projects/{project_id}/tasks/{task_id}/handoff", operation_id="handoffPasuProjectTask",
            summary="Hand off a project-linked canonical Pasu task to a colleague's Inbox",
            description="Hands off an existing project-linked canonical task via native Pasu Inbox so the recipient receives it in their independent Inbox and continues from the shared project context.",
            body_schema=_obj({
                "recipient_id": _ID,
                "request_key": {"type": "string", "minLength": 1, "maxLength": 100},
            }, ["recipient_id", "request_key"]),
            response="PasuInboxItem", success="201",
            extra_responses={"200": {"description": "Idempotent replay of an already sent handoff.", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/PasuInboxItem"}}}}},
            **{**write, "scopes": ["pasu_projects:write", "pasu_inbox:write"]})

    api.add("post", "/api/v1/pasu/projects/{project_id}/chats", operation_id="launchPasuProjectChat",
            summary="Launch a new native Pasu chat bound to authorized shared project context",
            description="Creates a new private-by-default Pasu chat owned by the caller that inherits only authorized shared project instructions and selected permitted source versions — never unrelated private conversations.",
            body_schema=_obj({
                "source_ids": {"type": "array", "items": _ID},
            }),
            response_schema=_obj({
                "conversation": {"type": "object"},
                "manifest": _MANIFEST,
            }, ["conversation", "manifest"]),
            success="201",
            **{**write, "scopes": ["pasu_projects:read", "pasu_chat:write", "files:read"]})

    api.add("post", "/api/v1/pasu/projects/{project_id}/runs", operation_id="runPasuProjectAssistant",
            summary="Run an authorized assistant against selected shared project sources",
            description="Executes one authorized BotStage inference call against selected permitted project source versions and instructions through the caller's active bot grant and exact approved route, producing a separately attributable versioned draft with an exact consumed manifest without altering originals.",
            body_schema=_obj({
                "bot_id": _ID,
                "title": {"type": "string", "maxLength": 160},
                "output_name": {"type": "string", "maxLength": 160},
                "prompt": {"type": "string", "maxLength": 16000},
                "entity_group_id": _ID,
                "task_id": _ID,
                "source_ids": {"type": "array", "items": _ID},
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": {"type": "string"},
            }, ["title", "prompt"]),
            response_schema=_DRAFT, success="201",
            **{**write, "scopes": ["pasu_projects:write", "pasu_bots:write", "files:read"]})

    api.add("get", "/api/v1/pasu/projects/{project_id}/drafts", operation_id="listPasuProjectDrafts",
            summary="List separately attributable assistant drafts for a shared project",
            description="Lists generated assistant drafts, their immutable version histories, exact consumed manifests, and promotion records.",
            response_schema=_obj({"drafts": {"type": "array", "items": _DRAFT}, "page": _PAGE}, ["drafts", "page"]),
            query=["limit"], extra_parameters=[_CURSOR], **read)

    api.add("post", "/api/v1/pasu/projects/{project_id}/drafts/{draft_id}/resume", operation_id="resumePasuProjectDraft",
            summary="Resume or regenerate a project draft with current context or an approved model switch",
            description="Revalidates current project, source, bot grant, and exact approved route authorization, appends a new immutable draft version with its consumed manifest, and preserves all prior draft versions intact.",
            body_schema=_obj({
                "bot_id": _ID,
                "prompt": {"type": "string", "maxLength": 16000},
                "entity_group_id": _ID,
                "task_id": _ID,
                "source_ids": {"type": "array", "items": _ID},
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": {"type": "string"},
            }),
            response_schema=_DRAFT,
            **{**write, "scopes": ["pasu_projects:write", "pasu_bots:write", "files:read"]})

    api.add("post", "/api/v1/pasu/projects/{project_id}/drafts/{draft_id}/promote", operation_id="promotePasuProjectDraft",
            summary="Promote an assistant draft version into canonical shared files through human action",
            description="Requires an authorized human user and current optimistic project version. Creates a new immutable native file (or appends a version to this draft's previously promoted file) without overwriting original sources, links it into canonical project sources, and records actor-attributed audit_log rows.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "draft_version": {"type": "integer", "minimum": 1},
                "folder_id": _ID,
                "file_name": {"type": "string", "maxLength": 160},
                "note": {"type": "string", "maxLength": 500},
                "link_task_artifact": {"type": "boolean"},
            }, ["version"]),
            response_schema=_obj({
                "project": _PROJECT,
                "draft": _DRAFT,
                "promoted_file_id": _ID,
                "promoted_version_id": _ID,
            }, ["project", "draft", "promoted_file_id", "promoted_version_id"]),
            **{**write, "scopes": ["pasu_projects:write", "files:write"]})
