# PASU-06: Native model-agnostic chat and conversation filing

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-02, PASU-05

## Scope
Native chat using approved model selector, history, streaming/cancellation where available, context and permitted attachments. Save to authorized matter folder as versioned transcript or general office account; personal draft and explicitly shared conversation, admin oversight. Existing file store and authorization, no implicit public sharing; preserve records if chat disabled. Link chat/response to tasks when board enabled, ordinary model chat works without bots.


Use the same centrally configured Pasu page panels; chat uses scoped references and stage context only when explicitly selected/authorized. Preserve matter and office filing destinations; do not expose private bot memory or unreviewed working artifacts through chat retrieval or implicit sharing.

## Acceptance criteria
Two filing destinations, unique transcript revision/idempotent save, role restrictions and revoked sharing, model unavailable/cancel/retry, visible actual route and privacy marker, API/MCP parity, UI QC.


Personal layout changes do not alter chat scope or filing permissions. Check authorized context reference resolution, denied cross-scope/private memory reads and unchanged saved conversations when layout or feature switches change.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
