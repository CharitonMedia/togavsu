"""The AI screen: connect a provider, then choose which model does which job."""

from contract.schemas import _obj

_TEXT = {"type": "string"}
_ID = {"type": "string", "minLength": 1}
_BOOL = {"type": "boolean"}
_LIST = {"type": "array", "items": _TEXT}
_SERVICE = {"type": "string", "enum": ["gemini", "claude", "chatgpt", "grok", "opencode", "copilot", "openrouter"]}
_CARD = _obj({
    "id": _ID, "name": _ID, "about": _TEXT,
    "sign_in": {"type": "string", "description": "The service to start a sign-in with; empty when this provider has none."},
    "through": {"type": "string", "description": "The provider's own program that does the sign-in."},
    "key": _BOOL, "key_page": _TEXT, "address": _BOOL, "import": _BOOL,
}, ["id", "name", "about", "sign_in", "through", "key", "key_page", "address", "import"])
_MODEL = _obj({"id": _ID, "name": _ID, "efforts": _LIST, "speech": {"type": "boolean", "description": "This model turns recordings into text and does nothing else."},
    "decision": {"type": "boolean", "description": "This model picks one of the choices it is given and says how sure it is."},
    "voice": {"type": "boolean", "description": "This model can type what a person says into the chat box."},
    "writes": {"type": "boolean", "description": "This model writes text, so it can do the other jobs."},
    "picture": {"type": "boolean", "description": "This model makes pictures for AI Chat."},
    "video": {"type": "boolean", "description": "This model makes short videos for AI Chat."}}, ["id", "name", "efforts", "speech", "decision", "voice", "writes", "picture", "video"])
_CONNECTION = _obj({
    "id": _ID, "name": _ID, "card": _ID, "how": _TEXT, "signed_in": _BOOL,
    "account": {"type": "string", "description": "Whose sign-in this is, such as an email address; empty when the provider has not said."},
    "replace": {"type": "array", "items": {"type": "string", "enum": ["sign_in", "file", "key", "add_key"]},
                "description": "The ways to put another account, settings file or key in its place."},
    "client_files": {"type": "boolean", "description": "Whether this connection may read client files."},
    "problem": {"type": "string", "description": "What only an administrator can fix, such as a refused key; empty when there is nothing."},
    "models": {"type": "array", "items": _MODEL}, "jobs": _LIST,
    "no_speech": {"type": "string", "description": "Why this connection can't take recordings; empty when it can."},
}, ["id", "name", "card", "how", "signed_in", "account", "replace", "client_files", "problem", "models", "jobs", "no_speech"])
_JOB = _obj({
    "id": _ID, "name": _ID, "about": _TEXT,
    "follows": {"type": "string", "description": "The job whose model this one uses while it has none of its own."},
    "client_files": {"type": "boolean", "description": "This job reads client files."},
}, ["id", "name", "about", "follows", "client_files"])
_CHOICE = _obj({"connection_id": _ID, "model": _ID, "effort": _TEXT}, ["connection_id", "model"])
_DECISION = _obj({
    "address": {"type": "string", "description": "The decision model's service inside this install; empty when it is off."},
    "own": {"type": "string", "description": "The address of the service that comes with Togavsu."},
    "answers": {"type": "boolean", "description": "Whether it answered just now."},
    "model": {"type": "string", "description": "The name that the service gives its model."},
    "confidence": {"type": "string", "description": "How sure it must be, from 0 to 1. Below that the language model decides."},
}, ["address", "own", "answers", "model", "confidence"])
_VIEW = _obj({
    "revision": {"type": "integer", "minimum": 1},
    "cards": {"type": "array", "items": _CARD},
    "connections": {"type": "array", "items": _CONNECTION},
    "jobs": {"type": "array", "items": _JOB},
    "choices": {"type": "object", "additionalProperties": _CHOICE},
    "waiting": {"type": "array", "items": _ID, "description": "Jobs whose connection was removed. They use no model until one is chosen."},
    "older": {"type": "string", "description": "The older settings that still choose models, until Everyday work has one here."},
    "decision": _DECISION,
    "refreshing": {"type": "boolean", "description": "Some connections are still being asked for their current models. Read this again shortly."},
}, ["revision", "cards", "connections", "jobs", "choices", "waiting", "older", "decision", "refreshing"])
_SAVED = _obj({"connection_id": _TEXT}, ["connection_id"])
_SIGN_IN = _obj({
    "id": _ID, "service": _SERVICE,
    "phase": {"type": "string", "enum": ["starting", "waiting", "verifying", "succeeded", "failed", "expired", "cancelled"]},
    "url": {"type": "string", "description": "The provider's sign-in page."},
    "code": {"type": "string", "description": "What to type on that page, when it asks for a code."},
    "paste": {"type": "boolean", "description": "That page shows a code to send back here."},
    "message": _TEXT, "expires_at": {"type": "string", "format": "date-time"},
    "connection_id": {"type": "string", "description": "What the sign-in connected, once it has succeeded."},
}, ["id", "service", "phase", "url", "code", "paste", "message", "expires_at", "connection_id"])
_CONNECTION_PATH = "/api/v1/ai/setup/connections/{connection_id}"
_SIGN_IN_PATH = "/api/v1/ai/setup/sign-ins/{sign_in_id}"


def add_ai_setup_routes(api) -> None:
    common = dict(tag="AI", features=["ai"], roles=["admin"], scopes=["ai:admin"])
    changed = dict(response_schema=_SAVED, events=["setting.updated"], **common)
    api.add("get", "/api/v1/ai/setup", operation_id="getAiSetup",
            summary="Get the AI connections and which model does which job",
            description="Returns the providers that can be connected, the connections with their models, the jobs and the model chosen for each. Never returns a key or a sign-in.",
            response_schema=_VIEW, writes=False, **common)
    api.add("put", "/api/v1/ai/setup/jobs", operation_id="chooseAiModels",
            summary="Choose which model does a job",
            description="Changes only the jobs in choices; null takes a job's own model away. A job that reads client files needs a connection that may read them: name it in allow_client_files to allow it now.",
            body_schema=_obj({
                "choices": {"type": "object", "additionalProperties": {"anyOf": [_CHOICE, {"type": "null"}]}},
                "allow_client_files": {"type": "array", "items": _ID},
            }, ["choices"]), **changed)
    api.add("put", "/api/v1/ai/setup/decision", operation_id="chooseDecisionModel",
            summary="Choose the decision model, or turn it off",
            description="The firm's own decision model is a small model inside this install that picks a document's category first. An empty address turns it off. A decision model of a connection is chosen with chooseAiModels, as the job decision, and goes before it. Changes only the fields sent; the address has to be inside the install.",
            body_schema=_obj({"address": _TEXT, "confidence": _TEXT}, []), **changed)
    api.add("post", "/api/v1/ai/setup/decision/try", operation_id="tryDecisionModel",
            summary="Try the chosen decision model with a made-up letter",
            description="Asks the connection's decision model one question about a made-up letter and returns its pick. No client data is sent. It answers 409 when no model is chosen or the model doesn't answer.",
            response_schema=_obj({"category": _TEXT, "confidence": {"type": "number"}}, ["category", "confidence"]), writes=False, **common)
    api.add("post", "/api/v1/ai/setup/keys", operation_id="addAiKey",
            summary="Connect a provider with an API key",
            description="Asks the provider for its models with the key before anything is saved. card is a card ID from getAiSetup. Cards with address take the server's address. connection_id replaces the key of a connection that exists. The key is sealed and never returned.",
            body_schema=_obj({
                "card": _ID, "key": {"type": "string", "writeOnly": True}, "address": _TEXT, "name": _TEXT, "connection_id": _TEXT,
            }, ["card"]), **changed)
    api.add("post", "/api/v1/ai/setup/opencode", operation_id="importOpenCodeSettings",
            summary="Bring in the model servers of an OpenCode settings file",
            description="Reads the text of opencode.jsonc or opencode.json and connects each model server in it that answers. connection_id is a connection from an earlier file: the server with that ID in this file takes its place, at its new address. Any key in the text is sealed and never returned.",
            body_schema=_obj({"settings": {"type": "string", "minLength": 1, "writeOnly": True}, "connection_id": _TEXT}, ["settings"]),
            response_schema=_obj({"results": {"type": "array", "items": _obj({
                "name": _TEXT, "connection_id": _TEXT, "models": {"type": "integer", "minimum": 0}, "note": _TEXT,
            }, ["name", "connection_id", "models", "note"])}}, ["results"]),
            events=["setting.updated"], **common)
    api.add("post", "/api/v1/ai/setup/sign-ins", operation_id="startAiSignIn",
            summary="Start signing in to a provider",
            description="Runs the provider's own sign-in program. A repeat starts afresh, whatever its Idempotency-Key. Read the sign-in until its phase is waiting, then open its url. The connection appears once the account has listed its models. With connection_id the new account takes that connection's place and the older one is signed out here; without it the account is added beside the others.",
            body_schema=_obj({"service": _SERVICE, "connection_id": _TEXT}, ["service"]), response_schema=_SIGN_IN, success="202",
            events=["setting.updated"], **common)
    api.add("get", _SIGN_IN_PATH, operation_id="getAiSignIn",
            summary="Read a sign-in that is under way",
            description="Only the administrator who started a sign-in can read it.",
            response_schema=_SIGN_IN, writes=False, **common)
    api.add("post", _SIGN_IN_PATH + "/code", operation_id="sendAiSignInCode",
            summary="Send back the code that a sign-in page showed",
            description="Only for a sign-in whose paste is true. The code is used once and not kept.",
            body_schema=_obj({"code": {"type": "string", "minLength": 1, "writeOnly": True}}, ["code"]),
            response_schema=_SIGN_IN, **common)
    api.add("delete", _SIGN_IN_PATH, operation_id="cancelAiSignIn",
            summary="Stop a sign-in that is under way",
            description="Leaves every connection as it is.",
            response_schema=_SIGN_IN, **common)
    api.add("patch", _CONNECTION_PATH, operation_id="updateAiConnection",
            summary="Rename a connection or decide whether it may read client files",
            description="Changes only the fields sent. A connection that does a job with client files must be able to read them.",
            body_schema=_obj({"name": _ID, "client_files": _BOOL}, []), **changed)
    api.add("post", _CONNECTION_PATH + "/refresh", operation_id="refreshAiConnection",
            summary="Ask a connection for its models again",
            description="Sends no prompt. Changes no choice of model.", **changed)
    api.add("delete", _CONNECTION_PATH, operation_id="disconnectAi",
            summary="Remove a connection",
            description="Signs out of the account here, or deletes the saved key. Refused while the connection does a job that leave_jobs does not name. A job that is left waits until someone chooses a model: it never moves to another provider by itself.",
            extra_parameters=[{
                "name": "leave_jobs", "in": "query", "required": False, "schema": _TEXT,
                "description": "Job IDs to leave without a model, separated by commas.",
            }], **changed)
