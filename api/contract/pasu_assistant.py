"""PASU-08 objective-driven assistant plans and bounded specialist stage runs."""

from contract.model import _page
from contract.schemas import _obj


def add_pasu_assistant_routes(api) -> None:
    plans = "/api/v1/pasu/assistant/plans"
    plan = plans + "/{plan_id}"
    common = dict(tag="Pasu", features=["pasu-assistant"], roles=["admin", "attorney", "staff"])
    read = ["pasu_assistant:read"]
    write = ["pasu_assistant:write"]
    api.add("get", plans, operation_id="listPasuAssistantPlans", summary="List assistant plans",
            description="Pages plans newest first. Every staff caller sees firm plans; a plan with a matter stays behind that matter's visibility rule. Each plan carries its scoped stages and, once started, its run progress.",
            scopes=read, paginate=True, response_schema=_page("PasuAssistantPlan"), writes=False, **common)
    api.add("post", plans, operation_id="proposePasuAssistantPlan", summary="Propose an assistant plan",
            description="Turns one bounded office objective into a reviewable scoped plan: staged inputs, actions, outputs, checks and dependencies, all inside the firm's already approved inference routes. With no stage list the plan is derived from the objective: summarize proposes document_summary; schedule, meeting, deadline or calendar proposes scheduling_proposal; draft, prepare or write proposes draft. An ordinary multi-word office objective that matches none of those becomes a draft. Pinning an input also proposes a document_summary stage. A recognized greeting or courtesy phrase is refused unless an input is pinned or a stage list is provided. A personal API token also needs files:read when a stage pins an input file.",
            scopes=[*write, "files:read"], body="PasuAssistantPropose", response="PasuAssistantPlan", success="201", **common)
    api.add("get", plan, operation_id="getPasuAssistantPlan", summary="Read an assistant plan",
            description="Reads the plan with its scoped stages and, once started, its single run. An inaccessible plan matter is not_found.",
            scopes=read, response="PasuAssistantPlan", writes=False, **common)
    api.add("patch", plan, operation_id="editPasuAssistantPlan", summary="Edit a proposed assistant plan",
            description="Staff edit before the one decision: title, objective and a full replacement of the stage list against the plan's current version. Pins are revalidated inside the plan's own matter; a stale version or a decided plan conflicts. A personal API token also needs files:read when a stage pins an input file.",
            scopes=[*write, "files:read"], body="PasuAssistantEdit", response="PasuAssistantPlan", **common)
    api.add("post", plan + "/decision", operation_id="decidePasuAssistantPlan", summary="Take the plan's one decision",
            description="Accept or reject a proposed plan, once. Accept creates exactly one canonical Pasu Kanban task per stage that requires assignment, in position order, in the same transaction, and each created task emits its own pasu_task.created; reject closes the proposal and emits nothing. A decided plan is final. A personal API token also needs pasu_tasks:write when a stage requires assignment.",
            scopes=[*write, "pasu_tasks:write"], body="PasuAssistantDecision", response="PasuAssistantPlan",
            events=["pasu_task.created"], extra_access={"event_read_scopes": ["pasu_tasks:read"]}, **common)
    api.add("post", plan + "/runs", operation_id="startPasuAssistantRun", summary="Start the plan's single run",
            description="Opens the one run of an accepted plan, empty and in progress; every stage starts pending. A second run conflicts. Send an empty JSON object; any field is rejected.",
            scopes=write, body_schema=_obj({}, []), response="PasuAssistantRun", success="201", **common)
    api.add("get", "/api/v1/pasu/assistant/runs/{run_id}", operation_id="getPasuAssistantRun",
            summary="Read run progress",
            description="Reads the run with every stage's current state, attempt number, artifact reference and latest checkpoint. Run access follows its plan's matter.",
            scopes=read, response="PasuAssistantRun", writes=False, **common)
    api.add("get", "/api/v1/pasu/assistant/runs/{run_id}/stages/{stage_id}/orientation",
            operation_id="getPasuAssistantOrientation", summary="Read a stage's worker orientation",
            description="What a fresh authorized worker reads before its first attempt: the stage contract, the plan objective and data class, dependency states, the immutable attempt history and the approved bot-stage model routes for this data class. The run must own the stage. Reading the models requires the Pasu bots switch on.",
            scopes=read, response="PasuAssistantOrientation", writes=False, **common)
    api.add("post", "/api/v1/pasu/assistant/stages/{stage_id}/execute", operation_id="executePasuAssistantStage",
            summary="Execute one fenced specialist attempt",
            description="Runs exactly one approved model call for the stage's current attempt: it fences the attempt with a lease, records the immutable started checkpoint, dispatches only the selected approved route, then records the deterministic checks and the versioned artifact file. A failed check pauses the run with a sanitized marker for a corrected attempt on another approved model. The stage state machine fences duplicates, so this operation refuses an Idempotency-Key. Returns 200 with the failed stage run when checks fail; 409 while the stage is running, fenced or dependent. A personal API token always needs files:write; it also needs files:read when the stage pins an input, and pasu_assistant:read, pasu_tasks:read, pasu_tasks:write and files:read when the stage carries a linked Kanban task.",
            scopes=[*write, *read, "pasu_tasks:read", "pasu_tasks:write", "files:read", "files:write"],
            body="PasuAssistantExecute", response="PasuAssistantStageRun",
            events=["pasu_task.updated"], extra_access={"event_read_scopes": ["pasu_tasks:read"]}, **common)
    api.add("post", "/api/v1/pasu/assistant/stages/{stage_id}/resume", operation_id="resumePasuAssistantStage",
            summary="Resume an interrupted stage from its unfinished checkpoint",
            description="Continues the current attempt only when a started checkpoint already exists. Resume is refused when the stage has zero checkpoints; retry with execute instead. The unfinished checkpoint is reused, so a resume never creates a duplicate task, draft, or artifact. The stage state machine fences duplicates, so this operation refuses an Idempotency-Key.",
            scopes=[*write, *read, "pasu_tasks:read", "pasu_tasks:write", "files:read", "files:write"],
            body="PasuAssistantExecute", response="PasuAssistantStageRun",
            events=["pasu_task.updated"], extra_access={"event_read_scopes": ["pasu_tasks:read"]}, **common)
    api.add("post", "/api/v1/pasu/assistant/stages/{stage_id}/review", operation_id="reviewPasuAssistantStage",
            summary="Review a stage that awaits review",
            description="An admin, attorney or staff member decides a stage whose attempt passed its checks and awaits review. Approve completes the stage and, when it carries a linked Kanban task, completes that task; reject fails the stage with a sanitized marker and reopens the run for a corrected attempt. The stage state machine fences duplicates, so this operation refuses an Idempotency-Key. A personal API token also needs pasu_tasks:read and pasu_tasks:write when approving a stage with a linked task.",
            scopes=[*write, "pasu_tasks:read", "pasu_tasks:write"],
            body="PasuAssistantReview", response="PasuAssistantStageRun",
            events=["pasu_task.updated"], extra_access={"event_read_scopes": ["pasu_tasks:read"]},
            **common)
