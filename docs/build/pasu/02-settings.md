# PASU-02: Independent Pasu switches

This change adds three default-on firm settings in **Admin → AI and inference → Pasu** and the shared server admission check. It uses the existing admin form, settings registry, REST and MCP operations, and audit ledger. No extra routes or migration are needed to persist the settings; a missing override reads its registered default, and an explicit off survives reopening the store.

| Surface | Registry key | Disabled behavior for consuming services |
|---|---|---|
| Kanban & Inbox | `pasu.kanban_inbox_enabled` | Hide board and inbox surfaces, stop new inbox admissions and board/inbox writes. Keep the canonical task service and authorized retained-record access. |
| AI Assistants & Workers | `pasu.bots_enabled` | Stop admissions and effects, cancel or safely drain active work subject to current grants, preserve history. |
| AI Chat | `pasu.chat_enabled` | Stop new chat, cancel interactive turns and keep applicable partial status; preserve conversations and filed records. Non-chat bot inference remains independent. |

## Contract for service owners

`internal/pasu.Enabled(ctx, reader, surface)` reads the current registered value; `Require(ctx, reader, surface)` rejects OFF and propagates unavailable or invalid settings without allowing work. Use the typed `KanbanInbox`, `Bots` and `Chat` selectors and the real settings registry. Do not cache an allow across queue admission, dispatch, or an effect; each consuming service rechecks at its server boundaries. This is a feature gate, not an actor, record, budget, provider or tool grant. Firm policy settings are admin-only and do not change user presets.

This stage does not mount a Pasu page, queue, worker or chat implementation. PASU-03 applies the inbox mutation guard; PASU-04 owns sidebar/board visibility (show Pasu if any surface is available); PASU-05/06 enforce chat route and data policy; PASU-07/08 wire bot admission, cancellation, effect checks and explicitly user-initiated work. Re-enabling a setting must not start or replay work. Existing deadlines, core task access and other model features remain independent of these Pasu switches.

## Acceptance

- PASU-02-AC: defaults, eight combinations through registry admission on real mounted settings, denied staff REST/MCP writes, invalid values, shared admin REST/MCP state, rendered admin controls, persistence across reopening, reset and actor audit.
- Exercising nonexistent product routes or synthetic worker stubs would not verify downstream behavior. The consuming PRs own direct-route enforcement, revocation and no replay with actual runtimes.
- No main merge, production deployment or binary promotion. Reversion of this contract after dependent PRs land is a coordinated code change, not a settings reset.
