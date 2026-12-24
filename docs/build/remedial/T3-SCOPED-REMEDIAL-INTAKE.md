# T3 scoped intake: core release remediation

Implementation assignment: `pr:412`. The acceptance contract in `docs/build/acceptance-locks.json` is authoritative. This PR extends the existing restricted T3 intake; it does not create a general dispatch API.

## Assigned PRs

Existing assignments remain unchanged: #318 and #313. Add only these five approved core implementation PRs on `main`:

- #408 — `remedial/core-share-with-client`
- #409 — `remedial/core-document-classification`
- #410 — `remedial/core-financial-history-ui`
- #411 — `remedial/core-provenance-matter-fields`
- #415 — `remedial/intake-core-release-blockers`

The new PRs are independent of the older #318/#313 sequence. The existing #313-to-#318 dependency remains intact. Do not impose an unrelated predecessor dependency on the new remediation PRs.

## Implementation requirements

1. The T3 bridge, `scoped_pr_intake.py`, gateway admission allowlist and restricted Desk MCP adapter recognize only #408, #409, #410, #411 and #415 in addition to the existing assignments #318 and #313.
2. `pr_contract` returns the live PR base/head and exact owner-approved contract for each new PR. `request_dispatch` accepts only those exact assigned PRs. `request_disposition` requires the current 40-character head and `repair` or `rebuild`.
3. Unknown PRs, wrong repositories, non-main base branches, stale heads, missing locks, unapproved contracts and duplicate dispatches are refused before a worker receives a prompt.
4. Preserve existing global STOP behavior, unrelated holds, exact dependency checks, three-correction accounting, isolated lane execution, independent Codex review, CI and protected merge gates.
5. T3 remains external free-first using the already approved non-Zen routes and existing budget/ZDR checks. Do not add OpenCode Zen, alter the $39/day hard cap, enable non-ZDR/private-data routes or move local Qwens to T3.
6. Tests cover allowed PRs, unknown PR rejection, stale base/head, missing lock, duplicate request, independent dependency grouping, provider-route allowlist and unchanged spend/privacy controls.

## Non-goals

No module PR dispatch, no global STOP removal, no production data, no migration, no deployment and no release publication. The STOP file remains an operator-controlled hold; this PR only prepares the bounded assignments and their admission checks.
