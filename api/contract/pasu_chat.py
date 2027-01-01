"""PASU-06 native chat routes: conversations, sharing, oversight, filing, and the Model·Effort picker."""

from contract.pasu_bots import FACE
from contract.pasu_connect import STEP
from contract.schemas import _dt, _null, _obj, _uuid

_ID = _uuid()
_FILING_ID = {**_ID, "minLength": 1}
_STAMP = _dt()
_AVAILABILITY = {"type": "string", "enum": ["available", "unavailable", "unknown"]}
_EFFORT = {"type": "string", "description": "A named effort the approved metadata advertises for the model, or empty to omit the effort override."}

_ATTACHMENT = _obj({"file_id": _ID, "version_id": _ID}, ["file_id", "version_id"])
_ATTACHED = _obj({"file_id": _ID, "version_id": _ID, "name": {"type": "string"}, "media_type": {"type": "string"}}, ["file_id", "version_id"])
_OFFER = _obj({
    "id": _ID, "do": {"type": "string", "enum": ["add_task", "change_task", "remember", "start_meeting", "use_connection"]},
    "state": {"type": "string", "enum": ["open", "done", "declined", "undone"]},
    "title": {"type": "string", "description": "A new task's title, the new title of a changed one, or what a connection would be used for."},
    "due": {"type": "string", "format": "date"}, "details": {"type": "string"},
    "text": {"type": "string", "description": "What the bot offers to remember."},
    "task_id": _ID, "task_title": {"type": "string"}, "task_due": {"type": "string", "format": "date"},
    "task_state": {"type": "string", "enum": ["open", "done", "waived"]},
    "meeting_id": _ID,
    "connection_name": {"type": "string"}, "with": {"type": "object", "additionalProperties": True, "description": "Exactly what would go out to the connection."},
    "why": {"type": "string", "enum": ["changes", "costs", "client"], "description": "Why a person is asked: it changes something outside, it costs money, or the chat can hold a client's information."},
    "cents": {"type": "integer", "minimum": 0, "description": "What it costs at the least."},
}, ["id", "do", "state"])
_MAKE_KIND = {"type": "string", "enum": ["picture", "video"]}
_SHAPE = {"type": "string", "enum": ["16:9", "4:3", "1:1", "9:16"], "description": "Width to height. A video is 16:9 or 9:16."}
_SECONDS = {"type": "integer", "minimum": 3, "maximum": 15, "description": "A video's length."}
_MAKE = _obj({
    "kind": _MAKE_KIND, "text": {"type": "string", "maxLength": 16000}, "shape": _SHAPE, "seconds": _SECONDS,
    "from": {**_ID, "description": "The message whose picture or video this one starts from."},
}, ["kind", "text", "shape"])
_MEDIA = _obj({
    "kind": _MAKE_KIND, "file_id": _ID, "version_id": _ID, "media_type": {"type": "string"},
    "size": {"type": "integer", "minimum": 0}, "seconds": _SECONDS,
    "cost_cents": {"type": "number", "minimum": 0, "description": "What the provider's own count comes to at its published price. Absent when no price is known."},
}, ["kind", "file_id", "version_id", "media_type", "size"])
_MAKER = _obj({
    "ready": {"type": "boolean"}, "why": {"type": "string", "description": "What is missing when it isn't ready."},
    "connection_name": {"type": "string"}, "model_name": {"type": "string"},
    "client_files": {"type": "boolean", "description": "The administrator lets this connection read client files."},
    "cents": {"type": "number", "minimum": 0, "description": "About what one picture costs, or one second of video; 0 when no price is known."},
}, ["ready", "why", "connection_name", "model_name", "client_files", "cents"])
_MESSAGE = _obj({
    "id": _ID, "seq": {"type": "integer", "minimum": 1},
    "role": {"type": "string", "enum": ["user", "assistant"]},
    "body": {"type": "string", "maxLength": 16000},
    "state": {"type": "string", "enum": ["pending", "complete", "cancelled", "failed"]},
    "retry_of": _ID,
    "connection_id": {"type": "string"}, "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"}, "effort": _EFFORT,
    "provider": {"type": "string"}, "marker": {"type": "string"},
    "connection_name": {"type": "string", "description": "The connection's name, for people."},
    "model_name": {"type": "string", "description": "The model's name, for people."},
    "attachments": {"type": "array", "items": _ATTACHED, "maxItems": 8},
    "steps": {"type": "array", "items": STEP, "description": "What the answer looked up with the firm's connections."},
    "offers": {"type": "array", "items": _OFFER, "maxItems": 25, "description": "What a bot offered to do. Nothing is done before the owner says yes."},
    "replaced": {"type": "boolean", "description": "An edit or another answer took its place. It stays on record and is never given to a model again."},
    "input_tokens": {"type": "integer", "minimum": 0}, "output_tokens": {"type": "integer", "minimum": 0},
    "project_manifest": {"type": "object"},
    "make": {**_MAKE, "description": "The picture or video that was asked for."},
    "media": {**_MEDIA, "description": "The finished picture or video; read it with getPasuChatMedia."},
    "problem": {"type": "string", "description": "Why there is no picture or video, for people."},
    "created_at": _STAMP, "updated_at": _STAMP,
}, ["id", "seq", "role", "body", "state", "created_at", "updated_at"])
_DRAFT = _obj({
    "text": {"type": "string", "maxLength": 16000},
    "connection_id": {"type": "string"}, "connection_revision": {"type": "integer", "minimum": 1},
    "model": {"type": "string"}, "effort": _EFFORT,
    "connection_name": {"type": "string"}, "model_name": {"type": "string"},
    "blocked": {"type": "boolean", "description": "True when the saved selection no longer matches an approved catalog key at the exact connection, revision and model it was saved with, or the catalog could not be read. The draft is kept; send stays blocked until a current choice is made."},
}, ["text", "blocked"])
_SHARE = _obj({"id": _ID, "conversation_id": _ID, "user_id": _ID, "created_at": _STAMP},
              ["id", "conversation_id", "user_id", "created_at"])
_FILING = _obj({"file_id": _ID, "version_id": _ID, "destination": {"type": "string", "enum": ["matter", "office"]},
                "matter_id": _ID, "folder_id": _ID, "created_at": _STAMP},
               ["file_id", "version_id", "destination", "created_at"])
_PROMPT = {"type": "string", "maxLength": 20000}
_SETTINGS = _obj({
    "temperature": {"type": "number", "minimum": 0, "maximum": 2},
    "top_p": {"type": "number", "minimum": 0, "maximum": 1},
    "top_k": {"type": "integer", "minimum": 1, "maximum": 1000},
    "max_tokens": {"type": "integer", "minimum": 1, "maximum": 1000000},
    "stop": {"type": "array", "items": {"type": "string", "minLength": 1, "maxLength": 100}, "maxItems": 4},
    "seed": {"type": "integer"},
    "frequency_penalty": {"type": "number", "minimum": -2, "maximum": 2},
    "presence_penalty": {"type": "number", "minimum": -2, "maximum": 2},
})
_SETTINGS["description"] = "Only the settings somebody set. A setting left out is not sent, and the provider uses its own. A model is sent only the settings it takes."
_CONVERSATION = _obj({
    "id": _ID, "owner_id": _ID,
    "title": {"type": "string", "maxLength": 120, "description": "The start of the first message until the owner renames it; empty while nothing has been sent."},
    "matter_id": _ID, "matter_name": {"type": "string"}, "project_id": _ID,
    "bot_id": {**_ID, "description": "The bot that answers. Left out in a plain conversation."},
    "bot": {**_obj({"id": _ID, "name": {"type": "string"}, "role": {"type": "string"}, "face": FACE,
                    "away": {"type": "string", "description": "Why it can't answer the owner now. The conversation can still be read."}},
                   ["id", "name", "face"]), "description": "Only when one conversation is read."},
    "visibility": {"type": "string", "enum": ["private", "shared"]},
    "message_count": {"type": "integer", "minimum": 0},
    "pinned": {"type": "boolean", "description": "Owner only."},
    "folder": {"type": "string", "maxLength": 60, "description": "The owner's folder it is in. Owner only."},
    "trashed_at": {**_STAMP, "description": "When the owner deleted it. Only in the trash."},
    "version": {"type": "integer", "minimum": 1},
    "created_at": _STAMP, "updated_at": _STAMP,
    "system_prompt": {**_PROMPT, "description": "What the owner tells the model in this conversation, in place of their default. Owner only."},
    "settings": _SETTINGS,
    "draft": _DRAFT, "messages": {"type": "array", "items": _MESSAGE},
    "shares": {"type": "array", "items": _SHARE}, "filing": _FILING,
    "task_links": {"type": "array", "items": _ID},
}, ["id", "owner_id", "title", "visibility", "message_count", "version", "created_at", "updated_at"])
_OVERSIGHT = _obj({
    "id": _ID, "owner_id": _ID, "matter_id": _ID,
    "visibility": {"type": "string", "enum": ["shared"]},
    "messages": {"type": "integer", "minimum": 0},
    "created_at": _STAMP, "updated_at": _STAMP,
}, ["id", "owner_id", "visibility", "messages", "created_at", "updated_at"])
_MODEL = _obj({
    "connection_id": {"type": "string"}, "provider": {"type": "string"}, "model": {"type": "string"},
    "connection_revision": {"type": "integer", "minimum": 1},
    "availability": _AVAILABILITY,
    "efforts": {"type": "array", "items": {"type": "string"}, "description": "Named efforts the approved metadata advertises. An empty list means this model does not advertise an effort control."},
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

_KEYSET_PAGE = _obj({
    "limit": {"type": "integer", "minimum": 1, "maximum": 200},
    "next_cursor": _null({"type": "string"}),
    "next_before": _null({"type": "integer", "minimum": 0}),
}, ["limit", "next_cursor", "next_before"])

# The generator creates the path parameters (conversation_id, message_id,
# share_id) from the path templates; the operations below declare no path
# parameters of their own.
_LIMIT = {"in": "query", "name": "limit", "required": False,
          "schema": {"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
          "description": "Page size."}
_KEYSET = {"in": "query", "name": "before", "required": False,
           "schema": {"type": "integer", "minimum": 0},
           "description": "Updated-at microsecond of the last row of the previous page; pairs with cursor."}
_CURSOR = {"in": "query", "name": "cursor", "required": False, "schema": {"type": "string"},
           "description": "Conversation id of the last row of the previous page, for a stable keyset page."}

_ACCESS = ("Private by default: the owner reads everything, an explicitly shared conversation is readable by the named colleagues, "
           "and an administrator reads only shared conversations. A matter-bound conversation additionally requires matter access. "
           "Private conversations stay owner-only, so a reader without a share learns nothing, not even existence. "
           "The API and MCP surfaces are identical.")


def add_pasu_chat_routes(api) -> None:
    common = dict(tag="Pasu", features=["pasu-chat"], roles=["admin", "attorney", "staff"])
    read = {**common, "scopes": ["pasu_chat:read"], "writes": False}
    write = {**common, "scopes": ["pasu_chat:write"]}
    api.add("get", "/api/v1/pasu/chat/conversations", operation_id="listPasuChatConversations",
            summary="List the chat conversations the caller can see",
            description=_ACCESS + " Newest activity first.",
            response_schema=_obj({"conversations": {"type": "array", "items": _CONVERSATION},
                                  "folders": {"type": "array", "items": {"type": "string"}, "description": "The caller's folders that hold a conversation."},
                                  "page": _KEYSET_PAGE}, ["conversations", "folders", "page"]),
            query=["limit"], extra_parameters=[_KEYSET, _CURSOR, {
                "in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "Only conversations bound to this matter.",
            }, {
                "in": "query", "name": "q", "required": False, "schema": {"type": "string", "maxLength": 200},
                "description": "Only conversations that hold every one of these words, in the name, the matter's name or what was said.",
            }, {
                "in": "query", "name": "trashed", "required": False, "schema": {"type": "boolean", "default": False},
                "description": "The caller's own deleted conversations instead of the current ones.",
            }, {
                "in": "query", "name": "place", "required": False, "schema": {"type": "string", "enum": ["pinned", "loose"]},
                "description": "pinned: only what the caller pinned. loose: only what is neither pinned nor in a folder.",
            }, {
                "in": "query", "name": "folder", "required": False, "schema": {"type": "string", "maxLength": 60},
                "description": "Only the caller's conversations in this folder.",
            }, {
                "in": "query", "name": "bot_id", "required": False, "schema": {"type": "string"},
                "description": "Only the caller's conversations with this bot. none: everything but the caller's conversations with a bot that they still have.",
            }], **read)
    api.add("post", "/api/v1/pasu/chat/conversations", operation_id="createPasuChatConversation",
            summary="Start a private chat conversation",
            description="Creates a conversation, private by default. A matter_id binds it to a matter the caller can already see and moves it to protected classification. A bot_id makes one of the caller's bots answer in it, with its instructions, notes and skills; an API token then also needs pasu_bots:write, here and to send.",
            body_schema=_obj({"matter_id": _null(_ID), "bot_id": _ID, "system_prompt": _PROMPT, "settings": _SETTINGS}),
            response_schema=_CONVERSATION, success="201", **write)
    api.add("get", "/api/v1/pasu/chat/conversations/{conversation_id}", operation_id="getPasuChatConversation",
            summary="Read one conversation",
            description=_ACCESS + " Owners also see the draft, shares, filing and task links; shared and oversight readers see messages only.",
            response_schema=_CONVERSATION, **read)
    api.add("patch", "/api/v1/pasu/chat/conversations/{conversation_id}", operation_id="editPasuChatConversation",
            summary="Change the name, visibility or saved draft",
            description="Owner only. Version is optimistic concurrency: a stale version is a conflict, never a lost write. Setting visibility back to private revokes every share in the same transaction. A blocked draft selection blocks send but never deletes the draft. An API token holding pasu_chat:write without pasu_chat:read receives only the conversation envelope: no draft, messages, shares, filing or task links come back through this write route.",
            body_schema=_obj({
                "version": {"type": "integer", "minimum": 1},
                "title": _null({"type": "string", "minLength": 1, "maxLength": 120}),
                "visibility": _null({"type": "string", "enum": ["private", "shared"]}),
                "draft_text": _null({"type": "string", "maxLength": 16000}),
                "draft_connection_id": _null({"type": "string"}),
                "draft_connection_revision": _null({"type": "integer", "minimum": 1,
                                                    "description": "The exact connection revision the picker showed for the saved selection. A changed or revoked revision keeps the selection blocked until an explicit new choice."}),
                "draft_model": _null({"type": "string"}),
                "draft_effort": _null(_EFFORT),
                "system_prompt": {**_PROMPT, "description": "Empty goes back to the owner's default."},
                "settings": {**_SETTINGS, "description": "Takes the place of all the conversation's settings."},
                "pinned": {"type": "boolean"},
                "folder": {"type": "string", "maxLength": 60, "description": "A folder is made by its first conversation and goes with its last. Empty takes the conversation out."},
            }, ["version"]),
            response_schema=_CONVERSATION, **write)
    api.add("get", "/api/v1/pasu/chat/defaults", operation_id="getPasuChatDefaults",
            summary="Read what every new message is asked with",
            description="The firm's system prompt goes first in everyone's messages. After it goes the conversation's own, or the caller's default when the conversation has none. The built-in one is used only while nobody has written any.",
            response_schema=_obj({
                "firm_system_prompt": _PROMPT, "system_prompt": _PROMPT, "settings": _SETTINGS,
                "built_in_system_prompt": {"type": "string"}, "can_edit_firm": {"type": "boolean"},
            }, ["firm_system_prompt", "system_prompt", "settings", "built_in_system_prompt", "can_edit_firm"]), **read)
    saved = _obj({"saved": {"type": "boolean"}}, ["saved"])
    api.add("put", "/api/v1/pasu/chat/defaults", operation_id="setPasuChatDefaults",
            summary="Set the caller's own default system prompt and settings",
            description="Applies to the caller's conversations that have none of their own, from the next message on.",
            body_schema=_obj({"system_prompt": _PROMPT, "settings": _SETTINGS}),
            response_schema=saved, **write)
    api.add("put", "/api/v1/pasu/chat/defaults/firm", operation_id="setPasuChatFirmPrompt",
            summary="Set the firm's system prompt",
            description="Administrators only. It goes first in every message that anyone in the firm sends in chat, and everyone who can use chat can read it.",
            body_schema=_obj({"system_prompt": _PROMPT}, ["system_prompt"]),
            response_schema=saved, **{**write, "roles": ["admin"]})
    trashed = _obj({"id": _ID, "trashed": {"type": "boolean"}}, ["id", "trashed"])
    api.add("delete", "/api/v1/pasu/chat/conversations/{conversation_id}", operation_id="trashPasuChatConversation",
            summary="Move a conversation to the trash",
            description="Owner only. The conversation reads as absent to everyone until its owner restores it, and a reply still being written is stopped. Transcripts already filed stay in the files under the same access rules.",
            response_schema=trashed, **write)
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/restore", operation_id="restorePasuChatConversation",
            summary="Restore a conversation from the trash",
            description="Owner only. Brings back the messages, shares, filing and task links as they were.",
            response_schema=trashed, **write)
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/seen", operation_id="seePasuChatConversation",
            summary="Mark a conversation as read",
            description="Owner only. The answers so far no longer count as new beside the bot. The conversation's version and place in the list stay as they are.",
            response_schema=_obj({"seen": {"type": "boolean"}}, ["seen"]), **write)
    api.add("get", "/api/v1/pasu/chat/start", operation_id="startPasuChat",
            summary="Read what a new conversation begins with",
            description="The model the administrator chose for chat, before a conversation exists. Blocked says that this work may not use it. Nothing is created and no provider is asked.",
            response_schema=_DRAFT, extra_parameters=[{
                "in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "The matter the conversation will be bound to.",
            }, {
                "in": "query", "name": "bot_id", "required": False, "schema": _ID,
                "description": "The bot that will answer. Then the model is the caller's choice for that bot, or the bot's own, or the one set for assistants.",
            }], **read)
    prompts = {"type": "array", "maxItems": 50, "items": _obj({
        "title": {"type": "string", "minLength": 1, "maxLength": 80}, "text": {"type": "string", "minLength": 1, "maxLength": 16000},
    }, ["title", "text"])}
    api.add("get", "/api/v1/pasu/chat/prompts", operation_id="getPasuChatPrompts",
            summary="List the saved prompts",
            description="The caller's own, and the ones an administrator saved for everyone in the firm.",
            response_schema=_obj({"prompts": prompts, "firm": prompts, "can_edit_firm": {"type": "boolean"}}, ["prompts", "firm", "can_edit_firm"]), **read)
    api.add("put", "/api/v1/pasu/chat/prompts", operation_id="setPasuChatPrompts",
            summary="Save the caller's own prompts",
            description="Takes the place of the whole list.",
            body_schema=_obj({"prompts": prompts}, ["prompts"]), response_schema=saved, **write)
    api.add("put", "/api/v1/pasu/chat/prompts/firm", operation_id="setPasuChatFirmPrompts",
            summary="Save the firm's prompts",
            description="Administrators only. Takes the place of the whole list, for everyone who can use chat.",
            body_schema=_obj({"prompts": prompts}, ["prompts"]), response_schema=saved, **{**write, "roles": ["admin"]})
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/files", operation_id="addPasuChatFile",
            summary="Keep an upload for a conversation",
            description="Owner only, and an API token also needs files:write. Takes a completed file upload. In a matter's conversation it becomes one of the matter's files, under the matter's access rules, and the matter must be open. In an office conversation only the conversation's readers can open it. Send its file_id and version_id as an attachment of a message.",
            body_schema=_obj({"upload_id": _ID}, ["upload_id"]),
            response_schema=_ATTACHED, success="201", **{**write, "scopes": ["pasu_chat:write", "files:write"]})
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/messages", operation_id="sendPasuChatMessage",
            summary="Send a message to the firm's Pasu assistant",
            description="Owner only. The selection must be an approved catalog key at the revision the picker showed; a blocked or stale choice is a conflict before anything is stored and the draft stays intact. There is no fallback route. The exact route, provider and privacy marker are recorded on the message. Attachments are validated under the caller's own file access: a picture goes to the model as it is, and a PDF, Word file, spreadsheet or text as its words. The files of earlier messages go along again, as far as eight files and the size limit allow. Every file counts as a client's: a message with one, and the rest of its conversation, goes only to a connection that may read client files.",
            body_schema=_obj({
                "text": {"type": "string", "maxLength": 16000},
                "connection_id": {"type": "string"},
                "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"},
                "effort": _EFFORT,
                "attachments": {"type": "array", "items": _ATTACHMENT, "maxItems": 8},
                "replaces": {**_ID, "description": "The caller's own earlier message that this one is an edit of. That message and everything after it are marked as replaced."},
            }, ["text", "connection_id", "connection_revision", "model"]),
            response_schema=_obj({"user": _MESSAGE, "assistant": _MESSAGE}, ["user", "assistant"]),
            success="201", **write)
    api.add("get", "/api/v1/pasu/chat/models", operation_id="listPasuChatModels",
            summary="List the approved Model·Effort picker options",
            description="The picker reads this on open. The first page asks every approved connection for its current models, all at once, and waits only briefly: a provider that is slow or does not answer keeps its saved list. It returns the approved models for the caller and classification with provider labels only. No prompt is sent, no send-time health check, and no endpoint, account or credential metadata. A matter_id asks for the protected classification; without it, general.",
            response_schema=_obj({"models": {"type": "array", "items": _MODEL}, "missing": {"type": "array", "items": _MISSING, "description": "Connected providers that offer no model here, and why."}, "refreshing": {"type": "boolean", "description": "Some providers are still being asked for their current models. Read the first page again shortly."}, "manage": {"type": "string", "description": "Where an administrator manages connections; empty for everyone else."},
                "page": _obj({"limit": {"type": "integer", "minimum": 1, "maximum": 200}, "next_cursor": _null({"type": "string"})}, ["limit", "next_cursor"])}, ["models", "missing", "refreshing", "manage", "page"]),
            query=["limit"], extra_parameters=[{
                "in": "query", "name": "cursor", "required": False, "schema": {"type": "string"},
                "description": "Opaque cursor returned by the previous model page.",
            }, {"in": "query", "name": "conversation_id", "required": False, "schema": _ID,
                "description": "Ask for the authorized classification of this conversation (matter, inherited protected project sources, or protected history) instead of general."},
               {"in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "Ask for the protected classification of this matter instead of general."},
               {"in": "query", "name": "files", "required": False, "schema": {"type": "boolean", "default": False},
                "description": "The next message has files. Every file counts as a client's, so this asks for the protected classification."},
               {"in": "query", "name": "bot_id", "required": False, "schema": _ID,
                "description": "The bot that a new conversation is with. Its notes can call for the protected classification."}],
            **read)
    place = [
        {"in": "query", "name": "conversation_id", "required": False, "schema": _ID, "description": "The conversation that the words are for."},
        {"in": "query", "name": "matter_id", "required": False, "schema": _ID, "description": "The matter that a new conversation will be bound to."},
        {"in": "query", "name": "bot_id", "required": False, "schema": _ID, "description": "The bot that a new conversation is with."},
        {"in": "query", "name": "files", "required": False, "schema": {"type": "boolean", "default": False},
         "description": "The next message has files, and every file counts as a client's."},
    ]
    api.add("get", "/api/v1/pasu/chat/voice", operation_id="getPasuChatVoice",
            summary="Read whether voice typing works in a conversation",
            description="Voice typing uses the model that an administrator chose for it. In a conversation that counts as a client's, that model's connection must be allowed to read client files. Nothing is sent to a provider.",
            response_schema=_obj({
                "ready": {"type": "boolean"},
                "why": {"type": "string", "description": "Why it doesn't work here; empty when it does."},
                "name": {"type": "string", "description": "The connection that hears the recording; empty when none was chosen."},
                "max_seconds": {"type": "integer", "minimum": 1, "description": "How long one recording may be."},
            }, ["ready", "why", "name", "max_seconds"]), extra_parameters=place, **read)
    api.add("post", "/api/v1/pasu/chat/voice", operation_id="typePasuChatVoice",
            summary="Turn a recording into words for the message box",
            description="The body is one recording of at most 16 MB: audio/webm, audio/mp4, audio/x-m4a, audio/ogg, audio/mpeg or audio/wav. The words come back and go nowhere else: no message is sent, and the recording is not kept. The text is empty when nothing was said.",
            request_content={kind: {"schema": {"type": "string", "contentMediaType": kind}} for kind in
                             ["audio/webm", "audio/mp4", "audio/x-m4a", "audio/ogg", "audio/mpeg", "audio/wav"]},
            response_schema=_obj({"text": {"type": "string"}}, ["text"]), extra_parameters=place, **write)
    api.add("get", "/api/v1/pasu/chat/oversight", operation_id="listPasuChatOversight",
            summary="List shared conversations for oversight",
            description="Administrator only: metadata and message counts of shared conversations, never message bodies. An admin reads one shared conversation's content through the detail route; private conversations never appear here.",
            response_schema=_obj({"conversations": {"type": "array", "items": _OVERSIGHT}, "page": _KEYSET_PAGE}, ["conversations", "page"]),
            query=["limit"], extra_parameters=[_KEYSET, _CURSOR, {
                "in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "Only shared conversations bound to this matter.",
            }], **{**read, "roles": ["admin"]})
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/shares", operation_id="sharePasuChatConversation",
            summary="Share a conversation with a colleague",
            description="Owner only, and the conversation must already be marked shared. The target must be an active staff user. Sharing grants read access only: the reader cannot edit, send, file or re-share.",
            body_schema=_obj({"user_id": _ID}, ["user_id"]),
            response_schema=_SHARE, success="201", **write)
    api.add("delete", "/api/v1/pasu/chat/shares/{share_id}", operation_id="revokePasuChatShare",
            summary="Revoke a share",
            description="Owner only. Denial is immediate: the named reader loses access on the next request. Making the conversation private revokes every share at once.",
            response_schema=_obj({"deleted": {"type": "boolean"}}, ["deleted"]),
            **write)
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/filing", operation_id="filePasuChatTranscript",
            summary="File the conversation transcript",
            description="Owner only, and an API token also needs pasu_chat:read to export conversation content and files:write to file it. Files through the existing file-store rules to a matter folder or the office library. Saving twice with an unchanged transcript adds no version: the save is one idempotent versioned write per destination. Filings never cross matter access. A matter filing requires a non-null folder_id and is refused with 400 when the matter is closed or archived. An office filing takes neither matter_id nor folder_id.",
            body_schema={"oneOf": [
                _obj({
                    "destination": {"type": "string", "enum": ["office"]},
                }, ["destination"]),
                _obj({
                    "destination": {"type": "string", "enum": ["matter"]},
                    "matter_id": _FILING_ID,
                    "folder_id": _FILING_ID,
                }, ["destination", "matter_id", "folder_id"]),
            ]},
            response_schema=_obj({"created": {"type": "boolean"}, "filing": _FILING}, ["created", "filing"]),
            **{**write, "scopes": ["pasu_chat:write", "pasu_chat:read", "files:write"]})
    api.add("get", "/api/v1/pasu/chat/conversations/{conversation_id}/task-candidates", operation_id="searchPasuChatTaskCandidates",
            summary="Search authorized board cards for a conversation",
            description="Owner only, and an API token also needs pasu_tasks:read. Returns only board cards the caller can already access. Search matches title, owner, creator, and matter or office context. Unauthorized cards never appear, including when a raw task id is supplied as the query.",
            response_schema=_obj({"cards": {"type": "array", "items": _obj({
                "id": _ID, "title": {"type": "string"}, "owner_id": _ID, "owner_name": {"type": "string"},
                "matter_id": _ID, "matter_name": {"type": "string"},
            }, ["id", "title", "owner_name", "matter_name"])},
                "next_cursor": _null({"type": "string"}),
            }, ["cards", "next_cursor"]),
            extra_parameters=[{
                "in": "query", "name": "q", "required": False, "schema": {"type": "string", "maxLength": 250},
                "description": "Search text matched against card title, owner, creator, and matter or office context.",
            }, {
                "in": "query", "name": "limit", "required": False, "schema": {"type": "integer", "minimum": 1, "maximum": 200},
                "description": "Maximum cards to return.",
            }, {
                "in": "query", "name": "cursor", "required": False, "schema": {"type": "string"},
                "description": "Keyset cursor: the last card id of the previous page. Pages are ordered by id DESC so identical titles remain reachable.",
            }],
            **{**read, "scopes": ["pasu_chat:read", "pasu_tasks:read"]})
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/task-links", operation_id="linkPasuChatTask",
            summary="Link a board task to the conversation",
            description="Owner only, and an API token also needs pasu_tasks:read because linking reads and references board tasks. Only while the Kanban board module is enabled. The task must be one the caller can already access. Linking is optional; layout changes never alter conversation permissions.",
            body_schema=_obj({"task_id": _ID}, ["task_id"]),
            response_schema=_obj({"task_id": _ID, "created_at": _STAMP}, ["task_id", "created_at"]),
            success="201", **{**write, "scopes": ["pasu_chat:write", "pasu_tasks:read"]})
    api.add("get", "/api/v1/pasu/chat/messages/{message_id}/stream", operation_id="streamPasuChatMessage",
            summary="Follow a reply as it is written",
            description="Server-sent events, for whoever may read the conversation. \"delta\" events carry {\"text\"}: first everything written so far, then each new piece. One \"done\" event ends the stream with the settled message, whose body is the whole reply. A reply that has already settled answers at once. Access is checked again while a long reply is written.",
            response_schema={"type": "string"}, content_type="text/event-stream", **read)
    api.add("post", "/api/v1/pasu/chat/messages/{message_id}/cancel", operation_id="cancelPasuChatMessage",
            summary="Cancel a pending reply",
            description="Owner only. Cancels a reply that has not settled; a reply that finished first makes the cancel a conflict. A cancelled reply can be retried with its recorded selection.",
            response_schema=_MESSAGE, **write)
    api.add("post", "/api/v1/pasu/chat/messages/{message_id}/retry", operation_id="retryPasuChatMessage",
            summary="Ask for another answer in place of a reply",
            description="Owner only. Without a body it re-runs the recorded connection, revision, model and effort exactly: a stale revision is a conflict, never a silent re-route. With a body, the model it names answers instead. The new reply carries retry_of the original message, which is marked as replaced. Replacing a complete reply also marks everything after it. A picture or video is asked for again, and paid for again, with the recorded model, and takes no body.",
            body_schema=_obj({
                "connection_id": {"type": "string"}, "connection_revision": {"type": "integer", "minimum": 1},
                "model": {"type": "string"}, "effort": _EFFORT,
            }, ["connection_id", "connection_revision", "model"]),
            response_schema=_MESSAGE, success="201", **write)
    api.spec["paths"]["/api/v1/pasu/chat/messages/{message_id}/retry"]["post"]["requestBody"]["required"] = False
    api.add("post", "/api/v1/pasu/chat/messages/{message_id}/offers/{offer_id}", operation_id="answerPasuChatOffer",
            summary="Answer what a bot offered to do",
            description="Owner only, and only in a signed-in session: an API token is refused, because a person has to answer. Yes does it as the caller, with the caller's own rights: it adds or changes a task, adds a line to the notes that the caller's bots read, or it starts a staff meeting, whose ID comes back as meeting_id. Undo takes it back after a yes, unless the task or note has changed since; a task that was added is waived, never deleted, and a meeting that started can't be undone, only ended. Repeating an answer does nothing more. A yes to use_connection sends it once, with the words in with when the person changed them, and the next message in the conversation answers from what came back; it can't be undone.",
            body_schema=_obj({"decision": {"type": "string", "enum": ["yes", "no", "undo"]}, "with": {"type": "object", "additionalProperties": True}}, ["decision"]),
            events=["pasu_task.created", "pasu_task.updated"], extra_access={"event_read_scopes": ["pasu_tasks:read"]},
            response_schema=_MESSAGE, **write)
    making = _obj({"picture": _MAKER, "video": _MAKER, "lengths": {"type": "array", "items": {"type": "integer"}, "description": "Video lengths to offer, in seconds."},
                   "manage": {"type": "string", "description": "Where an administrator chooses the models; empty for everyone else."}},
                  ["picture", "video", "lengths", "manage"])
    api.add("get", "/api/v1/pasu/chat/conversations/{conversation_id}/making", operation_id="getPasuChatMaking",
            summary="What makes pictures and videos in this conversation",
            description="The administrator's model for each, about what it costs, and what is missing when this conversation can't use it. A conversation that can hold client information needs a connection that may read client files.",
            response_schema=making, **read)
    api.add("get", "/api/v1/pasu/chat/making", operation_id="startPasuChatMaking",
            summary="What makes pictures and videos in a new conversation",
            description="The same as getPasuChatMaking, before a conversation exists. Nothing is created and no provider is asked.",
            response_schema=making, extra_parameters=[{
                "in": "query", "name": "matter_id", "required": False, "schema": _ID,
                "description": "The matter the conversation will be bound to.",
            }, {
                "in": "query", "name": "bot_id", "required": False, "schema": _ID,
                "description": "The bot the conversation will be with.",
            }], **read)
    api.add("post", "/api/v1/pasu/chat/conversations/{conversation_id}/making", operation_id="makePasuChatMedia",
            summary="Make a picture or a short video",
            description="Owner only. Sends the words, and the picture or video to start from, to the administrator's model for that kind, and costs money at the provider. It answers at once with a pending reply; the work goes on when nobody waits for it, and the reply ends as complete with media, or as failed with a problem. One at a time in a conversation. A changed video keeps its length. The result stays with the conversation until filePasuChatMedia saves a copy.",
            body_schema=_obj({"kind": _MAKE_KIND, "text": {"type": "string", "minLength": 1, "maxLength": 16000}, "shape": _SHAPE, "seconds": _SECONDS,
                              "from": {**_ID, "description": "A message of this conversation whose picture or video to change, or whose picture a video starts from."}}, ["kind", "text"]),
            response_schema=_obj({"user": _MESSAGE, "assistant": _MESSAGE}, ["user", "assistant"]),
            success="201", **write)
    api.add("get", "/api/v1/pasu/chat/messages/{message_id}/media", operation_id="getPasuChatMedia",
            summary="Read a picture or video of a conversation",
            description="For everyone who can read the conversation. It answers range requests. With download=true it comes as a file, and the download is logged.",
            extra_parameters=[{"in": "query", "name": "download", "required": False, "schema": {"type": "boolean", "default": False},
                               "description": "Send it as a file to keep."}],
            response_content={"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}},
            **{**read, "scopes": ["pasu_chat:read", "files:read"]})
    api.add("post", "/api/v1/pasu/chat/messages/{message_id}/media/filing", operation_id="filePasuChatMedia",
            summary="Save a picture or video to the firm's files",
            description="Owner only. Saves a copy to the office files, or to an open matter and, if given, one of its folders. A matter's own conversation saves only to that matter or to the office files. The copy is named as made by AI, and document processing never reads it.",
            body_schema={"oneOf": [
                _obj({"destination": {"type": "string", "enum": ["office"]}}, ["destination"]),
                _obj({"destination": {"type": "string", "enum": ["matter"]}, "matter_id": _FILING_ID, "folder_id": _FILING_ID}, ["destination", "matter_id"]),
            ]},
            response_schema=_obj({"file_id": _ID, "name": {"type": "string"}, "destination": {"type": "string", "enum": ["matter", "office"]}}, ["file_id", "name", "destination"]),
            success="201", **{**write, "scopes": ["pasu_chat:write", "pasu_chat:read", "files:write"]})
