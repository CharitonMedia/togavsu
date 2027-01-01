"""The services outside Togavsu that Pasu can use: an administrator adds them, a chat uses them."""

from contract.schemas import _obj, _uuid

_TEXT = {"type": "string"}
_ID = {"type": "string", "minLength": 1}
_BOOL = {"type": "boolean"}
_CENTS = {"type": "integer", "minimum": 0}
_DAY = {"type": "string", "description": "A date, as YYYY-MM-DD; absent when there is none."}
_AUTH = {"type": "string", "enum": ["none", "key", "sign_in", "pacer"]}
_PRIVACY = _obj({
    "link": {"type": "string", "description": "The service's own policy. Absent when nobody gave one."},
    "updated": _DAY, "read_on": {**_DAY, "description": "The day the policy was read for this summary."},
    "keeps": _TEXT, "trains": _TEXT, "shares": _TEXT,
    "silent": {"type": "string", "description": "What the policy doesn't say."},
}, [])
_CARD = _obj({
    "id": _ID, "name": _ID, "about": _TEXT, "auth": _AUTH,
    "key_page": {"type": "string", "description": "Where the service gives out accounts or keys."},
    "cost": _TEXT, "note": _TEXT, "privacy": _PRIVACY,
}, ["id", "name", "about", "auth", "key_page", "cost", "note", "privacy"])
_TOOL = _obj({
    "name": _ID, "title": _TEXT, "about": _TEXT,
    "reads": {"type": "boolean", "description": "It only looks something up. Every other tool waits for a person's yes."},
    "labeled": {"type": "boolean", "description": "The service says so itself."},
    "on": _BOOL, "cents": {**_CENTS, "description": "What one use costs at the least."},
}, ["name", "title", "about", "reads", "labeled", "on", "cents"])
_CONNECTION = _obj({
    "id": _ID, "card": {"type": "string", "description": "The ready-made service, or own."},
    "kind": {"type": "string", "enum": ["mcp", "api", "pacer"]}, "name": _ID, "about": _TEXT,
    "address": {"type": "string", "description": "The server's address without anything that could be a key."},
    "private": {"type": "boolean", "description": "It is on the firm's own network."},
    "auth": _AUTH, "ready": {"type": "boolean", "description": "False until someone has signed in."},
    "problem": {"type": "string", "description": "What only an administrator can fix; empty when there is nothing."},
    "everyone": _BOOL, "users": {"type": "array", "items": _uuid()},
    "client_info": {"type": "boolean", "description": "Pasu may send words from a client's chat without showing them first."},
    "tools": {"type": "array", "items": _TOOL}, "privacy": _PRIVACY,
    "spent_cents": {**_CENTS, "description": "What the service billed through Togavsu this quarter."},
}, ["id", "card", "kind", "name", "about", "address", "private", "auth", "ready", "problem", "everyone", "users", "client_info", "tools", "privacy", "spent_cents"])
_LOGIN = _obj({
    "name": _ID, "password": {"type": "string", "minLength": 1, "writeOnly": True},
    "secret": {"type": "string", "writeOnly": True, "description": "The setup key of an authenticator app, for an account that asks for its codes."},
    "client_code": _TEXT, "redaction": {"type": "boolean", "description": "The firm's own statement that it follows the redaction rules. PACER asks it of accounts that can file."},
}, ["name", "password"])
_KEY = {"type": "string", "writeOnly": True}
_NAMES = {"type": "array", "items": _ID}
_ONE = "/api/v1/pasu/connections/{connection_id}"
_IN_CHAT = _obj({
    "connections": {"type": "array", "items": _obj({
        "id": _ID, "name": _ID, "about": _TEXT, "on": _BOOL,
        "asks": {"type": "boolean", "description": "Pasu shows the words first in this chat, because it can hold a client's information."},
    }, ["id", "name", "about", "on", "asks"])},
    "manage": {"type": "string", "description": "Where an administrator sets them up; empty for everyone else."},
}, ["connections", "manage"])
STEP = _obj({
    "connection": _ID, "tool": _ID, "sent": {"type": "object", "additionalProperties": True, "description": "Exactly what went out."},
    "back": {"type": "string", "description": "What came back, cut when it was long. Written outside the firm."},
    "problem": _TEXT, "cents": {**_CENTS, "description": "What the service billed for it."}, "offer_id": _uuid(),
}, ["connection", "tool"])


def add_pasu_connect_routes(api) -> None:
    common = dict(tag="Pasu", features=["ai"], roles=["admin"], scopes=["ai:admin"])
    one = dict(response_schema=_CONNECTION, **common)
    api.add("get", "/api/v1/pasu/connections", operation_id="getPasuConnections",
            summary="List the outside services that Pasu can use",
            description="The services that come ready, each with a summary of its privacy policy, and the ones that the firm connected, with their tools. Never returns a key, a password or a sign-in.",
            response_schema=_obj({"cards": {"type": "array", "items": _CARD}, "connections": {"type": "array", "items": _CONNECTION},
                                  "waived_cents": {**_CENTS, "description": "PACER bills nothing for a quarter in which the whole account stays at this or less."}},
                                 ["cards", "connections", "waived_cents"]), writes=False, **common)
    api.add("post", "/api/v1/pasu/connections", operation_id="addPasuConnection",
            summary="Connect an outside service",
            description="Asks the service what it can do before anything is saved. card is a ready-made service. Without it, address is an MCP server, or the OpenAPI description of a web service; a server on the firm's own network works too. Of a firm's own server no tool is on until someone turns it on. The key is sealed and never returned. With auth sign_in the connection is ready once startPasuConnectionSignIn has been followed.",
            body_schema=_obj({
                "card": _TEXT, "name": _TEXT, "address": _TEXT, "auth": _AUTH, "key": _KEY,
                "key_header": {"type": "string", "description": "The header that the key goes in, when it isn't Authorization."},
                "key_prefix": {"type": "string", "description": "What stands before the key in key_header."},
                "privacy_link": {"type": "string", "description": "The address of the service's privacy policy."},
                "app_id": {"type": "string", "description": "The ID of an app made on the service's site, for a service that wants to know Togavsu before a sign-in."},
                "app_secret": _KEY, "login": _LOGIN,
            }, []), **one)
    api.add("patch", _ONE, operation_id="updatePasuConnection",
            summary="Choose a connection's tools, people, name or key",
            description="Changes only the fields sent. on names every tool that Pasu may use, and looks every tool that only looks something up though the service doesn't say so. A new key or login has to work before it takes the place of the old one.",
            body_schema=_obj({"name": _ID, "everyone": _BOOL, "users": {"type": "array", "items": _uuid()}, "client_info": _BOOL, "privacy_link": _TEXT,
                              "key": _KEY, "login": _LOGIN, "on": _NAMES, "looks": _NAMES}, []), **one)
    api.add("post", _ONE + "/look", operation_id="lookAtPasuConnection",
            summary="Ask a connection again what it can do",
            description="Keeps what was chosen. A tool that is new, or that describes itself differently now, is off.", **one)
    api.add("post", _ONE + "/sign-in", operation_id="startPasuConnectionSignIn",
            summary="Start signing in on a service's own site",
            description="Returns the page to open. The service sends the same administrator back to Togavsu, which finishes the sign-in by itself.",
            response_schema=_obj({"url": _ID}, ["url"]), **common)
    api.add("get", _ONE + "/uses", operation_id="getPasuConnectionUses",
            summary="See what was sent to a service, by whom and when",
            description="The newest 300 uses, the newest first. What came back stays in the chat that asked.",
            response_schema=_obj({"uses": {"type": "array", "items": _obj({
                "at": {"type": "string", "format": "date-time"}, "user": _TEXT, "tool": _TEXT,
                "sent": {"type": "object", "additionalProperties": True}, "problem": _TEXT, "cents": _CENTS,
            }, ["at", "user", "tool", "sent", "problem", "cents"])}}, ["uses"]), writes=False, **common)
    api.add("delete", _ONE, operation_id="removePasuConnection",
            summary="Remove a connection",
            description="Deletes its key or sign-in and its list of uses. What chats hold stays in them.", **one)
    staff = dict(tag="Pasu", features=["pasu-chat"], roles=["admin", "attorney", "staff"])
    api.add("get", "/api/v1/pasu/chat/connections", operation_id="getPasuChatConnections",
            summary="List what Pasu can use in a chat",
            description="The connections that the caller may use. Without conversation_id it answers for a new chat.",
            response_schema=_IN_CHAT, writes=False, scopes=["pasu_chat:read"], extra_parameters=[{
                "in": "query", "name": "conversation_id", "required": False, "schema": _uuid(),
                "description": "The chat to answer for."}], **staff)
    api.add("put", "/api/v1/pasu/chat/conversations/{conversation_id}/connections", operation_id="choosePasuChatConnections",
            summary="Turn connections off or on in one chat",
            description="Owner only. off names every connection that Pasu may not use in this chat.",
            body_schema=_obj({"off": _NAMES}, ["off"]), response_schema=_IN_CHAT, scopes=["pasu_chat:write"], **staff)
