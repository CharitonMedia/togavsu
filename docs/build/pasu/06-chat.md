# PASU-06: Native model-agnostic chat and conversation filing

Status: implemented on `pasu/06-chat`; awaiting exact-head CI and independent Codex checkpoint.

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

### Chats with a bot
A conversation can carry a `bot_id`. It is stored, shared, filed and searched like any other (`internal/core/pasu_chat_bots.go`); the bot decides what the model is told and which model is offered first.

- **Told:** the firm's prompt, then `pasuBotChatRules`, the bot's instructions, and the person's own prompt. The ICM notes and skills that the person may read through that bot come first in the message, in their untrusted frame. A chat gives a bot no tools of its own; see offers below.
- **Model:** the chat's own pick, then what the person picked for the bot, the bot's default, the `assistant` job, and the `chat` job. The operation is still `inference.Chat`.
- **Class:** a matter, a file, or one note marked protected makes the whole conversation protected. It is checked at send, at retry and again before the call.
- **Stopped:** a paused, archived or hidden bot, or one without the matter scope in a matter's chat, refuses new messages. The conversation stays readable.
- **Offers:** `internal/core/pasu_chat_offers.go`. A bot can end an answer with up to three `offer` blocks: `add_task`, `change_task` or `remember`. They are plain text, so any model can write them. They are taken out of the answer, checked against what the bot may offer, and stored with the message. `POST /api/v1/pasu/chat/messages/{message_id}/offers/{offer_id}` answers one with `yes`, `no` or `undo`. A yes runs through the task service or the ICM notes as the person who pressed it, once for each offer. Tasks need the `task.read` tool, and remembering needs `icm.write`. To add a kind, extend `accept`, `prompt`, `doPasuOffer` and `undoPasuOffer`, the contract, and `offerNode` in `pasu-chat.js`.
- **Lists:** `bot_id=<id>` lists the caller's chats with one bot and `bot_id=none` the rest. `POST .../seen` clears the count of new answers without changing the conversation's version.

## Validation
Implemented on `pasu/06-chat` with native Go unit, settings, API contract, and Postgres integration coverage; exact revision checks and independent Codex review run on PR #363.
