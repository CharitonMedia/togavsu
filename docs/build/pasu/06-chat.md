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

### Model and effort picker

- Place a compact **Model · Effort** chooser below the prompt. Opening it shows a left provider rail, searchable model list on the right and effort controls below. Allow stacking on phones. Provider configuration remains desktop-only.
- Implement one reusable picker and view model shared with #364. Refresh approved catalog metadata from #362 on open. No polling, Send-time health checks, exposed keys, internal endpoints or raw connection records.
- Browsing a provider leaves the current selection unchanged. Explicit model selection binds the exact connection ID, connection revision and provider model.
- Show only effort options advertised for that model, including Auto only when advertised. Hide effort controls when unsupported. Allow independent effort changes without reselecting the model. Never infer a substitute.
- Keep next-send model and effort with the draft. If a saved choice becomes unavailable, display it as blocked, preserve the draft and prevent inference requests or fallback until explicitly resolved.
- Accepted sends retain their actual model, connection revision and effort historically. Later changes leave history intact. Explicitly identify unknown or blocked selections.
- Verify keyboard navigation, accessible labels, visible focus, Escape dismissal, focus restoration and distinct loading, empty and unavailable states across desktop and phone layouts.

**Comparison references** — [OpenMausBot](https://github.com/milind-soni/OpenMausBot/blob/a227aaf37b518e173c0a81a146ed89b6ae01c901/src/components/ModelPicker.tsx#L465-L492) · [T3 Code](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/apps/web/src/components/chat/ProviderModelPicker.tsx#L145-L161)

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
