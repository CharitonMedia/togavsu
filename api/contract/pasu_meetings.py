"""Staff meetings that a bot listens to: the sound goes in, tasks on the board come out."""

from contract.schemas import _dt, _obj, _uuid

_ID = _uuid()
_NO_ID = {"type": "string", "description": "A user's ID; empty when it is nobody."}
_STATE = {"type": "string", "enum": ["on", "ending", "done"]}
_ACCESS = "Whoever started the meeting, administrators, and the staff who were heard in it or got a task from it."
_BY_HAND = "Only whoever started the meeting or an administrator, and only in a signed-in session: an API token is refused."

_MEETING = _obj({
    "id": _ID, "title": {"type": "string", "maxLength": 120}, "state": _STATE, "version": {"type": "integer"},
    "bot_id": {"type": "string"}, "bot_name": {"type": "string"},
    "started_at": _dt(), "ended_at": {"type": "string", "description": "Empty while the meeting goes on."},
    "elapsed": {"type": "number", "description": "How many seconds ago it started, by the server's clock."},
    "runs": {"type": "boolean", "description": "The caller may change it."},
    "pieces": {"type": "array", "items": {"type": "integer"}, "description": "The pieces of sound that are here."},
    "waiting": {"type": "integer", "description": "How many of them aren't words yet."},
    "missing": {"type": "integer", "description": "After the end: how many the page that listened still has."},
    "problem": {"type": "string", "description": "What the bot waits for, in words for people; empty when nothing."},
    "round_done": {"type": "boolean", "description": "The round in which everybody says their name is words."},
    "voices": {"type": "array", "items": _obj({
        "voice": {"type": "string"}, "user_id": _NO_ID, "name": {"type": "string"},
        "said": {"type": "string", "description": "What the voice said in the round, to know it by."},
    }, ["voice", "user_id", "name", "said"])},
    "line_count": {"type": "integer"},
    "lines": {"type": "array", "items": _obj({
        "at": {"type": "number", "description": "Seconds since the start."}, "voice": {"type": "string"},
        "who": {"type": "string"}, "text": {"type": "string"},
    }, ["at", "voice", "who", "text"])},
    "cards": {"type": "array", "items": _obj({
        "id": _ID, "task_id": _ID, "title": {"type": "string"}, "who": _NO_ID, "who_name": {"type": "string"},
        "due": {"type": "string", "description": "YYYY-MM-DD, or empty."}, "state": {"type": "string", "enum": ["open", "done", "waived"]},
        "quote": {"type": "string", "description": "The words that it comes from."}, "by": {"type": "string"}, "at": {"type": "number"},
        "maybe": {"type": "boolean", "description": "A person should look at it."}, "why": {"type": "string", "description": "What isn't clear about it."},
        "again": {"type": "boolean", "description": "The task was on the board before the meeting."}, "off": {"type": "boolean", "description": "It was taken off the board."},
    }, ["id", "task_id", "title", "who", "who_name", "due", "state", "quote", "by", "at", "maybe", "why", "again", "off"])},
    "summary": {"type": "array", "items": {"type": "string"}, "description": "What was reported and decided, once it is written up."},
    "staff": {"type": "array", "items": _obj({
        "id": _ID, "name": {"type": "string"}, "initials": {"type": "string"}, "tint": {"type": "string"},
    }, ["id", "name", "initials", "tint"])},
}, ["id", "title", "state", "version", "bot_id", "bot_name", "started_at", "ended_at", "elapsed", "runs", "pieces", "waiting", "missing", "problem",
    "round_done", "voices", "line_count", "lines", "cards", "summary", "staff"])


def add_pasu_meetings_routes(api) -> None:
    common = dict(tag="Pasu", features=["pasu-bots"], roles=["admin", "attorney", "staff"])
    read = {**common, "scopes": ["pasu_bots:read"], "writes": False}
    write = {**common, "scopes": ["pasu_bots:write"]}
    tasks = dict(events=["pasu_task.created", "pasu_task.updated"], extra_access={"event_read_scopes": ["pasu_tasks:read"]})
    one = "/api/v1/pasu/meetings/{meeting_id}"

    api.add("get", "/api/v1/pasu/meetings", operation_id="listPasuMeetings",
            summary="List staff meetings that a bot listened to",
            description=_ACCESS + " Newest first.",
            response_schema=_obj({"meetings": {"type": "array", "items": _obj({
                "id": _ID, "title": {"type": "string"}, "state": _STATE, "started_at": _dt(), "mine": {"type": "boolean"},
            }, ["id", "title", "state", "started_at", "mine"])}}, ["meetings"]), **read)
    api.add("post", "/api/v1/pasu/meetings", operation_id="startPasuMeeting",
            summary="Start a staff meeting",
            description="Only in a signed-in session. Starting it is the caller's yes to the tasks that the bot puts on the board from it, for this one meeting. It is refused, in words for people, while no model can hear or read a meeting.",
            body_schema=_obj({"bot_id": {"type": "string", "description": "The bot that listens; empty for none."},
                              "title": {"type": "string", "maxLength": 120}}, []),
            response_schema=_MEETING, success="201", **write)
    api.add("get", one, operation_id="getPasuMeeting",
            summary="Read a staff meeting",
            description=_ACCESS + " Each card shows its task as it stands on the board now.",
            response_schema=_MEETING, extra_parameters=[{
                "in": "query", "name": "from_line", "required": False, "schema": {"type": "integer", "minimum": 0},
                "description": "Leave out this many lines, because the caller has them.",
            }], **read)
    api.add("delete", one, operation_id="deletePasuMeeting",
            summary="Delete what was said in a meeting",
            description=_BY_HAND + " The words are gone for good, and the tasks stay on the board. The meeting has to be over.",
            response_schema=_obj({"deleted": {"type": "boolean"}}, ["deleted"]), **write)
    api.add("put", one + "/pieces/{piece}", operation_id="hearPasuMeetingPiece",
            summary="Send a piece of a meeting's sound",
            description=_BY_HAND + " The body is one whole recording of at most 8 MB and 180 seconds: audio/webm, audio/mp4, audio/x-m4a, audio/ogg, audio/mpeg or audio/wav. Piece 0 is the round in which everybody says their name, and the others count from 1. Sending a piece again changes nothing. One that comes up to two days after the end is still written up. The sound is kept, sealed, only until it is words.",
            request_content={kind: {"schema": {"type": "string", "contentMediaType": kind}} for kind in
                             ["audio/webm", "audio/mp4", "audio/x-m4a", "audio/ogg", "audio/mpeg", "audio/wav"]},
            response_schema=_obj({"piece": {"type": "integer"}, "state": _STATE}, ["piece", "state"]),
            extra_parameters=[
                {"in": "query", "name": "at", "required": True, "schema": {"type": "number", "minimum": 0}, "description": "When the piece began, in seconds since the start."},
                {"in": "query", "name": "seconds", "required": True, "schema": {"type": "number", "exclusiveMinimum": 0, "maximum": 180}, "description": "How long it is."},
            ], **tasks, **write)
    api.add("post", one + "/voices", operation_id="namePasuMeetingVoice",
            summary="Say whose voice it is",
            description=_BY_HAND + " What the voice took on goes to that person, unless somebody has it by now.",
            body_schema=_obj({"voice": {"type": "string"}, "user_id": _NO_ID}, ["voice", "user_id"]),
            response_schema=_MEETING, **tasks, **write)
    api.add("post", one + "/end", operation_id="endPasuMeeting",
            summary="End a staff meeting",
            description=_BY_HAND + " The bot stops listening, reads all of it once more, and writes it up. Everybody who got a task hears of it once.",
            body_schema=_obj({"rest": {"type": "array", "items": {"type": "integer", "minimum": 0}, "maxItems": 1000, "description": "The pieces that the page has yet to send. The end waits up to an hour for them."},
                              "now": {"type": "boolean", "description": "Finish without what isn't words yet."}}, []),
            response_schema=_MEETING, **tasks, **write)
    api.add("post", one + "/cards", operation_id="decidePasuMeetingCards",
            summary="Decide on the tasks of a meeting",
            description=_BY_HAND + " Off takes a task off the board, and back puts it there again; it is never deleted. Right takes the maybe away. Give assigns it. Without a card_id it is about all of the meeting's tasks, except give. A task that was there before the meeting is left alone.",
            body_schema=_obj({"card_id": {"type": "string"}, "decision": {"type": "string", "enum": ["off", "back", "right", "give"]},
                              "user_id": _NO_ID}, ["decision"]),
            response_schema=_MEETING, **tasks, **write)
