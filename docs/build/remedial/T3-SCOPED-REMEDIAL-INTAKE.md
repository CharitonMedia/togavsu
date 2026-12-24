# Proposed controller assignment: scoped T3 intake for release remediation

Planning only. No controller code or worker dispatch until the exact contract is locked and approved.

## Scope

Extend the existing restricted T3 intake to the four new core remedial PRs (#408-#411) on `main`. Keep exact PR/repository/branch/contract checks and the existing free-first external routing. This is a narrow allowlist extension, not a general dispatch API.

## Acceptance

1. The T3 bridge, `scoped_pr_intake.py`, gateway admission allowlist and restricted Desk MCP adapter recognize only PRs #408, #409, #410 and #411 in addition to the existing assignments.
2. `pr_contract` returns the live PR base/head and exact owner-approved contract for each new PR. `request_dispatch` accepts only those exact assigned PRs; `request_disposition` requires the current 40-character head and a supported repair/rebuild mode.
3. Unknown PRs, wrong repositories, non-main base branches, stale heads, missing locks, unapproved contracts and duplicate dispatches are refused before any worker receives a prompt.
4. Existing global STOP behavior, unrelated holds, exact dependency order, three-correction accounting, isolated lane execution and independent Codex/CI/branch-protection merge gates remain unchanged.
5. T3 routing remains external free-first using the already approved non-Zen routes and existing budget/ZDR checks. Do not add OpenCode Zen, alter the $39/day ceiling, enable non-ZDR/private data routes, or move Dot's local Qwens to T3.
6. Tests cover allowed PRs, unknown PR rejection, stale base/head, missing lock, duplicate request, provider-route allowlist and unchanged spend/privacy controls.

## Non-goals

No product code, no changes to any product acceptance contract, no global STOP removal, no dispatch of module PRs, no deployment, and no release publication.
