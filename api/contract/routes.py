"Route table for the Togavsu core API."

from __future__ import annotations

from contract.model import Contract, _attach_mcp_transfer, _batch, _batch_result, _page
from contract.schemas import QUERY
from contract.pasu_assistant import add_pasu_assistant_routes
from contract.ai_setup import add_ai_setup_routes
from contract.pasu_inference import add_pasu_inference_routes
from contract.pasu_chat import add_pasu_chat_routes
from contract.pasu_bots import add_pasu_bots_routes
from contract.pasu_connect import add_pasu_connect_routes
from contract.pasu_meetings import add_pasu_meetings_routes
from contract.pasu_projects import add_pasu_projects_routes
from contract.metadata import MODULE_SENDER_DESCRIPTION, FILE_DOWNLOAD, MODULE_GUIDE, TRUSTED_KEY_DESCRIPTION, finalize, version_publication

ADMIN = ["admin"]
STAFF = ["admin", "attorney", "staff"]
BILLING = ["admin", "attorney", "staff", "accountant"]
FIRM = ["admin", "attorney", "staff", "accountant"]
ANY = ["admin", "attorney", "staff", "accountant", "client"]
DIRECTORY = ["admin", "attorney", "staff", "client"]
CLIENT = ["client"]
VIEWER = {"module_delegation": "delegated_viewer"}
BOOKS_SERVICE = {"module_delegation": "service_principal"}

MATTER = {"access_inherits": "matter"}
FILE_ACCESS_CASES = [
    {"role": "staff", "attorney_only": True, "result": "allowed"},
    {"role": "attorney", "attorney_only": True, "result": "allowed"},
]
FILE_ACCESS = {
    "access_inherits": "file",
    "attorney_only_files": "not_found",
    "access_cases": FILE_ACCESS_CASES,
}
SHARED = {
    "access_inherits": "file",
    "client": "shared",
    "accountant": "receipts-and-invoice-pdfs",
    "attorney_only_files": "not_found",
    "access_cases": FILE_ACCESS_CASES,
}
PERSON_LOCK = {
    "fields": ["name", "category", "matter", "grouping"],
    "human_edit": "allowed",
    "automated_actor": "field_locked",
    "blocked_actors": ["doc_tender"],
}
TRUST_BILLING_DISPATCH = {
    "primary_domain": "time",
    "trust_entry": {
        "posted_by": "trust_handler",
        "append_only": True,
        "exactly_once": True,
        "time_module_also_posts": False,
        "below_zero": "blocks",
    },
}
REVERSAL_DISPATCH = {**TRUST_BILLING_DISPATCH, "applies_when": "payment_has_trust_entry"}
BATCH_MATTER = {
    "access_inherits": "matter",
    "batch_authorization": "all_or_nothing",
    "inaccessible_result": "not_found",
}
ICAL_POLICY = {
    "access_inherits": "matter",
    "feed_owner": "self_or_admin",
    "firm_feed_roles": ["admin"],
    "access_cases": [
        {"action": "read", "role": "staff", "owner": "other_user", "result": "not_found"},
        {"action": "read", "role": "staff", "owner": "self", "result": "allowed"},
        {"action": "create", "role": "staff", "owner": "firm", "result": "forbidden"},
        {"action": "create", "role": "admin", "owner": "firm", "result": "allowed"},
    ],
}
MODULE_HELP = {
    "client": "deny",
    "module_principal": {
        "actor_kind": "module",
        "scope": "help:write",
        "module_id_param": "module_id",
        "own_heading_only": True,
        "grants_admin": False,
    },
}
MODULE_MARKER = {
    "client": "deny",
    "module_delegation": "service_principal",
    "module_principal": {
        "actor_kind": "module",
        "scope": "markers:write",
        "module_id_param": "module_id",
        "own_namespace_only": True,
        "grants_admin": False,
        "ownership": "signed_module_principal",
        "firm_markers": "forbidden",
        "other_module": "forbidden",
        "caller_supplied_owner": "ignored",
    },
}
MODULE_SECRET = {
    "client": "deny",
    "module_principal": {
        "actor_kind": "module",
        "scope": "module_secrets:write",
        "module_id_param": "module_id",
        "own_secrets_only": True,
        "grants_admin": False,
        "other_module": "forbidden",
        "human_session": "forbidden",
    },
    # Module bearer only; no viewer. A context token is ignored at the handler.
    "module_delegation": "service_principal",
}
MODULE_DEVICE_EXCHANGE = {
    "client": "deny",
    "module_principal": {
        "actor_kind": "module",
        "scope": "modules:read",
        "module_id_param": "module_id",
        "own_namespace_only": True,
        "grants_admin": False,
        "other_module": "forbidden",
        "human_session": "forbidden",
    },
    "module_delegation": "service_principal",
}
DEVICE_GRANT_OWNERSHIP = {
    "client": "deny",
    "owner": "self_or_admin",
    "secret_on_read": False,
    "access_cases": [
        {"action": "list", "role": "staff", "owner": "self", "result": "allowed"},
        {"action": "list", "role": "staff", "owner": "other_user", "result": "omitted"},
        {"action": "revoke", "role": "staff", "owner": "self", "result": "allowed"},
        {"action": "revoke", "role": "staff", "owner": "other_user", "result": "not_found"},
        {"action": "revoke", "role": "admin", "owner": "other_user", "result": "allowed"},
        {"action": "create", "role": "client", "result": "forbidden"},
        {"action": "create", "credential": "bearer", "result": "forbidden"},
    ],
}
OWN = {"client": "own"}
NOTIFICATION_RECIPIENT = {
    "owner": "self",
    "recipient": "self",
    "roles_bound": ["admin", "attorney", "staff", "accountant", "client"],
    "filter_before": ["pagination", "unread_count"],
    "admin_sees_others": False,
    "inherits": "source_record",
    "attorney_only": "redacted",
}
TOKEN_OWNERSHIP = {
    "client": "own",
    "owner": "self_or_admin",
    "secret_on_read": False,
    "access_cases": [
        {"action": "read", "role": "client", "owner": "self", "result": "allowed"},
        {"action": "read", "role": "client", "owner": "other_user", "result": "not_found"},
        {"action": "read", "role": "staff", "owner": "other_user", "result": "not_found"},
        {"action": "read", "role": "staff", "owner": "self", "result": "allowed"},
        {"action": "read", "role": "admin", "owner": "other_user", "result": "allowed"},
        {"action": "revoke", "role": "staff", "owner": "other_user", "result": "not_found"},
        {"action": "revoke", "role": "staff", "owner": "self", "result": "allowed"},
        {"action": "revoke", "role": "client", "owner": "self", "result": "allowed"},
        {"action": "revoke", "role": "admin", "owner": "other_user", "result": "allowed"},
        {"action": "create", "role": "client", "owner": "self", "result": "forbidden"},
        {"action": "create", "role": "staff", "owner": "self", "result": "forbidden"},
        {"action": "create", "role": "accountant", "owner": "self", "result": "forbidden"},
        {"action": "create", "role": "admin", "owner": "named_user", "result": "allowed"},
    ],
}
TOKEN_ISSUANCE = {
    "issuance": "admin_only",
    "owner_binding": "user_or_module",
    "scope_bound": "caller_effective_and_owner",
    "bearer_amplification": False,
    "module_delegation": False,
}
SESSION_OWNERSHIP = {
    "client": "own",
    "owner": "self_or_admin",
    "access_cases": [
        {"role": "staff", "owner": "other_user", "result": "not_found"},
        {"role": "client", "owner": "self", "result": "allowed"},
        {"role": "admin", "owner": "other_user", "result": "allowed"},
    ],
}

ENTRY_TYPE_SCOPES = {
    "deposit": ["trust:write"],
    "withdrawal": ["trust:withdraw"],
    "transfer_to_operating": ["trust:withdraw"],
    "refund": ["trust:withdraw"],
    "adjustment": ["trust:withdraw"],
}
TRUST_SCOPE_CASES = [
    {"token_scopes": ["trust:write"], "entry_type": "deposit", "result": "allowed"},
    {"token_scopes": ["trust:write"], "entry_type": "withdrawal", "result": "scope_denied"},
    {"token_scopes": ["trust:write"], "entry_type": "transfer_to_operating", "result": "scope_denied"},
    {"token_scopes": ["trust:write"], "entry_type": "refund", "result": "scope_denied"},
    {"token_scopes": ["trust:write"], "entry_type": "adjustment", "result": "scope_denied"},
    {"token_scopes": ["trust:withdraw"], "entry_type": "withdrawal", "result": "allowed"},
    {"token_scopes": ["trust:write", "trust:withdraw"], "entry_type": "deposit", "result": "allowed"},
]
TRUST_ENTRY_ROLES = {
    "entry_type_roles": {
        "deposit": STAFF,
        "withdrawal": STAFF,
        "transfer_to_operating": STAFF,
        "refund": STAFF,
        "adjustment": STAFF,
    },
    "entry_type_scopes": ENTRY_TYPE_SCOPES,
    "scope_combination": "per_entry_type",
    "scope_cases": TRUST_SCOPE_CASES,
    "below_zero": "blocks",
    "access_inherits": "matter",
}


def add_routes(api: Contract) -> None:
    _platform(api)
    _identity(api)
    _practice(api)
    _billing(api)
    _trust(api)
    _trust_bank(api)
    _calendar(api)
    _pasu_tasks(api)
    add_pasu_assistant_routes(api)
    _files(api)
    _doc_tender(api)
    _shell(api)
    _admin(api)
    _modules(api)
    _payments(api)
    _invoice_autopay(api)
    _payment_plans(api)
    add_pasu_inference_routes(api)
    add_ai_setup_routes(api)
    add_pasu_chat_routes(api)
    add_pasu_connect_routes(api)
    add_pasu_bots_routes(api)
    add_pasu_meetings_routes(api)
    add_pasu_projects_routes(api)
    finalize(api.spec)


def _pasu_tasks(api: Contract) -> None:
    tasks = "/api/v1/pasu/tasks"
    task = tasks + "/{task_id}"
    inbox = "/api/v1/pasu/inbox"
    archive = "/api/v1/pasu/notices"
    history = {
        "tag": "Pasu", "features": ["pasu-tasks"], "roles": FIRM, "scopes": ["notifications:read"],
        "writes": False, "extra_access": {
            "module_delegation": "none",
            "scope_combination": "per_item",
            "record_type_scopes": {"pasu_task": ["pasu_tasks:read"], "pasu_inbox": ["pasu_inbox:read"]},
        },
    }
    api.add("get", archive, operation_id="listPasuNoticeHistory", summary="List retained Pasu notices",
            description="Lists retained recipient notices whether or not their board item is still available. Firm sessions and personal API tokens only; no module delegation. A bearer also needs the corresponding Pasu task or inbox read scope.",
            paginate=True, response_schema=_page("Notification"), extra_parameters=[{
                "in": "query", "name": "view", "required": False, "schema": {"enum": ["mine", "firm"]},
                "description": "Only an administrator may select the read-only firm archive.",
            }], **history)
    api.add("get", archive + "/{notification_id}", operation_id="getPasuNoticeHistory", summary="Read a retained Pasu notice",
            description="Returns the retained notice and append-only lifecycle metadata, never the newer task body. Firm administrators may inspect other recipients. Firm sessions and personal API tokens only; no module delegation. A bearer also needs the corresponding Pasu task or inbox read scope.",
            response="PasuNoticeHistory", **history)
    opts = {"tag": "Pasu", "features": ["pasu-tasks"], "roles": STAFF}
    read = ["pasu_tasks:read"]
    write = ["pasu_tasks:write"]
    event_scope = {"event_read_scopes": read}
    edit = [*write, *read]
    api.add("get", tasks, operation_id="listPasuTasks", summary="List canonical Pasu tasks",
            description="Firm or mine are filters on the same tasks. Mine returns tasks assigned to the caller. Optional matter, state, progress, lane, priority and assignment narrow either view. Only a firm admin can specify an assignee in the firm view.",
            scopes=read, paginate=True, query=["matter_id"], extra_parameters=[{
                "in": "query", "name": "scope", "required": False, "schema": {"enum": ["firm", "mine"]},
                "description": "Task view filter; defaults to firm.",
            }, {
                "in": "query", "name": "state", "required": False, "schema": {"enum": ["open", "done", "waived"]},
                "description": "Filter by canonical task state. Open includes tasks in progress.",
            }, {
                "in": "query", "name": "in_progress", "required": False, "schema": {"type": "boolean"},
                "description": "True for tasks someone has started, false for the rest.",
            }, {
                "in": "query", "name": "priority", "required": False, "schema": {"enum": ["low", "normal", "high", "urgent"]},
                "description": "Filter by canonical task priority.",
            }, {
                "in": "query", "name": "lane", "required": False, "schema": {"type": "string", "maxLength": 80},
                "description": "Filter by canonical lane.",
            }, {
                "in": "query", "name": "assignment", "required": False, "schema": {"enum": ["assigned", "unassigned"]},
                "description": "Filter by whether a task has an assignee.",
            }, {
                "in": "query", "name": "assignee_id", "required": False, "schema": {"$ref": "#/components/schemas/Uuid"},
                "description": "Filter the firm board by one assignee (firm admin only).",
            }], response_schema=_page("PasuTask"), writes=False, **opts)
    api.add("post", tasks, operation_id="createPasuTask", summary="Create a canonical Pasu task",
            description="Creates one task in the general office or in a readable matter available for new work. Closed, archived and Conflict No-Go matters can still be used to read existing tasks, but do not accept new tasks. An initial assignee must be an active firm staff user.",
            scopes=write, body="PasuTaskDraft", response="PasuTask", success="201", events=["pasu_task.created"], extra_access=event_scope, **opts)
    api.add("get", task, operation_id="getPasuTask", summary="Read a canonical Pasu task",
            description="Reads the same task used across firm, personal and matter views. Inaccessible artifact and stage references are omitted.",
            scopes=read, response="PasuTask", writes=False, **opts)
    api.add("patch", task, operation_id="updatePasuTask", summary="Update a Pasu task",
            description="Changes task details or state only against the current task version. Set in_progress to true to move an open card to In progress and false to move it back to Open; a done or waived task must be set to open in the same edit. A stale version returns conflict. An unchanged normalized edit returns the existing version.",
            scopes=edit, body="PasuTaskEdit", response="PasuTask", events=["pasu_task.updated"], extra_access=event_scope, **opts)
    api.add("post", task + "/assignment", operation_id="assignPasuTask", summary="Change a Pasu task assignment",
            description="Assigns an active firm staff user or clears the assignment with null. Repeating the existing assignment at its current version returns the existing task unchanged; stale versions conflict.",
            scopes=edit, body="PasuTaskAssignment", response="PasuTask", events=["pasu_task.assigned"], extra_access=event_scope, **opts)
    api.add("post", task + "/artifact", operation_id="linkPasuTaskArtifact", summary="Attach an immutable artifact reference",
            description="Links an accessible native file version in the same matter or office scope. Null removes only the link, not the file; rejects a stale task version.",
            scopes=[*edit, "files:read"], body="PasuTaskArtifactWrite", response="PasuTask", events=["pasu_task.updated"], extra_access=event_scope, **opts)
    api.add("get", task + "/comments", operation_id="listPasuTaskComments", summary="List Pasu task comments",
            description="Returns comments on the canonical task with the same role and matter access.",
            scopes=read, paginate=True, response_schema=_page("PasuTaskComment"), writes=False, **opts)
    api.add("post", task + "/comments", operation_id="commentOnPasuTask", summary="Add a Pasu task comment",
            description="Adds an attributed comment to the canonical task.",
            scopes=write, body="PasuTaskCommentWrite", response="PasuTaskComment", success="201", events=["pasu_task.comment_added"], extra_access=event_scope, **opts)
    api.add("get", inbox, operation_id="listPasuInbox", summary="Read the Pasu inbox",
            description="Lists the caller’s inbox by default; only an admin may select another recipient. Retained items are readable when the inbox feature is off.",
            scopes=["pasu_inbox:read"], paginate=True, extra_parameters=[{
                "in": "query", "name": "recipient_id", "required": False,
                "schema": {"$ref": "#/components/schemas/Uuid"}, "description": "Recipient for an admin inspection.",
            }], response_schema=_page("PasuInboxItem"), writes=False, **opts)
    api.add("post", inbox, operation_id="sendPasuInboxHandoff", summary="Send a Pasu task handoff",
            description="Creates one recipient inbox item for an existing open task. Reuse the same request_key for a retry; that replay returns the same item with HTTP 200 and no recipient acceptance fields. A matching Idempotency-Key instead replays the original HTTP response. The recipient and firm administrators can see the handoff in regular activity and the linked matter timeline. A personal API token also needs pasu_inbox:read. The event is not delivered to modules. A self-originated handoff that would change assignment also requires task read and write.",
            scopes=["pasu_inbox:write"], body="PasuInboxSend", response="PasuInboxItem", success="201",
            events=["pasu_inbox.received"], extra_access={"event_read_scopes": []},
            extra_responses={"200": {"description": "Replay of the original handoff", "content": {
                "application/json": {"schema": {"$ref": "#/components/schemas/PasuInboxItem"}},
            }}}, **opts)
    api.add("post", inbox + "/{inbox_id}/delegate", operation_id="delegatePasuInboxHandoff", summary="Forward an owned Pasu handoff",
            description="Only the named inbox recipient may forward to another active firm user. Creates a new receipt for the same canonical task without changing its assignee or the original receipt. Reusing the original request_key returns the same forwarded receipt.",
            scopes=["pasu_inbox:write"], body="PasuInboxDelegate", response="PasuInboxItem", success="201",
            events=["pasu_inbox.received"], extra_access={"event_read_scopes": []},
            extra_responses={"200": {"description": "Replay of the forwarded handoff", "content": {
                "application/json": {"schema": {"$ref": "#/components/schemas/PasuInboxItem"}},
            }}}, **opts)
    api.add("post", inbox + "/{inbox_id}/accept", operation_id="acceptPasuInboxHandoff", summary="Accept a Pasu task handoff",
            description="Only the named recipient can accept. Assigns the canonical open task against its current version; a matching replay returns its acceptance receipt without another assignment. Changing assignment through a self-originated handoff requires task read and write when accepted. The receipt recipient and firm administrators can see the acceptance in regular activity and the linked matter timeline. A personal API token also needs pasu_inbox:read. The event is not delivered to modules.",
            scopes=["pasu_inbox:write"], body="PasuTaskVersion", response="PasuInboxItem", events=["pasu_task.assigned", "pasu_inbox.accepted"], extra_access={"event_read_scopes": ["pasu_tasks:read"]}, **opts)


def _platform(api: Contract) -> None:
    api.add(
        "get",
        "/api/v1/openapi.json",
        operation_id="getOpenAPI",
        summary="OpenAPI document",
        description="Returns this OpenAPI 3.1 document. Public, so an agent can read the contract before it has a token.",
        tag="Platform",
        features=["openapi"],
        roles=None,
        scopes=[],
        public=True,
        response_schema={"type": "object", "additionalProperties": True},
    )
    api.add(
        "get",
        "/llms.txt",
        operation_id="getLlmsTxt",
        summary="Agent card",
        description=(
            "Public Markdown card: product, version, firm name when llms.show_firm_name is true, "
            "the OpenAPI and MCP URLs, the bearer-token requirement, and the optional firm paragraph. "
            "It holds no client or matter records."
        ),
        tag="Platform",
        features=["llms"],
        roles=None,
        scopes=[],
        public=True,
        response_content={"text/markdown": {"schema": {"type": "string"}}},
    )
    api.add(
        "get",
        "/api/v1/llms.txt",
        operation_id="getLlmsTxtV1",
        summary="Agent card under the versioned API",
        description="Same document as GET /llms.txt.",
        tag="Platform",
        features=["llms"],
        roles=None,
        scopes=[],
        public=True,
        response_content={"text/markdown": {"schema": {"type": "string"}}},
        mcp="alias",
        canonical="getLlmsTxt",
    )
    api.add(
        "get",
        "/healthz",
        operation_id="getHealthz",
        summary="Process health",
        description="Public liveness check for the proxy and the updater. Returns no firm data.",
        tag="Platform",
        features=["health"],
        roles=None,
        scopes=[],
        public=True,
        response="Health",
    )
    api.add(
        "get",
        "/api/v1/health",
        operation_id="getHealth",
        summary="API health",
        description="Same check as /healthz, on the versioned API.",
        tag="Platform",
        features=["health"],
        roles=None,
        scopes=[],
        public=True,
        response="Health",
        mcp="alias",
        canonical="getHealthz",
    )
    api.add(
        "post",
        "/mcp",
        operation_id="postMcp",
        summary="MCP transport",
        description=(
            "JSON-RPC 2.0 endpoint for agents. tools/call runs one OpenAPI operation: params.name is the "
            "operationId, and params.arguments carries path, query, body, idempotency_key, headers, and "
            "context_token. The call runs that operation's role and scope checks with the /mcp request's "
            "credentials before anything happens. Arguments can't set Authorization, Host, or roles. Every method "
            "except notifications/initialized needs the session cookie or a bearer token, initialize and "
            "tools/list included; a request with neither gets HTTP 401 unauthenticated and the method doesn't run. "
            "A cookie request sends X-CSRF-Token as an HTTP header on every call, read tools included; a copy in "
            "params.arguments doesn't count. A bearer request never sends it. notifications/initialized gets HTTP "
            "202 with no body. A failed operation comes back as a tool result with isError true and the core's "
            "error body in structuredContent. A request that isn't JSON-RPC 2.0 gets error -32600, an unknown "
            "method -32601, and bad tool arguments -32602: an unknown tool, a missing path argument, or an "
            "idempotency_key or header the operation doesn't take."
        ),
        tag="Platform",
        features=["mcp"],
        roles=ANY,
        scopes=[],
        body="JsonRpcRequest",
        response="JsonRpcResponse",
        writes=False,
        mcp="transport",
        extra_access={
            "client": "own",
            "tool_authorization": "underlying_http_operation",
            "anonymous_methods": ["notifications/initialized"],
        },
    )
    mcp_transport = api.spec["paths"]["/mcp"]["post"]
    mcp_transport["security"] = [{"sessionCookie": []}, {"bearerAuth": []}]
    mcp_transport["parameters"] = [{"$ref": "#/components/parameters/csrfToken"}]
    api.add(
        "get",
        "/api/v1/setup",
        operation_id="getSetup",
        summary="First-run status",
        description="Public. ready is false until the first admin, firm name, time zone, and backup passphrase are stored. setup_code_required is true while setup is open. This status never returns the code or its hash.",
        tag="Platform",
        features=["setup"],
        roles=None,
        scopes=[],
        public=True,
        response="SetupStatus",
    )
    api.add(
        "post",
        "/api/v1/setup",
        operation_id="createSetup",
        summary="Run first-run setup",
        description=(
            "Needs the current one-time setup_code, printed in the core log or by the core setup-code command. A "
            "missing or wrong code returns 403 setup_code_invalid before anything is written. After five wrong "
            "guesses from any client, the core replaces the code and prints the new one in the log. Creates the "
            "firm and the first admin, deletes the stored code hash, and returns an enrollment challenge with "
            "otpauth_uri and the TOTP secret. No session cookie is set, and setup is complete. Two-factor is "
            "optional unless security.totp_required.admin is on: call confirmTotpEnrollment to turn it on, or "
            "login to skip it. A second setup call returns already_set_up."
        ),
        tag="Platform",
        features=["setup"],
        roles=None,
        scopes=[],
        public=True,
        body="SetupRequest",
        response="EnrollmentChallenge",
        success="201",
        error_codes=["already_set_up", "setup_code_invalid"],
        extra_responses={"403": {"$ref": "#/components/responses/Forbidden"}},
        events=["user.created"],
    )
    api.spec["paths"]["/api/v1/setup"]["post"]["x-togavsu-next"] = "confirmTotpEnrollment"


def _identity(api: Contract) -> None:
    problem = {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}
    api.add(
        "post",
        "/api/v1/auth/login",
        operation_id="login",
        summary="Sign in",
        description=(
            "Password check. A user who has not turned on two-factor and holds no role that requires it "
            "(security.totp_required.<role>, all off by default) gets status authenticated and a session cookie. "
            "A user who already enrolled gets status totp_required and no session until the code is confirmed. "
            "A user whose role requires two-factor and who has not enrolled gets status enrollment_required and enrollment_token, then calls startTotpEnrollment. "
            "Repeated failures lock the account."
        ),
        tag="Identity",
        features=["auth"],
        roles=None,
        scopes=[],
        public=True,
        body="LoginRequest",
        response="LoginResponse",
        error_codes=["locked_out", "unauthenticated"],
        extra_responses={"401": {"description": "Wrong email or password.", "content": problem}, "423": {"description": "Locked out.", "content": problem}},
    )
    api.add(
        "post",
        "/api/v1/auth/totp",
        operation_id="verifyTotp",
        summary="Finish sign-in with TOTP",
        description="Exchanges a totp_token and a code for a session. This is only for a user who already finished enrollment. The first enrollment uses confirmTotpEnrollment.",
        tag="Identity",
        features=["auth"],
        roles=None,
        scopes=[],
        public=True,
        body="TotpRequest",
        response="LoginResponse",
        extra_responses={"401": {"description": "Wrong code.", "content": problem}},
    )
    api.add(
        "post",
        "/api/v1/auth/totp/enroll",
        operation_id="startTotpEnrollment",
        summary="Start TOTP enrollment before a session",
        description="Public. Takes the enrollment_token from a login whose status is enrollment_required. Returns otpauth_uri and the secret once. Does not set a session.",
        tag="Identity",
        features=["auth", "setup"],
        roles=None,
        scopes=[],
        public=True,
        body="EnrollmentStart",
        response="EnrollmentChallenge",
        error_codes=["unauthenticated"],
        extra_responses={"401": {"description": "Unknown enrollment token.", "content": problem}},
    )
    api.add(
        "post",
        "/api/v1/auth/totp/confirm",
        operation_id="confirmTotpEnrollment",
        summary="Confirm TOTP enrollment and open a session",
        description=(
            "Public. Confirms the first code for the enrollment_token from setup or startTotpEnrollment, sets the "
            "session cookie, and returns the first recovery codes once. A signed-in user who resets two-factor "
            "uses resetTotp and confirmTotpReset instead."
        ),
        tag="Identity",
        features=["auth", "setup"],
        roles=None,
        scopes=[],
        public=True,
        body="EnrollmentConfirm",
        response="SessionStarted",
        error_codes=["unauthenticated"],
        extra_responses={"401": {"description": "Wrong code.", "content": problem}},
    )
    api.add(
        "post",
        "/api/v1/auth/recovery",
        operation_id="verifyRecoveryCode",
        summary="Finish sign-in with a recovery code",
        description="One recovery code signs the user in and is then spent.",
        tag="Identity",
        features=["auth"],
        roles=None,
        scopes=[],
        public=True,
        body="RecoveryLoginRequest",
        response="LoginResponse",
        extra_responses={"401": {"description": "Wrong recovery code.", "content": problem}},
    )
    api.add(
        "post",
        "/api/v1/auth/logout",
        operation_id="logout",
        summary="Sign out",
        description="Ends the current session.",
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["sessions:write"],
        success="204",
        response_content={},
        extra_access=OWN,
    )
    api.add(
        "post",
        "/api/v1/auth/password-resets",
        operation_id="requestPasswordReset",
        summary="Request a password reset",
        description="Always returns 202. The mail is sent only when the email matches a user.",
        tag="Identity",
        features=["auth"],
        roles=None,
        scopes=[],
        public=True,
        body="PasswordResetRequest",
        success="202",
        response_schema={"type": "object", "additionalProperties": False, "properties": {}},
    )
    api.add(
        "post",
        "/api/v1/auth/password-resets/confirm",
        operation_id="confirmPasswordReset",
        summary="Set a password from a reset token",
        description="Consumes the reset token.",
        tag="Identity",
        features=["auth"],
        roles=None,
        scopes=[],
        public=True,
        body="PasswordResetConfirm",
        success="204",
        response_content={},
    )
    api.add(
        "get",
        "/api/v1/me",
        operation_id="getMe",
        summary="Current user",
        description=(
            "The signed-in profile. Password and TOTP material aren't included. "
            "A client also receives access_ended_matters, the count of closed matters whose access window has ended."
        ),
        tag="Identity",
        features=["profile"],
        roles=ANY,
        scopes=["profile:read"],
        response="User",
        include=True,
        extra_access={**OWN, "include_scope_pattern": "views:{module_id}.{view}:read"},
    )
    api.add(
        "patch",
        "/api/v1/me",
        operation_id="updateMe",
        summary="Update current profile",
        description="Name, phone, initials, and profile_file_id only. roles, email, linked_contact_id, rates, and bar fields are rejected by MeProfileWrite. Those are admin edits on the user record.",
        tag="Identity",
        features=["profile"],
        roles=ANY,
        scopes=["profile:write"],
        body="MeProfileWrite",
        response="User",
        events=["user.updated"],
        extra_access={
            **OWN,
            "rejected_fields": [
                "roles",
                "email",
                "linked_contact_id",
                "default_hourly_rate_cents",
                "bar_number",
                "bar_state",
            ],
        },
    )
    api.add(
        "get",
        "/api/v1/me/appointments",
        operation_id="listMeAppointments",
        summary="List upcoming client appointments",
        description=(
            "Returns upcoming client_meeting and court_date events on matters the client can read. "
            "Each row carries title, kind, start, end, all_day, location, and matter_id only. "
            "The firm calendar-events collection stays staff-only."
        ),
        tag="Calendar",
        features=["calendar"],
        roles=CLIENT,
        scopes=["calendar:read"],
        response_schema=_page("ClientAppointment"),
        paginate=False,
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "get",
        "/api/v1/me/trust",
        operation_id="getMeTrust",
        summary="List the client's trust balances and active replenishment requests",
        description=(
            "For each matter the client can read, returns the client's own trust balance in cents "
            "and the active replenishment requests naming the client's linked contact. "
            "No other client's figures and no account numbers."
        ),
        tag="Trust",
        features=["trust-replenishment"],
        roles=CLIENT,
        scopes=["trust:read"],
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["data"],
            "properties": {
                "data": {
                    "type": "array",
                    "items": {"$ref": "#/components/schemas/MeTrustMatter"},
                }
            },
        },
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "get",
        "/api/v1/me/trust-ledger",
        operation_id="getMeTrustLedger",
        summary="List the client's trust ledger entries for one matter",
        description=(
            "Returns ledger entries naming the client's linked contact on the given matter "
            "(date, type, amount, description). No other client's figures and no account numbers. "
            "matter_id is required."
        ),
        tag="Trust",
        features=["trust-ledger"],
        roles=CLIENT,
        scopes=["trust:read"],
        query=["matter_id"],
        response_schema=_page("ClientTrustLedgerEntry"),
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "get",
        "/api/v1/me/contact",
        operation_id="getMeContact",
        summary="Get linked contact details",
        description=(
            "Returns the client caller's linked contact primary email, primary phone and mailing address. "
            "Sign-in email stays on getMe and requestEmailChange."
        ),
        tag="Identity",
        features=["profile"],
        roles=CLIENT,
        scopes=["profile:read"],
        response="MeContact",
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "patch",
        "/api/v1/me/contact",
        operation_id="updateMeContact",
        summary="Update linked contact details",
        description=(
            "Changes the client caller's linked contact primary email, primary phone and/or mailing address. "
            "A replacement sets effective_to on the old row and adds a new primary row. "
            "For phone, an explicit empty string removes the current effective primary phone: "
            "the old row is end-dated and made non-primary, no replacement is inserted, and the response phone is null. "
            "Whitespace is trimmed before validation or removal. Omitted or null phone leaves it unchanged. "
            "Clearing without a current primary phone succeeds without an event. "
            "Audited with the client as actor; emits contact.updated with a client-visible timeline row. "
            "Sign-in email stays on requestEmailChange."
        ),
        tag="Identity",
        features=["profile"],
        roles=CLIENT,
        scopes=["profile:write"],
        body="MeContactWrite",
        response="MeContact",
        events=["contact.updated"],
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "post",
        "/api/v1/me/email-change",
        operation_id="requestEmailChange",
        summary="Request an email change",
        description=(
            "Starts a verified change of the caller's own email. The address isn't saved yet. "
            "A verification message goes to the new address. "
            "An address that belongs to another user returns duplicate_email. "
            "updateMe still refuses roles and linked_contact_id."
        ),
        tag="Identity",
        features=["profile"],
        roles=ANY,
        scopes=["profile:write"],
        body="EmailChangeRequest",
        response="EmailChangePending",
        error_codes=["duplicate_email"],
        extra_access=OWN,
    )
    api.add(
        "post",
        "/api/v1/me/email-change/confirm",
        operation_id="confirmEmailChange",
        summary="Confirm an email change",
        description=(
            "Consumes the verification token and sets only the caller's email. "
            "A token issued for another user is forbidden. "
            "Until this call succeeds, getMe still returns the previous email."
        ),
        tag="Identity",
        features=["profile"],
        roles=ANY,
        scopes=["profile:write"],
        body="EmailChangeConfirm",
        response="User",
        events=["user.updated"],
        extra_access={**OWN, "email_uniqueness": "confirmed_address"},
    )
    api.add(
        "post",
        "/api/v1/me/password",
        operation_id="changePassword",
        summary="Change password",
        description="Requires the current password.",
        tag="Identity",
        features=["profile"],
        roles=ANY,
        scopes=["profile:write"],
        body="PasswordChange",
        success="204",
        response_content={},
        extra_access=OWN,
    )
    api.add(
        "post",
        "/api/v1/me/totp/reset",
        operation_id="resetTotp",
        summary="Reset two-factor",
        description=(
            "Starts a new enrollment for the signed-in user after a fresh check of who they are. The body carries "
            "the current password, a code from the current authenticator, an unused recovery code, or a "
            "server-issued reauthentication token bound to this user and resetTotp. A boolean or a code from the "
            "new secret doesn't count. The current secret stays active until confirmTotpReset accepts the first "
            "new code. The response includes a single-use enrollment_token that expires. Another user's reset is "
            "not_found."
        ),
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["profile:write"],
        body="FactorReauthentication",
        response="TotpResetChallenge",
        events=["user.totp_reset_started"],
        extra_access={**OWN, "old_secret": "active_until_confirm", "token": "single_use_bounded"},
    )
    api.add(
        "post",
        "/api/v1/me/totp/reset/confirm",
        operation_id="confirmTotpReset",
        summary="Confirm a two-factor reset",
        description=(
            "Activates the pending secret for the signed-in user, then retires the old one. Send the "
            "enrollment_token that resetTotp returned; a correct code spends it. A wrong code, an expired token, "
            "or a replay leaves the active secret alone. A token issued for another user is forbidden."
        ),
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["profile:write"],
        body="TotpResetConfirm",
        response="User",
        events=["user.totp_reset"],
        error_codes=["unauthenticated"],
        extra_access={**OWN, "old_secret": "retired_after_valid_code", "token": "single_use_bounded"},
    )
    api.add(
        "post",
        "/api/v1/me/recovery-codes",
        operation_id="regenerateRecoveryCodes",
        summary="Regenerate recovery codes",
        description=(
            "Replaces the user's recovery codes after the same fresh check as resetTotp, with proof bound to "
            "regenerateRecoveryCodes. The new codes are returned once."
        ),
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["profile:write"],
        body="FactorReauthentication",
        response="RecoveryCodes",
        extra_access=OWN,
    )
    api.add(
        "get",
        "/api/v1/me/settings",
        operation_id="getMeSettings",
        summary="My settings",
        description="Personal reminder lead times, display time zone, mode, text size, and idle timeout.",
        tag="Identity",
        features=["me-settings"],
        roles=ANY,
        scopes=["profile:read"],
        response="MeSettings",
        extra_access=OWN,
    )
    api.add(
        "patch",
        "/api/v1/me/settings",
        operation_id="updateMeSettings",
        summary="Update my settings",
        description="idle_timeout_seconds runs from 60 seconds up to the firm's idle timeout; a value outside that range returns validation on idle_timeout_seconds.",
        tag="Identity",
        features=["me-settings"],
        roles=ANY,
        scopes=["profile:write"],
        body="MeSettings",
        response="MeSettings",
        extra_access=OWN,
    )
    api.add(
        "get",
        "/api/v1/me/notification-preferences",
        operation_id="getNotificationPreferences",
        summary="Notification preferences",
        description="The caller's grid. Trust-flag email to an admin or the lead attorney is email_required.",
        tag="Identity",
        features=["notification-preferences"],
        roles=FIRM,
        scopes=["notifications:read"],
        response="NotificationPreferences",
    )
    api.add(
        "put",
        "/api/v1/me/notification-preferences",
        operation_id="putNotificationPreferences",
        summary="Replace notification preferences",
        description="Rejects a body that turns off an email_required channel.",
        tag="Identity",
        features=["notification-preferences"],
        roles=FIRM,
        scopes=["notifications:write"],
        body="NotificationPreferences",
        response="NotificationPreferences",
        error_codes=["validation_failed"],
    )
    api.add(
        "get",
        "/api/v1/me/sidebar",
        operation_id="getSidebarState",
        summary="Sidebar collapse state",
        description="Collapsed sidebar and collapsed subgroups for this user.",
        tag="Identity",
        features=["sidebar"],
        roles=FIRM,
        scopes=["profile:read"],
        response="SidebarState",
    )
    api.add(
        "put",
        "/api/v1/me/sidebar",
        operation_id="putSidebarState",
        summary="Save sidebar collapse state",
        description="The saved state follows the user to another computer.",
        tag="Identity",
        features=["sidebar"],
        roles=FIRM,
        scopes=["profile:write"],
        body="SidebarState",
        response="SidebarState",
    )
    api.add(
        "get",
        "/api/v1/sessions",
        operation_id="listSessions",
        summary="List sessions",
        description="Sessions for the current user. An admin may pass user_id.",
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["sessions:read"],
        response_schema=_page("Session"),
        paginate=False,
        query=["user_id"],
        extra_access=SESSION_OWNERSHIP,
    )
    api.add(
        "delete",
        "/api/v1/sessions/{session_id}",
        operation_id="deleteSession",
        summary="End a session",
        description="Revokes one session.",
        tag="Identity",
        features=["auth"],
        roles=ANY,
        scopes=["sessions:write"],
        success="204",
        response_content={},
        extra_access=SESSION_OWNERSHIP,
    )
    api.resource(
        collection="/api/v1/users",
        schema="User",
        write="UserCreate",
        patch_schema="UserWritePatch",
        id_param="user_id",
        tag="Identity",
        feature="users",
        singular="user",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="users:read",
        write_scope="users:write",
        events={"created": "user.created", "updated": "user.updated"},
        create=True,
        update=True,
        include=True,
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/users/{user_id}/deactivate",
        operation_id="deactivateUser",
        summary="Deactivate a user",
        description="The user can no longer sign in. Rows they created stay attributed to them.",
        tag="Identity",
        features=["users"],
        roles=ADMIN,
        scopes=["users:write"],
        response="User",
        events=["user.updated"],
    )
    api.add(
        "post",
        "/api/v1/users/{user_id}/reactivate",
        operation_id="reactivateUser",
        summary="Reactivate a user",
        description="Turns a deactivated user back on with the password and two-step sign-in they had. Every session, API token, and connected module device from before stays off. A user who is already active is returned unchanged.",
        tag="Identity",
        features=["users"],
        roles=ADMIN,
        scopes=["users:write"],
        response="User",
        events=["user.updated"],
    )
    api.add(
        "get",
        "/api/v1/firm-profile",
        operation_id="getFirmProfile",
        summary="Get the firm profile",
        description=(
            "Returns name, short_name, address, phone, email, website, logo_file_id, and time_zone from the "
            "firm.* settings, plus client_portal, the client portal colors and label from Appearance. Every role "
            "may read it, clients included. A client, and the client portal and intake modules, get firm.client_email "
            "as email when it is set. Change these values through the admin settings."
        ),
        tag="Settings",
        features=["firm-profile"],
        roles=ANY,
        scopes=["firm:read"],
        response="FirmProfile",
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "get",
        "/api/v1/books/profile",
        operation_id="getBooksProfile",
        summary="Get the books profile",
        description=(
            "Firm name, time zone, and currency for a module that syncs the books. Currency is always USD. Module "
            "token with books:read, called with no viewer."
        ),
        tag="Billing",
        features=["books"],
        roles=BILLING,
        scopes=["books:read"],
        response="BooksProfile",
        extra_access=BOOKS_SERVICE,
    )
    api.add(
        "get",
        "/api/v1/books/matters/{matter_id}",
        operation_id="getBooksMatter",
        summary="Get a matter for books sync",
        description=(
            "Matter id, number, name, status, primary client_contact_id, and responsible_attorney_user_id for "
            "books sync. A missing matter is not_found. Module token with books:read, called with no viewer."
        ),
        tag="Billing",
        features=["books"],
        roles=BILLING,
        scopes=["books:read"],
        response="BooksMatter",
        extra_access={**BOOKS_SERVICE, **MATTER},
    )
    api.add(
        "get",
        "/api/v1/books/contacts/{contact_id}",
        operation_id="getBooksContact",
        summary="Get a billed contact for books sync",
        description=(
            "Billing details for books sync: kind, display name, given and family name, organization name, "
            "primary email, phone, billing address, and archived. No date of birth, identifier, tags, or custom "
            "fields. Only a client on a matter, or the contact on a payment or trust entry the module "
            "can read, comes back; any other contact is not_found. Module token with books:read, called with no "
            "viewer."
        ),
        tag="Billing",
        features=["books"],
        roles=BILLING,
        scopes=["books:read"],
        response="BooksContact",
        extra_access=BOOKS_SERVICE,
    )
    api.add("get", "/api/v1/modules/contact-phone-items", operation_id="listContactPhoneItems",
        summary="List module actions for a contact phone", description="Click-to-call items from enabled modules with approved contacts:read, for a signed-in viewer only. The core checks the phone and the contact before it returns any item.",
        tag="Modules", features=["modules"], roles=STAFF, scopes=["contacts:read"], query=["phone_id"], paginate=True,
        response_schema={"type":"object","properties":{"data":{"type":"array","items":{"type":"object"}},"page":{"$ref":"#/components/schemas/Page"}},"required":["data","page"]}, extra_access=VIEWER)
    api.add(
        "get",
        "/api/v1/user-directory",
        operation_id="listUserDirectory",
        summary="List the user directory",
        description=(
            "Directory rows with id, name, roles, and active, a page at a time. Staff and modules also get the "
            "work email; no auth or rate fields come back. Filters: ids (up to 100), role, active, and matter_id "
            "(users who can reach the matter). A client gets only id and name, and only for active users "
            "with the staff, attorney, or admin role."
        ),
        tag="Identity",
        features=["user-directory"],
        roles=DIRECTORY,
        scopes=["users:directory"],
        response_schema=_page("UserDirectoryEntry"),
        paginate=True,
        query=["ids", "role", "active", "matter_id"],
        extra_access={**VIEWER, "client": "own", "client_schema": "UserDirectoryClient"},
    )
    api.add(
        "get",
        "/api/v1/client-access",
        operation_id="getClientAccess",
        summary="Get client portal access for a contact",
        description=(
            "Returns portal access for the client user linked to contact_id: user_id, email, active, "
            "must_change_password, last_sign_in_at, and granted_at. Returns 404 when no client user exists or the "
            "contact isn't a client party on a matter the caller can read, and 409 when the linked user holds any "
            "role besides client."
        ),
        tag="Identity",
        features=["client-access"],
        roles=STAFF,
        scopes=["client_access:read"],
        response="ClientAccess",
        query=["contact_id"],
        error_codes=["not_found", "conflict", "forbidden", "scope_denied", "validation_failed"],
        extra_access=VIEWER,
    )
    api.add(
        "post",
        "/api/v1/client-access",
        operation_id="grantClientAccess",
        summary="Grant or refresh client portal access",
        description=(
            "Creates or finds the client user linked to contact_id and gives it a temporary password with "
            "must_change_password. System mail sends the client the sign-in email, that temporary password, and "
            "the portal sign-in link when the firm domain is set. The response is {user_id, created, email, "
            "mail_status} and never includes the password. The email defaults to the contact's primary email; "
            "with none, the call returns 400. A module without a viewer may only create access for a contact "
            "created by its own core-verified public workflow. A public step must match that workflow and list "
            "grantClientAccess in public_operations. Approved client_access:write is required. Module calls "
            "ignore the email override and refuse every existing account, including inactive accounts, without "
            "changing credentials or sending mail. Wrong creation provenance or a hidden contact returns not_found. "
            "A public step that created the access also gets choose_password_path once, for its visitor's browser only."
        ),
        tag="Identity",
        features=["client-access"],
        roles=STAFF,
        scopes=["client_access:write"],
        body="ClientAccessGrant",
        response="ClientAccessGrantResult",
        error_codes=["not_found", "conflict", "forbidden", "scope_denied", "validation"],
        events=["client_access.granted"],
        extra_access={"module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "post",
        "/api/v1/client-access/{user_id}/temporary-password",
        operation_id="resetClientAccessPassword",
        summary="Set a temporary client portal password",
        description=(
            "Sets a new temporary password with must_change_password, signs the user out everywhere, and returns "
            "{temporary_password} once. Temporary passwords never reach logs, the audit log, or events."
        ),
        tag="Identity",
        features=["client-access"],
        roles=STAFF,
        scopes=["client_access:write"],
        response="ClientAccessTemporaryPassword",
        error_codes=["not_found", "conflict", "forbidden", "scope_denied"],
        events=["client_access.password_reset"],
        extra_access=VIEWER,
    )
    api.add(
        "post",
        "/api/v1/client-access/{user_id}/deactivate",
        operation_id="deactivateClientAccess",
        summary="Deactivate client portal access",
        description="Deactivates a client-only portal user. They can't sign in until reactivated.",
        tag="Identity",
        features=["client-access"],
        roles=STAFF,
        scopes=["client_access:write"],
        response="ClientAccessStatus",
        error_codes=["not_found", "conflict", "forbidden", "scope_denied"],
        events=["client_access.deactivated"],
        extra_access=VIEWER,
    )
    api.add(
        "post",
        "/api/v1/client-access/{user_id}/reactivate",
        operation_id="reactivateClientAccess",
        summary="Reactivate client portal access",
        description="Reactivates a deactivated client-only portal user.",
        tag="Identity",
        features=["client-access"],
        roles=STAFF,
        scopes=["client_access:write"],
        response="ClientAccessStatus",
        error_codes=["not_found", "conflict", "forbidden", "scope_denied"],
        events=["client_access.reactivated"],
        extra_access=VIEWER,
    )
    api.resource(
        collection="/api/v1/api-tokens",
        schema="ApiToken",
        id_param="token_id",
        tag="Identity",
        feature="api-tokens",
        singular="API token",
        plural="API tokens",
        read_roles=ANY,
        write_roles=ANY,
        read_scope="tokens:read",
        write_scope="tokens:write",
        create=False,
        update=False,
        extra_features=["profile"],
        extra_access=TOKEN_OWNERSHIP,
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/api-tokens",
        operation_id="createApiToken",
        summary="Issue an API token",
        description=(
            "An admin issues a token and sees its secret once. The token belongs to one user or one module. Each "
            "requested scope must be held by the issuing credential and allowed by the owner's role or the "
            "module's approved permissions, so a bearer can't mint a scope it lacks. Staff, accountants, and "
            "clients can't issue tokens."
        ),
        tag="Identity",
        features=["api-tokens"],
        roles=ADMIN,
        scopes=["tokens:write"],
        body="ApiTokenWrite",
        response="ApiTokenCreated",
        success="201",
        extra_access={**TOKEN_OWNERSHIP, **TOKEN_ISSUANCE},
    )
    api.add(
        "delete",
        "/api/v1/api-tokens/{token_id}",
        operation_id="revokeApiToken",
        summary="Revoke an API token",
        description="The owner or an admin revokes a token. Another user's token is not_found. The revoked token stops working on its next call.",
        tag="Identity",
        features=["api-tokens"],
        roles=ANY,
        scopes=["tokens:write"],
        success="204",
        response_content={},
        extra_access=TOKEN_OWNERSHIP,
    )


def _practice(api: Contract) -> None:
    api.resource(
        collection="/api/v1/contacts",
        schema="Contact",
        id_param="contact_id",
        tag="Contacts",
        feature="contacts",
        singular="contact",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="contacts:read",
        write_scope="contacts:write",
        bulk=True,
        history=True,
        paginate_history=False,
        archive=True,
        include=True,
        csv=True,
        paginate=False,
        filters=["q", "archived", "tag", "kind", "custom", "email", "phone"],
        events={"created": "contact.created", "updated": "contact.updated", "archived": "contact.archived"},
        extra_access={"attorney_only": ["identifier"]},
    )
    for schema, singular, feature in (
        ("ContactAddress", "address", "contact-channels"),
        ("ContactEmail", "email", "contact-channels"),
        ("ContactPhone", "phone", "contact-channels"),
        ("ContactTag", "tag", "contact-channels"),
    ):
        api.resource(
            collection=f"/api/v1/contact-{_slug(schema)}",
            schema=schema,
            id_param=f"{_slug(schema)[:-1]}_id" if schema != "ContactAddress" else "address_id",
            tag="Contacts",
            feature=feature,
            singular=singular,
            read_roles=STAFF,
            write_roles=STAFF,
            read_scope="contacts:read",
            write_scope="contacts:write",
            bulk=True,
            include=True,
            paginate=False,
            filters=["contact_id"],
            events={"created": "contact.updated", "updated": "contact.updated"},
        )
    api.add(
        "post",
        "/api/v1/contacts/capture",
        operation_id="captureContact",
        summary="Read a contact from pasted text or a filed document",
        description=(
            "Reads a signature, vCard, email, uploaded file, or a document this person can already read, and returns "
            "contact candidates and possible duplicates. It does not create or change a contact. "
            "The caller needs contacts:read and contacts:write. A file_id also needs files:read. "
            "A missing or uncertain field stays blank. Text that tries to instruct a program is not followed. "
            "A filed document is read from its Markdown copy, and a quarantined version is not returned."
        ),
        tag="Contacts",
        features=["contacts"],
        roles=STAFF,
        scopes=["contacts:read", "contacts:write"],
        writes=False,
        request_content={
            "application/json": {
                "schema": {
                    "type": "object",
                    "additionalProperties": False,
                    "properties": {
                        "text": {"type": "string", "description": "Pasted signature, vCard, or email."},
                        "file_id": {"type": "string", "description": "A document already on file. Requires files:read."},
                    },
                }
            },
            "multipart/form-data": {
                "schema": {
                    "type": "object",
                    "additionalProperties": False,
                    "properties": {
                        "text": {"type": "string", "description": "Pasted signature, vCard, or email."},
                        "file_id": {"type": "string", "description": "A document already on file. Requires files:read."},
                        "file": {
                            "type": "string",
                            "contentMediaType": "application/octet-stream",
                            "description": "A card, scan, email, vCard, PDF, or other supported file.",
                        },
                    },
                }
            },
        },
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "notice": {"type": "string"},
                "error": {"type": "string"},
                "ai_note": {"type": "string"},
                "candidates": {"type": "array", "items": {"type": "object"}},
                "duplicates": {"type": "array", "items": {"type": "object"}},
            },
        },
        error_codes=["forbidden", "scope_denied", "validation", "not_found"],
        extra_access={"module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "get",
        "/api/v1/contacts/lookup-phone",
        operation_id="lookupContactPhone",
        summary="Find contacts by phone number",
        description=(
            "CORE-43. Returns every contact whose current phone number, read as E.164, is e164, with each "
            "contact's open and on-hold matters. Stored numbers typed with spaces, dashes or brackets match too. "
            "A contact with no open or on-hold matter comes back with its name and no matter. A module may call "
            "it with a viewer or with its own token. A number that isn't E.164 returns a validation error on e164; "
            "the running core sends the code validation."
        ),
        tag="Contacts",
        features=["contacts", "contact-channels"],
        roles=STAFF,
        scopes=["contacts:read"],
        query=["e164"],
        required_query=["e164"],
        response="PhoneLookupResult",
        error_codes=["forbidden", "scope_denied", "validation"],
        extra_access={**MATTER, "module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "post",
        "/api/v1/contacts/{contact_id}/merge",
        operation_id="mergeContact",
        summary="Merge a contact",
        description="Relinks module rows to the survivor in the same transaction and archives this contact. Attorneys, staff and admins can merge.",
        tag="Contacts",
        features=["contacts", "merge"],
        roles=STAFF,
        scopes=["contacts:write"],
        body="MergeRequest",
        response="MergeResult",
        error_codes=["merge_in_progress"],
        extra_responses={"503": {"$ref": "#/components/responses/Problem"}},
        events=["contact.merged"],
    )
    api.resource(
        collection="/api/v1/matters",
        schema="Matter",
        id_param="matter_id",
        tag="Matters",
        feature="matters",
        singular="matter",
        read_roles=STAFF + ["client"],
        write_roles=STAFF,
        read_scope="matters:read",
        write_scope="matters:write",
        bulk=True,
        history=True,
        paginate_history=False,
        include=True,
        csv=True,
        filters=["q", "status", "practice_area_id", "responsible_user_id", "billing_type", "archived", "custom"],
        archive=True,
        events={"created": "matter.created", "updated": "matter.updated", "archived": "matter.archived"},
        extra_access={**MATTER, "client": "own", "client_schema": "MatterClient"},
        extra_features=["matter-glance", "include-extensions"],
    )
    _project_client_matters(api)
    api.spec["paths"]["/api/v1/matters"]["get"]["description"] = (
        "Matters the caller can see. A client gets only matters where their linked contact is a client party, "
        "newest opened_on first, as MatterClient. A closed matter stays readable to the client for "
        "client_access.days_after_close days after closed_on, then drops out. Every staff member, attorney "
        "and admin sees every matter."
    )
    api.spec["paths"]["/api/v1/matters/{matter_id}"]["get"]["description"] = (
        "One matter. A client gets MatterClient fields, and only while their linked contact is a client party "
        "and the access window is open; otherwise not_found."
    )
    api.spec["paths"]["/api/v1/matters/{matter_id}"]["patch"]["description"] = (
        "Patches ordinary fields. status can move among prospect, open, and on_hold. It can't set closed or "
        "change a closed matter; use closeMatter. reopenMatter, for an attorney, staff member, or admin with a reason, "
        "restores the status from before the close and emits matter.reopened."
    )
    api.add(
        "get",
        "/api/v1/matters/lookup",
        operation_id="lookupMatters",
        summary="Find matters to pick",
        description=(
            "The matters the caller can read whose number, name or client's name holds q, or whose number or "
            "matter_id is q, case aside: what the matter pickers search as you type. Roles apply as for "
            "listMatter. With pickable=true, closed, archived and conflict no-go matters are left out, as forms "
            "that create or assign leave them out. A matter whose number or matter_id is the whole of q comes "
            "first. The other hits come in the matter pickers' list order: every status but closed first, with "
            "prospect, open and on_hold ranked together, then closed; within each group, newest opened_on first. "
            "So a newer prospect or on_hold matter comes ahead of an older open one. Hits stop at "
            "api.max_page_size; more is true when matches were left out. An empty q returns the first matters "
            "in that order. A client gets no lookup."
        ),
        tag="Matters",
        features=["matters"],
        roles=STAFF,
        scopes=["matters:read"],
        query=["q", "pickable"],
        response="MatterLookupResult",
        error_codes=["forbidden", "scope_denied", "validation"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/matters/{matter_id}/close-preview",
        operation_id="previewMatterClose",
        summary="Preview matter close warnings",
        description="Returns warnings for unpaid invoices and nonzero trust. Writes nothing.",
        tag="Matters",
        features=["matter-close"],
        roles=STAFF,
        scopes=["matters:read"],
        response="CloseResult",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/matters/{matter_id}/close",
        operation_id="closeMatter",
        summary="Close a matter",
        description="Closes the matter. An unpaid invoice or a leftover trust balance is a warning on the result and does not stop the close.",
        tag="Matters",
        features=["matter-close"],
        roles=STAFF,
        scopes=["matters:write"],
        body="CloseMatter",
        response="CloseResult",
        events=["matter.closed"],
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/matters/{matter_id}/reopen",
        operation_id="reopenMatter",
        summary="Reopen a matter",
        description="Needs a reason. Restores the status from before the close. The close date and close reason stay on the record and on the timeline.",
        tag="Matters",
        features=["matter-reopen"],
        roles=STAFF,
        scopes=["matters:write"],
        body="ReopenMatter",
        response="Matter",
        events=["matter.reopened"],
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/matters/{matter_id}/merge",
        operation_id="mergeMatter",
        summary="Merge a matter",
        description=(
            "Relinks module rows to the survivor in the same transaction and archives this matter. The caller "
            "must be able to see both matters. A missing survivor, or a matter the caller's role doesn't reach, "
            "returns not_found, and nothing is relinked, archived, or emitted. Neither matter is hard-deleted."
        ),
        tag="Matters",
        features=["matters", "merge"],
        roles=STAFF,
        scopes=["matters:write"],
        body="MergeRequest",
        response="MergeResult",
        error_codes=["merge_in_progress"],
        extra_responses={"503": {"$ref": "#/components/responses/Problem"}},
        events=["matter.merged"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/worklists/matters-missing-case-number",
        operation_id="listMattersMissingCaseNumber",
        summary="Matters missing a case number",
        description="Open matters with no case number that have a court, or a name matching a configured docket pattern. Read only.",
        tag="Matters",
        features=["missing-case-number"],
        roles=STAFF,
        scopes=["matters:read"],
        response_schema=_page("Matter"),
        paginate=True,
        include=True,
        extra_access={**MATTER, "include_scope_pattern": "views:{module_id}.{view}:read"},
    )
    api.add(
        "get",
        "/api/v1/matters/{matter_id}/timeline",
        operation_id="listMatterTimeline",
        summary="Case timeline",
        description="Events for one matter, newest first. Client actions are marked client_visible. Private Pasu handoff events are visible to their recipients and firm administrators; a personal API token also needs pasu_inbox:read. A missing matter is not_found.",
        tag="Matters",
        features=["activity"],
        roles=STAFF,
        scopes=["events:read"],
        response_schema=_page("Event"),
        paginate=True,
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/matter-parties",
        schema="MatterParty",
        id_param="party_id",
        tag="Matters",
        feature="matter-parties",
        singular="matter party",
        plural="matter parties",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="matters:read",
        write_scope="matters:write",
        bulk=True,
        filters=["matter_id", "contact_id"],
        events={"created": "matter.updated", "updated": "matter.updated"},
        include=True,
        extra_access=MATTER,
        paginate=False,
    )
    api.add(
        "delete",
        "/api/v1/matter-parties/{party_id}",
        operation_id="deleteMatterParty",
        summary="Remove a matter party",
        description="Takes the person off the matter. The contact and past conflict checks stay, and a client loses portal access to the matter. A conflict problem names each reason when it is the person's last link on the matter, or a client's last client link, and they have a trust balance, a pending payment, or an active or past due payment plan there; or when they are the only client and the matter has an unpaid invoice.",
        tag="Matters",
        features=["matter-parties"],
        roles=STAFF,
        scopes=["matters:write"],
        success="204",
        response_content={},
        events=["matter.party_removed"],
        extra_parameters=[{"name": "reason", "in": "query", "required": False, "schema": {"type": "string"},
                           "description": "Why the person was removed. It goes in the matter's edit history."}],
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/matter-markers",
        schema="MatterMarker",
        id_param="matter_marker_id",
        tag="Matters",
        feature="matter-markers",
        singular="matter marker",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="matters:read",
        write_scope="matters:write",
        filters=["matter_id"],
        events={"created": "matter.updated", "updated": "matter.updated", "deleted": "matter.updated"},
        delete=True,
        delete_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["removed"],
            "properties": {"removed": {"type": "boolean", "const": True}},
        },
        bulk=True,
        include=True,
        extra_access=MATTER,
        paginate=False,
    )
    api.resource(
        collection="/api/v1/marker-definitions",
        schema="MarkerDefinition",
        id_param="marker_id",
        tag="Matters",
        feature="matter-markers",
        singular="marker definition",
        read_roles=STAFF,
        write_roles=ADMIN,
        read_scope="settings:read",
        write_scope="settings:write",
        filters=["active"],
    )
    api.spec["paths"]["/api/v1/marker-definitions"]["post"]["description"] += (
        " Admin only, with settings:write. Modules can't call it: a module registers markers in its own "
        "namespace with createModuleMarker and markers:write, and that scope doesn't make it an admin."
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/markers",
        operation_id="createModuleMarker",
        summary="Register a module marker",
        description=(
            "An approved module token with markers:write registers one marker in its own namespace. The owner is "
            "the signed module id on the token, and the path module_id must match it; an owner in the body is "
            "ignored. A human session is forbidden, and so is a firm marker or another module's marker. "
            "settings:write and an admin role don't stand in for markers:write. The label is plain text and the "
            "color a six-digit hex value. An optional display target must be a page inside the module; a URL or "
            "any other scheme is rejected. A second active marker with the same label in this namespace is a "
            "conflict. Revoking hides the definition and leaves existing matter pins in place."
        ),
        tag="Matters",
        features=["matter-markers"],
        roles=[],
        scopes=["markers:write"],
        body="ModuleMarkerWrite",
        response="ModuleMarker",
        success="201",
        events=["marker.created"],
        error_codes=["forbidden", "scope_denied", "conflict"],
        extra_access=MODULE_MARKER,
    )
    api.add(
        "patch",
        "/api/v1/modules/{module_id}/markers/{marker_id}",
        operation_id="updateModuleMarker",
        summary="Update a module marker",
        description=(
            "Updates the calling module's own marker. A firm marker or another module's marker is forbidden. A "
            "duplicate active label in this namespace is a conflict. A revoked marker stays revoked; register a "
            "new one. Label, color, and display target get the same checks as createModuleMarker."
        ),
        tag="Matters",
        features=["matter-markers"],
        roles=[],
        scopes=["markers:write"],
        body="ModuleMarkerWritePatch",
        response="ModuleMarker",
        events=["marker.updated"],
        error_codes=["forbidden", "scope_denied", "conflict", "not_found"],
        extra_access=MODULE_MARKER,
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/markers/{marker_id}/revoke",
        operation_id="revokeModuleMarker",
        summary="Revoke a module marker",
        description=(
            "Sets the calling module's marker inactive. The row stays, and so do matter pins that use it. A firm "
            "marker or another module's marker is forbidden. Revoking an inactive marker returns the first result "
            "and emits nothing."
        ),
        tag="Matters",
        features=["matter-markers"],
        roles=[],
        scopes=["markers:write"],
        response="ModuleMarker",
        events=["marker.revoked"],
        error_codes=["forbidden", "scope_denied", "not_found"],
        extra_access=MODULE_MARKER,
    )
    api.resource(
        collection="/api/v1/fee-agreements",
        schema="FeeAgreement",
        id_param="fee_agreement_id",
        tag="Matters",
        feature="fee-agreements",
        singular="fee agreement",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="matters:read",
        write_scope="matters:write",
        history=True,
        bulk=True,
        filters=["matter_id", "status"],
        events={"created": "fee_agreement.created", "updated": "fee_agreement.updated"},
        include=True,
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/notes",
        schema="Note",
        id_param="note_id",
        tag="Notes",
        feature="notes",
        singular="note",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="notes:read",
        write_scope="notes:write",
        bulk=True,
        archive=True,
        filters=["q", "matter_id", "contact_id", "author_id", "tag", "from_date", "to_date", "pinned", "status"],
        events={"created": "note.created", "updated": "note.updated", "archived": "note.archived"},
        include=True,
        extra_access=MATTER,
    )
    api.spec["paths"]["/api/v1/notes"]["get"]["description"] = (
        api.spec["paths"]["/api/v1/notes"]["get"]["description"].rstrip()
        + " The default page size is notes.page_size."
    )
    api.resource(
        collection="/api/v1/conflict-records",
        schema="ConflictRecord",
        id_param="conflict_record_id",
        tag="Conflicts",
        feature="conflicts",
        singular="conflict record",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="conflicts:read",
        write_scope="conflicts:write",
        bulk=True,
        filters=["q"],
        events={"created": "conflict_record.created", "updated": "conflict_record.updated"},
        include=True,
        extra_access={"attorney_only": ["reason"], "access_inherits": "matter"},
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/matters/{matter_id}/conflict-checks",
        operation_id="runConflictCheck",
        summary="Run a conflict check",
        description="Searches contacts, matter parties, and conflict records by name, alias, and date of birth, and drops hits below the score floor. Extra names are capped by practice.conflict_additional_names_max (20 by default) and practice.conflict_name_max_chars (200 characters per name by default). Going over either cap returns validation on names, and no check is stored.",
        tag="Conflicts",
        features=["conflicts"],
        roles=STAFF,
        scopes=["conflicts:read"],
        body_schema={"type": "object", "additionalProperties": False, "properties": {"names": {"type": "array", "items": {"type": "string", "minLength": 1}}}},
        response="ConflictCheck",
        success="201",
        events=["conflict_check.created"],
        extra_access=MATTER,
    )
    api.spec["paths"]["/api/v1/matters/{matter_id}/conflict-checks"]["post"]["requestBody"]["required"] = False
    api.add(
        "get",
        "/api/v1/conflict-checks",
        operation_id="listConflictChecks",
        summary="List conflict checks",
        description="Conflict checks the caller can see.",
        tag="Conflicts",
        features=["conflicts"],
        roles=STAFF,
        scopes=["conflicts:read"],
        response_schema=_page("ConflictCheck"),
        paginate=False,
        include=True,
        query=["matter_id"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/conflict-checks/{conflict_check_id}",
        operation_id="getConflictCheck",
        summary="Get a conflict check",
        description="One check and its hits. Attorneys, staff and admins see the reasons; any other caller gets them redacted.",
        tag="Conflicts",
        features=["conflicts"],
        roles=STAFF,
        scopes=["conflicts:read"],
        response="ConflictCheck",
        include=True,
        extra_access={**MATTER, "attorney_only": ["reason"]},
    )
    api.add(
        "post",
        "/api/v1/conflict-checks/{conflict_check_id}/decisions",
        operation_id="decideConflictHit",
        summary="Record a conflict decision",
        description="An attorney, staff member, or admin records clear, escalate, or no go for one hit.",
        tag="Conflicts",
        features=["conflicts"],
        roles=STAFF,
        scopes=["conflicts:decide"],
        body="ConflictDecision",
        response="ConflictCheck",
        events=["conflict_check.decided"],
        extra_access=MATTER,
    )
    _admin_lists(api)
    api.add(
        "put",
        "/api/v1/matters/{matter_id}/custom-fields",
        operation_id="putMatterCustomFields",
        summary="Set matter custom fields",
        description="Writes values for definitions that apply to the matter's practice area. A field limited to another practice area returns validation.",
        tag="Custom fields",
        features=["custom-fields"],
        roles=STAFF,
        scopes=["matters:write"],
        body="CustomFieldValuesWrite",
        response="Matter",
        events=["matter.updated"],
        extra_access=MATTER,
    )
    api.add(
        "put",
        "/api/v1/time-entries/{time_entry_id}/custom-fields",
        operation_id="putTimeEntryCustomFields",
        summary="Set time entry custom fields",
        description="Writes values for definitions of record type time_entry.",
        tag="Custom fields",
        features=["custom-fields"],
        roles=STAFF,
        scopes=["time:write"],
        body="CustomFieldValuesWrite",
        response="TimeEntry",
        events=["time_entry.updated"],
        extra_access=MATTER,
        replaceable="time",
    )
    api.add(
        "put",
        "/api/v1/expenses/{expense_id}/custom-fields",
        operation_id="putExpenseCustomFields",
        summary="Set expense custom fields",
        description="Writes values for definitions of record type expense.",
        tag="Custom fields",
        features=["custom-fields"],
        roles=STAFF,
        scopes=["expenses:write"],
        body="CustomFieldValuesWrite",
        response="Expense",
        events=["expense.updated"],
        extra_access=MATTER,
        replaceable="time",
    )
    api.add(
        "post",
        "/api/v1/custom-field-values:bulk",
        operation_id="bulkCustomFieldValue",
        summary="Write custom field values in one batch",
        description=(
            "Each item names a record. A bearer token needs the write scope for each item's record type, not all "
            "four. time_entry and expense items follow putTimeEntryCustomFields and putExpenseCustomFields, "
            "including the time replacement domain; matter and contact items stay on the core. Every item is "
            "authorized and routed before any write. When a module holds the time domain, the core writes no "
            "time_entry or expense values, and if that module is unavailable the whole batch is rejected, core "
            "items included. One inaccessible matter rejects the batch with not_found and writes nothing."
        ),
        tag="Custom fields",
        features=["custom-fields", "bulk"],
        roles=STAFF,
        scopes=["contacts:write", "matters:write", "time:write", "expenses:write"],
        extra_access={
            **BATCH_MATTER,
            "scope_combination": "per_item",
            "record_type_scopes": {
                "matter": ["matters:write"],
                "contact": ["contacts:write"],
                "time_entry": ["time:write"],
                "expense": ["expenses:write"],
            },
            "record_type_domain": {"matter": None, "contact": None, "time_entry": "time", "expense": "time"},
            "domain_routing": "per_item",
            "resolve_before_write": True,
            "replaced_core": "read_only",
            "unavailable_replacement": "batch_rejected",
            "partial_core_write": False,
        },
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["items"],
            "properties": {
                "items": {
                    "type": "array",
                    "minItems": 1,
                    "items": {
                        "type": "object",
                        "additionalProperties": False,
                        "required": ["record_type", "record_id", "values"],
                        "properties": {
                            "record_type": {"type": "string", "enum": ["matter", "contact", "time_entry", "expense"]},
                            "record_id": {"$ref": "#/components/schemas/Uuid"},
                            "values": {"type": "array", "items": {"$ref": "#/components/schemas/CustomFieldValue"}},
                        },
                    },
                }
            },
        },
        success="201",
        response_schema={"type": "object", "additionalProperties": False, "required": ["updated"], "properties": {"updated": {"type": "integer", "minimum": 0}}},
        events=["custom_field.updated"],
        error_codes=["batch_rejected", "not_found"],
    )
    api.add(
        "put",
        "/api/v1/contacts/{contact_id}/custom-fields",
        operation_id="putContactCustomFields",
        summary="Set contact custom fields",
        description="Writes contact custom-field values.",
        tag="Custom fields",
        features=["custom-fields"],
        roles=STAFF,
        scopes=["contacts:write"],
        body="CustomFieldValuesWrite",
        response="Contact",
        events=["contact.updated"],
    )


def _admin_lists(api: Contract) -> None:
    specs = [
        ("PracticeArea", "practice area", "practice areas", "practice-areas", "practice_area_id"),
        ("County", "county", "counties", "counties", "county_id"),
        ("ReferralSource", "referral source", "referral sources", "referral-sources", "referral_source_id"),
        ("PartyRole", "party role", "party roles", "party-roles", "party_role_id"),
        ("FeeItem", "fee item", "fee items", "fee-items", "fee_item_id"),
        ("ActivityType", "activity type", "activity types", "activity-types", "activity_type_id"),
        ("ExpenseType", "expense type", "expense types", "expense-types", "expense_type_id"),
        ("CustomFieldDefinition", "custom field definition", "custom field definitions", "custom-fields", "definition_id"),
    ]
    # practice_areas, counties, and referral_sources are section 5 records, so their reads take include=.
    # The other lists are settings-table catalogs (section 5 Firm settings) and are not extension targets.
    section5 = {"PracticeArea", "County", "ReferralSource"}
    for schema, singular, plural, feature, id_param in specs:
        api.resource(
            collection=f"/api/v1/{feature}" if feature != "custom-fields" else "/api/v1/custom-field-definitions",
            schema=schema,
            id_param=id_param,
            tag="Admin lists",
            feature=feature,
            singular=singular,
            plural=plural,
            read_roles=STAFF,
            write_roles=ADMIN,
            read_scope="settings:read",
            write_scope="settings:write",
            include=schema in section5,
            filters=["active"] if schema != "CustomFieldDefinition" else ["record_type", "practice_area_id"],
            events={"created": "setting.updated", "updated": "setting.updated", "deleted": "setting.updated"},
            delete=schema in ("ActivityType", "ExpenseType"),
            paginate=schema in ("PartyRole", "FeeItem", "ActivityType", "ExpenseType"),
        )
    for feature, id_param, uses in (
        ("activity-types", "activity_type_id", "a time entry or an open timer"),
        ("expense-types", "expense_type_id", "an expense"),
    ):
        api.spec["paths"][f"/api/v1/{feature}/{{{id_param}}}"]["delete"]["description"] = (
            f"Deletes a type that no record uses. A type on {uses} returns conflict; "
            "set active to false to take it off the forms instead. The deletion is audited."
        )
    # CORE-20: settings catalog reads are viewer-delegable; writes stay undelegated.
    for operation_id in (
        "listCounty",
        "getCounty",
        "listPracticeArea",
        "getPracticeArea",
        "listPartyRole",
        "getPartyRole",
        "listCustomFieldDefinition",
        "getCustomFieldDefinition",
    ):
        method, path = api.operation_ids[operation_id].split(" ", 1)
        api.spec["paths"][path][method]["x-togavsu-access"]["module_delegation"] = ("delegated_viewer_or_service_principal" if operation_id in ("listPracticeArea", "getPracticeArea", "getCounty", "listPartyRole", "getPartyRole", "listCustomFieldDefinition", "getCustomFieldDefinition") else "delegated_viewer")
    for operation_id in ("listPracticeArea", "getPracticeArea"):
        method, path = api.operation_ids[operation_id].split(" ", 1)
        operation = api.spec["paths"][path][method]
        _attach_mcp_transfer(operation)
        operation["description"] += (
            " Modules need approved settings:read and may use a delegated viewer or their own service token."
            " A core-signed public step must also list this operation in public_operations; listing one read does not grant the other."
            " Service and public-step reads return only id, name and active per area, without audit metadata, creator identities,"
            " matter types, stages, default folders or included extension data, even when include is requested."
            " Viewer responses keep their existing fields and include behavior. Use active=true for the public picker"
            " and pass the selected core id as practice_area_id to createMatter."
            " Practice-area writes and other settings reads keep their existing access rules."
        )
        response = operation["responses"]["200"]["content"]["application/json"]["schema"]
        row = response["properties"]["data"]["items"] if operation_id == "listPracticeArea" else response
        viewer = dict(row)
        row.clear()
        row["oneOf"] = [viewer, {"$ref": "#/components/schemas/PracticeAreaDirectoryEntry"}]
    api.add(
        "post",
        "/api/v1/custom-field-definitions/{definition_id}/retire",
        operation_id="retireCustomFieldDefinition",
        summary="Retire a custom field",
        description="Hides the field and keeps its values. The database schema doesn't change.",
        tag="Admin lists",
        features=["custom-fields"],
        roles=ADMIN,
        scopes=["settings:write"],
        response="CustomFieldDefinition",
        events=["setting.updated"],
    )


def _billing(api: Contract) -> None:
    api.resource(
        collection="/api/v1/time-entries",
        schema="TimeEntry",
        id_param="time_entry_id",
        tag="Billing",
        feature="time-entries",
        singular="time entry",
        plural="time entries",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="time:read",
        write_scope="time:write",
        bulk=True,
        history=True,
        include=True,
        csv=True,
        filters=["matter_id", "user_id", "from_date", "to_date", "billable", "invoice_id", "custom"],
        delete=True,
        events={"created": "time_entry.created", "updated": "time_entry.updated", "deleted": "time_entry.deleted"},
        replaceable="time",
        extra_access=MATTER,
    )
    api.spec["paths"]["/api/v1/time-entries/{time_entry_id}"]["delete"]["description"] += (
        " An entry on an invoice, or one that a module's records are linked to, returns 409 conflict. "
        "The message names the modules."
    )
    api.resource(
        collection="/api/v1/timers",
        schema="Timer",
        id_param="timer_id",
        tag="Billing",
        feature="timers",
        singular="timer",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="time:read",
        write_scope="time:write",
        patch_schema="TimerPatch",
        delete=True,
        include=True,
        events={"created": "timer.started", "updated": "timer.updated", "deleted": "timer.discarded"},
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/timers/{timer_id}/reset",
        operation_id="resetTimer",
        summary="Reset a timer",
        description="Sets the timer's accumulated_seconds back to zero and keeps its matter and description. A running timer keeps running from zero; a paused one stays paused at zero.",
        tag="Billing",
        features=["timers"],
        roles=STAFF,
        scopes=["time:write"],
        response="Timer",
        events=["timer.reset"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/timers/{timer_id}/save",
        operation_id="saveTimer",
        summary="Save a timer as a time entry",
        description="Stops the timer and creates one finished time entry from it, with needs_review false. The body is the review. The matter, description, and activity type are required; a field the body leaves out comes from the timer. Returns 409 when the timer is already stopped.",
        tag="Billing",
        features=["timers"],
        roles=STAFF,
        scopes=["time:write"],
        body="TimerSave",
        response="TimerStopResult",
        events=["time_entry.created"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/timers/{timer_id}/pause",
        operation_id="pauseTimer",
        summary="Pause a timer",
        description="Pauses the caller's timer. A missing timer is not_found.",
        tag="Billing",
        features=["timers"],
        roles=STAFF,
        scopes=["time:write"],
        response="Timer",
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/timers/{timer_id}/stop",
        operation_id="stopTimer",
        summary="Stop a timer",
        description="Stops the timer and creates one draft time entry. The returned timer has status stopped.",
        tag="Billing",
        features=["timers"],
        roles=STAFF,
        scopes=["time:write"],
        response="TimerStopResult",
        events=["time_entry.created"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.spec["paths"]["/api/v1/timers"]["post"]["description"] = (
        "Starts a timer for the caller, on a matter or with no matter yet. stopTimer refuses a timer with no matter; set one with PATCH or pass matter_id to saveTimer. "
        "If that user already has a paused timer on the matter, that timer resumes with its accumulated_seconds, and no second timer is created. "
        "Starting a timer past the firm's billing.timers_active_max setting (default 3) returns 409."
    )
    api.add(
        "post",
        "/api/v1/timers/{timer_id}/resume",
        operation_id="resumeTimer",
        summary="Resume a paused timer",
        description="Sets a paused timer back to running. accumulated_seconds is kept, so elapsed time is not reset.",
        tag="Billing",
        features=["timers"],
        roles=STAFF,
        scopes=["time:write"],
        response="Timer",
        replaceable="time",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/expenses",
        schema="Expense",
        id_param="expense_id",
        tag="Billing",
        feature="expenses",
        singular="expense",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="expenses:read",
        write_scope="expenses:write",
        bulk=True,
        history=True,
        include=True,
        csv=True,
        filters=["matter_id", "from_date", "to_date", "billable", "invoice_id", "custom"],
        events={"created": "expense.created", "updated": "expense.updated"},
        replaceable="time",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/invoices",
        schema="Invoice",
        write="InvoicePatch",
        patch_schema="InvoicePatch",
        id_param="invoice_id",
        tag="Billing",
        feature="invoices",
        singular="invoice",
        read_roles=BILLING + ["client"],
        write_roles=STAFF,
        read_scope="invoices:read",
        write_scope="invoices:write",
        create=False,
        history=True,
        include=True,
        csv=True,
        filters=["matter_id", "status", "from_date", "to_date"],
        events={"updated": "invoice.updated"},
        replaceable="time",
        extra_access={**MATTER, "client": "shared"},
    )
    _project_client_invoices(api)
    api.add(
        "post",
        "/api/v1/invoice-drafts",
        operation_id="createInvoiceDrafts",
        summary="Draft invoices from unbilled time",
        description=(
            "Pulls unbilled time and expenses for one matter, a list of matters, or a date range; a flat-fee "
            "matter bills its fee. Set exactly one selector: matter_id, matter_ids, or from_date with to_date. A "
            "date range does not require matter_id or matter_ids, and from_date must be on or before to_date. A "
            "date range drafts only the matters this caller may bill, one matter at a time. Naming a matter the "
            "caller can't see returns "
            "not_found and drafts nothing. No selector, two selectors, or a reversed range returns validation and "
            "drafts nothing."
        ),
        extra_access={
            **MATTER,
            "draft_selector": {
                "alternatives": ["matter_id", "matter_ids", "date_range"],
                "mutual_exclusion": True,
                "date_order": "from_on_or_before_to",
                "date_range_matters": "authorized_only",
                "named_matter_hidden": "not_found",
                "empty_selector": "validation_failed",
                "matters_required": False,
            },
        },
        tag="Billing",
        features=["invoices", "billing-worklist"],
        roles=STAFF,
        scopes=["invoices:write"],
        body="InvoiceDraftRequest",
        response_schema=_batch_result("Invoice"),
        success="201",
        events=["invoice.drafted"],
        replaceable="time",
    )
    api.add(
        "post",
        "/api/v1/invoices:bulk",
        operation_id="bulkInvoice",
        summary="Create invoices in one batch",
        description=(
            "The importer's invoice write. Each item needs the role and scope of the operation its status stands "
            "for: a draft follows createInvoiceDrafts (invoices:write), sent and viewed follow sendInvoice, void "
            "follows voidInvoice, a write-off follows writeOffInvoice, and an amount paid follows createPayment. "
            "Paid also needs sendInvoice and its invoices:send scope. One item the caller can't perform "
            "rejects the whole batch before any row is written. The core validates every item, reconciles the "
            "integer cents, and checks each matter; any failure writes nothing. A repeated Idempotency-Key "
            "with the same body returns the original invoices and emits nothing; the same key with a different "
            "body is idempotency_conflict. A committed batch emits invoice.created once per item, over HTTP and "
            "MCP alike. A client sees only InvoiceClient fields, now and on later reads. Opening imports (source "
            "form, csv, or api) also emit invoice.imported, set imported true, and can skip rows whose "
            "external_ref is already present. Preview runs the commit path in a transaction and rolls it back. "
            "Both modes return a result for every row, and one refusal rolls back the batch. A duplicate "
            "external_ref inside one file is an error, even when an earlier run imported that ref."
        ),
        tag="Billing",
        features=["invoices", "bulk"],
        roles=STAFF,
        scopes=["invoices:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["items"],
            "properties": {
                "items": {
                    "type": "array",
                    "minItems": 1,
                    "items": {"$ref": "#/components/schemas/InvoiceWrite"},
                },
                "preview": {
                    "type": "boolean",
                    "description": "When true, run the import as a check only and return a result for each row.",
                },
            },
        },
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["data", "results"],
            "properties": {
                "data": {"type": "array", "items": {"$ref": "#/components/schemas/Invoice"}},
                "results": {"type": "array", "items": {"$ref": "#/components/schemas/BulkInvoiceResult"}},
                "skipped": {
                    "type": "array",
                    "items": {"type": "object"},
                    "description": "Rows skipped because their external_ref was already imported. Response only.",
                },
            },
        },
        success="201",
        events=["invoice.created", "invoice.imported"],
        error_codes=["batch_rejected", "validation_failed", "not_found", "idempotency_conflict", "forbidden", "scope_denied"],
        replaceable="time",
        extra_responses={
            "422": {
                "description": "Batch rejected. The results report every row, and nothing is written.",
                "content": {"application/json": {"schema": {
                    "type": "object", "required": ["code", "message", "results"],
                    "properties": {"code": {"type": "string"}, "message": {"type": "string"},
                        "field": {"type": "string"}, "results": {"type": "array", "items": {"$ref": "#/components/schemas/BulkInvoiceResult"}}},
                }}},
            },
            "200": {
                "description": "Preview only (preview=true): a result for each row, and nothing written.",
                "content": {
                    "application/json": {
                        "schema": {
                            "type": "object",
                            "additionalProperties": False,
                            "required": ["preview", "results"],
                            "properties": {
                                "preview": {"type": "boolean", "const": True},
                                "results": {
                                    "type": "array",
                                    "items": {"$ref": "#/components/schemas/BulkInvoiceResult"},
                                },
                            },
                        }
                    }
                },
            }
        },
        extra_access={
            **MATTER,
            "batch_authorization": "all_or_nothing",
            "reconciliation": "exact_cents",
            "idempotency": "same_body_replays",
            "client": "deny",
            "client_schema": "InvoiceClient",
            "events_on": "commit",
            "replay_events": False,
        },
    )
    api.add(
        "put",
        "/api/v1/invoices/{invoice_id}/draft",
        operation_id="updateInvoiceDraft",
        summary="Edit a draft invoice",
        description=(
            "Replaces lines on a draft, including a catalog fee item whose description and amount stay editable, "
            "and sets adjustment_cents and adjustment_reason. The invoice must have status draft; any other "
            "status returns conflict and writes nothing. Approve with approveInvoice. An accountant can't call "
            "this."
        ),
        tag="Billing",
        features=["invoices"],
        roles=STAFF,
        scopes=["invoices:write"],
        body="InvoiceDraftEdit",
        response="Invoice",
        events=["invoice.updated"],
        error_codes=["conflict"],
        replaceable="time",
        extra_access={**MATTER, "required_status": "draft"},
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/approve",
        operation_id="approveInvoice",
        summary="Approve an invoice",
        description="An attorney, staff member, or admin approves a draft.",
        tag="Billing",
        features=["invoices"],
        roles=STAFF,
        scopes=["invoices:approve"],
        response="Invoice",
        events=["invoice.approved"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/send",
        operation_id="sendInvoice",
        summary="Send an invoice",
        description="deliver=email sends the PDF by system mail. deliver=file marks the invoice sent with no "
                    "mail. Either way the status becomes sent. With outgoing email not set up, deliver=email "
                    "returns 409 mail_not_configured with the message \"Email isn't set up yet. An "
                    "administrator can set it up under Settings.\" and the invoice stays unchanged.",
        error_codes=["conflict", "mail_not_configured"],
        extra_responses={"409": {"description": "The invoice can't be sent in its current state, or outgoing email isn't set up (mail_not_configured).", "content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}},
        tag="Billing",
        features=["invoices"],
        roles=STAFF,
        scopes=["invoices:send"],
        body="InvoiceSend",
        response="Invoice",
        events=["invoice.sent"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/invoices/{invoice_id}/pdf",
        operation_id="getInvoicePdf",
        summary="Download an invoice PDF",
        description="Renders the PDF from the firm logo and settings. An imported invoice with a document of record redirects (303) to the pinned version; with Accept: application/pdf the original version streams instead, which is what MCP asks for. The invoice status doesn't change.",
        extra_responses={"303": {"description": "Imported invoice. Follow the redirect to its document of record.",
            "headers": {"Location": {"required": True, "schema": {"type": "string"}, "description": "Download path for the file version pinned at import."}}}},
        tag="Billing",
        features=["invoices"],
        roles=BILLING + ["client"],
        scopes=["invoices:read"],
        response_content={"application/pdf": {"schema": {"type": "string", "contentMediaType": "application/pdf"}}},
        replaceable="time",
        extra_access={**SHARED, "client": "shared"},
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/void",
        operation_id="voidInvoice",
        summary="Void an invoice",
        description="Voids the invoice and returns its time and expenses to unbilled.",
        tag="Billing",
        features=["invoices"],
        roles=STAFF,
        scopes=["invoices:write"],
        body="Reason",
        response="Invoice",
        events=["invoice.voided"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/invoices/{invoice_id}/apply-trust",
        operation_id="getInvoiceApplyTrust",
        summary="List eligible trust funding sources for an invoice",
        description=(
            "Returns the active trust accounts that can fund this invoice, each with trust_account_id, label, "
            "matter_id, matter_label, and available_cents. Inactive accounts are omitted. need_choice is true "
            "when more than one eligible account is listed."
        ),
        tag="Billing",
        features=["collections", "trust-ledger"],
        roles=BILLING,
        scopes=["invoices:read"],
        response="InvoiceApplyTrust",
        writes=False,
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/apply-trust",
        operation_id="applyTrustToInvoice",
        summary="Apply trust to an invoice",
        description=(
            "Posts trust transfers to operating and matching payments. The amount is required in the body. "
            "An attorney, staff member, or admin can call it. The invoice update follows the time domain, and the trust "
            "handler posts the ledger rows; a time module never posts a second. On a flat-fee invoice with other lines, "
            "the amount settles the unpaid fee first and any rest is a second transfer and payment, so applied_cents "
            "and payments report the full amount. The named trust_account_id is the only account drawn; the server never "
            "substitutes another. Available funds on that account are rechecked at commit. An amount above the named "
            "account's available trust funds returns 409 conflict. A repeated Idempotency-Key with the same body returns "
            "the original result and sets Idempotent-Replay."
        ),
        tag="Billing",
        features=["collections", "trust-ledger"],
        roles=STAFF,
        scopes=["trust:withdraw"],
        body="ApplyTrust",
        response="ApplyTrustResult",
        events=["payment.completed", "trust.entry_posted"],
        replaceable="time",
        domain_dispatch=TRUST_BILLING_DISPATCH,
        extra_access={**TRUST_ENTRY_ROLES},
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/write-off",
        operation_id="writeOffInvoice",
        summary="Write off an invoice balance",
        description="Writes off amount_cents of a sent invoice's open balance and records the reason, which is required. An amount above the balance due returns validation on amount_cents. A draft, a void invoice, or one with no balance due returns conflict.",
        tag="Billing",
        features=["invoices", "collections"],
        roles=STAFF,
        scopes=["invoices:write"],
        body="WriteOff",
        response="Invoice",
        events=["invoice.updated"],
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/invoices/{invoice_id}/replenishment-requests",
        operation_id="requestInvoiceReplenishment",
        summary="Request replenishment for an invoice balance",
        description="Creates a replenishment request linked to the invoice. The amount is required.",
        tag="Billing",
        features=["collections", "trust-replenishment"],
        roles=STAFF,
        scopes=["trust:write"],
        body="TrustReplenishmentWrite",
        response="TrustReplenishment",
        success="201",
        events=["trust.replenishment_requested"],
        replaceable="trust",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/payments",
        schema="Payment",
        id_param="payment_id",
        tag="Billing",
        feature="payments",
        singular="payment",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="payments:read",
        write_scope="payments:write",
        bulk=True,
        update=False,
        include=True,
        csv=True,
        filters=["matter_id", "invoice_id", "from_date", "to_date", "status"],
        events={"created": "payment.created"},
        replaceable="time",
        extra_access=MATTER,
        extra_features=["collections"],
    )
    api.spec["paths"]["/api/v1/payments"]["post"]["description"] = (
        "Records a payment. A repeated Idempotency-Key with the same body returns the original payment; the "
        "same key with a different body returns idempotency_conflict and writes nothing. An operating "
        "destination needs payments:write. A completed trust destination also needs trust:write, checked "
        "before any payment or ledger row is written. A registered processor records a payment with no viewer "
        "by presenting the grant from initiateProcessorPayment; payments:write alone, with no viewer and no "
        "grant, is forbidden. payment.created fires when the row is inserted, and payment.completed only when "
        "the new row's status is completed. A replay emits nothing."
    )
    for payment_path in ("/api/v1/payments", "/api/v1/payments:bulk"):
        payment_operation = api.spec["paths"][payment_path]["post"]
        if "payment.completed" not in payment_operation["x-togavsu-events"]:
            payment_operation["x-togavsu-events"].append("payment.completed")
        payment_operation["x-togavsu-access"]["payment_events"] = {
            "selection": "resulting_state",
            "created_when": "row_inserted",
            "completed_when": "status_becomes_completed",
            "updated_when": "status_changes_without_completion",
            "replay": "no_event",
            "bulk": "per_item",
        }
    api.add(
        "post",
        "/api/v1/payments/processor-initializations",
        operation_id="initiateProcessorPayment",
        summary="Authorize a registered payment processor",
        description=(
            "A signed-in viewer asks the core to authorize one installed processor for this matter, contact, "
            "amount, and destination. A client viewer is limited to their own readable matter, their linked "
            "contact, and the selected processor: trust deposits use the configured trust account and deposit "
            "limits, and operating consultation fees use fee_type and the current server fee unless firm staff (admin, attorney or staff) choose is_pro_bono, which keeps the entered amount. Client requests with is_pro_bono are refused. A client can't pay "
            "an invoice directly. The core sends processor_authorization in the payment.processor_authorized "
            "event to that module only; the grant never appears in this call's response, and the call writes no "
            "payment or trust entry. An unregistered module, or any module other than the named processor, gets no grant. A "
            "missing matter is not_found and issues nothing. An operating destination needs "
            "payments:write on the caller and on the module; a trust destination also needs trust:write on both, "
            "checked before delivery. The grant covers this one payment and gives no admin or firm-wide access. "
            "The processor's later callback needs no iframe or signed-in viewer. "
            "With autopay true (a client trust deposit with the autopay box ticked, on a module with its payment.plans.v1 setup, "
            "offered only when the module also provides start_autopay_payment, since the pay page has no card fields for a module), "
            "Togavsu then calls the module's start_autopay_payment and answers with authorization_url, the module's page where "
            "the client enters the card or bank account; the browser goes there at once. Togavsu never stores, logs or audits that "
            "address. An Idempotency-Key replay returns the same initialization and payment with a fresh page from the module (409 once the payment is made or the initialization is denied). "
            "The key is bound in the transaction that stores the initialization, so first submissions sent at the same time with one key make one "
            "initialization, one grant and one module page; the others get 409 while that page is still opening, and a later replay returns the first. "
            "A replay checks the caller again as a new submission would: a client no longer a party on the matter gets the same "
            "not_found and no page. If the first checkout is durably denied, 502 module_refused or module_unavailable "
            "includes details.checkout_denied=true and its grant cannot record a payment. A replay of that denial returns 409 checkout_denied. "
            "Only those confirmed denials permit a fresh key. If a replacement page cannot be confirmed, 502 module_unavailable "
            "does not carry that flag; the prior grant may still record a payment, so the original key must be retained."
        ),
        tag="Billing",
        features=["payments"],
        roles=DIRECTORY,
        scopes=["payments:write"],
        body="ProcessorInitializationWrite",
        response="ProcessorInitialization",
        success="201",
        events=["payment.processor_authorized"],
        error_codes=["forbidden", "scope_denied", "module_unavailable", "module_refused", "checkout_denied"],
        replaceable="time",
        extra_access={**MATTER, "client":"own_matter", "processor_issuance": "payment_processor", "event_read_scopes": ["payments:write"]},
    )
    api.add(
        "post",
        "/api/v1/payments/{payment_id}/status",
        operation_id="updatePaymentStatus",
        summary="Update a payment status",
        description=(
            "Pending can become completed or failed. Sending the same status again writes nothing. Completed, "
            "failed, and reversed are final here: a late callback that would move one returns conflict and "
            "changes neither the payment nor the ledger, and reversed never becomes completed. Correct a settled "
            "payment with reversePayment, not status failed. The amount never changes. A registered processor "
            "calls this with the core-issued grant and no viewer session; the payment id, matter, and amount must "
            "match the grant. The first completion of a trust payment needs trust:write before any ledger row is "
            "written, and a later completion posts no second row. A payments:write token with no viewer and no "
            "grant is forbidden. payment.completed fires when pending becomes completed. A change to failed emits "
            "payment.updated. A same-status replay emits nothing."
        ),
        tag="Billing",
        features=["payments"],
        roles=STAFF,
        scopes=["payments:write"],
        body="PaymentStatusWrite",
        response="Payment",
        events=["payment.updated", "payment.completed"],
        replaceable="time",
        extra_access={
            **MATTER,
            "payment_events": {
                "selection": "resulting_state",
                "created_when": "row_inserted",
                "completed_when": "status_becomes_completed",
                "updated_when": "status_changes_without_completion",
                "replay": "no_event",
                "bulk": "per_item",
            },
        },
    )
    api.add(
        "post",
        "/api/v1/payments/{payment_id}/reverse",
        operation_id="reversePayment",
        summary="Reverse a payment",
        description=(
            "Posts a reversal and leaves the original payment and its trust row as they were. An operating "
            "payment, one with no trust entry, needs payments:write. A trust-linked payment also needs "
            "trust:withdraw, checked before the status changes and before any ledger write. Missing scopes, the "
            "wrong role, or a missing matter write nothing. When the scopes and the role allow it, the trust "
            "handler appends exactly one reversal, and a time module never posts another. When the trust entry was "
            "already reversed in the trust ledger, the payment takes that reversal and no second one posts. A payment "
            "made from trust to pay an invoice returns 409 conflict while a refund on it is completed or pending; a "
            "failed refund doesn't count, and a trust deposit still reverses. A reversal that would take "
            "this client's matter balance below zero returns 409 conflict. Rollback, denial, and replay emit "
            "nothing."
        ),
        tag="Billing",
        features=["payments"],
        roles=STAFF,
        scopes=["payments:write"],
        body="PaymentReversalRequest",
        response="Payment",
        events=["payment.reversed"],
        error_codes=["scope_denied"],
        replaceable="time",
        domain_dispatch=REVERSAL_DISPATCH,
        extra_access={
            **MATTER,
            "payment_events": {
                "selection": "resulting_state",
                "replay": "no_event",
                "completed_when": "status_becomes_completed",
                "updated_when": "status_changes_without_completion",
            },
        },
    )
    api.add(
        "get",
        "/api/v1/payments/{payment_id}/refunds",
        operation_id="listPaymentRefunds",
        summary="List refunds on a payment",
        description="Refunds on a payment the caller may read.",
        tag="Billing",
        features=["payments"],
        roles=BILLING,
        scopes=["payments:read"],
        response_schema=_page("PaymentRefund"),
        paginate=True,
        include=True,
        replaceable="time",
        extra_access={**MATTER, "include_scope_pattern": "views:{module_id}.{view}:read"},
    )
    api.add(
        "post",
        "/api/v1/payments/{payment_id}/refunds",
        operation_id="createPaymentRefund",
        summary="Create a payment refund",
        description=(
            "Records a refund on a completed payment. Admin, attorney, and staff, with payments:write; a trust "
            "destination also needs trust:withdraw, checked before any ledger write. Called with a viewer and an "
            "Idempotency-Key. Payments made through built-in LawPay refuse refunds, reversals, and status changes "
            "here; staff use the LawPay console. An amount of zero, or more than the payment minus its pending "
            "and completed refunds, returns 400 refund_exceeds_payment. A payment that isn't completed returns "
            "conflict. status is pending (the default) or completed. Completing a trust refund posts one trust "
            "ledger entry of type refund in the same transaction. An operating refund on an invoice lowers the "
            "amount paid and can move the invoice from paid back to sent. A pending refund on a payment a module "
            "recorded sends refund_authorization to that module in payment.refund_authorized."
        ),
        tag="Billing",
        features=["payments"],
        roles=STAFF,
        scopes=["payments:write"],
        body="PaymentRefundWrite",
        response="PaymentRefund",
        success="201",
        events=["payment.refund_created", "payment.refund_authorized", "payment.refunded", "trust.entry_posted", "trust.flag_raised"],
        error_codes=["forbidden", "scope_denied", "refund_exceeds_payment"],
        replaceable="time",
        domain_dispatch=REVERSAL_DISPATCH,
        extra_access={
            **MATTER,
            "event_read_scopes": ["payments:read"],
            "payment_events": {
                "selection": "resulting_state",
                "created_when": "row_inserted",
                "completed_when": "status_becomes_completed",
                "replay": "no_event",
            },
        },
    )
    api.add(
        "post",
        "/api/v1/payments/{payment_id}/check-refund",
        operation_id="checkLawPayRefund",
        summary="Bring in a refund made in LawPay",
        description=(
            "Reads a built-in LawPay operating payment from LawPay and records money LawPay gave back that Togavsu "
            "doesn't show yet, as a completed refund. It refunds nothing. A charge voided in LawPay counts as "
            "refunded in full. Returns the payment, changed or not. Admin, attorney, and staff, with payments:write. "
            "A trust deposit returns conflict; reverse its entry in the trust ledger."
        ),
        tag="Billing",
        features=["payments"],
        roles=STAFF,
        scopes=["payments:write"],
        response="Payment",
        events=["payment.refund_created", "payment.refunded"],
        error_codes=["forbidden", "scope_denied", "conflict"],
        extra_access={**MATTER, "event_read_scopes": ["payments:read"]},
    )
    api.add(
        "post",
        "/api/v1/payments/{payment_id}/refunds/{refund_id}/status",
        operation_id="updatePaymentRefundStatus",
        summary="Update a payment refund status",
        description=(
            "Pending can become completed or failed. Sending the same status again writes nothing. Call it with a "
            "viewer, or with no viewer and the refund_authorization grant from payment.refund_authorized. "
            "Completing a trust refund needs trust:withdraw before the ledger write. Completing a trust refund on a "
            "payment made by check also needs the refund check's number, sent as reference_number with status "
            "completed or set when the refund was created. A real change emits "
            "payment.refunded or payment.refund_failed; a replay emits nothing."
        ),
        tag="Billing",
        features=["payments"],
        roles=STAFF,
        scopes=["payments:write"],
        body="PaymentRefundStatusWrite",
        response="PaymentRefund",
        events=["payment.refunded", "payment.refund_failed", "trust.entry_posted", "trust.flag_raised"],
        error_codes=["forbidden", "scope_denied"],
        replaceable="time",
        domain_dispatch=REVERSAL_DISPATCH,
        extra_access={
            **MATTER,
            "event_read_scopes": ["payments:read"],
            "payment_events": {
                "selection": "resulting_state",
                "completed_when": "status_becomes_completed",
                "replay": "no_event",
            },
        },
    )
    api.add(
        "get",
        "/api/v1/billing/worklist",
        operation_id="getBillingWorklist",
        summary="Billing worklist",
        description="Flat-fee rows marked Needs fee amount, Awaiting trust funds, Ready to apply, or Collected, plus hourly rows with an unbilled total.",
        tag="Billing",
        features=["billing-worklist"],
        roles=BILLING,
        scopes=["invoices:read"],
        response="BillingWorklist",
        replaceable="time",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/billing/flat-fees/{matter_id}/apply",
        operation_id="applyFlatFee",
        summary="Apply a flat fee from trust",
        description=(
            "Moves the confirmed amount from trust to operating, and the row can then show Collected. An "
            "attorney, staff member, or admin can post it. The trust handler posts the one ledger row; a time module that holds "
            "the domain never posts a second. An amount above the matter's available trust funds returns "
            "409 conflict."
        ),
        tag="Billing",
        features=["billing-worklist", "trust-ledger"],
        roles=STAFF,
        scopes=["trust:withdraw"],
        body="FlatFeeApply",
        response="TrustPostResult",
        events=["trust.entry_posted"],
        replaceable="time",
        domain_dispatch=TRUST_BILLING_DISPATCH,
        extra_access=TRUST_ENTRY_ROLES,
    )
    for report_id, feature, query, required in (
        ("unbilled-time", "reports", ["matter_id", "from_date", "to_date", "user_id"], []),
        ("time-by-user", "reports", ["from_date", "to_date", "user_id"], ["from_date", "to_date"]),
        ("ar-aging", "reports", ["as_of"], []),
        ("payments-received", "reports", ["from_date", "to_date"], ["from_date", "to_date"]),
        ("write-offs", "reports", ["from_date", "to_date"], ["from_date", "to_date"]),
        ("trust-balances", "reports", ["trust_account_id", "to_date", "as_of"], []),
        ("trust-client-ledger", "reports", ["client_id", "matter_id", "to_date", "as_of"], ["client_id"]),
        ("trust-account-ledger", "reports", ["trust_account_id", "from_date", "to_date", "as_of"], ["trust_account_id"]),
        ("reconciliations", "reports", ["trust_account_id"], []),
        ("doc-tender-spend", "reports", ["from_date", "to_date", "matter_id"], ["from_date", "to_date"]),
    ):
        scopes = ["reports:read"]
        roles = BILLING
        replaceable = None
        if report_id.startswith("trust") or report_id == "reconciliations":
            scopes = ["trust:read"]
            replaceable = "trust"
        elif report_id in {"unbilled-time", "time-by-user", "ar-aging", "payments-received", "write-offs"}:
            replaceable = "time"
        api.add(
            "get",
            f"/api/v1/reports/{report_id}",
            operation_id="report" + "".join(part.title() for part in report_id.split("-")),
            summary={"unbilled-time": "Unbilled time", "time-by-user": "Time by user", "ar-aging": "AR aging", "payments-received": "Payments received", "write-offs": "Write-offs", "trust-balances": "Trust balances", "trust-client-ledger": "Trust client ledger", "trust-account-ledger": "Trust account ledger", "reconciliations": "Trust reconciliations", "doc-tender-spend": "Doc Tender spend"}[report_id] + " report",
            description=_report_description(report_id),
            tag="Reports",
            features=[feature, "trust-reports"] if replaceable else [feature],
            roles=roles,
            scopes=scopes,
            query=query,
            required_query=required,
            csv=True,
            response="ReportTable",
            replaceable=replaceable,
            extra_access=MATTER,
        )


def _trust(api: Contract) -> None:
    api.resource(
        collection="/api/v1/trust-accounts",
        schema="TrustAccount",
        id_param="trust_account_id",
        tag="Trust",
        feature="trust-accounts",
        singular="trust account",
        read_roles=BILLING,
        write_roles=ADMIN,
        read_scope="trust:read",
        write_scope="trust:write",
        filters=["active"],
        events={"created": "trust_account.created", "updated": "trust_account.updated"},
        include=True,
        replaceable="trust",
    )
    api.spec["paths"]["/api/v1/trust-accounts/{trust_account_id}"]["patch"]["description"] += (
        " Setting active to false returns 409 conflict while the account's ledger balance isn't zero."
    )
    api.resource(
        collection="/api/v1/trust-ledger",
        schema="TrustEntry",
        id_param="trust_entry_id",
        tag="Trust",
        feature="trust-ledger",
        singular="trust ledger entry",
        plural="trust ledger entries",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="trust:read",
        write_scope="trust:write",
        create=False,
        update=False,
        filters=["matter_id", "client_id", "trust_account_id", "from_date", "to_date"],
        include=True,
        replaceable="trust",
        extra_access=MATTER,
        extra_features=["trust-below-zero"],
    )
    api.add(
        "post",
        "/api/v1/trust-ledger",
        operation_id="postTrustEntry",
        summary="Post a trust ledger entry",
        description=(
            "Appends a deposit, withdrawal, transfer to operating, refund, or adjustment. The bearer scope "
            "depends on the entry type (entry_type_scopes): a deposit needs trust:write, and the other four need "
            "trust:withdraw, so a token with only trust:write is scope_denied on them. Attorneys, staff, "
            "and admins can post all five; accountants and clients can't. An adjustment amount is signed, positive to credit the "
            "client and negative to debit, with adjustment_direction set to match. A debit that would take "
            "this client's matter balance below zero returns 409 conflict and writes nothing. Exact available "
            "funds post. A restored balance below zero still raises trust.flag_raised and emails the admins "
            "and the lead attorney. Rollback, denial, and replay emit nothing."
        ),
        tag="Trust",
        features=["trust-ledger", "trust-below-zero"],
        roles=STAFF,
        scopes=["trust:write", "trust:withdraw"],
        body="TrustEntryWrite",
        response="TrustPostResult",
        success="201",
        events=["trust.entry_posted", "trust.flag_raised"],
        replaceable="trust",
        error_codes=["forbidden", "scope_denied"],
        extra_access=TRUST_ENTRY_ROLES,
    )
    api.add(
        "post",
        "/api/v1/trust-ledger:bulk",
        operation_id="bulkTrustEntry",
        summary="Post trust ledger entries in one batch",
        description=(
            "Posts the batch in one transaction; a failed item posts nothing. Items apply in order, and each one "
            "sees the balance the item before it left. An item that would take a matter below zero rejects "
            "the batch. Rollback, denial, and replay emit neither trust.entry_posted nor trust.flag_raised. "
            "Each item uses entry_type_scopes, so a trust:write token is scope_denied for a withdrawal, "
            "transfer, refund, or adjustment in the batch, and nothing posts. There's no bulk edit or bulk delete."
        ),
        tag="Trust",
        features=["trust-ledger", "trust-below-zero", "bulk"],
        roles=STAFF,
        scopes=["trust:write", "trust:withdraw"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["items"],
            "properties": {"items": {"type": "array", "minItems": 1, "items": {"$ref": "#/components/schemas/TrustEntryWrite"}}},
        },
        response_schema=_batch_result("TrustPostResult"),
        success="201",
        events=["trust.entry_posted", "trust.flag_raised"],
        replaceable="trust",
        error_codes=["batch_rejected", "scope_denied"],
        extra_access=TRUST_ENTRY_ROLES,
    )
    api.add(
        "post",
        "/api/v1/trust-ledger/{trust_entry_id}/reversals",
        operation_id="reverseTrustEntry",
        summary="Reverse a trust ledger entry",
        description=(
            "Appends a reversal entry and keeps the original row; this ledger has no update or delete. Reversing "
            "a deposit subtracts its amount. A reversal that would take this client's matter balance below "
            "zero returns 409 conflict. Rollback, denial, and replay emit "
            "nothing. An entry that belongs to a completed payment or refund returns 409 conflict with "
            "details.payment_id, and nothing changes: reverse the payment with reversePayment instead. A flat fee "
            "application and a built-in LawPay deposit still reverse here, but a flat fee application returns 409 "
            "conflict while a refund on its payment is completed or pending."
        ),
        tag="Trust",
        features=["trust-ledger"],
        roles=STAFF,
        scopes=["trust:withdraw"],
        body="TrustReversalRequest",
        response="TrustPostResult",
        success="201",
        events=["trust.entry_posted", "trust.flag_raised"],
        replaceable="trust",
        extra_access={"below_zero": "blocks", "access_inherits": "matter"},
    )
    api.add(
        "get",
        "/api/v1/trust/balances",
        operation_id="getTrustBalances",
        summary="Trust balances",
        description="One row per balance. A matter row names client_id, matter_id, and trust_account_id, a client row names client_id, and an account row names trust_account_id. The three-amount snapshot on a posted entry is TrustBalances, a different shape. to_date or as_of, when supplied, is the inclusive book-date cutoff; omitted, balances are current spendable funds as of the firm's today. to_date and as_of must agree when both are supplied.",
        tag="Trust",
        features=["trust-ledger"],
        roles=BILLING,
        scopes=["trust:read"],
        query=["matter_id", "client_id", "trust_account_id", "to_date", "as_of"],
        response_schema=_page("TrustBalanceRow"),
        paginate=True,
        replaceable="trust",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/trust-flags",
        schema="TrustFlag",
        write="TrustFlagResolve",
        id_param="trust_flag_id",
        tag="Trust",
        feature="trust-flags",
        singular="trust flag",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="trust:read",
        write_scope="trust:write",
        create=False,
        update=False,
        include=True,
        filters=["status", "matter_id", "trust_account_id", "flag_scope"],
        replaceable="trust",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/trust-flags/{trust_flag_id}/resolve",
        operation_id="resolveTrustFlag",
        summary="Resolve a trust flag",
        description="An attorney, staff member, or admin resolves the flag with a note. The ledger entry stays.",
        tag="Trust",
        features=["trust-flags"],
        roles=STAFF,
        scopes=["trust:write"],
        body="TrustFlagResolve",
        response="TrustFlag",
        events=["trust.flag_resolved"],
        replaceable="trust",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/trust-replenishment-requests",
        schema="TrustReplenishment",
        id_param="replenishment_id",
        tag="Trust",
        feature="trust-replenishment",
        singular="replenishment request",
        read_roles=BILLING + CLIENT,
        write_roles=STAFF,
        read_scope="trust:read",
        write_scope="trust:write",
        update=False,
        bulk=True,
        include=True,
        filters=["matter_id", "status"],
        events={"created": "trust.replenishment_requested"},
        replaceable="trust",
        extra_access={**MATTER, "client": "own", "client_schema": "TrustReplenishmentClient"},
    )
    _project_client_replenishment(api)
    api.add(
        "post",
        "/api/v1/trust-replenishment-requests/{replenishment_id}/cancel",
        operation_id="cancelTrustReplenishment",
        summary="Cancel a replenishment request",
        description="Sets status cancelled. The event fires only after the status commits; a denied call writes and emits nothing.",
        tag="Trust",
        features=["trust-replenishment"],
        roles=STAFF,
        scopes=["trust:write"],
        response="TrustReplenishment",
        events=["trust.replenishment_cancelled"],
        replaceable="trust",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/trust-replenishment-requests/{replenishment_id}/satisfy",
        operation_id="satisfyTrustReplenishment",
        summary="Satisfy a replenishment request",
        description="Sets status satisfied. The event fires only after the status commits; a denied call writes and emits nothing.",
        tag="Trust",
        features=["trust-replenishment"],
        roles=STAFF,
        scopes=["trust:write"],
        response="TrustReplenishment",
        events=["trust.replenishment_satisfied"],
        replaceable="trust",
        extra_access=MATTER,
    )
    api.resource(
        collection="/api/v1/trust-reconciliations",
        schema="TrustReconciliation",
        id_param="reconciliation_id",
        tag="Trust",
        feature="trust-reconciliation",
        singular="reconciliation",
        read_roles=BILLING,
        write_roles=STAFF,
        read_scope="trust:read",
        write_scope="trust:write",
        update=False,
        bulk=True,
        include=True,
        filters=["trust_account_id"],
        events={"created": "trust.reconciled"},
        replaceable="trust",
    )


def _trust_bank(api: Contract) -> None:
    """Bank import, matching and the reconciliation worksheet (PRD batch 3 sections 7.4 to 7.6, 7.10)."""
    account = "/api/v1/trust/accounts/{trust_account_id}"
    api.add(
        "get",
        account + "/statements",
        operation_id="listBankStatements",
        summary="List imported bank statements",
        description="Lists the statement files imported for the trust account, oldest first. The files themselves aren't kept.",
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response_schema=_page("BankStatementImport"),
        paginate=True,
        extra_access=MATTER,
    )
    api.add(
        "post",
        account + "/statements",
        operation_id="import_bank_statement",
        summary="Import a bank statement",
        description=(
            "Imports an OFX, QFX, QBO or CSV statement file sent in base64. Lines already imported for the account are skipped, "
            "by the bank's transaction id for OFX and by a hash of the line for CSV, so the same file twice imports nothing new. "
            "An OFX-family file fills the statement's ending balance and date. A file holding statements for several accounts "
            "imports the one ending in the account's last four digits, or the one named by statement. The first CSV file for an "
            "account needs mapping, which is saved for the account; later CSV files use it without asking, and a CSV file with "
            "no saved or sent mapping returns validation on mapping with nothing stored. After the import each new line is "
            "matched on its own when exactly one unmatched ledger entry has the same amount and direction within "
            "trust.recon_match_days and the check numbers agree when both have one. The ledger never changes. The bank account "
            "number is never stored or answered. Staff, attorneys, admins and accountants may import."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:write"],
        body="BankStatementImportWrite",
        response="BankStatementImportResult",
        success="201",
        events=["trust.statement_imported", "trust.matched"],
        extra_access=MATTER,
    )
    api.add(
        "post",
        account + "/statements:preview",
        operation_id="previewBankStatement",
        summary="Read a bank statement file without importing it",
        description=(
            "Reads the file and stores nothing: its format, the account statements in it, and for a CSV file the saved mapping "
            "or one proposed from the header row, with the headers and first rows."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:write"],
        body="BankStatementImportWrite",
        response="BankStatementPreview",
        writes=False,
        extra_access=MATTER,
    )
    api.add(
        "get",
        account + "/bank-lines",
        operation_id="list_bank_lines",
        summary="List bank statement lines",
        description=(
            "Lists the account's imported bank lines with their match state. An unmatched line lists the unmatched ledger "
            "entries that fit it one to one; more than one means a person picks. status is matched, unmatched or all."
           
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        query=["status", "from_date", "to_date"],
        response_schema=_page("BankLine"),
        paginate=True,
        extra_access=MATTER,
    )
    api.add(
        "get",
        account + "/unmatched-entries",
        operation_id="listUnmatchedTrustEntries",
        summary="List ledger entries with no bank match",
        description="Lists the account's ledger entries that no match holds, with each one's book date and signed amount.",
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response_schema=_page("UnmatchedTrustEntry"),
        paginate=True,
        extra_access=MATTER,
    )
    api.add(
        "get",
        account + "/worksheet",
        operation_id="get_reconciliation_worksheet",
        summary="Get the reconciliation worksheet",
        description=(
            "The three-way reconciliation of the account on a statement end date. Statement balance, from "
            "statement_balance_cents or else an import whose statement ends on that date, plus deposits in transit, less "
            "outstanding checks and withdrawals, against the trust ledger balance and the total of client balances, each "
            "client and matter listed. Each pair that doesn't agree is in differences, and bank lines with no ledger entry "
            "are listed. Ledger entries use their check or slip date. Nothing is stored."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response="ReconciliationWorksheet",
        extra_parameters=[
            {"name": "end", "in": "query", "required": True, "schema": {"type": "string", "format": "date"}, "description": "Statement end date, YYYY-MM-DD."},
            {"name": "statement_balance_cents", "in": "query", "required": False, "schema": {"type": "integer"}, "description": "Statement ending balance typed in, in cents. Without it the imported statement's balance for the end date is used."},
        ],
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/trust/matches",
        operation_id="match_trust_entries",
        summary="Match bank lines and ledger entries",
        description=(
            "Matches bank lines and ledger entries on one account by hand, or accepts a suggested match with its ids. Every item "
            "must be unmatched and the totals equal: one to one, many to one, or entries that net to zero with no bank line. "
            "An item already matched returns conflict, and so does a bank line in a signed reconciliation's period."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:write"],
        body="TrustMatchWrite",
        response="TrustMatch",
        success="201",
        events=["trust.matched"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/trust/matches/{match_id}",
        operation_id="getTrustMatch",
        summary="Get a match",
        description="Returns one match group, including one that was undone.",
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response="TrustMatch",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/trust/matches/{match_id}/unmatch",
        operation_id="unmatchTrustEntries",
        summary="Undo a match",
        description=(
            "Undoes a match with a new row; the match's rows and the ledger stay as they are, and its bank lines and entries "
            "are unmatched again. Undoing it twice returns conflict. A match with a bank line in a signed reconciliation's period "
            "returns conflict until an admin reopens that reconciliation."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:write"],
        response="TrustMatch",
        events=["trust.unmatched"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/trust/match-suggestions",
        operation_id="listTrustMatchSuggestions",
        summary="List suggested matches",
        description=(
            "Lists suggested many-to-one matches on the account: an unmatched bank deposit equal to the sum of two or more "
            "unmatched card or ACH deposits booked on days in a row, from trust.recon_match_days before the bank date up to it. "
            "Accept one by sending its bank_line_ids and ledger_ids to match_trust_entries."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        query=["trust_account_id"],
        required_query=["trust_account_id"],
        response_schema=_page("TrustMatchSuggestion"),
        paginate=True,
        extra_access=MATTER,
    )
    _trust_signoff(api)


def _trust_signoff(api: Contract) -> None:
    """Sign-off, reopen and the report (PRD batch 3 sections 7.7, 7.8, 7.10)."""
    recon = "/api/v1/trust/reconciliations/{reconciliation_id}"
    api.add(
        "post",
        recon + "/signoff",
        operation_id="sign_reconciliation",
        summary="Sign a reconciliation",
        description=(
            "Signs a reconciliation stored with POST /api/v1/trust-reconciliations. The worksheet on its statement date with its "
            "statement balance is frozen with every match group in the period in an append-only sign-off row, and the report "
            "PDF is saved on the core's files as a trust record. After that, matches in the period can't change. The caller "
            "needs a role listed in trust.recon_signoff_roles (default attorney, staff and admin). A reconciliation that doesn't "
            "balance needs explanation, which prints on the report, and returns conflict when "
            "trust.recon_allow_unbalanced_signoff is off. A date already signed returns conflict until an admin reopens it."
           
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:write"],
        body="ReconciliationSignoffWrite",
        response="ReconciliationSignoff",
        success="201",
        events=["trust.reconciliation_signed"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        recon + "/signoff",
        operation_id="getReconciliationSignoff",
        summary="Get a reconciliation's sign-off",
        description="Returns the signed version of the reconciliation with its frozen figures, and the reopen when there was one. An unsigned reconciliation returns not_found.",
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response="ReconciliationSignoff",
        extra_access=MATTER,
    )
    api.add(
        "post",
        recon + "/reopen",
        operation_id="reopenTrustReconciliation",
        summary="Reopen a signed reconciliation",
        description=(
            "Admins only. Reopens a signed version with a reason. It writes a reopen row and a new, unsigned reconciliation "
            "for the same date and statement balance through the reconciliation service; the signed version and its report "
            "stay. Matches in the period can change again, and signing the new reconciliation makes the next version. A "
            "version already reopened, or a later signed date, returns conflict."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=["admin"],
        scopes=["trust:write"],
        body="ReconciliationReopenWrite",
        response="ReconciliationReopenResult",
        events=["trust.reconciliation_reopened"],
        extra_access=MATTER,
    )
    api.add(
        "get",
        recon + "/report",
        operation_id="getReconciliationReport",
        summary="Download a signed reconciliation's report",
        description=(
            "The report PDF saved at sign-off: firm and account, period, the three balances, deposits in transit, outstanding "
            "checks, the client balance listing, differences and explanation, the match groups, and the signer's name and "
            "time. A reopened version's report still opens. format=csv returns one section as text/csv. An unsigned "
            "reconciliation returns not_found."
        ),
        tag="Trust",
        features=["trust-reconciliation"],
        roles=BILLING,
        scopes=["trust:read"],
        response_content={
            "application/pdf": {"schema": {"type": "string", "contentMediaType": "application/pdf"}},
            "text/csv": {"schema": {"type": "string"}},
        },
        extra_parameters=[
            {"name": "format", "in": "query", "required": False, "schema": {"type": "string", "enum": ["pdf", "csv"]}, "description": "pdf is the default."},
            {"name": "section", "in": "query", "required": False,
             "schema": {"type": "string", "enum": ["summary", "deposits_in_transit", "outstanding_checks", "client_balances", "differences", "match_groups"]},
             "description": "The section for format=csv. summary is the default."},
        ],
        extra_access=MATTER,
    )


def _court_calendar(api: Contract) -> None:
    """Court-date proposals. Paths sit under /api/v1/calendar/ so a module that
    replaces the calendar receives them instead of the core writing its own calendar."""
    proposal = {
        "type": "object",
        "additionalProperties": True,
        "description": "One proposed hearing or deadline still waiting for a person, or the decision already recorded.",
    }
    common = dict(
        tag="Calendar",
        features=["calendar"],
        roles=STAFF,
        replaceable="calendar",
        extra_access=MATTER,
    )
    api.add(
        "get",
        "/api/v1/calendar/court-proposals",
        operation_id="listCourtCalendarProposal",
        summary="List court date proposals",
        description="Unresolved court-date proposals the caller may read. Each source file is checked. A source the caller cannot open is omitted. Nothing here is on the calendar until it is accepted.",
        scopes=["calendar:read"],
        response_schema={"type": "object", "additionalProperties": True, "properties": {"proposals": {"type": "array", "items": proposal}}},
        paginate=True,
        **common,
    )
    body = {"type": "object", "additionalProperties": True, "description": "Optional edits. confirm_calendar_text is required before an attorney-only excerpt is copied onto the calendar. matter_id, due_on, and target_event_id resolve a proposal that is not ready."}
    accept_events = ["calendar_event.created", "calendar_event.updated", "calendar_event.deleted", "deadline.created", "deadline.updated"]
    for action, operation_id, summary, scopes, events in (
        ("accept", "acceptCourtCalendarProposal", "Accept a court date proposal", ["calendar:write", "deadlines:write"], accept_events),
        ("decline", "declineCourtCalendarProposal", "Decline a court date proposal", ["calendar:write"], None),
        ("defer", "deferCourtCalendarProposal", "Defer a court date proposal", ["calendar:write"], None),
    ):
        api.add(
            "post",
            "/api/v1/calendar/court-proposals/{proposal_id}/" + action,
            operation_id=operation_id,
            summary=summary,
            description=summary + ". The decision and any calendar change commit together. A repeat accept returns the existing calendar row. Accepting a deadline needs deadlines:write as well as calendar:write. Attorney-only source text is not copied onto the calendar unless confirm_calendar_text is set. Decline does not remove an event that was already accepted.",
            scopes=scopes,
            body_schema=body,
            response_schema=proposal,
            events=events,
            **common,
        )
    api.add(
        "post",
        "/api/v1/calendar/court-proposals:bulk",
        operation_id="bulkCourtCalendarProposal",
        summary="Accept or decline several court date proposals",
        description="Each id is decided on its own. One failure does not undo the others. Uncertain cancellation targets are refused rather than applied to the wrong event. Accepting a deadline needs deadlines:write as well as calendar:write.",
        scopes=["calendar:write", "deadlines:write"],
        body_schema={"type": "object", "additionalProperties": False, "required": ["ids", "action"], "properties": {"ids": {"type": "array", "items": {"type": "string"}}, "action": {"type": "string", "enum": ["accept", "decline"]}, "seen_updated_at": {"type": "object", "additionalProperties": {"type": "string"}, "description": "Map of proposal id to the seen_updated_at revision the reviewer opened."}}},
        response_schema={"type": "object", "additionalProperties": True},
        events=accept_events,
        **common,
    )


def _calendar(api: Contract) -> None:
    api.resource(
        collection="/api/v1/calendar-events",
        schema="CalendarEvent",
        id_param="calendar_event_id",
        tag="Calendar",
        feature="calendar",
        singular="calendar event",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="calendar:read",
        write_scope="calendar:write",
        bulk=True,
        include=True,
        filters=["matter_id", "user_id", "from_time", "to_time", "kind", "view", "origin"],
        events={"created": "calendar_event.created", "updated": "calendar_event.updated", "deleted": "calendar_event.deleted"},
        delete=True,
        replaceable="calendar",
        extra_access=MATTER,
    )
    for calendar_path, calendar_method in (("/api/v1/calendar-events", "post"), ("/api/v1/calendar-events/{calendar_event_id}", "get"), ("/api/v1/calendar-events/{calendar_event_id}", "patch")):
        calendar_op = api.spec["paths"][calendar_path][calendar_method]
        calendar_op["description"] += " Optional video marks a video booking: requested (boolean, required on create), provider (a manifest module id of 2 to 42 lowercase slug characters, or null), host_user_id (a new or changed host must be an active core user; null clears it), and provider_meeting_id (an opaque string up to 200 characters, or null). location carries the join link. On PATCH, omitted video is kept, null clears it, and an object merges only the fields it carries against the current row, even with other writers at work. requested is optional on PATCH; a null field clears it, and requested resets to false. An event with no video starts with requested false and null fields. A host who is later deactivated stays on an unchanged event. A bad video field returns validation naming that field. Changing the meeting id doesn't set requested. The usual staff and service write rules apply. Calendar event notifications carry record ids only; recipients read the video fields with getCalendarEvent."
        calendar_op["x-togavsu-mcp"]["description"] = calendar_op["description"]
    busy_read = api.spec["paths"]["/api/v1/calendar-events"]["get"]
    busy_read["description"] += " view=busy needs an active user_id and a from_time before to_time, no wider than the available-dates maximum. It returns only events where the requested active user is an attendee, with starts_at, ends_at, and all_day only, paged as usual. matter_id and kind filters are refused. view=occupancy is for a module's service principal with calendar:read. It returns starts_at, ends_at, and all_day for every event that overlaps the interval, assigned or not. No event id, title, matter, kind, attendee, or video data comes back, and there are no separate counts. It uses the same range limit and paging and refuses user_id, matter_id, and kind filters. When a connected outside calendar was last read more than calendar.sync_fresh_seconds ago, it is read again first; if it can't be read, the answer is 503 calendar_unavailable, and a booking module offers no times. Ordinary event reads include video fields where the event is readable."
    busy_read["responses"]["503"] = {"$ref": "#/components/responses/Problem"}
    busy_read["description"] += " origin=togavsu returns events made in Togavsu; origin=external returns events that came in from an outside calendar and aren't linked to a matter. Each event carries origin, external_owner_user_id, and external_busy_only. An external event from a user's own outside calendar reads as Busy with no location or notes to anyone but its owner."
    busy_read["responses"]["200"]["content"]["application/json"]["schema"] = {"anyOf": [_page("CalendarEvent"), _page("CalendarBusyBlock"), _page("CalendarOccupancyBlock")]}
    busy_read["x-togavsu-mcp"]["description"] = busy_read["description"]
    _court_calendar(api)
    api.resource(
        collection="/api/v1/deadlines",
        schema="Deadline",
        id_param="deadline_id",
        tag="Calendar",
        feature="deadlines",
        singular="deadline",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="deadlines:read",
        write_scope="deadlines:write",
        bulk=True,
        include=True,
        filters=["matter_id", "responsible_user_id", "status", "from_date", "to_date"],
        events={"created": "deadline.created", "updated": "deadline.updated", "deleted": "deadline.deleted"},
        delete=True,
        replaceable="calendar",
        extra_access=MATTER,
    )
    deadline_delete = api.spec["paths"]["/api/v1/deadlines/{deadline_id}"]["delete"]
    deadline_delete["description"] = (
        "Deletes a deadline entered by mistake. To close one that no longer applies, set its status to waived "
        "instead. The audit log keeps every value it had, and no more reminders go out. A deadline a module's "
        "record points at returns conflict, and the message names the module."
    )
    deadline_delete["x-togavsu-mcp"]["description"] = deadline_delete["description"]
    api.add(
        "post",
        "/api/v1/calendar/available-dates",
        operation_id="previewAvailableDates",
        summary="List available hearing dates",
        description="Returns days with no court date, block, or all-day event, formatted for a pleading and for a letter. Read only.",
        tag="Calendar",
        features=["available-dates"],
        roles=STAFF,
        scopes=["calendar:read"],
        body="AvailableDatesRequest",
        response="AvailableDatesResponse",
        writes=False,
        events=[],
        replaceable="calendar",
        extra_access=MATTER,
    )
    _calendar_sync(api)
    api.resource(
        collection="/api/v1/ical-feeds",
        schema="IcalFeed",
        id_param="feed_id",
        tag="Calendar",
        feature="ical",
        singular="iCal feed",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="calendar:read",
        write_scope="calendar:write",
        create=False,
        update=False,
        replaceable="calendar",
        extra_access=ICAL_POLICY,
    )
    api.add(
        "post",
        "/api/v1/ical-feeds",
        operation_id="createIcalFeed",
        summary="Create an iCal feed",
        description=(
            "Returns the secret URL once. Staff can create only their own feed; naming another user's owner_user_id "
            "returns forbidden. An admin can create a feed for any active user, and the firm feed (owner_user_id null) "
            "is admin only. While calendar.ical_enabled is false, the call returns validation on calendar.ical_enabled and creates no feed."
        ),
        tag="Calendar",
        features=["ical"],
        roles=STAFF,
        scopes=["calendar:write"],
        body="IcalFeedWrite",
        response="IcalFeedCreated",
        success="201",
        replaceable="calendar",
        extra_access=ICAL_POLICY,
    )
    api.add(
        "post",
        "/api/v1/ical-feeds/{feed_id}/revoke",
        operation_id="revokeIcalFeed",
        summary="Revoke an iCal feed",
        description="The owner or an admin revokes the feed, and the secret URL stops working. Another staff user gets not_found.",
        tag="Calendar",
        features=["ical"],
        roles=STAFF,
        scopes=["calendar:write"],
        response="IcalFeed",
        replaceable="calendar",
        extra_access=ICAL_POLICY,
    )
    api.add(
        "get",
        "/ical/{secret}.ics",
        operation_id="downloadIcal",
        summary="Download an iCal feed",
        description=(
            "The secret URL is the credential. A revoked feed, or calendar.ical_enabled false, returns not_found. "
            "Events on matters the feed owner can't see now are left out."
        ),
        tag="Calendar",
        features=["ical"],
        roles=None,
        scopes=[],
        public=True,
        response_content={"text/calendar": {"schema": {"type": "string"}}},
        replaceable="calendar",
        extra_access=ICAL_POLICY,
    )


def _files(api: Contract) -> None:
    api.resource(
        collection="/api/v1/files",
        schema="File",
        write="FileRename",
        id_param="file_id",
        tag="Files",
        feature="files",
        singular="file",
        read_roles=BILLING + ["client"],
        write_roles=STAFF,
        read_scope="files:read",
        write_scope="files:write",
        create=False,
        update=False,
        include=True,
        csv=True,
        filters=["matter_id", "contact_id", "folder_id", "q", "trashed", "attorney_only", "category_id", "document_type_id", "library"],
        extra_access=SHARED,
    )
    api.add(
        "post",
        "/api/v1/files:bulk",
        operation_id="bulkFile",
        summary="Publish staged uploads as files in one batch",
        description=(
            "Each item names a staged upload; the batch carries no bytes and no storage key. Importer modules "
            "publish through this operation. upload_id values must be unique in the batch, and a repeat rejects "
            "it with nothing written. Publication is one transaction: every new file and first version is "
            "created, or none is. After the commit, each new version emits file.version_created. An upload that "
            "already has a file replays: the original file comes back and no event or grant is added. A failed "
            "item returns batch_rejected, leaves every upload staged, and emits no file.created and no "
            "file.version_created."
        ),
        tag="Files",
        features=["files", "file-uploads", "bulk"],
        roles=STAFF,
        scopes=["files:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["items"],
            "properties": {"items": {"type": "array", "minItems": 1, "items": {"$ref": "#/components/schemas/FileBulkItem"}}},
        },
        response_schema=_batch_result("File"),
        success="201",
        events=["file.created", "file.version_created"],
        error_codes=["batch_rejected"],
        extra_access={**FILE_ACCESS, **version_publication("bulk", "import"), "unique_upload_ids": True},
    )
    api.add(
        "get",
        "/api/v1/files/unassigned/{upload_id}",
        operation_id="reviewUnassignedFile",
        summary="Review an unassigned ingested file",
        description=(
            "Returns one file this module published with no matter; matter_id is null. The module can't set a "
            "matter, browse another module's unassigned files, or reuse another module's upload. Matching the "
            "file to a matter happens later, in Doc Tender review; this call never guesses one."
        ),
        tag="Files",
        features=["files", "file-uploads", "doc-tender"],
        roles=STAFF,
        scopes=["files:read"],
        response="File",
        include=True,
        extra_access={
            **FILE_ACCESS,
            "include_scope_pattern": "views:{module_id}.{view}:read",
            "unassigned_review": True,
            "assigns_matter": False,
        },
    )
    api.add(
        "post",
        "/api/v1/files/publication-grants",
        operation_id="issueFilePublicationGrant",
        summary="Issue a background file publication grant",
        description=(
            "Issues one grant, before the upload, to an installed module that already holds files:write. The "
            "grant names that module, one matter the module's service principal can reach, the source, the "
            "publication sequence, and an expiry. A matter outside that reach is "
            "not_found, and an admin role doesn't widen it. The grant gives no admin or firm-wide access. The "
            "core delivers background_file_authorization to the module in file.background_authorized, and "
            "createFileUpload through bulkFile then run under the grant with no viewer."
        ),
        tag="Files",
        features=["files", "file-uploads"],
        roles=STAFF,
        scopes=["files:write"],
        body="BackgroundFileGrantRequest",
        response="BackgroundFileAuthorization",
        success="201",
        events=["file.background_authorized"],
        error_codes=["scope_denied", "forbidden", "not_found"],
        extra_access={
            **FILE_ACCESS,
            "grant_issuance": "background_file_publication",
            "authorization_category": "service_principal_issuance",
            "event_read_scopes": ["files:write"],
            "grants_admin": False,
            "firmwide_bypass": False,
            "viewer_required": False,
            "task_grant_required": False,
            "existing_grant_authorizes_issuance": False,
        },
    )
    for method, path, op, summary, body, event, desc in (
        ("post", "/api/v1/files/{file_id}/rename", "renameFile", "Rename a file", "FileRename", "file.updated", "Changes the name only. The extension stays unless an editor save converts the file to DOCX. A person may rename a locked file; Doc Tender still can't replace that name."),
        ("post", "/api/v1/files/{file_id}/move", "moveFile", "Move a file between folders", "FileMove", "file.updated", "Changes the folder record. The bytes stay on the same storage key."),
        ("post", "/api/v1/files/{file_id}/status", "markFileStatus", "Mark a file status", "FileStatusWrite", "file.updated", "Sets draft, final, executed, filed, or received. A file the core takes in from a client or an outside party starts as received. A module service with approved files:write may mark its own published files on matters it can reach, and the signature module may mark its signed fee-agreement file executed."),
        ("post", "/api/v1/files/{file_id}/trash", "trashFile", "Trash a file", None, "file.trashed", "The file stays listed and restorable. A record file (record true) is refused with conflict for every caller, admins included."),
        ("post", "/api/v1/files/{file_id}/restore", "restoreFile", "Restore a file from trash", None, "file.updated", "Clears trashed_at."),
    ):
        api.add(
            method,
            path,
            operation_id=op,
            summary=summary,
            description=desc,
            tag="Files",
            features=["files"],
            roles=STAFF,
            scopes=["files:write"],
            body=body,
            response="File",
            events=[event],
            extra_access=FILE_ACCESS,
        )
    api.spec["paths"]["/api/v1/files/{file_id}/rename"]["post"]["x-togavsu-access"]["person_lock"] = PERSON_LOCK
    api.add(
        "patch",
        "/api/v1/files/{file_id}",
        operation_id="updateFileMetadata",
        summary="Update file metadata",
        description=(
            "Sets attorney_only, shared_with_client, category, document type, matter, or contact without adding a version. A "
            "person with files:write may change a field another person locked; Doc Tender and other automated "
            "actors get field_locked. Rename and move change the name and folder. The edit is audited. A caller who "
            "can't read an attorney-only file gets not_found. Moving the file to another matter "
            "needs access to both matters, and a flag in the request can't stand in for that check. A move to another "
            "matter sets shared_with_client to false, even when the request sets it to true. A record file "
            "can't move to another matter (conflict); one with no matter yet can be filed on one once. record "
            "itself isn't writable here."
        ),
        tag="Files",
        features=["files"],
        roles=STAFF,
        scopes=["files:write"],
        body="FileMetadataWrite",
        response="File",
        events=["file.updated"],
        extra_access={**FILE_ACCESS, "person_lock": PERSON_LOCK},
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/purge",
        operation_id="purgeFile",
        summary="Empty a file from the trash",
        description="Admin only, after the caller types the file name. The audit row stays. A module row that still points at the file blocks the purge with conflict and names the module. A record file (record true) is refused with conflict for every caller, admins included.",
        tag="Files",
        features=["files"],
        roles=ADMIN,
        scopes=["files:write"],
        body="FilePurge",
        success="204",
        response_content={},
        events=["file.purged"],
        error_codes=["confirm_name_mismatch", "conflict"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/versions",
        operation_id="listFileVersions",
        summary="List file versions",
        description=(
            "The file's versions, highest number last. Versions are never updated or deleted. A client gets the "
            "current version alone, with an empty note."
        ),
        tag="Files",
        features=["file-versions"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        response_schema=_page("FileVersion"),
        paginate=False,
        include=True,
        extra_access={**SHARED, "include_scope_pattern": "views:{module_id}.{view}:read"},
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/versions",
        operation_id="addFileVersion",
        summary="Add a file version from a finished upload",
        description=(
            "Attaches one staged upload as a new version in one transaction and marks the upload published. The "
            "upload must have status staged. No new file record is created. A failed attach leaves the upload "
            "staged. record in the body is ignored here; a record file's new version is refused with conflict "
            "for every caller, admins included."
        ),
        tag="Files",
        features=["file-versions", "file-uploads"],
        roles=STAFF,
        scopes=["files:write"],
        body="FileVersionWrite",
        response="FileVersion",
        success="201",
        events=["file.version_created"],
        extra_access={**FILE_ACCESS, **version_publication("new_version")},
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/history",
        operation_id="historyFile",
        summary="File edit and version history",
        description="Field edits and version saves for this file, newest first. Anyone at the firm who can read the file can read its history; a client is refused with forbidden. The admin audit log is separate. Attorney-only values are redacted. A caller who can't read an attorney-only file gets not_found.",
        tag="Files",
        features=["files", "edit-history"],
        roles=BILLING,
        scopes=["files:read"],
        response_schema=_page("FileHistoryEntry"),
        extra_access={**FILE_ACCESS, "accountant": SHARED["accountant"]},
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/links",
        operation_id="listFileLinks",
        summary="List typed file links",
        description="conversion_of, grouped_photo_source, and attachment links. A link shows only when the caller can read both files; the file's role rules and the attorney-only flag apply.",
        tag="Files",
        features=["files", "conversions"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        response_schema=_page("FileLink"),
        paginate=False,
        include=True,
        extra_access=SHARED,
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/links",
        operation_id="createFileLink",
        summary="Link an attachment",
        description=(
            "Creates a typed link from this file to to_file_id. The caller must be able to change this file and "
            "read the other; a missing or attorney-only file the caller can't see is not_found. Both "
            "files must be on the same matter, or both on none, or the call returns validation on to_file_id and "
            "writes nothing. A link never changes after it's created. The OpenAPI document allows only attachment "
            "here and names matter_mismatch for files on different matters; the running core also accepts "
            "conversion_of and grouped_photo_source, and sends validation."
        ),
        tag="Files",
        features=["files"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        body="FileLinkWrite",
        response="FileLink",
        success="201",
        events=["file.linked"],
        error_codes=["matter_mismatch", "validation_failed"],
        extra_access={
            **FILE_ACCESS,
            "client": "shared",
            "authorizes": "both_files",
            "relationship_immutable": True,
            "server_owned_relationships": ["conversion_of", "grouped_photo_source"],
            "access_cases": FILE_ACCESS_CASES + [
                {"from_visible": False, "to_visible": False, "result": "not_found"},
                {"from_visible": False, "to_visible": True, "result": "not_found"},
                {"from_visible": True, "to_visible": False, "result": "not_found"},
                {"from_visible": True, "to_visible": True, "same_matter": False, "result": "matter_mismatch"},
                {"from_visible": True, "to_visible": True, "same_matter": True, "relationship": "attachment", "result": "allowed"},
                {"relationship": "conversion_of", "result": "validation_failed"},
            ],
        },
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/versions/{version_id}/download",
        operation_id="downloadFileVersion",
        summary="Download a file version",
        description=(
            "Checks the SHA-256 before the bytes leave the core; a mismatch fails the read and emails the admins. "
            "A quarantined version needs confirm=true. The download is written to the audit log and the case "
            "timeline, and a client download is highlighted. For a client, any version but the current one is "
            "not_found, except the one an invoice sent to them names as its document of record."
        ),
        tag="Files",
        features=["file-versions", "quarantine"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        query=["disposition", "confirm"],
        response_content={"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
        events=["file.downloaded"],
        error_codes=["quarantine_confirmation_required"],
        extra_access={**SHARED, **FILE_DOWNLOAD},
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/share-link",
        operation_id="getFileShareLink",
        summary="Get a file share link",
        description=(
            "Returns url and expires_at: a short-lived address that serves this file's current version once, with "
            "no sign-in, so a module can hand a picture or PDF to an outside service such as a texting provider. "
            "Needs files:read and files:share. The caller must be able to read the file: role and attorney-only "
            "rules apply, and a hidden file answers not_found. A trashed or quarantined file can't be shared. "
            "The link stops working after files.share_link_minutes (60 by default) or after its first use. "
            "Togavsu keeps only a hash of it; the address shows in this response and nowhere else, so it never "
            "appears in the audit log, events or another response. Returns the code validation on the firm domain "
            "when the install has no domain set."
        ),
        tag="Files",
        features=["file-share-links"],
        roles=STAFF,
        scopes=["files:read", "files:share"],
        response="FileShareLink",
        error_codes=["validation"],
        extra_access={**FILE_ACCESS, "module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "get",
        "/share/f/{share_token}",
        operation_id="downloadFileShareLink",
        summary="Open a file share link",
        description=(
            "The address from getFileShareLink is the credential. The first request within "
            "files.share_link_minutes returns the file's current version. Later requests, and any request after "
            "the time runs out, return 410 gone. An address Togavsu never made returns not_found. The file is "
            "checked again for the person or module that made the link, so a file trashed, quarantined or no longer readable "
            "since then isn't served. A HEAD request gets the same headers with no body and doesn't use the link. "
            "The file goes out like a signed-in download: a plain preview type (PDF, raster image, audio, video, "
            "plain text) opens inline, and anything else, HTML and SVG included, is an attachment with "
            "Content-Security-Policy sandbox; default-src 'none'. Every answer has nosniff. The bytes are checked "
            "against the version's SHA-256 as they stream, and a failed check breaks the transfer."
        ),
        tag="Files",
        features=["file-share-links"],
        roles=None,
        scopes=[],
        public=True,
        response_content={"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
        events=["file.downloaded"],
        error_codes=["gone"],
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/versions/{version_id}/restore",
        operation_id="restoreFileVersion",
        summary="Restore an older version",
        description="Copies the chosen version forward as a new version. The old version stays. A record file (record true) is refused with conflict for every caller, admins included.",
        tag="Files",
        features=["file-versions"],
        roles=STAFF,
        scopes=["files:write"],
        response="FileVersion",
        success="201",
        events=["file.version_created"],
        extra_access={**FILE_ACCESS, **version_publication("copy")},
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/versions/{version_id}/quarantine",
        operation_id="quarantineFileVersion",
        summary="Set the quarantine flag",
        description=(
            "A module with files:write marks a version quarantined. The version stays visible and downloads only "
            "after confirmation. A missing file is not_found. The OpenAPI document also describes a "
            "scan grant, delivered with file.version_created, that lets a scanner call this with no viewer; the "
            "running core doesn't issue it."
        ),
        tag="Files",
        features=["quarantine"],
        roles=STAFF,
        scopes=["files:write"],
        body="QuarantineWrite",
        response="FileVersion",
        events=["file.quarantine_changed"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/renditions",
        operation_id="listFileRenditions",
        summary="List renditions",
        description="Markdown copies, PDF previews, and grouped PDFs for the file. A client gets only those made from the current version.",
        tag="Files",
        features=["file-renditions"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        query=["kind"],
        response_schema=_page("FileRendition"),
        paginate=False,
        include=True,
        extra_access=SHARED,
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/renditions/{rendition_id}",
        operation_id="downloadFileRendition",
        summary="Download a rendition",
        description=(
            "Returns the rendition bytes: the Markdown copy, the PDF preview, or the grouped PDF. The Markdown "
            "copy is named after the file with .md. The download is written to the audit log and the case "
            "timeline, and a client download is highlighted. The file's role rules and the attorney-only flag apply. A "
            "rendition of a quarantined version needs confirm=true. For a client, one made from an older version "
            "is not_found."
        ),
        tag="Files",
        features=["file-renditions"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        query=["confirm"],
        response_content={"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
        events=["file.downloaded"],
        error_codes=["quarantine_confirmation_required"],
        extra_access={**SHARED, **FILE_DOWNLOAD},
    )
    api.add(
        "post",
        "/api/v1/file-uploads",
        operation_id="createFileUpload",
        summary="Start a chunked upload",
        description="Returns the chunk size and the next offset. After a dropped connection, call getFileUpload and PUT the next chunk.",
        tag="Files",
        features=["file-uploads"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        body="FileUploadWrite",
        response="FileUpload",
        success="201",
        error_codes=["payload_too_large"],
        extra_access={
            **MATTER,
            "client": "shared",
            "access_cases": [
                {"role": "client", "matter": "own_shared", "result": "allowed"},
                {"role": "client", "matter": "other_client", "result": "not_found"},
            ],
        },
    )
    api.add(
        "get",
        "/api/v1/file-uploads/{upload_id}",
        operation_id="getFileUpload",
        summary="Resume an upload",
        description=(
            "Returns the caller's upload with next_offset, so a dropped connection can pick up where it stopped. "
            "owner_user_id is the caller. Another client's upload is not_found."
        ),
        tag="Files",
        features=["file-uploads"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        response="FileUpload",
        extra_access={
            "client": "own",
            "owner": "self",
            "access_cases": [
                {"role": "client", "owner": "self", "result": "allowed"},
                {"role": "client", "owner": "other_client", "result": "not_found"},
            ],
        },
    )
    api.add(
        "put",
        "/api/v1/file-uploads/{upload_id}",
        operation_id="putFileChunk",
        summary="Write an upload chunk",
        description=(
            "The body is application/octet-stream, and Content-Range sets the offset. Chunks are the configured "
            "size, 8 MB by default. A resumed upload sends the next_offset from getFileUpload. Another client's "
            "upload is not_found."
        ),
        tag="Files",
        features=["file-uploads"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        extra_parameters=[
            {
                "name": "Content-Range",
                "in": "header",
                "required": True,
                "schema": {"type": "string"},
                "description": "bytes start-end/total",
            }
        ],
        request_content={
            "application/octet-stream": {
                "schema": {"type": "string", "contentMediaType": "application/octet-stream"}
            }
        },
        response="FileUpload",
        extra_access={
            "client": "own",
            "owner": "self",
            "access_cases": [
                {"role": "client", "owner": "self", "result": "allowed"},
                {"role": "client", "owner": "other_client", "result": "not_found"},
            ],
        },
    )
    api.add(
        "post",
        "/api/v1/file-uploads/{upload_id}/complete",
        operation_id="completeFileUpload",
        summary="Stage a completed upload",
        description=(
            "Checks the SHA-256 and stores the encrypted bytes with status staged. If the upload declared a "
            "SHA-256 and the bytes hash to something else, the call returns 409 conflict and the upload resets to "
            "byte 0; send the bytes again. No file, version, or Doc Tender job exists yet. publishFile, "
            "addFileVersion, or bulkFile publishes the staged upload in a later transaction, and that publish "
            "reports a matching hash already on the matter. This call emits no event."
        ),
        tag="Files",
        features=["file-uploads"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        response="FileUpload",
        success="200",
        extra_access={
            **MATTER,
            "client": "shared",
            "owner": "self",
            "access_cases": [
                {"role": "client", "owner": "self", "matter": "own_shared", "result": "allowed"},
                {"role": "client", "owner": "other_client", "result": "not_found"},
                {"role": "client", "matter": "other_client", "result": "not_found"},
            ],
        },
    )
    api.add(
        "post",
        "/api/v1/files",
        operation_id="publishFile",
        summary="Publish a staged upload as a file",
        description=(
            "Creates the file and its first version from one staged upload in one transaction, then marks the "
            "upload published. Run completeFileUpload first. A failed publish leaves the upload staged, creates "
            "no file, and emits nothing. After the commit, the new version emits file.version_created. record true "
            "keeps the file as a record: only this publish sets it, nothing clears it, and its content, trash state "
            "and matter can't change afterwards. A client portal user can't set record true; that publish is refused with 403."
        ),
        tag="Files",
        features=["files", "file-uploads"],
        roles=STAFF + ["client"],
        scopes=["files:write"],
        body="FileBulkItem",
        response="File",
        success="201",
        events=["file.created", "file.version_created"],
        extra_access={
            **FILE_ACCESS,
            **version_publication("upload"),
            "client": "shared",
            "owner": "self",
            "access_cases": FILE_ACCESS_CASES + [
                {"role": "client", "owner": "self", "matter": "own_shared", "result": "allowed"},
                {"role": "client", "owner": "other_client", "result": "not_found"},
                {"role": "client", "matter": "other_client", "result": "not_found"},
            ],
        },
    )
    api.add(
        "post",
        "/api/v1/file-archives",
        operation_id="createFileArchive",
        summary="Download a zip of files",
        description=(
            "Zips a folder, a file_ids selection, or entries (a version or rendition with a checked relative "
            "path). Each included file is written to the audit log and the case timeline as file.downloaded, and "
            "a client download is highlighted. If any selected version is quarantined and confirm_quarantine "
            "isn't true, the call returns quarantine_confirmation_required and no zip. Every entry is checked as "
            "the viewer before the first byte, and one hidden entry makes the whole archive not_found. "
            "Credentials, the context token included, are checked once at the start, and the response finishes "
            "streaming even if the token expires midway. This call takes no Idempotency-Key: a repeat builds the "
            "zip again."
        ),
        tag="Files",
        features=["files"],
        roles=BILLING + ["client"],
        scopes=["files:read"],
        body="FileArchiveRequest",
        idempotency_key=False,
        response_content={"application/zip": {"schema": {"type": "string", "contentMediaType": "application/zip"}}},
        events=["file.downloaded"],
        error_codes=["quarantine_confirmation_required"],
        extra_access={
            **SHARED,
            **FILE_DOWNLOAD,
            "archive_cases": [
                {"confirm_quarantine": False, "contains_quarantined": True, "result": "quarantine_confirmation_required"},
                {"confirm_quarantine": True, "contains_quarantined": True, "result": "allowed"},
            ],
        },
    )
    api.resource(
        collection="/api/v1/folders",
        schema="Folder",
        id_param="folder_id",
        tag="Files",
        feature="folders",
        singular="folder",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="files:read",
        write_scope="files:write",
        filters=["matter_id"],
        events={"created": "folder.created", "updated": "folder.updated", "deleted": "folder.deleted"},
        delete=True,
        include=True,
        extra_access=MATTER,
        paginate=False,
    )
    api.spec["paths"]["/api/v1/folders/{folder_id}"]["delete"]["description"] = (
        "Deletes a folder that holds no files. A folder with any file that hasn't been purged returns conflict; "
        "move the files out first. The deletion is audited. The OpenAPI document lists a folder.deleted event, "
        "which the running core doesn't emit."
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/lock",
        operation_id="acquireEditLock",
        summary="Take an edit lock",
        description="One editor at a time. A lock someone else holds returns edit_lock_held with the holder.",
        tag="Editor",
        features=["edit-locks", "editor"],
        roles=STAFF,
        scopes=["files:write"],
        response="EditLock",
        error_codes=["edit_lock_held"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/lock/renew",
        operation_id="renewEditLock",
        summary="Renew an edit lock",
        description="Keeps the lock while the editor is open. A lock lapses after the editor.lock_timeout setting, 5 minutes by default.",
        tag="Editor",
        features=["edit-locks"],
        roles=STAFF,
        scopes=["files:write"],
        response="EditLock",
        extra_access=FILE_ACCESS,
    )
    api.add(
        "delete",
        "/api/v1/files/{file_id}/lock",
        operation_id="releaseEditLock",
        summary="Release an edit lock",
        description="The holder releases the lock. An admin can release anyone's lock, and that release is audited.",
        tag="Editor",
        features=["edit-locks"],
        roles=STAFF,
        scopes=["files:write"],
        success="204",
        response_content={},
        events=["file.lock_released"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/editor",
        operation_id="getEditor",
        summary="Pinned LawCraft commit",
        description="The LawCraft commit this build runs, 6cf372f75e1fcd95bf190b72827eb41bd2ab4f90. Read only; no setting changes it.",
        tag="Editor",
        features=["editor"],
        roles=FIRM,
        scopes=["files:read"],
        response="EditorInfo",
    )
    api.add(
        "get",
        "/api/v1/editor/commands",
        operation_id="listEditorCommands",
        summary="List allowed editor commands",
        description="Commands a headless run may execute. Nothing that touches the file system or the network is on the list.",
        tag="Editor",
        features=["editor-runs"],
        roles=STAFF,
        scopes=["editor:run"],
        response_schema=_page("EditorCommand"),
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/editor-runs",
        operation_id="runEditor",
        summary="Run editor commands",
        description="Runs the command list on the current version and saves a new version or a new file. A file system or network command returns command_refused. The run is sandboxed and audited.",
        tag="Editor",
        features=["editor-runs"],
        roles=STAFF,
        scopes=["editor:run"],
        body="EditorRun",
        response="EditorRunResult",
        success="201",
        events=["file.version_created"],
        error_codes=["command_refused"],
        extra_access={**FILE_ACCESS, **version_publication("editor")},
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/conversions",
        operation_id="convertFile",
        summary="Convert a file",
        description=(
            "Creates a new file in the requested format and a conversion_of link to the source, and returns both. "
            "The new file's first version emits file.version_created after the commit. A failed conversion writes "
            "no file and emits nothing. A caller who can't read an attorney-only source gets not_found."
        ),
        tag="Editor",
        features=["conversions"],
        roles=STAFF,
        scopes=["editor:run"],
        body="Conversion",
        response="ConversionResult",
        success="201",
        events=["file.created", "file.version_created"],
        extra_access={**FILE_ACCESS, **version_publication("conversion")},
    )
    api.add(
        "post",
        "/api/v1/matters/{matter_id}/pleadings",
        operation_id="createPleading",
        summary="Start a new pleading",
        description=(
            "Does what New pleading on a matter does. It writes a new DOCX from LawCraft's New Pleading "
            "skeleton and saves it in the matter's Pleadings folder, or at the top of the matter's files when "
            "there is no such folder. The caption comes from the matter: its court, county, case number, client "
            "parties, and opposing parties. The firm block comes from the firm profile and the matter's lead "
            "attorney. type is motion, notice, answer, or petition, and title is required. A missing client party, "
            "opposing party, county, case number (a petition may go without one), or firm profile detail returns "
            "validation with the step to fix it. A caller whose role doesn't reach the matter, or a matter that doesn't "
            "exist, gets not_found. The new file's first version emits file.version_created after the commit. "
            "The same Idempotency-Key and body return the first file again and make no second one."
        ),
        tag="Editor",
        features=["editor-runs"],
        roles=STAFF,
        scopes=["editor:run"],
        body="PleadingCreate",
        response="File",
        success="201",
        events=["file.version_created"],
        extra_access={**MATTER, **version_publication("pleading")},
    )
    api.resource(
        collection="/api/v1/court-profiles",
        schema="CourtProfile",
        id_param="court_profile_id",
        tag="Editor",
        feature="court-profiles",
        singular="court profile",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="files:read",
        write_scope="files:write",
        include=True,
        events={"created": "court_profile.created", "updated": "court_profile.updated"},
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/court-profiles/{court_profile_id}/verify",
        operation_id="verifyCourtProfile",
        summary="Verify a court profile",
        description="A person approves a profile, including one an agent created.",
        tag="Editor",
        features=["court-profiles"],
        roles=STAFF,
        scopes=["files:write"],
        response="CourtProfile",
        events=["court_profile.verified"],
    )
    api.resource(
        collection="/api/v1/storage-backends",
        schema="StorageBackend",
        id_param="storage_backend_id",
        tag="Storage",
        feature="storage-backends",
        singular="storage backend",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="files:write",
        write_scope="files:write",
        events={"created": "storage_backend.created", "updated": "storage_backend.updated"},
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/storage-backends/{storage_backend_id}/test",
        operation_id="testStorageBackend",
        summary="Test a storage backend",
        description="Runs the adapter health check.",
        tag="Storage",
        features=["storage-backends"],
        roles=ADMIN,
        scopes=["files:write"],
        response="StorageBackend",
    )
    api.resource(
        collection="/api/v1/storage-moves",
        schema="StorageMove",
        id_param="storage_move_id",
        tag="Storage",
        feature="storage-moves",
        singular="storage move",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="files:read",
        write_scope="files:write",
        update=False,
        events={"created": "storage_move.started"},
        paginate=False,
    )
    storage_move = api.spec["paths"]["/api/v1/storage-moves"]["post"]
    storage_move["description"] = (
        storage_move["description"].rstrip()
        + " scope matter needs matter_id, and the matter must exist before any byte is copied; a missing "
          "matter gets not_found and the move doesn't start. scope all copies the whole "
          "firm."
    )
    storage_move["x-togavsu-access"].update(
        {
            "authorize_before": "external_effect",
            "external_effects": ["byte_copy"],
            "matter_id": "required_when_scope_matter",
        }
    )
    api.add(
        "post",
        "/api/v1/storage-moves/{storage_move_id}/confirm",
        operation_id="confirmStorageMove",
        summary="Confirm a storage move",
        description=(
            "Deletes the old copies only after the move has checked every SHA-256 and an admin confirms. A "
            "matter-scoped move checks the matter again first; a missing matter gets not_found and nothing is "
            "deleted."
        ),
        extra_access={
            "authorize_before": "external_effect",
            "external_effects": ["byte_delete"],
        },
        tag="Storage",
        features=["storage-moves"],
        roles=ADMIN,
        scopes=["files:write"],
        response="StorageMove",
        events=["storage_move.confirmed"],
    )


def _doc_tender(api: Contract) -> None:
    api.add(
        "get",
        "/api/v1/doc-tender/jobs",
        operation_id="listDocTenderJobs",
        summary="List Doc Tender jobs",
        description="One job per file version. Closed-matter files are not_processed_matter_closed.",
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response_schema=_page("DocTenderJob"),
        paginate=True,
        include=True,
        query=["matter_id", "status"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/doc-tender/jobs/{job_id}",
        operation_id="getDocTenderJob",
        summary="Get a Doc Tender job",
        description="Status, stage, attempts, and the last error. Labels and citations come from getDocTenderResult.",
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response="DocTenderJob",
        include=True,
        extra_access=FILE_ACCESS,
    )
    api.add(
        "post",
        "/api/v1/doc-tender/jobs/{job_id}/retry",
        operation_id="retryDocTenderJob",
        summary="Retry a Doc Tender job",
        description=(
            "Queues another attempt and emits doc_tender.retry_scheduled. Steps that passed aren't redone, and a "
            "person-locked name, category, matter, or grouping is left alone. doc_tender.published fires only "
            "when a later transaction stores checked results, so a retry that fails emits none."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:write"],
        response="DocTenderJob",
        events=["doc_tender.retry_scheduled"],
        extra_access={
            **FILE_ACCESS,
            "doc_tender_retry": {
                "on_accept": "doc_tender.retry_scheduled",
                "on_later_failure": [],
                "published_event": "doc_tender.published",
                "published_on": "checked_results_transaction",
            },
        },
    )
    api.resource(
        collection="/api/v1/doc-tender/exceptions",
        schema="DocTenderException",
        write="DocTenderResolve",
        id_param="exception_id",
        tag="Doc Tender",
        feature="doc-tender",
        singular="Doc Tender exception",
        read_roles=STAFF,
        write_roles=STAFF,
        read_scope="doc_tender:read",
        write_scope="doc_tender:write",
        create=False,
        update=False,
        include=True,
        filters=["status", "kind"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "post",
        "/api/v1/doc-tender/exceptions/{exception_id}/resolve",
        operation_id="resolveDocTenderException",
        summary="Resolve a Doc Tender exception",
        description="Accept, correct, assign matter, retry, or keep. Correct and assign lock the fields the person set. The file's role rules apply.",
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:write"],
        body="DocTenderResolve",
        response="DocTenderException",
        events=["doc_tender.exception_resolved"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/doc-tender-result",
        operation_id="getDocTenderResult",
        summary="Read a published Doc Tender result",
        description=(
            "The published summary, name parts, category, and critical fields. "
            "Each field has a confidence and a page or timestamp citation. "
            "The file's role rules and attorney-only flag apply. A file with no published result is not_found."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response="DocTenderResult",
        include=True,
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/files/{file_id}/doc-tender-status",
        operation_id="getDocTenderStatus",
        summary="Read a file's Doc Tender status",
        description=(
            "The newest job's status and its Files-tab label, with the file's open or kept review flags. A file "
            "in a closed matter reads Not processed (matter closed). The file's role rules and attorney-only "
            "flag apply, so a file the caller can't read is not_found."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response="DocTenderFileStatus",
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/doc-tender/summaries",
        operation_id="getDocTenderSummaries",
        summary="Read Doc Tender summaries for files",
        description=(
            "The newest Doc Tender summary of each named file, for the summary popup on file links and for agents. "
            "Name up to api.max_page_size files (default 200) with file_id, repeated or comma separated. "
            "Each file's role rules and attorney-only flag apply: a file the caller cannot read, "
            "and a file with no summary yet, is left out of data."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["data"],
            "properties": {
                "data": {
                    "type": "array",
                    "items": {
                        "type": "object",
                        "additionalProperties": False,
                        "required": ["file_id", "summary"],
                        "properties": {
                            "file_id": {"$ref": "#/components/schemas/Uuid"},
                            "summary": {"type": "string", "description": "Three to five sentences, 600 characters at most."},
                        },
                    },
                }
            },
        },
        extra_parameters=[
            {
                "name": "file_id",
                "in": "query",
                "required": False,
                "style": "form",
                "explode": True,
                "schema": {"type": "array", "items": {"type": "string"}},
                "description": "File ids, repeated or comma separated; at most api.max_page_size (default 200).",
            }
        ],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/doc-tender-reprocess",
        operation_id="reprocessDocTenderFile",
        summary="Reprocess a file with Doc Tender",
        description=(
            "A person asks Doc Tender to process the file's current version again and gets the queued job; emits "
            "doc_tender.retry_scheduled. A person-locked name, category, matter, or grouping is left alone. A "
            "file in a closed matter is stored as not_processed_matter_closed and makes no model call. The file's "
            "role rules and attorney-only flag apply, so a file the caller can't read is not_found."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:write"],
        response="DocTenderJob",
        success="202",
        events=["doc_tender.retry_scheduled"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "post",
        "/api/v1/files/{file_id}/doc-tender-rerun",
        operation_id="rerunDocTenderFile",
        summary="Re-run naming and category",
        description=(
            "A person asks Doc Tender to name and categorize the file's current version again and gets the queued job; emits doc_tender.retry_scheduled. "
            "The file's earlier reads are kept, so only the label and category steps run; a version with no published job is processed in full. "
            "The new name and category may replace Doc Tender's own earlier ones; a person-locked name, category, matter, or grouping is left alone. "
            "A file in a closed matter is refused. "
            "The file's role rules and attorney-only flag apply: a file the caller cannot read is not_found."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:write"],
        response="DocTenderJob",
        success="202",
        events=["doc_tender.retry_scheduled"],
        extra_access=FILE_ACCESS,
    )
    api.add(
        "get",
        "/api/v1/doc-tender/model-choices",
        operation_id="getDocTenderModelChoices",
        summary="Doc Tender model choices",
        description=(
            "The models the AI tab offers for each Doc Tender task, keyed by task. "
            "Every task, labeling and categorizing included, can use a local endpoint."
        ),
        tag="Doc Tender",
        features=["doc-tender"],
        roles=ADMIN,
        scopes=["doc_tender:read"],
        response="DocTenderModelChoices",
    )
    api.resource(
        collection="/api/v1/doc-tender/categories",
        schema="DocCategory",
        id_param="category_id",
        tag="Doc Tender",
        feature="doc-tender",
        singular="Doc Tender category",
        plural="Doc Tender categories",
        read_roles=STAFF,
        write_roles=ADMIN,
        read_scope="doc_tender:read",
        write_scope="doc_tender:write",
        include=True,
        filters=["active"],
        events={"created": "doc_tender.category_updated", "updated": "doc_tender.category_updated"},
        paginate=False,
    )
    api.resource(
        collection="/api/v1/doc-tender/document-types",
        schema="DocumentType",
        id_param="document_type_id",
        tag="Doc Tender",
        feature="doc-tender",
        singular="document type",
        read_roles=STAFF,
        write_roles=ADMIN,
        read_scope="doc_tender:read",
        write_scope="doc_tender:write",
        filters=["active"],
        events={"created": "doc_tender.document_type_updated", "updated": "doc_tender.document_type_updated"},
        paginate=False,
    )
    api.add(
        "get",
        "/api/v1/doc-tender/naming",
        operation_id="getDocTenderNaming",
        summary="Get the naming pattern",
        description="Reads the doctender.naming_pattern setting.",
        tag="Doc Tender",
        features=["doc-tender"],
        roles=STAFF,
        scopes=["doc_tender:read"],
        response="NamingPattern",
    )
    api.add(
        "put",
        "/api/v1/doc-tender/naming",
        operation_id="putDocTenderNaming",
        summary="Set the naming pattern",
        description="Admin only. Saves the doctender.naming_pattern setting, and the next file uses it. A pattern with a status token or an unknown token returns validation on pattern, and the saved pattern stays.",
        tag="Doc Tender",
        features=["doc-tender"],
        roles=ADMIN,
        scopes=["doc_tender:write"],
        body="NamingPattern",
        response="NamingPattern",
        events=["setting.updated"],
    )


def _shell(api: Contract) -> None:
    api.add(
        "get",
        "/api/v1/search",
        operation_id="search",
        summary="Search",
        description=(
            "Staff search across matters, people, invoices, and files, plus module scopes the core merges in. "
            "The API needs q of at least search.min_chars characters (2 by default) and returns validation on q "
            "otherwise. scope defaults to all. Roles and "
            "attorney-only fields apply in every scope, and clients get forbidden. An invoice hit opens "
            "/billing/invoices/{invoice_id}. The Files and All scopes search file names and saved Markdown "
            "through the files service and are offered to staff roles only. A matter file hit opens "
            "/practice/matters/{matter_id}/files?q= plus the URL query-escaped file name. A file with no "
            "matter opens its current version at "
            "/api/v1/files/{file_id}/versions/{version_id}/download?disposition=inline, and the hit is "
            "omitted if that version is missing or quarantined. Search keeps reading matches the caller can "
            "see until the scope's hit limit is full or the matches run out. Opening a file hit takes no edit "
            "lock."
        ),
        tag="Shell",
        features=["search"],
        roles=STAFF,
        scopes=["search:use"],
        query=["q", "scope"],
        required_query=["q"],
        response="SearchResponse",
        extra_access={**MATTER, "client": "deny"},
    )
    api.add(
        "get",
        "/api/v1/nav/client-context",
        operation_id="getClientNavContext",
        summary="Client portal navigation",
        description=(
            "Lists {module_id, tab_id, title} for every enabled module's client tabs with nav true. Client role "
            "only; staff, attorney, accountant, and admin callers get forbidden."
        ),
        tag="Shell",
        features=["nav", "client-portal"],
        roles=["client"],
        scopes=["profile:read"],
        response="ClientNavContext",
        extra_access={**VIEWER, "client": "own"},
    )
    api.add(
        "get",
        "/api/v1/portal/links",
        operation_id="getPortalLink",
        summary="Get a client portal address",
        description=(
            "CORE-42. Returns the client portal address for one record so a module that texts or emails a client "
            "never builds one. kind invoice gives the address the core's invoice email carries, "
            "https://{firm host}/portal/client-portal/invoices?invoice_id={id}; it needs the client portal module "
            "turned on. kind plan gives /portal/plans/{id} and kind payment_method gives /portal/plans/{id}/method "
            "on the same host. kind signature takes a signature request id (signature_request_id in "
            "signature.request.v1) and gives /portal/signatures/{id}, a core page that needs the portal sign-in, "
            "checks that the signed-in client is a signer on that request and only then opens the signing "
            "module's sign tab, which opens DocuSeal for that signer; a client who isn't a signer, or a request "
            "that is finished, declined, voided or expired, gets a plain page that says so. For an invoice or a "
            "signature request the caller must be able to read it; a signature request is read "
            "through lawpay-docuseal's signature_requests view and the file each row is keyed to, and one the "
            "caller can't read is not_found. A plan or "
            "payment_method link is checked against a plan record only once the payment plan work registers its "
            "check; until then any well-formed id gets an address. A bad id or kind returns the code validation. "
            "Every address needs "
            "the client to sign in; none signs anyone in. 409 when the firm's host isn't set or, for an invoice, "
            "the client portal module is off, or, for a signature request, lawpay-docuseal is off. invoices:read "
            "covers every kind because the address carries no record data."
        ),
        tag="Modules",
        features=["client-portal", "modules"],
        roles=STAFF,
        scopes=["invoices:read"],
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["kind", "id", "url"],
            "properties": {
                "kind": {"type": "string", "enum": ["invoice", "plan", "payment_method", "signature"]},
                "id": {"$ref": "#/components/schemas/Uuid"},
                "url": {"type": "string", "format": "uri", "description": "Absolute https address on the firm's host."},
            },
        },
        error_codes=["forbidden", "scope_denied", "not_found", "validation", "conflict"],
        extra_parameters=[
            {"name": "kind", "in": "query", "required": True, "schema": {"type": "string", "enum": ["invoice", "plan", "payment_method", "signature"]}, "description": "The record the address is for."},
            {"name": "id", "in": "query", "required": True, "schema": {"$ref": "#/components/schemas/Uuid"}, "description": "The invoice, payment plan or signature request id."},
        ],
        extra_access={**MATTER, "module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "get",
        "/api/v1/nav/context",
        operation_id="getNavContext",
        summary="Sidebar context",
        description=(
            "Admin flag, firm short name and label, installed modules, badge counts, and the entries this user's "
            "role can see. Each badge counts only records the viewer can read: attorney-only records drop out for a role that can't "
            "read them. Hiding an entry here is display only; each route still runs its own access check."
        ),
        tag="Shell",
        features=["nav"],
        roles=FIRM,
        scopes=["profile:read"],
        response="NavContext",
        extra_access={
            "access_inherits": "underlying_record",
            "badge_counts": {
                "source": "viewer_authorized_records",
                "filter_before": "count",
                "attorney_only": "excluded",
            },
        },
    )
    api.resource(
        collection="/api/v1/notifications",
        schema="Notification",
        id_param="notification_id",
        tag="Shell",
        feature="notifications",
        singular="notification",
        read_roles=ANY,
        write_roles=STAFF,
        read_scope="notifications:read",
        write_scope="notifications:write",
        update=False,
        filters=["read"],
        delete=True,
        events={"created": "notification.created", "deleted": "notification.deleted"},
        extra_access=NOTIFICATION_RECIPIENT,
    )
    api.spec["paths"]["/api/v1/notifications/{notification_id}"]["delete"]["description"] = (
        "Dismisses a native Pasu notice without removing its history or firm events. "
        "Deletes an ordinary notice from the caller's list. Only the recipient can dismiss or delete."
    )
    created = api.spec["paths"]["/api/v1/notifications"]["post"]
    for key in ("owner", "recipient", "roles_bound", "filter_before", "admin_sees_others"):
        created["x-togavsu-access"].pop(key, None)
    created["x-togavsu-access"]["creation_separate"] = True
    created["x-togavsu-access"]["recipient"] = "named_on_create"
    created["summary"] = "Create notifications for resolved recipients"
    created["description"] = (
        "Resolves recipients from user_id, audience, or recipient_roles (service call only) and drops users who "
        "can't read the matter. Each remaining recipient gets one notification, and an email too where their "
        "preference has email on. Returns {created, notification_ids}."
    )
    created["responses"]["201"]["content"]["application/json"]["schema"] = {"$ref": "#/components/schemas/CreateNotificationResult"}
    api.add(
        "post",
        "/api/v1/notifications/{notification_id}/read",
        operation_id="markNotificationRead",
        summary="Mark a notification read",
        description="The caller can mark only their own notifications. The first acknowledgement of a Pasu notice appends a notification.read event to firm history. Changing the live task does not remove the notice.",
        tag="Shell",
        features=["notifications"],
        roles=ANY,
        scopes=["notifications:write"],
        response="Notification",
        events=["notification.read"],
        extra_access={**NOTIFICATION_RECIPIENT, "event_read_scopes": []},
    )
    api.add(
        "post",
        "/api/v1/notifications:read-all",
        operation_id="markAllNotificationsRead",
        summary="Mark all notifications read",
        description="Clears the caller's unread count. The count covers only authorized owned rows, filtered before paging. Each changed Pasu notice emits one recipient-only notification.read event. Within the configured idempotency retention period, a replay does not acknowledge notices that arrived after the original request. A keyed request accepts no more than 200 visible unread notices; an over-limit request does not change any notice. Unkeyed mark-all is unchanged.",
        tag="Shell",
        features=["notifications"],
        roles=ANY,
        scopes=["notifications:write"],
        success="204",
        response_content={},
        events=["notification.read"],
        extra_access={**NOTIFICATION_RECIPIENT, "event_read_scopes": []},
    )
    api.add(
        "get",
        "/api/v1/widgets",
        operation_id="listWidgets",
        summary="List widgets the caller can place",
        description="Core widgets the role can read, plus approved module widgets. Each item names a click-through target.",
        tag="Shell",
        features=["widgets"],
        roles=FIRM,
        scopes=["layouts:read"],
        response_schema=_page("WidgetCatalogItem"),
        paginate=True,
    )
    for widget_id, roles, scope, feature in (
        ("my-time", STAFF, "time:read", "time-entries"),
        ("running-timer", STAFF, "time:read", "timers"),
        ("unbilled", BILLING, "time:read", "time-entries"),
        ("my-open-matters", STAFF, "matters:read", "matters"),
        ("upcoming-deadlines", STAFF, "deadlines:read", "deadlines"),
        ("todays-calendar", STAFF, "calendar:read", "calendar"),
        ("trust-alerts", BILLING, "trust:read", "trust-flags"),
        ("replenishment-requests", BILLING, "trust:read", "trust-replenishment"),
        ("ar-aging", BILLING, "reports:read", "reports"),
        ("recent-activity", STAFF, "events:read", "activity"),
        ("pending-conflict-checks", STAFF, "conflicts:read", "conflicts"),
        ("module-alerts", ADMIN, "modules:read", "modules"),
    ):
        api.add(
            "get",
            f"/api/v1/widgets/{widget_id}",
            operation_id="widget" + "".join(part.title() for part in widget_id.split("-")),
            summary={"my-time": "My time today and this week", "running-timer": "Running timer", "unbilled": "Unbilled time", "my-open-matters": "My open matters", "upcoming-deadlines": "Upcoming deadlines", "todays-calendar": "Today's calendar", "trust-alerts": "Trust alerts", "replenishment-requests": "Replenishment requests", "ar-aging": "AR aging", "recent-activity": "Recent activity", "pending-conflict-checks": "Pending conflict checks", "module-alerts": "Module alerts"}[widget_id] + " widget",
            description=(
                "Returns the widget rows and the title's link target. The target's query matches the filters behind "
                "the rows."
                + (" The date range matches the deadlines page." if widget_id == "upcoming-deadlines" else "")
            ),
            tag="Shell",
            features=["widgets", feature],
            roles=roles,
            scopes=[scope],
            query=["from_date", "to_date", "matter_id"],
            response="Widget",
            extra_access=MATTER,
        )
    api.add(
        "get",
        "/api/v1/me/layout",
        operation_id="getCurrentLayout",
        summary="Get the working layout",
        description="The user's working layout of one page: home, or the page that page= names. Widgets and panels the user can no longer see drop out when the layout loads. Away from home, a user with no working layout gets their default setup for that page; with no default, they get the page's standard layout.",
        query=["page"],
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:read"],
        response="HomeLayout",
    )
    api.add(
        "put",
        "/api/v1/me/layout",
        operation_id="putCurrentLayout",
        summary="Save the working layout",
        description="Saves show, hide, move, and resize. The working layout isn't a named layout and doesn't count toward the cap.",
        query=["page"],
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:write"],
        body="HomeLayoutWrite",
        response="HomeLayout",
    )
    api.resource(
        collection="/api/v1/me/layouts",
        schema="HomeLayout",
        id_param="layout_id",
        tag="Shell",
        feature="layouts",
        singular="saved layout",
        read_roles=FIRM,
        write_roles=FIRM,
        read_scope="layouts:read",
        write_scope="layouts:write",
        delete=True,
        events={"created": "layout.created", "updated": "layout.updated", "deleted": "layout.deleted"},
        extra_access=OWN,
    )
    for method in ("get", "post"):
        api.spec["paths"]["/api/v1/me/layouts"][method].setdefault("parameters", []).append(dict(QUERY["page"]))
    api.spec["paths"]["/api/v1/me/layouts"]["get"]["description"] += " page= picks the page; home is the default."
    api.spec["paths"]["/api/v1/me/layouts"]["post"]["x-togavsu-error-codes"] = ["layout_limit"]
    api.spec["paths"]["/api/v1/me/layouts"]["post"]["description"] += (
        " Saving a named layout past home.max_saved_layouts (10 by default) returns layout_limit. Each page has its own count."
    )
    api.add(
        "post",
        "/api/v1/me/layouts/{layout_id}/default",
        operation_id="setDefaultLayout",
        summary="Mark a saved layout as the default",
        description="Marks the layout as the user's default for its page; each page keeps one default. With page=, a layout saved on another page returns not_found. Without page=, the layout's own page is used.",
        query=["page"],
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:write"],
        response="HomeLayout",
        extra_access=OWN,
    )
    api.add(
        "post",
        "/api/v1/me/layouts/{layout_id}/apply",
        operation_id="applyLayout",
        summary="Apply a saved layout",
        description="Copies the saved layout onto the working layout of its page. Widgets the user can't see are dropped; the rest stay. With page=, a layout saved on another page returns not_found.",
        query=["page"],
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:write"],
        response="HomeLayout",
        extra_access=OWN,
    )
    api.add(
        "post",
        "/api/v1/me/layout/panels/{panel}/{op}",
        operation_id="movePanel",
        summary="Move, hide, or show one panel",
        description=(
            "One Customize step on the page that page= names, for a page other than home. op is hide, show, up, down, side, "
            "or main: hide and show a panel, move it up or down among the shown panels of its tab and column, or move it to "
            "the side or main column. The body is optional; {\"past\": \"<panel id>\"} names the shown neighbor to swap with "
            "on up or down, skipping panels between them that are hidden. Any signed-in firm user may arrange a page they can "
            "open. Returns the working layout after the change. An unknown panel or op returns validation_failed."
        ),
        query=["page"],
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:write"],
        body="PanelMove",
        response="HomeLayout",
    )
    api.spec["paths"]["/api/v1/me/layout/panels/{panel}/{op}"]["post"]["requestBody"]["required"] = False
    api.add(
        "get",
        "/api/v1/layout-pages",
        operation_id="listLayoutPages",
        summary="List the pages that keep layouts",
        description="Lists every page other than home where each user keeps a working layout and named setups, with the page's tabs and core panels in their standard places. Admin pages, such as admin and file-storage, appear for admins only; only admins keep layouts of them. Pass a page's id as page= on the layout endpoints.",
        tag="Shell",
        features=["layouts"],
        roles=FIRM,
        scopes=["layouts:read"],
        response_schema=_page("LayoutPage"),
        paginate=True,
    )
    api.add(
        "get",
        "/api/v1/me/layout-reset-options",
        operation_id="listLayoutResetOptions",
        summary="Layouts offered on reset",
        description="The user's default saved layout of the page first, then their other saved layouts, then the role default on home or the page's standard layout anywhere else. A user with no saved layouts gets only that last option.",
        query=["page"],
        tag="Shell",
        features=["layouts", "role-layouts"],
        roles=FIRM,
        scopes=["layouts:read"],
        response_schema=_page("HomeLayout"),
        paginate=True,
        extra_access=OWN,
    )
    api.add(
        "get",
        "/api/v1/role-layouts/{role}",
        operation_id="getRoleLayout",
        summary="Get a role default layout",
        description=(
            "The layout the role starts with on one page: home, or the page that page= names. Away from home, a role with "
            "no layout set gets the page's standard panel order."
        ),
        query=["page"],
        tag="Shell",
        features=["role-layouts"],
        roles=ADMIN,
        scopes=["layouts:read"],
        response="RoleLayout",
    )
    api.add(
        "put",
        "/api/v1/role-layouts/{role}",
        operation_id="putRoleLayout",
        summary="Set a role default layout",
        description=(
            "An admin sets the layout a role starts with on one page: home's widgets, or, with page=, the panels of a page "
            "that GET /api/v1/layout-pages lists. Users of that role who have not arranged the page start from it. A body "
            "page must match page=. An admin page takes a layout for the admin role only."
        ),
        query=["page"],
        tag="Shell",
        features=["role-layouts"],
        roles=ADMIN,
        scopes=["layouts:write"],
        body="RoleLayout",
        response="RoleLayout",
        events=["setting.updated"],
    )
    api.resource(
        collection="/api/v1/help/sections",
        schema="HelpSection",
        id_param="section_id",
        tag="Help",
        feature="help",
        singular="help section",
        read_roles=FIRM,
        write_roles=ADMIN,
        read_scope="help:read",
        write_scope="help:write",
        delete=True,
        events={"created": "help.updated", "updated": "help.updated", "deleted": "help.updated"},
    )
    api.resource(
        collection="/api/v1/help/items",
        schema="HelpItem",
        id_param="item_id",
        tag="Help",
        feature="help",
        singular="help item",
        read_roles=FIRM,
        write_roles=ADMIN,
        read_scope="help:read",
        write_scope="help:write",
        delete=True,
        filters=["section_id"],
        events={"created": "help.updated", "updated": "help.updated", "deleted": "help.updated"},
    )
    api.add(
        "get",
        "/api/v1/help/topics",
        operation_id="listHelpTopics",
        summary="List guide topics",
        description="Topics in this version's guide, in the enabled modules' pages and in the firm's own help. screen narrows the list to the topic a ? icon opens. Read one with getHelpTopic.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM,
        scopes=["help:read"],
        query=["q", "screen"],
        response_schema=_page("HelpTopic"),
        paginate=True,
    )
    api.add(
        "get",
        "/api/v1/help/topics/{topic_id}",
        operation_id="getHelpTopic",
        summary="Read one page of the guide",
        description="One page in Markdown. An agent begins with the page named start: it leads from what a person wants to do to the page that has it, and a link such as /help/topics/billing-invoice there is read here as billing-invoice. Module pages and the firm's own help are read the same way.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM,
        scopes=["help:read"],
        response="HelpTopicPage",
    )
    api.add(
        "get",
        "/api/v1/help/guide",
        operation_id="getHelpGuide",
        summary="User guide HTML",
        description="The guide for the running version. Staff only; a client gets not_found.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"text/html": {"schema": {"type": "string"}}, "text/markdown": {"schema": {"type": "string"}}},
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/api/v1/help/guide.pdf",
        operation_id="getHelpGuidePdf",
        summary="User guide PDF",
        description="The same guide as a PDF. A client gets not_found.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"application/pdf": {"schema": {"type": "string", "contentMediaType": "application/pdf"}}},
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/api/v1/help/guide.okf.zip",
        operation_id="getHelpGuideOkf",
        summary="User guide as an OKF bundle",
        description="The same guide, the pages of the enabled modules and the firm's own help as an Open Knowledge Format 0.3 bundle: a zip of Markdown files with YAML front matter, for an agent to read. Its index.md says where to start. A client gets not_found.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"application/zip": {"schema": {"type": "string", "contentMediaType": "application/zip"}}},
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/api/v1/help/answers",
        operation_id="findHelpAnswers",
        summary="Find the guide sections that answer a question",
        description="The closest sections of the guide, of the enabled modules' pages and of the firm's own help, best first, for a question in plain words (q). screen is the path of the screen the person is on. An empty list means the guide has no answer. When none of them answers it, read the page named start with getHelpTopic.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM,
        scopes=["help:read"],
        query=["q", "screen"],
        response_schema={"type": "object", "additionalProperties": False, "required": ["data"], "properties": {"data": {"type": "array", "items": {"$ref": "#/components/schemas/HelpPassage"}}}},
    )
    api.add(
        "get",
        "/help/guide",
        operation_id="getHelpGuideAlias",
        summary="User guide browser path",
        description="Browser path for getHelpGuide, with the same rules.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"text/html": {"schema": {"type": "string"}}},
        mcp="alias",
        canonical="getHelpGuide",
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/help/guide.pdf",
        operation_id="getHelpGuidePdfAlias",
        summary="User guide PDF browser path",
        description="Browser path for getHelpGuidePdf, with the same rules.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"application/pdf": {"schema": {"type": "string", "contentMediaType": "application/pdf"}}},
        mcp="alias",
        canonical="getHelpGuidePdf",
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/help/guide.okf.zip",
        operation_id="getHelpGuideOkfAlias",
        summary="User guide OKF bundle browser path",
        description="Browser path for getHelpGuideOkf, with the same rules.",
        tag="Help",
        features=["help-guide"],
        roles=FIRM + ["client"],
        scopes=["help:read"],
        response_content={"application/zip": {"schema": {"type": "string", "contentMediaType": "application/zip"}}},
        mcp="alias",
        canonical="getHelpGuideOkf",
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "get",
        "/api/v1/help/modules/{module_id}/pages",
        operation_id="listModuleHelpPages",
        summary="List a module's help pages",
        description="Pages under the module's heading. Needs a staff sign-in; a client gets not_found. The core sanitizes the Markdown before it renders. A module update replaces its pages, disabling hides them, and uninstalling removes them.",
        tag="Help",
        features=["module-help"],
        roles=FIRM,
        scopes=["help:read"],
        response_schema=_page("HelpPage"),
        paginate=True,
        extra_access=dict(MODULE_GUIDE),
    )
    api.add(
        "post",
        "/api/v1/help/modules/{module_id}/pages",
        operation_id="createModuleHelpPage",
        summary="Register a module help page",
        description=(
            "An approved module token with help:write registers a page under its own heading, and the path "
            "module_id must equal the token's module id. The token isn't an admin and can't write firm help or "
            "another module's heading. A human session, an admin's included, is forbidden here."
        ),
        tag="Help",
        features=["module-help"],
        roles=[],
        scopes=["help:write"],
        body="HelpPageWrite",
        response="HelpPage",
        success="201",
        extra_access=MODULE_HELP,
    )
    api.add(
        "put",
        "/api/v1/help/modules/{module_id}/pages",
        operation_id="replaceModuleHelpPages",
        summary="Replace a module's help pages",
        description="Replaces the pages under this module's heading, with the same module-token rule as createModuleHelpPage. A human admin session is forbidden.",
        tag="Help",
        features=["module-help"],
        roles=[],
        scopes=["help:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["pages"],
            "properties": {"pages": {"type": "array", "items": {"$ref": "#/components/schemas/HelpPageWrite"}}},
        },
        response_schema=_batch_result("HelpPage"),
        extra_access=MODULE_HELP,
    )
    api.add(
        "delete",
        "/api/v1/help/modules/{module_id}/pages/{page_id}",
        operation_id="deleteModuleHelpPage",
        summary="Remove a module help page",
        description="Removes one page under the calling module's heading. Another module's token, or any human session, is forbidden.",
        tag="Help",
        features=["module-help"],
        roles=[],
        scopes=["help:write"],
        success="204",
        response_content={},
        extra_access=MODULE_HELP,
    )
    api.add(
        "get",
        "/api/v1/events",
        operation_id="listEvents",
        summary="Activities feed",
        description="The firm's event stream, newest first. The default window is activity.window_days and the default page size activity.page_size. actor_kind=module also returns staff and client writes a module made on their behalf, which carry module_id; person filters keep those rows too. Pasu handoff events appear in regular activity for their recipient and firm administrators; a personal API token also needs pasu_inbox:read.",
        tag="Shell",
        features=["activity", "events"],
        roles=STAFF,
        scopes=["events:read"],
        query=["actor_kind", "actor_id", "matter_id", "from_time", "to_time"],
        response_schema=_page("Event"),
        paginate=True,
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/events",
        operation_id="createEvent",
        summary="Append a module event",
        description="A module adds an event to the timeline and the activity feed. The server sets the actor from the token.",
        tag="Shell",
        features=["events"],
        roles=STAFF,
        scopes=["events:write"],
        body="EventWrite",
        response="Event",
        success="201",
        extra_access=MATTER,
    )
    api.add(
        "post",
        "/api/v1/events:bulk",
        operation_id="bulkEvent",
        summary="Append module events in one batch",
        description="One transaction. Every item's matter is authorized first, and one inaccessible matter returns not_found and writes none of the batch.",
        tag="Shell",
        features=["events", "bulk"],
        roles=STAFF,
        scopes=["events:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["items"],
            "properties": {"items": {"type": "array", "minItems": 1, "items": {"$ref": "#/components/schemas/EventWrite"}}},
        },
        response_schema=_batch_result("Event"),
        success="201",
        error_codes=["batch_rejected", "not_found"],
        extra_access=BATCH_MATTER,
    )
    api.add(
        "get",
        "/api/v1/audit-log",
        operation_id="listAuditLog",
        summary="Audit log",
        description=(
            "Append-only. Every create, update, and delete is recorded with actor, role, and source, and this "
            "path has no write method. Each row keeps its record's read scope and attorney-only "
            "redaction: attorney-only old and new values "
            "are redacted for a caller who can't read them. Rows come newest first, api.page_size to a page by "
            "default. Follow page.next_cursor for older ones. The filters combine. Rows for a module's API calls have "
            "entity_type service_call."
        ),
        tag="Shell",
        features=["audit"],
        roles=ADMIN,
        scopes=["audit:read"],
        query=["entity_type", "entity_id", "audit_actor_id", "from_time", "to_time"],
        response_schema=_page("AuditEntry"),
        paginate=True,
    )
    api.add(
        "get",
        "/api/v1/webhook-deliveries",
        operation_id="listWebhookDeliveries",
        summary="Webhook deliveries",
        description=(
            "Recent signed deliveries and their retry state, newest first. Admin only. Retries run on "
            "api.webhook_attempts over api.webhook_window_hours, 8 attempts over 24 hours by default. A delivery "
            "about a matter that no longer exists is left out. A core event the module can't read now is left out too."
        ),
        tag="Shell",
        features=["webhooks"],
        roles=ADMIN,
        scopes=["webhooks:read"],
        response_schema=_page("WebhookEvent"),
        paginate=True,
    )


def _admin(api: Contract) -> None:
    api.add(
        "get",
        "/api/v1/settings",
        operation_id="listSettings",
        summary="List settings",
        description="Every setting with its key, label, type, tab, value, default, configured, locked, help, and, for a pick list, allowed. Admins see every setting. A module with settings:read and an approved contracts:call or contracts:provide gets one row, modules.contract_call_max_bytes. A secret's value never comes back; configured says whether it's set.",
        tag="Settings",
        features=["settings"],
        roles=ADMIN,
        scopes=["settings:read"],
        response_schema=_page("Setting"),
        paginate=False,
        query=["tab"],
    )
    api.add(
        "get",
        "/api/v1/settings/{setting_key}",
        operation_id="getSetting",
        summary="Get one setting",
        description="One setting, for an admin. A module may read only modules.contract_call_max_bytes, with settings:read and an approved contract permission.",
        tag="Settings",
        features=["settings"],
        roles=ADMIN,
        scopes=["settings:read"],
        response="Setting",
    )
    api.add(
        "patch",
        "/api/v1/settings/{setting_key}",
        operation_id="updateSetting",
        summary="Update a setting",
        description="Admin only. Applies on the next request, and the audit log stores the old and new values. A locked setting returns validation on value for anything but its default. The OpenAPI document names setting_locked for a locked key and use_provider_endpoint for a secret one; the running core sends validation for a locked key and neither code.",
        tag="Settings",
        features=["settings"],
        roles=ADMIN,
        scopes=["settings:write"],
        body="SettingUpdate",
        response="Setting",
        events=["setting.updated"],
        error_codes=["setting_locked", "use_provider_endpoint", "local_endpoint_refused"],
    )
    api.add(
        "post",
        "/api/v1/settings/{setting_key}/reset",
        operation_id="resetSetting",
        summary="Reset a setting to its default",
        description="Admin only. Restores the default and audits the change. A locked setting always holds its default, so its reset succeeds without changing anything or writing an audit row.",
        tag="Settings",
        features=["settings"],
        roles=ADMIN,
        scopes=["settings:write"],
        response="Setting",
        events=["setting.updated"],
        error_codes=["setting_locked"],
    )
    api.add(
        "get",
        "/api/v1/settings/appearance",
        operation_id="getAppearance",
        summary="Get appearance",
        description="The appearance settings as one object. Staff may read it.",
        tag="Settings",
        features=["appearance"],
        roles=FIRM,
        scopes=["settings:read"],
        response="Appearance",
    )
    api.add(
        "put",
        "/api/v1/settings/appearance",
        operation_id="putAppearance",
        summary="Update appearance",
        description="Admin only. Takes effect on the next page load, with no restart.",
        tag="Settings",
        features=["appearance"],
        roles=ADMIN,
        scopes=["settings:write"],
        body="Appearance",
        response="Appearance",
        events=["setting.updated"],
    )
    api.add(
        "get",
        "/api/v1/ai/providers",
        operation_id="listAiProviders",
        summary="List AI providers",
        description="Each provider's configured flag and the last four characters of its key. The key itself never comes back.",
        tag="AI",
        features=["ai"],
        roles=ADMIN,
        scopes=["ai:admin"],
        response_schema=_page("AiProvider"),
        paginate=False,
    )
    api.add(
        "put",
        "/api/v1/ai/providers/{provider}/key",
        operation_id="putAiProviderKey",
        summary="Set an AI provider key",
        description="Stores the key encrypted. The response doesn't echo it. The local provider can run with no key.",
        tag="AI",
        features=["ai"],
        roles=ADMIN,
        scopes=["ai:admin"],
        body="AiKey",
        response="AiProvider",
        events=["setting.updated"],
    )
    api.add(
        "post",
        "/api/v1/ai/providers/{provider}/check",
        operation_id="checkAiProvider",
        summary="Check an AI provider key",
        description="Runs the same check as the Provider check button. A failed check returns ok false.",
        tag="AI",
        features=["ai"],
        roles=ADMIN,
        scopes=["ai:admin"],
        response="ProviderCheck",
    )
    api.add(
        "post",
        "/api/v1/ai/calls",
        operation_id="createAiCall",
        summary="Run an AI call",
        description=(
            "A module with ai:use asks the core to call a model, and the provider key stays in the core. If the "
            "primary model fails and a secondary is set, the core tries the secondary, and the log lists both "
            "attempts. With matter_id set, the matter must exist before any provider call or log row. A "
            "missing matter gets not_found, the provider isn't called, and nothing is logged. HTTP and MCP run the same check."
        ),
        tag="AI",
        features=["ai"],
        roles=STAFF,
        scopes=["ai:use"],
        body="AiCallRequest",
        response="AiCall",
        success="201",
        events=["ai.call_completed"],
        extra_access={
            "matter_id": "optional",
            "authorize_before": "external_effect",
            "external_effects": ["provider_invocation", "log_write"],
        },
    )
    api.add(
        "get",
        "/api/v1/ai/calls",
        operation_id="listAiCalls",
        summary="AI call log",
        description=(
            "Task, provider, model, tokens, fallback, and the user or module that asked, newest first. "
            "Every call is listed."
        ),
        tag="AI",
        features=["ai"],
        roles=ADMIN,
        scopes=["ai:admin"],
        query=["from_time", "to_time", "matter_id", "ai_task", "ai_provider", "ai_module_id"],
        response_schema=_page("AiCall"),
        paginate=True,
    )
    api.add(
        "put",
        "/api/v1/mail/smtp-password",
        operation_id="putSmtpPassword",
        summary="Set the SMTP password",
        description="Write-only secret for system mail.",
        tag="Mail",
        features=["mail"],
        roles=ADMIN,
        scopes=["settings:write"],
        body="MailPassword",
        success="204",
        response_content={},
        events=["setting.updated"],
    )
    api.add(
        "post",
        "/api/v1/mail/test",
        operation_id="testMail",
        summary="Send a test system email",
        description="Sends one test message with the current SMTP settings, or through the email module when that route is on.",
        tag="Mail",
        features=["mail"],
        roles=ADMIN,
        scopes=["settings:write"],
        body="MailTest",
        success="202",
        response_schema={"type": "object", "additionalProperties": False, "required": ["accepted"], "properties": {"accepted": {"type": "boolean"}}},
    )
    
    api.add(
        "post",
        "/api/v1/mail/messages",
        operation_id="sendModuleMail",
        summary="Send module mail",
        description=(
            "A module token with mail:send sends firm mail to users or matter parties. The core resolves the "
            "addresses and never returns them. Each recipient comes back sent, failed, or skipped. With matter_id "
            "and at least one sent recipient, the core appends a mail.sent timeline event (summary \"Email sent: "
            "{subject}\", client_visible false). Mail goes through the email module when system mail routing is "
            "on, and by SMTP otherwise. A repeated Idempotency-Key with the same body returns the original "
            "result."
        ),
        tag="Mail",
        features=["mail"],
        roles=[],
        scopes=["mail:send"],
        body="ModuleMailWrite",
        response="ModuleMailResult",
        error_codes=["forbidden", "scope_denied", "not_found", "validation_failed", "idempotency_conflict"],
        events=["mail.sent"],
        extra_access={
            **MATTER,
            "module_delegation": "delegated_viewer_or_service_principal",
        },
    )
    api.add(
        "post",
        "/api/v1/mail/matches",
        operation_id="matchMail",
        summary="Match mail to contacts and matters",
        description=(
            "A module token with matters:read and contacts:read matches addresses, matter numbers, case numbers, "
            "name tokens, and known matter ids, at most 50 of each. Returns contacts_by_address and up to 50 "
            "matters, each with via. A service call returns a match_token good for 15 minutes. A viewer call "
            "applies that viewer's role."
        ),
        tag="Mail",
        features=["mail"],
        roles=STAFF,
        scopes=["matters:read", "contacts:read"],
        body="MailMatchRequest",
        response="MailMatchResult",
        writes=False,
        error_codes=["forbidden", "scope_denied", "validation_failed"],
        extra_access={**MATTER, "module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "post",
        "/api/v1/mail/filing-grants",
        operation_id="issueMailFilingGrant",
        summary="Issue a mail filing grant",
        description=(
            "A module service principal with notes:write and files:write presents a match_token, a matter_id from "
            "that token, and a message_key. Returns a mail_filing task authorization good for 15 "
            "minutes and emits mail.filing_authorized."
        ),
        tag="Mail",
        features=["mail"],
        roles=[],
        scopes=["notes:write", "files:write"],
        body="MailFilingGrantRequest",
        response="MailFilingAuthorization",
        success="201",
        events=["mail.filing_authorized"],
        error_codes=["forbidden", "scope_denied", "not_found", "validation_failed"],
        extra_access={
            "module_delegation": "service_principal",
            "client": "deny",
        },
    )
    api.resource(
        collection="/api/v1/problem-reports",
        schema="ProblemReport",
        id_param="problem_report_id",
        tag="Mail",
        feature="problem-reports",
        singular="problem report",
        read_roles=ADMIN,
        write_roles=FIRM,
        read_scope="settings:read",
        write_scope="profile:write",
        update=False,
        events={"created": "problem_report.created"},
    )
    api.add(
        "get",
        "/api/v1/system/seats",
        operation_id="getSeatCount",
        summary="Seat count",
        description="Counts active seats so a commercial host can bill. The core checks no license key.",
        tag="Settings",
        features=["seats"],
        roles=ADMIN,
        scopes=["settings:read"],
        response="SeatCount",
    )
    api.resource(
        collection="/api/v1/backups",
        schema="Backup",
        write="RestoreWrite",
        id_param="backup_id",
        tag="Backups",
        feature="backups",
        singular="backup",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="backups:admin",
        write_scope="backups:admin",
        create=False,
        update=False,
        delete=True,
        events={"deleted": "backup.deleted"},
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/backups",
        operation_id="createBackup",
        summary="Create a backup",
        description="Makes a backup now, encrypted with the backups.passphrase setting that first-run setup stores.",
        tag="Backups",
        features=["backups"],
        roles=ADMIN,
        scopes=["backups:admin"],
        response="Backup",
        success="202",
        events=["backup.started"],
    )
    api.add(
        "get",
        "/api/v1/backups/{backup_id}/download",
        operation_id="downloadBackup",
        summary="Download a backup",
        description=(
            "Downloads the encrypted archive. Admin only. A Range header such as bytes=0-8388607 returns that part "
            "as 206 with Content-Range, so an agent can read a large archive over /mcp in parts. Only one range is "
            "taken. A read that starts at byte 0, or reads the whole archive, checks its checksum first. Join the "
            "parts and compare their SHA-256 with checksum from getBackup. Each read, whole or ranged, is in the "
            "audit log. An older supervisor sends the whole archive for a range, so the core keeps one copy and "
            "answers ranges from it until the last range is sent."
        ),
        tag="Backups",
        features=["backups"],
        roles=ADMIN,
        scopes=["backups:admin"],
        response_content={"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
        extra_parameters=[
            {
                "name": "Range",
                "in": "header",
                "required": False,
                "schema": {"type": "string", "pattern": "^bytes=[0-9]+-[0-9]*$"},
                "description": "One byte range: bytes=start-end or bytes=start-. Leave it out for the whole archive.",
            }
        ],
        extra_responses={
            "206": {
                "description": "The bytes the Range header asked for.",
                "headers": {
                    "X-Request-Id": {"$ref": "#/components/headers/RequestId"},
                    "Content-Range": {
                        "description": "bytes start-end/total",
                        "schema": {"type": "string"},
                    },
                },
                "content": {"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
            },
            "416": {
                "description": "The range starts past the end of the archive (range_not_satisfiable).",
                "content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}},
            },
        },
    )
    api.resource(
        collection="/api/v1/backup-destinations",
        schema="BackupDestination",
        id_param="destination_id",
        tag="Backups",
        feature="backup-destinations",
        singular="backup destination",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="backups:admin",
        write_scope="backups:admin",
        delete=True,
        events={"created": "backup_destination.created", "updated": "backup_destination.updated", "deleted": "backup_destination.deleted"},
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/backup-destinations/{destination_id}/test",
        operation_id="testBackupDestination",
        summary="Test a backup destination",
        description="Writes and reads back a probe object. A failure comes back to the admin as validation_failed.",
        tag="Backups",
        features=["backup-destinations"],
        roles=ADMIN,
        scopes=["backups:admin"],
        response="BackupDestination",
    )
    api.resource(
        collection="/api/v1/restores",
        schema="Restore",
        id_param="restore_id",
        tag="Backups",
        feature="restores",
        singular="restore",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="backups:admin",
        write_scope="backups:admin",
        update=False,
        events={"created": "restore.started"},
        paginate=False,
    )
    api.spec["paths"]["/api/v1/restores"]["post"]["description"] = (
        "Starts a restore. By default every signed-in user first gets a countdown, set by "
        "backups.restore_warning_minutes, and the answer is 202 with status scheduled and starts_at; Togavsu "
        "starts the restore at that time. warning_minutes 0 starts it at once and answers 201. The body needs "
        "passphrase and one source: backup_id for a stored backup, or upload_token from createBackupUpload for an "
        "archive the admin downloaded. A body with neither source is validation_failed. Only one restore can wait "
        "or run at a time; another is conflict until the first is called off or finishes. A repeated "
        "Idempotency-Key with the same body returns the first answer and sets or starts nothing, also after the "
        "core restarts; the same key with another body is "
        "idempotency_conflict. A restore cannot start while a carry-over bring-back is unresolved."
    )
    api.spec["paths"]["/api/v1/restores"]["post"]["x-togavsu-error-codes"] = ["validation_failed", "idempotency_conflict", "restore_outcome_unknown", "operation_in_progress"]
    api.spec["paths"]["/api/v1/restores"]["post"]["responses"]["502"] = {
        "description": "restore_outcome_unknown means the restore may have started. Check history. Reconcile a keyed request only with the original Idempotency-Key and body. Do not repeat an unkeyed request while the outcome is unknown.",
        "content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}},
    }
    api.spec["paths"]["/api/v1/restores"]["post"]["responses"]["202"] = {
        "description": "Scheduled. The restore starts at starts_at.",
        "headers": {"X-Request-Id": {"$ref": "#/components/headers/RequestId"}},
        "content": {"application/json": {"schema": {"$ref": "#/components/schemas/ScheduledRestore"}}},
    }
    api.add(
        "get",
        "/api/v1/restores/scheduled",
        operation_id="getScheduledRestore",
        summary="Read the waiting restore",
        description="The restore waiting on its countdown. not_found when none waits.",
        tag="Backups",
        features=["restores"],
        roles=ADMIN,
        scopes=["backups:admin"],
        response="ScheduledRestore",
        extra_access={"client": "deny"},
    )
    api.add(
        "delete",
        "/api/v1/restores/scheduled",
        operation_id="cancelScheduledRestore",
        summary="Call off the waiting restore",
        description=(
            "Calls off the restore waiting on its countdown. Users see that it was called off. "
            "not_found when none waits. With created_at, it calls off only the restore set at that time; when "
            "another restore waits instead, it is conflict and nothing is called off. The call-off takes effect once "
            "the audit log records it; a call-off the log can't record leaves the countdown running. A repeated "
            "Idempotency-Key returns the first 204 and calls off nothing, so a retry never calls off a restore set "
            "after the first call."
        ),
        error_codes=["not_found", "conflict", "validation_failed", "idempotency_conflict"],
        extra_parameters=[{"name": "created_at", "in": "query", "required": False, "schema": {"type": "string", "format": "date-time"},
                           "description": "The waiting restore's created_at, as getScheduledRestore gives it."}],
        tag="Backups",
        features=["restores"],
        roles=ADMIN,
        scopes=["backups:admin"],
        success="204",
        response_content={},
        extra_access={"client": "deny"},
    )
    api.add(
        "get",
        "/api/v1/restore-notice",
        operation_id="getRestoreNotice",
        summary="Restore notice",
        description=(
            "What every signed-in user should see about a restore: a countdown, a restore running now, one called "
            "off in the last 10 minutes, or one that finished in the last 24 hours. A client gets no reason, only "
            "the countdown. Reading it doesn't count as activity, so it doesn't keep a session from timing out."
        ),
        tag="Backups",
        features=["restores"],
        roles=ANY,
        scopes=["profile:read"],
        response="RestoreNotice",
        extra_access=OWN,
    )
    # Backup and restore ids are the supervisor's names, not UUIDs.
    for path, item in api.spec["paths"].items():
        for name, pattern in (("backup_id", "^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$"), ("restore_id", "^restore-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$")):
            if "{" + name + "}" not in path:
                continue
            for op in item.values():
                for param in op.get("parameters", []) if isinstance(op, dict) else []:
                    if param.get("name") == name and param.get("in") == "path":
                        param["schema"] = {"type": "string", "pattern": pattern}
    api.add(
        "post",
        "/api/v1/backup-uploads",
        operation_id="createBackupUpload",
        summary="Upload a backup archive",
        description=(
            "Accepts the encrypted archive from downloadBackup, or another backup file the admin holds, and "
            "returns upload_token. It doesn't start a restore; createRestore takes the token and the passphrase. "
            "To send the archive in parts, as /mcp must, give each part a Content-Range header, bytes "
            "start-end/total. The first part starts at 0 and answers 201 with upload_token. Send each later part "
            "with that upload_token in the query, starting at next_offset; it answers 200. complete is true and "
            "checksum is set when the archive is ready to restore. Use a separate Idempotency-Key for each part "
            "and reuse it with the same request on retry. A part that starts at a different offset is conflict."
        ),
        tag="Backups",
        features=["backups", "restores"],
        roles=ADMIN,
        scopes=["backups:admin"],
        request_content={
            "application/octet-stream": {
                "schema": {"type": "string", "contentMediaType": "application/octet-stream"}
            }
        },
        response="BackupUpload",
        success="201",
        extra_parameters=[
            {
                "name": "Content-Range",
                "in": "header",
                "required": False,
                "schema": {"type": "string", "pattern": "^bytes [0-9]+-[0-9]+/[0-9]+$"},
                "description": "bytes start-end/total for one part. Leave it out to send the whole archive at once.",
            }
        ],
        extra_responses={
            "200": {
                "description": "A later part was stored.",
                "headers": {"X-Request-Id": {"$ref": "#/components/headers/RequestId"}},
                "content": {"application/json": {"schema": {"$ref": "#/components/schemas/BackupUpload"}}},
            },
        },
    )
    api.spec["paths"]["/api/v1/backup-uploads"]["post"].setdefault("parameters", []).append({
        "name": "backup_id",
        "in": "query",
        "required": False,
        "schema": {"type": "string", "pattern": "^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}(\\.tgbk)?$"},
        "description": (
            "The archive's file name, with or without .tgbk; its encrypted manifest names this id. An archive "
            "this install still holds byte for byte restores by its own id without it. Any other archive needs "
            "it. In a part upload, send it with the first part."
        ),
    })
    api.spec["paths"]["/api/v1/backup-uploads"]["post"]["parameters"].append({
        "name": "upload_token",
        "in": "query",
        "required": False,
        "schema": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "description": "For a part after the first: the upload_token the first part returned.",
    })
    _carryovers(api)
    api.add(
        "get",
        "/api/v1/updates",
        operation_id="listUpdates",
        summary="Update history",
        description="Core update attempts, including aborts that kept the running version.",
        tag="Updates",
        features=["updates"],
        roles=ADMIN,
        scopes=["updates:admin"],
        response_schema=_page("UpdateRecord"),
        paginate=False,
    )
    api.add(
        "post",
        "/api/v1/updates",
        operation_id="startUpdate",
        summary="Update now",
        description=(
            "An admin starts an update now. Scheduled runs stay inside the update window. A failed signature, migration, "
            "or health check aborts and keeps the running version. operation_in_progress while a bring-back from "
            "carry-over is still being checked or still has module logins turned off or a core down; Togavsu keeps "
            "checking, and nothing starts."
        ),
        tag="Updates",
        features=["updates"],
        roles=ADMIN,
        scopes=["updates:admin"],
        body="UpdateStart",
        response="UpdateRecord",
        success="202",
        events=["update.started"],
        error_codes=["operation_in_progress"],
    )


def _carryovers(api: Contract) -> None:
    """Work saved after a restored backup (docs/platform/interfaces.md, Carry-over)."""
    carry_errors = ["validation_failed", "carryover_not_ready", "operation_in_progress", "recovery_required"]
    api.resource(
        collection="/api/v1/carryovers",
        schema="Carryover",
        write="CarryoverLeaveOut",
        id_param="carryover_id",
        tag="Backups",
        feature="carryovers",
        extra_features=["restores"],
        singular="carry-over list",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="backups:admin",
        write_scope="backups:admin",
        create=False,
        update=False,
        delete=True,
        paginate=False,
    )
    paths = api.spec["paths"]
    paths["/api/v1/carryovers"]["get"]["description"] = (
        "Lists the work saved after each restored backup, newest first. A restore, or an update undo that runs one, "
        "collects every record that differs from the backup before Togavsu starts again. counts here split out only "
        "applied and left_out; getCarryover gives the exact split. An install without carry-over lists none."
    )
    paths["/api/v1/carryovers/{carryover_id}"]["get"]["description"] = (
        "One list with its items. Each item names its table, kind, record, matter and status, with matter_name and "
        "label added for display. The items cover every matter. "
        "No values from the records are returned."
    )
    paths["/api/v1/carryovers/{carryover_id}"]["delete"]["description"] = (
        "Removes the list. Only this call removes one. The records stay in the safety backup until local "
        "retention removes that backup. operation_in_progress while a bring-back runs, and while a finished one still "
        "has module logins turned off, a core down, or an outcome Togavsu hasn't read yet. The list "
        "can be deleted with work on any matter still in it."
    )
    paths["/api/v1/carryovers/{carryover_id}"]["delete"]["x-togavsu-error-codes"] = ["operation_in_progress"]
    api.add(
        "post",
        "/api/v1/carryovers/{carryover_id}/bring-back",
        operation_id="bringBackCarryover",
        summary="Bring back work saved after a backup",
        description=(
            "Writes the named items, or all pending items, back into the database in one job. Togavsu stops for a "
            "moment while the records go in and starts again. History rows about each record come with it. An item "
            "that is applied, waiting, refused, or in conflict without force is carryover_not_ready, and nothing "
            "starts. operation_in_progress while another backup job runs; recovery_required while a restore is still "
            "open. Named items and all cover every matter. Poll "
            "getCarryoverJob for the result. Repeating the same Idempotency-Key and selection returns the existing job. "
            "Using the same key with a different selection returns idempotency_conflict."
        ),
        tag="Backups",
        features=["carryovers", "restores"],
        roles=ADMIN,
        scopes=["backups:admin"],
        body="CarryoverBringBack",
        response="CarryoverJob",
        success="202",
        error_codes=[*carry_errors, "idempotency_conflict"],
    )
    api.add(
        "get",
        "/api/v1/carryovers/{carryover_id}/jobs/{job_id}",
        operation_id="getCarryoverJob",
        summary="Get a bring-back job",
        description="One bring-back job and its result.",
        tag="Backups",
        features=["carryovers"],
        roles=ADMIN,
        scopes=["backups:admin"],
        response="CarryoverJob",
    )
    api.add(
        "post",
        "/api/v1/carryovers/{carryover_id}/leave-out",
        operation_id="leaveOutCarryover",
        summary="Leave out or keep work saved after a backup",
        description=(
            "Marks the named items, or every item not brought back, as left out, or with undo takes that mark away. "
            "Nothing is deleted; a left-out item can still be brought back. It covers every matter, as "
            "bringBackCarryover does. A named item that was brought back already is carryover_not_ready, with items listing "
            "those keys, and nothing is marked. Returns the list with its items."
        ),
        tag="Backups",
        features=["carryovers"],
        roles=ADMIN,
        scopes=["backups:admin"],
        body="CarryoverLeaveOut",
        response="Carryover",
        error_codes=["validation_failed", "carryover_not_ready", "operation_in_progress"],
    )
    # Carry-over and job ids are the supervisor's names, not UUIDs.
    patterns = {
        "carryover_id": "^carry-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$",
        "job_id": "^job-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$",
    }
    for path, item in paths.items():
        if not path.startswith("/api/v1/carryovers"):
            continue
        for op in item.values():
            for param in op.get("parameters", []) if isinstance(op, dict) else []:
                if param.get("in") == "path" and param.get("name") in patterns:
                    param["schema"] = {"type": "string", "pattern": patterns[param["name"]]}


def _modules(api: Contract) -> None:
    api.spec["x-togavsu-frame-session-csrf"] = {
        "request_header": "X-Togavsu-Session-CSRF",
        "form_field": "csrf",
        "path": "/m/{module_id}/…",
        "method": "GET",
        "description": "Only after a browser session signs in does the core pass that session's CSRF token to the module frame. It strips CSRF headers, cookies, and Authorization the caller sent, and marks frame responses Cache-Control: no-store. The token never goes in a URL or a shared cache, and a bearer-only or anonymous request gets none. The module renders it, HTML-escaped, in a hidden csrf field for urlencoded POSTs. Cookie POSTs still need it: a missing token, or one from another session, is refused before the request reaches the module. Module context tokens and public-page CSRF work separately.",
    }
    api.add(
        "get",
        "/api/v1/modules",
        operation_id="listModules",
        summary="List installed modules",
        description="Installed modules, their approved permissions, and whether one replaces time, trust, or calendar.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("Module"),
        paginate=True,
    )
    api.add(
        "post",
        "/api/v1/modules",
        operation_id="installModule",
        summary="Install a module",
        description=(
            "Installs from a marketplace listing (JSON body) or a local signed package (multipart field package). "
            "The signature is checked before anything runs, and unsigned or tampered packages are refused. The "
            "signed package manifest is ModuleManifest: container, permissions, widgets, tabs, help, and optional "
            "data contributions. A widget needs a click-through target, either one of the module's tabs or a "
            "core page. Install publishes the manifest's help pages. A migration that leaves the "
            "module schema, duplicates a core record, or adds a trigger, function, extension, role, or grant is "
            "refused, and so is a changed migration that already ran. The response waits for permission approval "
            "when the admin hasn't decided."
        ),
        tag="Modules",
        features=["modules", "marketplace"],
        roles=ADMIN,
        scopes=["modules:write"],
        request_content={
            "application/json": {"schema": {"$ref": "#/components/schemas/ModuleInstall"}},
            "multipart/form-data": {"schema": {"$ref": "#/components/schemas/ModulePackageUpload"}},
        },
        response="Module",
        success="202",
        events=["module.install_requested"],
        error_codes=["unsigned_module", "tampered_module", "validation_failed", "migration_refused", "marketplace_unconfigured", "under_review"],
        extra_responses={"410": {"$ref": "#/components/responses/Problem"}},
    )
    api.add(
        "get",
        "/api/v1/modules/{module_id}",
        operation_id="getModule",
        summary="Get an installed module",
        description="One module and its permission decisions.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response="Module",
    )
    api.add(
        "post", "/api/v1/modules/{module_id}/report",
        operation_id="reportModule", summary="Report an installed module",
        description="An admin reports an installed marketplace module with a required reason. The core sends the module_id, the installed version, the reason, and the source firm to the marketplace, audits the report, and returns the marketplace's answer. Cookie writes need CSRF.",
        tag="Modules", features=["modules","marketplace"], roles=ADMIN, scopes=["modules:write"],
        body="ModuleReport",response="ModuleReportAnswer", events=["module.reported"], error_codes=["validation_failed","marketplace_unconfigured","unavailable","rate_limited"],
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/permissions",
        operation_id="decideModulePermissions",
        summary="Approve module permissions",
        description=(
            "Decisions name scopes from the signed manifest; a required flag in this body is ignored. Declining a "
            "required permission cancels the install and issues no token. Declining an optional one installs with "
            "a token holding only the approved scopes. New permissions on an update wait here while the old "
            "version keeps running. Scopes approved earlier stay unless the new manifest drops them or this "
            "decision declines them. Approving one new scope leaves the earlier approvals in place, and no new "
            "scope is ever approved automatically. An admin's API token with modules:write can approve whatever "
            "the admin can approve on screen, including scopes that token doesn't hold; the audit log names the "
            "token on each decision."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body="ModulePermissions",
        response="Module",
        events=["module.permissions_decided"],
        error_codes=["permission_declined"],
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/enable",
        operation_id="enableModule",
        summary="Enable a module",
        description="Enables the module without restarting the core.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        response="Module",
        events=["module.enabled"],
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/disable",
        operation_id="disableModule",
        summary="Disable a module",
        description="Disables the module and keeps its schema. Its help pages hide. No restart.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        response="Module",
        events=["module.disabled"],
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/uninstall",
        operation_id="uninstallModule",
        summary="Uninstall a module",
        description="The admin types the module id in confirmation for either choice. data=keep leaves the schema locked for a later reinstall. data=delete drops the schema only after a completed backup that holds it: the one backup_id names, or a new one the core takes when backup_id is empty.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body="ModuleUninstall",
        response="Module",
        events=["module.removed"],
        error_codes=["validation_failed"],
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/update",
        operation_id="updateModule",
        summary="Update an installed module",
        description=(
            "Takes the next marketplace version or a local signed package. The core verifies the signature and "
            "applies the new migrations before the new version starts. New permissions wait for "
            "decideModulePermissions, and the old version keeps running until they're approved. A failed "
            "signature, migration, or start leaves the previous version installed."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        request_content={
            "application/json": {"schema": {"$ref": "#/components/schemas/ModuleUpdate"}},
            "multipart/form-data": {"schema": {"$ref": "#/components/schemas/ModulePackageUpload"}},
        },
        response="ModuleUpdateResult",
        success="202",
        events=["module.update_requested"],
        error_codes=["unsigned_module", "tampered_module", "migration_refused", "permission_declined"],
        extra_access={"on_new_permissions": "awaiting_approval_keep_running", "on_failure": "keep_previous_version"},
    )
    api.add(
        "get",
        "/api/v1/modules/{module_id}/settings",
        operation_id="getModuleSettings",
        summary="Get module settings",
        description="Values for the settings schema in the module manifest.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema={"type":"array","items":{"type":"object","additionalProperties":True}},
    )
    api.add(
        "put",
        "/api/v1/modules/{module_id}/settings",
        operation_id="putModuleSettings",
        summary="Update module settings",
        description="Validates the module's settings and applies them live. Admins use modules:write. The module itself uses module_settings:write with an admin viewer context; modules:write is forbidden to modules. A key named by a host_setting network entry is admin only: a module write to it is forbidden and audited whatever the network approval says, and a request that mixes such keys with others saves nothing.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body_schema={"type": "object", "additionalProperties": True},
        response_schema={"type": "object", "additionalProperties": True},
        events=["setting.updated"],
    )
    api.add(
        "put",
        "/api/v1/modules/{module_id}/own-settings",
        operation_id="putOwnModuleSettings",
        summary="Update module settings",
        description="Validates the module's settings and applies them live. Admins use modules:write. The module itself uses module_settings:write with an admin viewer context; modules:write is forbidden to modules. A key named by a host_setting network entry is admin only: a module write to it is forbidden and audited whatever the network approval says, and a request that mixes such keys with others saves nothing.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["module_settings:write"],
        body_schema={"type": "object", "additionalProperties": True},
        response_schema={"type": "object", "additionalProperties": True},
        events=["setting.updated"],
        extra_access={"module_delegation":"delegated_viewer"},
    )
    api.add(
        "post",
        "/api/v1/me/module-devices",
        operation_id="createModuleDeviceGrant",
        summary="Connect a device to a module",
        description=(
            "Session only; a bearer token is refused. Creates a device grant for the signed-in staff user and the "
            "named module, which must declare device_connect, and returns the grant with its secret once. The "
            "device-connect page calls this after the user approves. A grant lapses after 90 days unused, or when "
            "the user is deactivated."
        ),
        tag="Modules",
        features=["modules", "profile"],
        roles=STAFF,
        scopes=[],
        body="ModuleDeviceWrite",
        response="ModuleDevice",
        success="201",
        events=["module_device.created"],
        error_codes=["forbidden", "not_found", "validation_failed"],
        extra_access=DEVICE_GRANT_OWNERSHIP,
    )
    api.add(
        "get",
        "/api/v1/me/module-devices",
        operation_id="listModuleDeviceGrants",
        summary="List my module device grants",
        description=(
            "The caller's active device grants that haven't lapsed. The secret is never included."
        ),
        tag="Modules",
        features=["modules", "profile"],
        roles=STAFF,
        scopes=["profile:read"],
        response_schema=_page("ModuleDevice"),
        paginate=True,
        extra_access=DEVICE_GRANT_OWNERSHIP,
    )
    api.add(
        "delete",
        "/api/v1/me/module-devices/{device_id}",
        operation_id="revokeModuleDeviceGrant",
        summary="Revoke a module device grant",
        description=(
            "Revokes one device grant. Owners revoke their own, and an admin can revoke anyone's. Emits "
            "module_device.revoked."
        ),
        tag="Modules",
        features=["modules", "profile"],
        roles=STAFF,
        scopes=["profile:write"],
        success="204",
        response_content={},
        events=["module_device.revoked"],
        error_codes=["forbidden", "not_found", "scope_denied"],
        extra_access=DEVICE_GRANT_OWNERSHIP,
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/device-context-tokens",
        operation_id="exchangeModuleDeviceGrant",
        summary="Exchange a device grant for a context token",
        description=(
            "The module's own bearer, with modules:read, presents a device secret and gets a context token for "
            "that user, good for 10 minutes, like createModuleContextToken. An optional matter_id is checked "
            "before the token is signed. A context token on the request is ignored. A revoked "
            "grant, one unused for 90 days, or one whose user is deactivated returns unauthenticated."
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["modules:read"],
        body="DeviceContextRequest",
        response="ContextToken",
        success="201",
        error_codes=["forbidden", "scope_denied", "not_found", "unauthenticated"],
        extra_access=MODULE_DEVICE_EXCHANGE,
    )
    api.add(
        "put",
        "/api/v1/modules/{module_id}/secrets/{name}",
        operation_id="putModuleSecret",
        summary="Store a module secret",
        description=(
            "The calling module's own bearer stores one sealed secret under name; the path module_id must match "
            "the token's module, and a context token is ignored. Limits: 512 secrets per module, 16 KiB each, "
            "names matching ^[a-z0-9/_-]{1,128}$. The audit log records the name only. Uninstalling with "
            "keep-data keeps secrets, and delete removes them. If-None-Match: * creates the secret only when the "
            "name is free and returns 409 conflict otherwise, so two concurrent creators can't overwrite a sealed "
            "key."
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["module_secrets:write"],
        body="ModuleSecretWrite",
        success="204",
        response_content={},
        error_codes=["forbidden", "scope_denied", "not_found", "conflict"],
        extra_parameters=[
            {
                "name": "If-None-Match",
                "in": "header",
                "required": False,
                "schema": {"type": "string", "enum": ["*"]},
                "description": "With *, create only when the name is free; an existing name returns 409 conflict.",
            }
        ],
        extra_access=MODULE_SECRET,
    )
    api.add(
        "get",
        "/api/v1/modules/{module_id}/secrets/{name}",
        operation_id="getModuleSecret",
        summary="Read a module secret",
        description=(
            "Returns the clear value of one sealed secret for the calling module. "
            "A missing name is not_found. A context token is ignored."
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["module_secrets:write"],
        response="ModuleSecret",
        error_codes=["forbidden", "scope_denied", "not_found"],
        extra_access=MODULE_SECRET,
    )
    api.add(
        "delete",
        "/api/v1/modules/{module_id}/secrets/{name}",
        operation_id="deleteModuleSecret",
        summary="Delete a module secret",
        description=(
            "Removes one sealed secret for the calling module. "
            "A missing name is not_found. A context token is ignored."
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["module_secrets:write"],
        success="204",
        response_content={},
        error_codes=["forbidden", "scope_denied", "not_found"],
        extra_access=MODULE_SECRET,
    )
    api.add(
        "post",
        "/api/v1/modules/{module_id}/context-tokens",
        operation_id="createModuleContextToken",
        summary="Issue an iframe context token",
        description=(
            "A short-lived signed context for the sandboxed frame: user, roles, and the matter in view. The "
            "module never gets the session cookie. With matter_id set, the viewer's access to the matter is "
            "checked before the token is signed, and a matter the viewer can't see returns not_found and no token. A "
            "client gets a token only for their own shared matter. It allows the upload sequence, including "
            "resume through getFileUpload, and every published client read: shared files, their downloads, and "
            "the client's own invoices. Other clients, unshared files, other matters, and attorney-only files "
            "stay not_found. The module's approved scopes still meet the viewer's role, ownership, "
            "sharing, and field limits. The token carries the caller's roles; a client can't name another client "
            "or ask for a firm role."
        ),
        tag="Modules",
        features=["modules"],
        roles=FIRM + ["client"],
        scopes=["modules:read"],
        body="ContextTokenRequest",
        response="ContextToken",
        success="201",
        extra_access={
            **MATTER,
            "client": "own_matter",
            "client_context": {
                "own_matters_only": True,
                "impersonation": "forbidden",
                "firm_roles_unless_held": False,
                "client_session_authorized_by": "role",
                "modules_read_required_for": "firm_bearer",
                "scope_does_not_bypass_matter": True,
                "sequence": [
                    {"step": "obtain_context", "operation": "createModuleContextToken"},
                    {"step": "init_upload", "operation": "createFileUpload"},
                    {"step": "chunk", "operation": "putFileChunk"},
                    {"step": "resume_status", "operation": "getFileUpload"},
                    {"step": "resumed_chunk", "operation": "putFileChunk"},
                    {"step": "complete", "operation": "completeFileUpload"},
                    {"step": "publish", "operation": "publishFile"},
                    {"step": "attachment", "operation": "createFileLink"},
                ],
                "access_cases": [
                    {"role": "client", "matter": "own_shared", "modules_read": False, "result": "allowed"},
                    {"role": "client", "matter": "other_client", "result": "not_found"},
                    {"role": "client", "matter": "own_unshared", "result": "not_found"},
                    {"role": "client", "matter": "other_client", "modules_read": True, "result": "not_found"},
                    {"role": "client", "requested_roles": ["admin"], "result": "forbidden"},
                    {"role": "client", "impersonate": True, "result": "forbidden"},
                ],
            },
        },
    )
    # CORE-31 module service contracts.
    api.add(
        "get",
        "/api/v1/modules/contract-links",
        operation_id="listModuleContractLinks",
        summary="List approved module contract links",
        description="Admin view of the approved links between consumer and provider modules, by contract.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("ModuleContractLink"),
        paginate=True,
    )
    api.add(
        "get",
        "/api/v1/modules/setup-plan",
        operation_id="planModuleSetup",
        summary="See what setting up modules would do",
        description=(
            "What startModuleSetup would do for modules, or with all for everything that isn't running yet: each module's "
            "version, every permission it asks for with the reason, and the modules that would work together. A module that "
            "shows its work in another one, such as Zoom in Phone and meetings, brings that one along, and added_for says "
            "why. Changes nothing. Show this to the person before you start it."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response="ModuleSetupPlan",
        extra_parameters=[
            {"name": "modules", "in": "query", "required": False, "schema": {"type": "string"}, "description": "Module ids, separated by commas."},
            {"name": "all", "in": "query", "required": False, "schema": {"type": "boolean"}, "description": "Every marketplace module that isn't running yet."},
        ],
        error_codes=["forbidden", "scope_denied", "validation", "conflict"],
    )
    api.add(
        "post",
        "/api/v1/modules/setup",
        operation_id="startModuleSetup",
        summary="Install, approve, finish, or update modules in one call",
        description=(
            "Approves every permission planModuleSetup lists, less those in decline, and sets the modules up one after "
            "another in the background: it downloads, installs, starts, and links them. all leaves out the modules marked "
            "optional unless modules names them. Send the plan's id as plan_id, and nothing happens if the plan has changed "
            "since. Answers at once with what it started; listModuleSetup has the progress."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body="ModuleSetupRequest",
        response="ModuleSetupPlan",
        success="202",
        events=["module.install_requested", "module.permissions_decided", "module.enabled", "module.update_requested", "module.contract_linked"],
        error_codes=["forbidden", "scope_denied", "validation", "conflict"],
    )
    api.add(
        "get",
        "/api/v1/modules/setup",
        operation_id="listModuleSetup",
        summary="Follow a module setup",
        description="How far the latest setup is, one entry per module, in the order they run. A restart of Togavsu clears it.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("ModuleSetupJob"),
        paginate=True,
    )
    api.add(
        "get",
        "/api/v1/modules/contract-link-options",
        operation_id="listModuleContractLinkOptions",
        summary="List the module links an admin can make",
        description=(
            "For each module and each contract it uses, every installed module that provides it and whether the two "
            "can be linked now. Pass a ready entry's contract, consumer_id, and provider_id to createModuleContractLink."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("ModuleContractLinkOption"),
        paginate=True,
    )
    api.add(
        "post",
        "/api/v1/modules/contract-links",
        operation_id="createModuleContractLink",
        summary="Approve a module contract link",
        description=(
            "An admin links a consumer module to a provider for one named contract. Emits module.contract_linked. "
            "Each contract gets one provider per firm unless the provider declares many."
        ),
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["contract", "consumer_id", "provider_id"],
            "properties": {
                "contract": {"type": "string"},
                "consumer_id": {"type": "string"},
                "provider_id": {"type": "string"},
            },
        },
        response="ModuleContractLink",
        success="201",
        events=["module.contract_linked"],
        error_codes=["conflict", "not_found", "validation"],
    )
    api.add(
        "delete",
        "/api/v1/modules/contract-links/{link_id}",
        operation_id="deleteModuleContractLink",
        summary="Remove a module contract link",
        description="An admin unlinks a contract. Calls on it return contract_unlinked at once. Emits module.contract_unlinked.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        success="204",
        response_content={},
        events=["module.contract_unlinked"],
        error_codes=["not_found"],
    )
    api.add(
        "get",
        "/api/v1/modules/contracts/{contract}/providers",
        operation_id="listModuleContractProviders",
        summary="List linked providers for a contract",
        description=(
            "The provider module ids the calling consumer is linked to for this contract. Ids only, never "
            "addresses."
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["contracts:call"],
        response_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["data", "page"],
            "properties": {
                "data": {"type": "array", "items": {"type": "string"}},
                "page": {"$ref": "#/components/schemas/Page"},
            },
        },
        paginate=True,
        error_codes=["scope_denied", "not_found", "forbidden"],
        extra_access={"module_delegation": "service_principal"},
    )
    api.add(
        "post",
        "/api/v1/modules/contracts/{contract}/{operation}",
        operation_id="callModuleContract",
        summary="Call a linked module contract operation",
        description=(
            "The consumer module's bearer, with contracts:call, posts a body; the core proxies it to the linked "
            "provider's declared path, HMAC-signed like events, with the caller's context token when there is "
            "one. On a contract with several providers, X-Togavsu-Contract-Provider picks a linked provider by "
            "module id; without it, the earliest link wins. Neither module learns the other's address. An "
            "unlinked contract returns contract_unlinked. For processor.payment.v1, authorize takes "
            "ProcessorPaymentWrite and recover takes ProcessorPaymentRecover, and both return "
            "ProcessorPaymentResult (200 final, 202 pending). Both need the consumer bearer's payments:write and "
            "a current payments:write approval on both modules. The core stores a pending receipt before it asks "
            "the provider, so a replay recovers without authorizing twice, and a changed authorize body for an "
            "existing intent is a conflict. intent_id carries the idempotency on this contract: Idempotency-Key "
            "is still length-checked, but HTTP responses aren't cached, and every repeat rechecks scopes and "
            "links and reads the current recovered result. Authorize and recover write no core matter, contact, "
            "or payment; only an approved receipt lets intake continue. The core-handled record operation takes "
            "ProcessorPaymentRecord and returns Payment (200). It binds the approved receipt once to a matter and "
            "contact this consumer created after the intent, using only the stored amount, operating destination, "
            "provider, and reference. It needs the consumer bearer's contracts:call and payments:write, approvals "
            "on both modules, and the link, and makes no viewer or provider call. A retry returns the same "
            "payment; changed targets are a conflict; an unknown intent, or another module's, is not_found; and "
            "pending, declined, or trust receipts are refused. Money fields can't be sent. The binding, payment, "
            "audit row, and events commit together. "
            + MODULE_SENDER_DESCRIPTION
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["contracts:call"],
        body_schema={"type": "object", "additionalProperties": True},
        response_schema={"type": "object", "additionalProperties": True},
        extra_parameters=[
            {
                "name": "X-Togavsu-Contract-Provider",
                "in": "header",
                "required": False,
                "schema": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 63,
                    "pattern": "^[a-z][a-z0-9-]{0,62}$",
                },
                "description": "The linked provider's module id, on a contract with several providers. A module id, never an address.",
            }
        ],
        error_codes=["scope_denied", "contract_unlinked", "not_found", "payload_too_large", "too_large", "forbidden"],
        extra_access={"module_delegation": "service_principal"},
    )
    api.add(
        "post",
        "/api/v1/modules/contracts/{contract}/events",
        operation_id="pushModuleContractEvent",
        summary="Push a contract event to linked consumers",
        description=(
            "The provider module's bearer, with contracts:provide, queues a contract event for the named linked "
            "consumers, delivered like core events. The envelope is contract, event, event_id (UUID), occurred_at "
            "(RFC 3339), and data (object). contract must match the route, and event must be nonempty and outside "
            "every core event namespace (file.*, matter.*, contact.*, calendar.*, payment.*, and the rest). Every "
            "enabled consumer that declares the contract, holds approved contracts:call, and is linked to this "
            "provider gets the fields unchanged. Each recipient and event_id pair is delivered once, from a queue "
            "kept apart from core events, with signed retries; a core event with the same id still delivers. "
            "Duplicate top-level keys return 400. On a replay, the audit counts only newly queued recipients. The "
            "older targeted envelope (id, contract, consumer_id, occurred_at, action, payload) still works: its "
            "action uses the contract prefix, or document.generated for documents.generate.v1, stays outside core "
            "event namespaces, and goes only to the named linked consumer. "
            + MODULE_SENDER_DESCRIPTION
        ),
        tag="Modules",
        features=["modules"],
        roles=[],
        scopes=["contracts:provide"],
        body_schema={"oneOf": [
            {"$ref": "#/components/schemas/BindingContractEvent"},
            {"$ref": "#/components/schemas/TargetedContractEvent"},
        ]},
        success="204",
        response_content={},
        error_codes=["scope_denied", "not_found", "forbidden", "validation"],
        extra_access={"module_delegation": "service_principal"},
    )
    # CORE-34 staff banners.
    api.add(
        "get",
        "/api/v1/modules/banners",
        operation_id="listModuleBanners",
        summary="List staff banner slots",
        description="Enabled modules with staff_banner, in modules.staff_banner_order.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("ModuleStaffBanner"),
        paginate=False,
    )
    api.add(
        "put",
        "/api/v1/modules/banner-order",
        operation_id="putModuleBannerOrder",
        summary="Set staff banner order",
        description="An admin sets the order of module ids in the staff banner slot.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        body_schema={
            "type": "object",
            "additionalProperties": False,
            "required": ["order"],
            "properties": {"order": {"type": "array", "items": {"type": "string"}}},
        },
        success="204",
        response_content={},
    )
    api.add(
        "get",
        "/api/v1/marketplace/listings",
        operation_id="listMarketplaceListings",
        summary="Browse the marketplace",
        description="Reads the marketplace through the core. An empty modules.marketplace_address returns marketplace_unconfigured. A pulled listing is left out, and a flagged listing includes the operator's note.",
        tag="Modules",
        features=["marketplace"],
        roles=ADMIN,
        scopes=["modules:read"],
        query=["q"],
        response_schema=_page("MarketplaceListing"),
        paginate=True,
        error_codes=["marketplace_unconfigured"],
    )
    api.add(
        "get",
        "/api/v1/marketplace/listings/{listing_id}",
        operation_id="getMarketplaceListing",
        summary="Get a marketplace listing",
        description="Author, signing key, permissions, version history, price note, and the marketplace notice.",
        tag="Modules",
        features=["marketplace"],
        roles=ADMIN,
        scopes=["modules:read"],
        response="MarketplaceListing",
    )
    api.resource(
        collection="/api/v1/module-alerts",
        schema="ModuleAlert",
        write="ModuleAlert",
        id_param="alert_id",
        tag="Modules",
        feature="marketplace",
        singular="module alert",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="modules:read",
        write_scope="modules:write",
        create=False,
        update=False,
    )
    api.resource(
        collection="/api/v1/trusted-signing-keys",
        schema="TrustedKey",
        id_param="key_id",
        tag="Modules",
        feature="modules",
        singular="trusted signing key",
        read_roles=ADMIN,
        write_roles=ADMIN,
        read_scope="modules:read",
        write_scope="modules:write",
        delete=True,
        events={"created": "signing_key.added", "deleted": "signing_key.removed"},
    )
    api.add(
        "post",
        "/api/v1/trusted-signing-keys/{key_id}/restore",
        operation_id="restoreTrustedKey",
        summary="Restore the built-in signing key",
        description="Restores trust in the Chariton Media (built in) key after an admin removed it. Any other key id is not_found.",
        tag="Modules",
        features=["modules"],
        roles=ADMIN,
        scopes=["modules:write"],
        response="TrustedKey",
        events=["signing_key.restored"],
    )
    for path in ("/api/v1/trusted-signing-keys", "/api/v1/trusted-signing-keys/{key_id}",
                 "/api/v1/trusted-signing-keys/{key_id}/restore"):
        for operation in api.spec["paths"][path].values():
            operation["description"] += " " + TRUSTED_KEY_DESCRIPTION
            operation["x-togavsu-mcp"]["description"] = operation["description"]
    api.add(
        "get",
        "/api/v1/domain-handlers",
        operation_id="listDomainHandlers",
        summary="List domain handlers",
        description="Whether time, trust, and calendar are served by the core or by a module.",
        tag="Modules",
        features=["domain-replacement"],
        roles=ADMIN,
        scopes=["modules:read"],
        response_schema=_page("DomainHandler"),
        paginate=True,
    )
    api.add(
        "put",
        "/api/v1/domain-handlers/{domain}",
        operation_id="putDomainHandler",
        summary="Switch a replaceable domain",
        description=(
            "Sends that domain's API calls to the module and keeps core data readable; an empty module id hands "
            "the domain back to the core. A debit that would take a matter below zero is refused either way. Switching "
            "time doesn't let the time module post trust: a billing operation that moves trust posts exactly one "
            "append-only row through the trust handler, whether the core or a module holds trust."
        ),
        tag="Modules",
        features=["domain-replacement"],
        roles=ADMIN,
        scopes=["modules:write"],
        body="DomainHandlerWrite",
        response="DomainHandler",
        events=["domain.switched"],
        extra_access={
            "trust_posting": {
                "billing_transfer_posted_by": "trust_handler",
                "exactly_once": True,
                "append_only": True,
                "time_module_also_posts": False,
            }
        },
    )
    api.add(
        "post",
        "/hooks/{module_id}/{hook_id}",
        operation_id="postInboundWebhook",
        summary="Forward an inbound provider webhook",
        description=(
            "Public, POST only. The core forwards the raw body, query string, and headers to the module's "
            "declared inbound_webhooks path and adds X-Togavsu-Module and X-Togavsu-Inbound-Hook. It drops Cookie, "
            "X-CSRF-Token, and the X-Togavsu context, task, event, and public-step headers. Authorization goes through "
            "only when the hook sets forward_authorization and the module holds webhooks:authorization. A module that isn't installed or "
            "is disabled, or a hook it doesn't declare, is not_found and nothing is forwarded. A body over "
            "modules.inbound_webhook_max_bytes (1048576 by default) returns 413 payload_too_large. More than "
            "modules.inbound_webhook_rate_per_minute (120 by default) per hook per minute returns 429 "
            "rate_limited with Retry-After. The response is the module's status and body. The audit log records "
            "delivery counts, not bodies."
        ),
        tag="Modules",
        features=["modules", "inbound-webhooks"],
        roles=None,
        scopes=[],
        public=True,
        writes=False,
        request_content={
            "*/*": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}
        },
        response_content={
            "*/*": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}
        },
        error_codes=["not_found", "payload_too_large", "rate_limited"],
        extra_responses={
            "413": {
                "description": "Body larger than modules.inbound_webhook_max_bytes.",
                "content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}},
            },
        },
    )




def _project_client_replenishment(api: Contract) -> None:
    staff_item = {"$ref": "#/components/schemas/TrustReplenishment"}
    client_item = {"$ref": "#/components/schemas/TrustReplenishmentClient"}
    mixed = {"oneOf": [staff_item, client_item]}
    page = {
        "type": "object",
        "additionalProperties": False,
        "required": ["data", "page"],
        "properties": {
            "data": {"type": "array", "items": mixed},
            "page": {"$ref": "#/components/schemas/Page"},
        },
    }
    list_op = api.spec["paths"]["/api/v1/trust-replenishment-requests"]["get"]
    get_op = api.spec["paths"]["/api/v1/trust-replenishment-requests/{replenishment_id}"]["get"]
    list_op["responses"]["200"]["content"]["application/json"]["schema"] = page
    get_op["responses"]["200"]["content"]["application/json"]["schema"] = mixed
    for operation in (list_op, get_op):
        operation["x-togavsu-access"]["client"] = "own"
        operation["x-togavsu-access"]["client_schema"] = "TrustReplenishmentClient"
        operation["x-togavsu-access"]["staff_schema"] = "TrustReplenishment"
        operation["x-togavsu-access"]["client_projection"] = "allowlist"
    # Writes stay staff-only.
    for method in ("post",):
        if method in api.spec["paths"]["/api/v1/trust-replenishment-requests"]:
            api.spec["paths"]["/api/v1/trust-replenishment-requests"][method]["x-togavsu-access"]["client"] = "deny"

def _project_client_matters(api: Contract) -> None:
    staff_item = {"$ref": "#/components/schemas/Matter"}
    client_item = {"$ref": "#/components/schemas/MatterClient"}
    mixed = {"oneOf": [staff_item, client_item]}
    page = {
        "type": "object",
        "additionalProperties": False,
        "required": ["data", "page"],
        "properties": {
            "data": {"type": "array", "items": mixed},
            "page": {"$ref": "#/components/schemas/Page"},
        },
    }
    list_op = api.spec["paths"]["/api/v1/matters"]["get"]
    get_op = api.spec["paths"]["/api/v1/matters/{matter_id}"]["get"]
    list_op["responses"]["200"]["content"]["application/json"]["schema"] = page
    get_op["responses"]["200"]["content"]["application/json"]["schema"] = mixed
    for operation in (list_op, get_op):
        operation["x-togavsu-access"]["client"] = "own"
        operation["x-togavsu-access"]["client_schema"] = "MatterClient"
        operation["x-togavsu-access"]["staff_schema"] = "Matter"
        operation["x-togavsu-access"]["client_projection"] = "allowlist"


def _project_client_invoices(api: Contract) -> None:
    staff_item = {"$ref": "#/components/schemas/Invoice"}
    client_item = {"$ref": "#/components/schemas/InvoiceClient"}
    mixed = {"oneOf": [staff_item, client_item]}
    page = {
        "type": "object",
        "additionalProperties": False,
        "required": ["data", "page"],
        "properties": {
            "data": {"type": "array", "items": mixed},
            "page": {"$ref": "#/components/schemas/Page"},
        },
    }
    list_op = api.spec["paths"]["/api/v1/invoices"]["get"]
    get_op = api.spec["paths"]["/api/v1/invoices/{invoice_id}"]["get"]
    list_op["responses"]["200"]["content"]["application/json"]["schema"] = page
    fields = api.spec["components"]["schemas"]["Invoice"]["properties"]
    notice_fields = ("id", "matter_id", "number", "status", "due_on", "balance_due_cents")
    notice = {
        "type": "object",
        "additionalProperties": False,
        "description": "What a module's own token, with no viewer and no books:read, reads of an invoice.",
        "required": list(notice_fields),
        "properties": {k: fields[k] for k in notice_fields},
    }
    get_op["responses"]["200"]["content"]["application/json"]["schema"] = {"oneOf": [staff_item, client_item, notice]}
    get_op["description"] = (
        get_op.get("description", "")
        + " A module with its own token, no viewer and only invoices:read gets the invoice's id, matter, number, status, due date and balance, "
        "enough to word a reminder. With books:read it gets the whole invoice."
    ).strip()
    for operation in (list_op, get_op):
        operation["x-togavsu-access"]["client_schema"] = "InvoiceClient"
        operation["x-togavsu-access"]["staff_schema"] = "Invoice"
        operation["x-togavsu-access"]["client_projection"] = "allowlist"
    history = api.spec["paths"]["/api/v1/invoices/{invoice_id}/history"]["get"]
    history["responses"]["200"]["content"]["application/json"]["schema"] = {
        "type": "object",
        "additionalProperties": False,
        "required": ["data", "page"],
        "properties": {
            "data": {
                "type": "array",
                "items": {
                    "oneOf": [
                        {"$ref": "#/components/schemas/AuditEntry"},
                        {"$ref": "#/components/schemas/InvoiceClientHistoryEntry"},
                    ]
                },
            },
            "page": {"$ref": "#/components/schemas/Page"},
        },
    }
    history["x-togavsu-access"]["client_schema"] = "InvoiceClientHistoryEntry"
    history["x-togavsu-access"]["staff_schema"] = "AuditEntry"
    history["x-togavsu-access"]["client_projection"] = "allowlist"


def _slug(schema: str) -> str:
    name = schema.removeprefix("Contact")
    return {
        "Address": "addresses",
        "Email": "emails",
        "Phone": "phones",
        "Tag": "tags",
    }[name]


def _calendar_sync(api: Contract) -> None:
    """Two-way calendar sync with Google and Microsoft 365 (batch 3 PRD 6.7)."""
    sync = {"features": ["calendar-sync"], "tag": "Calendar", "replaceable": "calendar"}
    sync_errors = ["validation", "forbidden", "not_found", "conflict"]
    api.add(
        "get",
        "/api/v1/calendar/accounts",
        operation_id="listCalendarAccounts",
        summary="List connected calendar accounts",
        description="Admin only. Lists the connected Google and Microsoft 365 accounts. An account never contains the service account key or client secret; secret_set says whether one is stored.",
        roles=ADMIN,
        scopes=["calendar:read"],
        response="CalendarAccountList",
        paginate=False,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/accounts",
        operation_id="saveCalendarAccount",
        summary="Connect a calendar account",
        description="Admin only. Connects the Google or Microsoft 365 account for provider, or changes the one already connected for it. secret is the Google service account JSON key or the Microsoft client secret. It is stored sealed and never returned; leave it empty to keep the stored one. Microsoft needs tenant_id and client_id. delegated_admin turns on Google domain-wide delegation.",
        roles=ADMIN,
        scopes=["calendar:write"],
        body="CalendarAccountWrite",
        response="CalendarAccount",
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "delete",
        "/api/v1/calendar/accounts/{account_id}",
        operation_id="deleteCalendarAccount",
        summary="Disconnect a calendar account",
        description="Admin only. Disconnects the account and drops its stored secret. Togavsu events stay as they are.",
        roles=ADMIN,
        scopes=["calendar:write"],
        success="204",
        response_content={},
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "get",
        "/api/v1/calendar/links",
        operation_id="listCalendarLinks",
        summary="List linked calendars",
        description="MCP tool list_calendar_links. Lists the outside calendars linked to the firm calendar and to users. An admin sees every link; anyone else sees only their own.",
        roles=STAFF,
        scopes=["calendar:read"],
        response="CalendarLinkList",
        paginate=False,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/links",
        operation_id="saveCalendarLink",
        summary="Link an outside calendar",
        description="Links an outside calendar to the firm calendar (owner_user_id null) or to a user, replacing the one they had. An admin may link any calendar. A user may link only their own, and only while calendar.sync_users_choose is on: their primary calendar at their Togavsu email, a Microsoft calendar in their own mailbox, or one the provider names them the owner of. Anyone else's calendar, the firm calendar included, is forbidden. A calendar already linked to someone else or to the firm calendar is a validation problem. An empty calendar_id uses the user's own primary calendar at their Togavsu email, which needs Google domain-wide delegation or Microsoft.",
        roles=STAFF,
        scopes=["calendar:write"],
        body="CalendarLinkWrite",
        response="CalendarLink",
        success="201",
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "delete",
        "/api/v1/calendar/links/{link_id}",
        operation_id="deleteCalendarLink",
        summary="Unlink an outside calendar",
        description="Stops syncing the linked calendar. Events already in either calendar stay. The same rules as saveCalendarLink decide who may unlink it.",
        roles=STAFF,
        scopes=["calendar:write"],
        success="204",
        response_content={},
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/links/{link_id}/sync",
        operation_id="syncCalendarLink",
        summary="Sync a linked calendar now",
        description="MCP tool sync_calendar_link. Sends waiting changes to the linked calendar and reads its changes back now, and returns the counts. Changes the calendar kept refusing until they were marked failed get fresh tries first. A link the caller can't see is not_found. A provider refusal is a conflict problem with the provider's message.",
        roles=STAFF,
        scopes=["calendar:write"],
        response="CalendarSyncResult",
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/links/{link_id}/test",
        operation_id="testCalendarLink",
        summary="Test a linked calendar",
        description="Reads one event, then writes and deletes one test event, and says what happened in plain words. The account's status follows the result.",
        roles=STAFF,
        scopes=["calendar:write"],
        response="CalendarLinkTestResult",
        error_codes=sync_errors,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/events/{calendar_event_id}/link-matter",
        operation_id="linkExternalEvent",
        summary="Link an outside event to a matter",
        description="MCP tool link_external_event. Links an event that came in from an outside calendar to a matter and gives it a kind. It then becomes an ordinary Togavsu event and goes back out under calendar.sync_detail. The owner may link an event from their own calendar; staff may link one from the firm calendar.",
        roles=STAFF,
        scopes=["calendar:write"],
        body="CalendarEventLinkMatter",
        response="CalendarEvent",
        error_codes=sync_errors,
        extra_access=MATTER,
        **sync,
    )
    api.add(
        "get",
        "/api/v1/calendar/deleted-events",
        operation_id="listDeletedCalendarEvents",
        summary="List events deleted outside",
        description="Lists events deleted in an outside calendar that the caller may restore. An event from another user's own calendar is left out.",
        roles=STAFF,
        scopes=["calendar:read"],
        response="DeletedCalendarEventList",
        extra_access=MATTER,
        **sync,
    )
    api.add(
        "post",
        "/api/v1/calendar/deleted-events/{calendar_event_id}/restore",
        operation_id="restoreCalendarEvent",
        summary="Restore an event deleted outside",
        description="Brings back an event deleted in an outside calendar, under its own id, and sends it out again.",
        roles=STAFF,
        scopes=["calendar:write"],
        response="CalendarEvent",
        error_codes=sync_errors,
        extra_access=MATTER,
        **sync,
    )
    for path, method in (
        ("/api/v1/calendar/accounts", "get"),
        ("/api/v1/calendar/accounts", "post"),
        ("/api/v1/calendar/accounts/{account_id}", "delete"),
        ("/api/v1/calendar/links", "get"),
        ("/api/v1/calendar/links", "post"),
        ("/api/v1/calendar/links/{link_id}", "delete"),
        ("/api/v1/calendar/links/{link_id}/sync", "post"),
        ("/api/v1/calendar/links/{link_id}/test", "post"),
        ("/api/v1/calendar/events/{calendar_event_id}/link-matter", "post"),
        ("/api/v1/calendar/deleted-events", "get"),
        ("/api/v1/calendar/deleted-events/{calendar_event_id}/restore", "post"),
    ):
        operation = api.spec["paths"][path][method]
        operation["x-togavsu-mcp"]["description"] = operation["description"]


def _report_description(report_id: str) -> str:
    notes = {
        "ar-aging": " AR aging omits zero-fee matters.",
        "unbilled-time": " Unbilled time and expenses.",
        "trust-balances": " Trust balances by client. to_date or as_of is the inclusive book-date cutoff; omitted, the report uses the firm's today. to_date and as_of must agree when both are supplied.",
        "trust-client-ledger": " One client's ledger. to_date or as_of is the inclusive book-date cutoff; omitted, the report uses the firm's today. to_date and as_of must agree when both are supplied.",
        "trust-account-ledger": " One trust account's ledger. to_date or as_of is the inclusive book-date cutoff; omitted, the report uses the firm's today. to_date and as_of must agree when both are supplied.",
        "reconciliations": " Reconciliation history.",
        "doc-tender-spend": " Doc Tender spend by day, matter, and file type.",
    }
    return "Report rows. format=csv returns text/csv with every matching row." + notes.get(report_id, "")


def _invoice_autopay(api: Contract) -> None:
    """Invoice autopay (batch 3 PRD 5.7 and 5.10). A client turns it on with the autopay box on the core pay page;
    there is no endpoint that turns it on, so neither an agent nor staff can authorize it."""
    about = (
        " A client turns on autopay by ticking the box on the core pay page when they pay on a matter: that charge becomes "
        "the source, with the client's limit per invoice and a frozen copy of the words they agreed to. The source is a LawPay "
        "charge, or, when payments.processor names a payment module that provides payment.plans.v1 with its setup, the charge "
        "that module recorded as the payment's reference_number; the autopay and each charge it schedules record that "
        "processor, and every later call and event for them goes there whatever payments.processor says later. Each invoice "
        "then sent on the matter with a balance at or under the limit is scheduled for its due date, or tomorrow when the due "
        "date has passed (LawPay's ScheduleFromCharge, or schedule_invoice on the module); an invoice over the limit isn't "
        "scheduled and the client and the responsible attorney get an email. Paying, voiding or lowering the invoice before "
        "the date cancels or moves the charge. A paid charge is a trust deposit on the matter, recorded once by its "
        "transaction id; with payments.autopay_apply_to_invoice on, the system then applies it to its invoice. Togavsu "
        "never asks for a failed charge again, but the processor may retry it by itself, and a retry that collects is "
        "recorded once as paid. While a module can't be reached, the autopay and its scheduled charges say so in "
        "attention, nothing new is scheduled and nothing is treated as cancelled. No response holds a card number, bank "
        "account number, Hosted Fields token or LawPay key. Staff need payments:read or payments:write; "
        "a missing matter answers not_found. A client sees and stops only their own autopay, and another client's "
        "answers not_found."
    )
    access = {**MATTER, "client": "own", "module_delegation": "delegated_viewer"}
    api.add(
        "get",
        "/api/v1/invoice-autopay",
        operation_id="list_invoice_autopay",
        summary="List invoice autopay",
        description="Lists the autopay authorizations the caller may see, newest first, each with its scheduled, paid, failed and cancelled invoice charges. matter_id and status (active or stopped) narrow the list." + about,
        tag="Billing",
        features=["payments"],
        roles=ANY,
        scopes=["payments:read"],
        query=["matter_id", "status"],
        response_schema=_page("InvoiceAutopay"),
        paginate=True,
        extra_access=access,
    )
    api.add(
        "get",
        "/api/v1/invoice-autopay/{autopay_id}",
        operation_id="getInvoiceAutopay",
        summary="Get one invoice autopay",
        description="Reads one autopay authorization with its invoice charges." + about,
        tag="Billing",
        features=["payments"],
        roles=ANY,
        scopes=["payments:read"],
        response="InvoiceAutopay",
        extra_access=access,
    )
    api.add(
        "post",
        "/api/v1/invoice-autopay/{autopay_id}/stop",
        operation_id="stop_invoice_autopay",
        summary="Turn off invoice autopay",
        description=(
            "Turns autopay off. Every charge its processor still holds for it is cancelled first, then the autopay is stopped "
            "with who stopped it and when. Invoices stay open. A charge a payment module says already ran is left for the "
            "module's occurrence event to record. If the processor doesn't confirm a cancel, autopay stays on and the answer "
            "is 502 autopay_cancel_failed; try again. If a charge needs staff to check it with its processor, such as a "
            "schedule whose outcome stayed unknown (attention_code schedule_unknown), which the processor may still run, the "
            "answer is 409 autopay_cancel_failed until staff mark it checked, and if the autopay's module can't be reached, 409 "
            "module_unreachable; autopay stays on. "
            "Stopping an autopay that is already off returns it unchanged." + about
        ),
        tag="Billing",
        features=["payments"],
        roles=DIRECTORY,
        scopes=["payments:write"],
        response="InvoiceAutopay",
        events=["invoice_autopay.stopped"],
        extra_responses={"502": {"description": "The processor didn't confirm a cancel. Autopay is still on."},
                         "409": {"description": "The autopay's payment module can't be reached, or a charge needs staff to check it with the module. Autopay is still on."}},
        extra_access=access,
    )
    api.add(
        "post",
        "/api/v1/invoice-autopay/{autopay_id}/charges/{charge_id}/checked",
        operation_id="markInvoiceAutopayChargeChecked",
        summary="Mark an autopay charge as checked",
        description=(
            "Records that staff checked, with its payment module, a scheduled charge the module couldn't cancel (attention_code "
            "cancel_not_found or cancel_unknown), a schedule whose outcome was unknown (schedule_unknown) or a charge set aside "
            "(set_aside). A schedule_unknown charge needs outcome, what the processor did, or the answer is 400 validation on "
            "field outcome: collected marks the charge paid, and autopay never schedules its invoice again, so a payment staff "
            "recorded by hand is never charged twice; not_charged lets the invoice be scheduled again. Other flags need no body. "
            "A charge the module didn't know is marked cancelled; a charge whose fate the "
            "module couldn't tell stays scheduled and the invoice is compared with it again, so it may be cancelled and "
            "scheduled anew. Either one for which an earlier report from the module set money aside as a trust deposit on "
            "the matter is settled as a mismatch whose money was set aside: the module cancels the old schedule first, then "
            "the charge is marked paid and its invoice isn't scheduled again. "
            "The module's occurrence event for the charge, when one comes, is still recorded. A charge set "
            "aside (attention_code set_aside) keeps its status, and the money recorded for it stays a trust deposit; only the "
            "flag is cleared. A scheduled module charge flagged occurrence_mismatch or transaction_conflict is cancelled with "
            "its module first: the answer is 409 autopay_cancel_failed, the flag and hold kept, until the module confirms the "
            "schedule ended. A mismatch whose money was set aside is then marked paid and its invoice isn't scheduled again; "
            "otherwise the charge is marked cancelled and the invoice may be scheduled anew. When the module answers that the "
            "schedule already ran (already_charged) and no money is recorded for the charge, the charge is marked paid with "
            "its flag kept, so its invoice isn't scheduled again, and the answer is 409 autopay_cancel_failed asking staff to "
            "record the payment and check it again; that next check clears the flag. A LawPay charge flagged amount_unknown "
            "(LawPay reported it paid without a positive amount, so nothing was posted) is marked paid, since LawPay collected "
            "it; staff record the money by hand. A charge with nothing to check is "
            "returned unchanged. Clients can't call it." + about
        ),
        tag="Billing",
        features=["payments"],
        roles=DIRECTORY,
        scopes=["payments:write"],
        body="InvoiceAutopayChargeCheck",
        response="InvoiceAutopay",
        events=["invoice_autopay.charge_checked"],
        extra_access={**MATTER, "module_delegation": "delegated_viewer"},
    )


def _payments(api: Contract) -> None:
    ident = {"type": "string"}
    def obj(properties, required=()):
        return {"type": "object", "properties": properties, "required": list(required), "additionalProperties": False}
    result = {"type": "object", "additionalProperties": True}
    amount = {"type": "integer", "minimum": 1, "description": "Deposit in cents, bounded by the current Admin > Payments minimum and maximum deposit settings."}
    init = obj({"purpose": {"type":"string","enum":["trust_deposit"]}, "matter_id": ident,
                "replenishment_request_id": ident, "amount_cents": {"type":"integer","minimum":0,"description":"Zero lets the client enter an amount; otherwise subject to Admin > Payments deposit settings."},
                "invoice_id": {**ident, "description":"An unpaid invoice of this matter: the deposit opens at its balance, in place of amount_cents. The money goes into trust, and the firm applies it to the invoice."}}, ["purpose","matter_id"])
    pay = obj({"token_id":ident,"session_token":ident,"amount_cents":amount,
               "autopay":{"type":"boolean","description":"The pay page's autopay box (batch 3 PRD 5.7). True makes this charge the source for the matter's future invoices. Send it only when pay init returned autopay.offered."},
               "autopay_cap_cents":{"type":"integer","minimum":1,"description":"With autopay: the most autopay charges for one invoice, in cents. An invoice over it isn't charged."},
               "autopay_authorization_text":{"type":"string","description":"With autopay: the words the client agreed to, exactly as pay init returned them in autopay.authorization_text. Different words get 409 autopay_terms_changed and no charge."}},["token_id","session_token"])
    operations = [
        ("post", "/api/v1/portal/pay/init", "initPortalPay", "Sign a portal trust-deposit session", CLIENT, ["payments:write","trust:write"], init, "200"),
        ("post", "/api/v1/portal/pay", "chargePortalPay", "Charge a portal trust deposit and record it", CLIENT, ["payments:write","trust:write"], pay, "200"),
        ("post", "/api/v1/portal/pay/client-error", "logPaymentClientError", "Log a client or staff payment error", DIRECTORY, ["payments:write"], obj({"matter_id":{**ident,"description":"Required for staff; payments:write and matter access are checked on this matter."},"error_code":{**ident,"description":"The pay page's error code: PAY-101 (Hosted Fields did not load), PAY-104 (Hosted Fields could not set up), PAY-105 (a submitted payment failed) or PAY-INIT (the page could not start). Any other value is stored as other. No message, address or user agent is taken from the browser; core stores the code with the page it knows, the matter, the caller and the time."},"error_message":{**ident,"description":"Legacy. Older pay pages and portal modules still send it; it is accepted and its value is discarded unread, never stored or logged."},"page_url":{**ident,"description":"Legacy. Older pay pages and portal modules still send it; it is accepted and its value is discarded unread, never stored or logged."}}), "204"),
        ("post", "/api/v1/operating/pay", "chargeOperatingFee", "Charge the consultation fee set on the server", DIRECTORY, ["payments:write"], {"$ref":"#/components/schemas/OperatingChargeWrite"}, "200"),
        ("get", "/api/v1/payments/hosted-fields", "getPaymentHostedFields", "Read Hosted Fields configuration and consultation fees", ANY, ["payments:read"], None, "200"),
        ("get", "/api/v1/invoices/{invoice_id}/payability", "getInvoicePayability", "Read core invoice payability", ANY, ["invoices:read"], None, "200"),
        ("get", "/api/v1/matters/{matter_id}/payability", "getMatterPayability", "Read core matter payability", DIRECTORY, ["matters:read"], None, "200"),
    ]
    for method, path, op, summary, roles, scopes, body, success in operations:
        api.add(method, path, operation_id=op, summary=summary,
                description="LawPay payments. The client portal takes trust deposits and replenishment requests only: a direct invoice payment returns 422, and a deposit leaves invoices alone until staff apply trust. A portal payment needs the signed pay session and the matching client, and the deposit has to fall within the Admin > Payments minimum and maximum. The core charges the card once and records the payment and the trust deposit together. Operating charges use the fee set on the server; intake conversion belongs to the intake module. The core never receives raw card data and never retries a charge. If the charge succeeds and the write after it fails, no later job records it: the response returns the transaction id and asks the client to contact the firm, and the core emails the admins, the lead attorney, and any extra Payments-tab recipients. Pay init and operating pay name the selected, enabled processor; POST /api/v1/payments/processor-initializations carries its authorization and records the charge. Built-in LawPay charges only while it's the selected processor. A client calls with their own session, or a module calls with its token and the client's context; generic payment and trust writes refuse clients. Only GET /api/v1/payments/hosted-fields returns the Hosted Fields public_key, and only to payments:read callers. Delegated viewers and module service principals may read this public configuration; public steps must list getPaymentHostedFields. It contains no secret key or account credentials. The core-owned module card window reads it after checking module approvals and its viewer context or public step. Init and ordinary pay pages do not carry it. Credentials stay sealed and redacted; only the admin Payments tab shows the tokenized webhook URL.",
                tag="Billing", features=["payments"], roles=roles, scopes=scopes, public=False,
                body_schema=body, response_schema=result, response_content={} if success=="204" else None, success=success,
                extra_responses={"422":{"description":"Direct invoice payment is refused. Use a trust deposit; invoices stay unchanged until staff apply trust."}} if op in {"initPortalPay", "chargePortalPay"} else None,
                events=["payment.created","payment.completed"] if op=="chargePortalPay" else [],
                extra_access={**MATTER,"client":"own","module_delegation":"delegated_viewer_or_service_principal" if op in {"chargeOperatingFee", "getPaymentHostedFields"} else "delegated_viewer"})
    operating = api.spec["paths"]["/api/v1/operating/pay"]["post"]
    operating["description"] += " Send expected_amount_cents with the price shown to the client. It is optional for every fee type and checked when supplied. Modules taking consultation fees should always send it. Omitting it keeps the existing charge behavior. A different current fee returns HTTP 409 consult_fee_changed with details.amount_cents and details.enabled before any LawPay call or write, including a charge reservation. A supplied null or non-integer expectation returns a validation error. An unchanged idempotent replay returns the original stored result even when fees have changed or been turned off; changing fee_type on a used key returns idempotency_conflict."
    operating["x-togavsu-mcp"]["description"] = "Charge the consultation price. Optional integer expected_amount_cents checks the price shown to the client; modules taking consultation fees should always send it. Omitting it keeps the existing charge behavior. A mismatch returns 409 consult_fee_changed with details.amount_cents and details.enabled before any write or LawPay call. Completed idempotent replays return the original result after fee changes."
    operating["responses"]["409"] = {"description": "The fee changed, or the idempotency key conflicts or has an unconfirmed payment outcome.", "content": {"application/json": {"schema": {"oneOf": [{"$ref":"#/components/schemas/ConsultFeeChanged"}, {"type":"object", "properties":{"code":{"enum":["idempotency_conflict","payment_outcome_unknown"]}}, "required":["code"], "additionalProperties":True}]}}}}
    api.add(
        "post",
        "/api/v1/payments/check-lawpay",
        operation_id="checkLawPaySettings",
        summary="Check the LawPay settings with LawPay",
        description=(
            "Reads the firm's accounts from LawPay with the saved secret key and compares them with the Payments tab. "
            "It charges and changes nothing. ok is true when LawPay took the key and lists LawPay operating account as "
            "one that isn't a trust account; otherwise message says what to fix. It can't test the public key. Admin only, "
            "with payments:read. Returns conflict until a secret key is saved."
        ),
        tag="Billing",
        features=["payments"],
        roles=["admin"],
        scopes=["payments:read"],
        response_schema=obj(
            {"ok": {"type": "boolean"}, "secret_key_accepted": {"type": "boolean"}, "operating_account_name": {"type": "string"}, "message": {"type": "string"}},
            ["ok", "secret_key_accepted", "operating_account_name", "message"],
        ),
        writes=False,
        error_codes=["forbidden", "scope_denied", "conflict"],
    )
    api.add("get", "/api/v1/payments/consult-fees", operation_id="getConsultFees", summary="Read consultation fees for every intake channel", description="Signed-in staff may read. Modules require settings:read and may use a delegated viewer or service principal. Public steps must list getConsultFees in public_operations. Admins must save whole-dollar fees of at least $1; blank and zero values are refused without changing saved amounts. Legacy blank fees saved before validation are null. A consultation charge needing a legacy blank fee returns consult_fee_unset: Set the consultation fee in Admin > Payments. When off, consultation charges return consult_fee_off before LawPay or a processor runs. Manual and bulk entries keep entered amounts. Consultation processor initialization uses the configured fee and completion keeps the authorized amount. Trust deposits and other payments keep their existing behavior. Currency is USD.", tag="Billing", features=["payments"], roles=BILLING, scopes=["settings:read"], response_schema=obj({"enabled":{"type":"boolean"},"standard_cents":{"type":["integer","null"]},"emergency_cents":{"type":["integer","null"]},"currency":{"type":"string","const":"usd"}},["enabled","standard_cents","emergency_cents","currency"]), extra_access={"module_delegation":"delegated_viewer_or_service_principal"})
    api.add("post", "/api/v1/operating/payments/{payment_id}/attach", operation_id="attachOperatingIntakePayment", summary="Attach an approved intake receipt to its matter", events=["payment.created","payment.completed"], description="Only the originating module with payments:write may attach its approved operating receipt. Delegated viewer and service principal supported. Matter and contact access apply. Repeating the same attachment returns the same payment. A different matter or contact returns 409. No new gateway charge. Requires Idempotency-Key.", tag="Billing", features=["payments"], roles=STAFF, scopes=["payments:write"], body_schema=obj({"matter_id":ident,"contact_id":ident},["matter_id","contact_id"]), response_schema=obj({"ok":{"type":"boolean"},"payment_id":ident,"lawpay_transaction_id":ident,"amount_cents":{"type":"integer"},"status":{"type":"string"}},["ok","payment_id","lawpay_transaction_id","amount_cents","status"]), extra_access={**MATTER,"module_delegation":"delegated_viewer_or_service_principal"})
    saved_request = obj(
        {
            "method": {"type": "string", "description": "The saved request's HTTP method in capitals, like POST."},
            "path": {"type": "string", "description": "The saved request's path under /api/v1/, with no query."},
            "idempotency_key": {"type": "string", "maxLength": 200, "description": "The Idempotency-Key the request was sent with."},
        },
        ["method", "path", "idempotency_key"],
    )
    api.add(
        "post",
        "/api/v1/intake-workflow-adoptions",
        operation_id="adoptIntakeWorkflow",
        summary="Hand an unfinished intake's saved requests to another staff member",
        description=(
            "For a module finishing an intake that another staff member started. The core keeps each write's answer "
            "under its Idempotency-Key and the person who sent it. This moves those saved requests from "
            "original_user_id to the signed-in person, so that person's identical request replays the first answer "
            "and makes no second record. A changed body is still a conflict, and the first person's repeat is "
            "refused. Nothing else changes: no record gets a new creator or author, and no payment is touched. "
            "Only a module token with a context token for a signed-in admin, attorney, or staff member may call "
            "it, the module must list adoptIntakeWorkflow under staff_operations in its manifest, and it needs "
            "matters:write. A client, an accountant, a person's own session or token, a module with no person, and "
            "a public page's step get 403. Each saved request is named by its method, path, and Idempotency-Key. "
            "Covered: POST /api/v1/contacts, contact-phones, contact-emails, contact-addresses, matters, "
            "matter-parties, notes, conflict-records, events, client-access, payments, "
            "payments/processor-initializations, "
            "operating/pay, operating/payments/{payment_id}/attach, and every write under /api/v1/calendar-events. "
            "Only a request this module sent for original_user_id moves. A key that another module or another "
            "person holds refuses the whole call with 403; payments and processor initializations can't show "
            "that, so there such a key reads not_found. A key the core has no record of, or a route that saves no "
            "answer, is reported not_found and does not stop the rest. The signed-in person must be able to open "
            "every contact and matter the saved answers name, or the call gets 403. A request that is still "
            "running refuses the call with 409 request_in_progress: send the same call again. All requests move "
            "in one transaction, or none do. Sending the same body again gives the same answer and changes "
            "nothing. One audit entry records the first person, the new person, and how many requests moved. It "
            "holds no request bodies. requests holds 1 to 50 entries with no duplicates."
        ),
        tag="Modules",
        features=["modules"],
        roles=STAFF,
        scopes=["matters:write"],
        body_schema=obj({"original_user_id": ident, "requests": {"type": "array", "minItems": 1, "maxItems": 50, "items": saved_request}}, ["original_user_id", "requests"]),
        response_schema=obj(
            {
                "original_user_id": ident,
                "user_id": {**ident, "description": "The signed-in person, who now holds the adopted requests."},
                "adopted": {"type": "integer", "description": "How many of the requests this person now holds."},
                "requests": {
                    "type": "array",
                    "items": obj(
                        {
                            "method": {"type": "string"},
                            "path": {"type": "string"},
                            "idempotency_key": {"type": "string"},
                            "status": {"type": "string", "enum": ["adopted", "not_found"]},
                        },
                        ["method", "path", "idempotency_key", "status"],
                    ),
                },
            },
            ["original_user_id", "user_id", "adopted", "requests"],
        ),
        error_codes=["forbidden", "scope_denied", "validation", "conflict", "request_in_progress"],
        extra_access={"module_delegation": "delegated_viewer"},
    )
    attach = api.spec["paths"]["/api/v1/operating/payments/{payment_id}/attach"]["post"]
    attach["parameters"] = [{"name":"Idempotency-Key", "in":"header", "required":True, "schema":{"type":"string"}} if parameter.get("$ref", "").endswith("/idempotencyKey") else parameter for parameter in attach["parameters"]]
    api.add("get", "/api/v1/matters/{matter_id}/conflict-audit-records", operation_id="listConflictAuditRecords", summary="Read sealed No-Go audit records and appended login attempts", description="Only attorneys get conflict_reason; every other role gets [redacted]. Staff can read refund outcomes and errors. Sealed records never change, except that rejected sign-ins by the deactivated No-Go Client account are appended.", tag="Practice", features=["conflicts"], roles=STAFF, scopes=["conflicts:read", "matters:read"], paginate=True, response_schema=result, extra_access={**MATTER, "module_delegation":"delegated_viewer"})
    for method, path, op, scopes in [
        ("get", "/api/v1/operating/payments/{payment_id}", "getOperatingIntakePayment", ["payments:read"]),
        ("post", "/api/v1/operating/payments/{payment_id}/write-failure", "reportOperatingIntakeWriteFailure", ["payments:write"]),
    ]:
        api.add(method, path, operation_id=op, summary="Read an intake operating receipt" if method=="get" else "Report failed module intake recording after an approved charge", description="Only the originating module, the one that started the intake, can read the core receipt. The core stores an operating payment, made before any matter exists, bound to contact_id or the module's intake_reference. A failure report uses the core's amount and transaction id, logs PAY-DB-POST, and sends the missed-charge email to the admins and any extra Payments-tab recipients. It returns 500 post_charge_write_failed with the contact-the-firm message and the transaction id. No charge or retry follows, and the stored receipt stays as it was.", tag="Billing", features=["payments"], roles=STAFF, scopes=scopes, body_schema=obj({"error_message":ident}) if method=="post" else None, response_schema=result, extra_access={"module_delegation":"delegated_viewer_or_service_principal"})
    api.add("post", "/hooks/lawpay", operation_id="receiveLawPayWebhook", summary="Log every LawPay webhook", description="Needs the token in the address shown on Administrative > Payments. An unset, missing, or wrong token gets 401, and nothing is stored or changed. Only application/json is accepted (415 otherwise), and a body over 1 MiB gets 413. An accepted delivery returns 200. The hook saves the raw payload first. Only a known pending LawPay payment can become completed or failed. Completed, failed and reversed payments remain untouched. An unknown transaction id is logged and nothing more. Never writes the trust ledger or calls LawPay.", tag="Billing", features=["payments"], roles=None, scopes=[], public=True, body_schema=result, response_schema=result, extra_responses={"401":{"description":"Webhook token unset, missing, or wrong. Nothing stored or changed."},"413":{"description":"Body exceeds 1 MiB."},"415":{"description":"Content-Type must be application/json."}}, extra_parameters=[{"name":"token", "in":"query", "required":True, "schema":{"type":"string"}, "description":"Sealed runtime webhook token from Admin > Payments."}])


def _payment_plans(api: Contract) -> None:
    """Payment plans (batch 3 PRD 5.4 to 5.6, 5.8 and 5.10)."""
    ident = {"type": "string"}
    cents = {"type": "integer", "minimum": 0}

    def obj(properties, required=()):
        return {"type": "object", "properties": properties, "required": list(required), "additionalProperties": False}

    installment = obj(
        {
            "number": {"type": "integer"},
            "occurrence_id": ident,
            "due_on": {"type": "string", "format": "date"},
            "amount_cents": cents,
            "status": {"type": "string", "enum": ["pending", "paid", "failed", "taken", "upcoming"]},
            "attempts": {"type": "integer"},
            "lawpay_transaction_id": ident,
            "payment_id": ident,
        },
        ["number", "due_on", "amount_cents", "status", "attempts"],
    )
    plan = {
        "type": "object",
        "additionalProperties": False,
        "required": [
            "id", "matter_id", "payer_contact_id", "total_cents", "down_payment_cents", "installment_cents",
            "installment_count", "interval", "first_on", "destination", "status", "invoice_ids", "installments", "paid_cents",
        ],
        "properties": {
            "id": ident,
            "matter_id": ident,
            "payer_contact_id": ident,
            "created_by": ident,
            "total_cents": cents,
            "down_payment_cents": cents,
            "installment_cents": cents,
            "installment_count": {"type": "integer", "minimum": 1},
            "interval": {"type": "string", "enum": ["week", "two_weeks", "month"]},
            "first_on": {"type": "string", "format": "date"},
            "destination": {"type": "string", "enum": ["trust", "operating"]},
            "note": {"type": "string"},
            "status": {"type": "string", "enum": ["offered", "active", "past_due", "completed", "cancelled", "setup_failed", "withdrawn"]},
            "processor": {"type": "string", "description": "lawpay, or the id of the payment module the plan was saved with. Later calls and events go to that module only."},
            "recurring_id": {"type": "string", "description": "LawPay's or the payment module's recurring charge id. Not a card or bank token."},
            "down_payment_id": ident,
            "authorization_text": {"type": "string", "description": "The frozen words the client agreed to, or \"Authorized by phone, recorded by\" the staff user."},
            "authorized_at": {"type": "string", "format": "date-time"},
            "authorized_by_user_id": ident,
            "authorized_kind": {"type": "string", "enum": ["client_portal", "staff_phone"]},
            "authorized_ip": {"type": "string"},
            "recorded_by": ident,
            "cancelled_at": {"type": "string", "format": "date-time"},
            "cancelled_by": ident,
            "created_at": {"type": "string", "format": "date-time"},
            "updated_at": {"type": "string", "format": "date-time"},
            "invoice_ids": {"type": "array", "items": ident},
            "invoices": {"type": "array", "items": obj({"id": ident, "number": {"type": "string"}}, ["id", "number"])},
            "matter_number": {"type": "string"},
            "matter_name": {"type": "string"},
            "payer_name": {"type": "string"},
            "paid_cents": cents,
            "installments": {"type": "array", "items": installment},
            "attention": {"type": "string", "description": "Plain words when a plan on a payment module needs staff to look: the module lost its payment.plans.v1 setup, or an outcome is waiting to be checked."},
            "authorization_url": {
                "type": "string", "format": "uri",
                "description": "Only on the authorize or method answer for a plan on a payment module: the module's own https page where the payer enters card or bank details. Send the browser there at once. Togavsu never stores it.",
            },
        },
    }
    plan_notice = {
        "type": "object",
        "additionalProperties": False,
        "description": "What a module's own token, with no viewer, reads of a plan.",
        "required": ["id", "matter_id", "payer_contact_id", "status"],
        "properties": {k: plan["properties"][k] for k in ("id", "matter_id", "payer_contact_id", "status")},
    }
    plan_list = obj({"data": {"type": "array", "items": plan}, "page": {"$ref": "#/components/schemas/Page"}}, ["data", "page"])
    occurrence = obj(
        {
            "plan_id": ident,
            "occurrence_id": ident,
            "due_on": {"type": "string", "format": "date"},
            "amount_cents": cents,
            "status": {"type": "string", "enum": ["pending", "paid", "failed", "taken"]},
            "attempts": {"type": "integer"},
            "lawpay_transaction_id": ident,
            "payment_id": ident,
            "last_read_at": {"type": "string", "format": "date-time"},
        },
        ["plan_id", "occurrence_id", "due_on", "amount_cents", "status", "attempts", "last_read_at"],
    )
    occurrence_list = obj({"data": {"type": "array", "items": occurrence}, "page": {"$ref": "#/components/schemas/Page"}}, ["data", "page"])
    plan_write = obj(
        {
            "matter_id": ident,
            "payer_contact_id": {**ident, "description": "A contact on the matter with an email. Defaults to the primary client party."},
            "total_cents": {"type": "integer", "minimum": 1, "description": "What the plan collects, down payment included."},
            "down_payment_cents": {**cents, "description": "Charged when the client authorizes. Leftover cents are added to it."},
            "installment_cents": {**cents, "description": "Send this or installment_count; the other is worked out."},
            "installment_count": {"type": "integer", "minimum": 0},
            "interval": {"type": "string", "enum": ["week", "two_weeks", "month"]},
            "first_on": {"type": "string", "format": "date", "description": "Tomorrow or later in the firm's time zone."},
            "destination": {"type": "string", "enum": ["trust", "operating"]},
            "invoice_ids": {"type": "array", "items": ident, "description": "The invoices an operating plan pays, oldest first."},
            "note": {"type": "string", "description": "Shown to the client on the plan page."},
        },
        ["total_cents", "interval", "first_on", "destination"],
    )
    token = obj(
        {
            "token_id": {**ident, "description": "The one-time Hosted Fields token from the browser. Never stored. Required for a LawPay plan; a plan on a payment module takes none."},
            "authorize": {"type": "boolean", "description": "The I authorize these charges box. Required true when authorizing."},
        },
        [],
    )
    take = obj({"occurrence_id": ident, "token_id": {**ident, "description": "The one-time Hosted Fields token from the staff page. Never stored."}}, ["occurrence_id", "token_id"])
    plan_errors = ["validation_failed", "not_found", "forbidden", "conflict"]
    module_errors = ["module_unreachable", "module_unavailable", "module_refused", "already_active", "plan_ended"]
    charge_errors = plan_errors + ["card_declined", "payment_outcome_unknown", "post_charge_write_failed"] + module_errors
    rules = (
        " Payment plans run on built-in LawPay, or on a processor module that provides payment.plans.v1; otherwise 409 with "
        "\"Payment plans need LawPay or a payment module that supports plans.\" No response holds a card number, "
        "bank number, Hosted Fields token or LawPay key. A plan stays with the processor it was saved with: changing payments.processor "
        "doesn't move it. While a plan's payment module lacks its setup, its changes and cancel answer 409 module_unreachable and the plan "
        "is never treated as cancelled."
    )
    access = {**MATTER, "client": "own", "module_delegation": "delegated_viewer"}
    staff_access = {**MATTER, "module_delegation": "delegated_viewer"}
    api.add(
        "get", "/api/v1/payment-plans", operation_id="listPaymentPlans", summary="List payment plans",
        description="Plans the caller may read, oldest first. Staff see plans on matters they can read; a client sees only plans they pay, never a withdrawn one. Filter by matter_id and status." + rules,
        tag="Billing", features=["payment-plans"], roles=ANY, scopes=["payments:read"], paginate=True, query=["matter_id", "status"],
        response_schema=plan_list, extra_access=access,
    )
    api.add(
        "post", "/api/v1/payment-plans", operation_id="createPaymentPlan", summary="Offer a payment plan",
        description=(
            "Saves a plan with status offered and emails the payer the CORE-42 portal link to review and authorize it. Installments are equal; "
            "when the total less the down payment doesn't divide evenly, the leftover cents are added to the down payment. The first installment "
            "is tomorrow or later. An operating plan needs payments.plan_allow_operating and the invoices it pays. An agent can offer a plan but "
            "can't authorize one. Emits payments.plan_offered." + rules
        ),
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], body_schema=plan_write, response_schema=plan,
        success="201", events=["payments.plan_offered"], error_codes=plan_errors, extra_access=staff_access,
    )
    api.add(
        "post", "/api/v1/payment-plans/preview", operation_id="previewPaymentPlan", summary="Work out a payment plan without saving it",
        description="Returns the plan the same body would create, with the down payment, installment amount and dates, so the form shows them before saving. Writes nothing." + rules,
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], body_schema=plan_write, response_schema=plan,
        writes=False, error_codes=plan_errors, extra_access=staff_access,
    )
    api.add(
        "get", "/api/v1/payment-plans/{plan_id}", operation_id="getPaymentPlan", summary="Read a payment plan",
        description=(
            "One plan with its paid, failed and upcoming installments, dates, amounts and LawPay transaction ids. A client reads only a plan they pay. "
            "A module with a viewer reads what the viewer may. A module with its own token and payments:read gets only the plan's id, matter, payer "
            "and status, enough to word a plan notice: no amounts, dates, invoices, authorization record or LawPay ids. A missing "
            "plan answers 404 not_found." + rules
        ),
        tag="Billing", features=["payment-plans"], roles=ANY, scopes=["payments:read"], response_schema={"oneOf": [plan, plan_notice]},
        extra_access={**access, "module_delegation": "delegated_viewer_or_service_principal"},
    )
    api.add(
        "patch", "/api/v1/payment-plans/{plan_id}", operation_id="updatePaymentPlan", summary="Change an offered payment plan",
        description="Replaces the terms of a plan that's still offered and emails the payer again. Once a plan is active, only the client's new card or bank account and cancel change it (409)." + rules,
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], body_schema=plan_write, response_schema=plan,
        events=["payment_plan.updated"], error_codes=plan_errors, extra_access=staff_access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/withdraw", operation_id="withdrawPaymentPlan", summary="Withdraw an offered payment plan",
        description="Takes back a plan the client hasn't authorized. Nothing was charged. An active plan is cancelled instead (409)." + rules,
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], response_schema=plan, error_codes=plan_errors,
        events=["payment_plan.withdrawn"], extra_access=staff_access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/cancel", operation_id="cancelPaymentPlan", summary="Cancel a payment plan",
        description="Calls LawPay's cancel for the recurring charge and, once LawPay confirms, marks the plan cancelled. Past payments stay. Staff with billing write access or the paying client may cancel. Emits payments.plan_cancelled." + rules,
        tag="Billing", features=["payment-plans"], roles=DIRECTORY, scopes=["payments:write"], response_schema=plan, events=["payments.plan_cancelled"],
        error_codes=plan_errors + ["lawpay_unavailable", "cancel_not_confirmed", "cancel_not_recorded"] + module_errors, extra_access=access,
    )
    api.add(
        "get", "/api/v1/payment-plans/{plan_id}/occurrences", operation_id="listPaymentPlanOccurrences", summary="List what LawPay reported for a plan's installments",
        description="One row per installment LawPay has reached: due date, amount, status, attempts, LawPay transaction id and the payment recorded for it." + rules,
        tag="Billing", features=["payment-plans"], roles=ANY, scopes=["payments:read"], paginate=True, response_schema=occurrence_list, extra_access=access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/authorize", operation_id="authorizePaymentPlan", summary="Authorize a payment plan with Hosted Fields",
        description=(
            "Only from the client's plan page (/portal/plans/{plan_id}) or the staff phone page, with a browser session: an API token, a module or an "
            "agent gets 403, so an agent can never authorize a plan. With a down payment, one LawPay charge pays it and sets up the installments "
            "with max_occurrences equal to the installment count and max_amount equal to the total less the down payment; with none, one recurring "
            "charge is created. The plan stores the frozen authorization text, time, user and IP. When LawPay charges the down payment but returns "
            "no recurring charge id, the down payment stays recorded, the plan is setup_failed and the responsible attorney and admins get the "
            "missed-charge email. Nothing is ever charged again. Phone enrollment needs payments.plan_allow_staff_enrollment. Emits "
            "payments.plan_activated. For a plan on a payment module no token is sent: Togavsu records the authorization, calls the "
            "module's create_plan and answers with authorization_url, the module's page where the payer enters card or bank details; "
            "the plan becomes active when the module reports plan.authorization_finished." + rules
        ),
        tag="Billing", features=["payment-plans"], roles=DIRECTORY, scopes=["payments:write"], body_schema=token, response_schema=plan,
        events=["payments.plan_activated", "payment.created", "payment.completed"], error_codes=charge_errors, extra_access=access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/method", operation_id="updatePaymentPlanMethod", summary="Change a plan's card or bank account",
        description=(
            "The paying client, from /portal/plans/{plan_id}/method with a browser session, sends a new Hosted Fields token; Togavsu passes it to "
            "LawPay for later installments. A past due installment stays past due. For a plan on a payment module no token is sent: Togavsu "
            "calls the module's update_method and answers with authorization_url." + rules
        ),
        tag="Billing", features=["payment-plans"], roles=CLIENT, scopes=["payments:write"], body_schema=token, response_schema=plan,
        events=["payment_plan.method_changed"], error_codes=charge_errors, extra_access=access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/take-installment", operation_id="takePaymentPlanInstallment", summary="Take a past due installment as a one-time payment",
        description="Staff charge one failed installment once, from the plan page with Hosted Fields and a browser session. The payment counts toward the plan. LawPay's schedule is unchanged. Emits payments.plan_occurrence_paid." + rules,
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], body_schema=take, response_schema=plan,
        events=["payments.plan_occurrence_paid", "payment.created", "payment.completed"], error_codes=charge_errors, extra_access=staff_access,
    )
    api.add(
        "post", "/api/v1/payment-plans/{plan_id}/checked", operation_id="markPaymentPlanChecked", summary="Mark a payment plan as checked with its payment module",
        description=(
            "Clears a plan's attention flag once staff have checked the plan with its payment module, after the module couldn't say whether "
            "the plan was set up, whether a new card or bank account was saved, or didn't know the plan when asked to cancel it. Changes "
            "nothing else. 409 when nothing is waiting to be checked." + rules
        ),
        tag="Billing", features=["payment-plans"], roles=STAFF, scopes=["payments:write"], response_schema=plan, error_codes=plan_errors,
        events=["payment_plan.checked"], extra_access=staff_access,
    )
    hook = api.spec["paths"]["/hooks/lawpay"]["post"]
    hook["description"] = hook["description"].replace(
        "Never writes the trust ledger or calls LawPay.",
        "Never writes the trust ledger itself. A delivery that names a running payment plan's recurring charge makes the core read that plan's occurrences from LawPay and record what LawPay reports, keyed by transaction id, so a repeat writes nothing.",
    )
