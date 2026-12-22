# Owner-approved free-first build routing

Scope: controller and development worker infrastructure only; preserve all existing task contracts, holds, tests and release gates.

- BUILD-01: Free-first worker routing on LawLab; no Cursor, Claude, paid OpenCode Go or Codex development dispatch.
- BUILD-02: CheaperInference integration with a hard shared $39/day maximum including in-flight reservations; fail closed on uncertain spend or pricing.
- BUILD-03: Privacy enforcement: no client data, credentials or private source sent to external providers; non-ZDR routes require explicit permission, and private data requires ZDR.
- BUILD-04: Codex restricted to independent checkpoint reviews on Render-1.

Owner approval: Patrick Nolan, December 21, 2026. Approved. Get that PR merged with those four acceptance criteria locked. Keep the $39/day hard cap and everything else on hold.

Validation: one targeted controller/worker policy test cycle using synthetic inputs only; existing required checks remain unchanged.
