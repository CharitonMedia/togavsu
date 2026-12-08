# Togavsu build instructions

Read togavsu-core-prd.md first. It is the approved product scope. Module tasks also read togavsu-initial-modules-prd.md, the approved scope for the initial modules (core PRD section 9.10). Read docs/build/WORKFLOW.md and your assignment in docs/build/tasks.json before editing.

## Implementation
Implementation agents work in isolated hosted workspaces, one branch and workspace per assignment. The required check named "Codex checkpoint" (.github/workflows/codex-checkpoint.yml) is a read-only Claude Code review on Opus of the exact base and head revisions. Start with at most four implementation agents plus one integration lead. Never use client data, production services, or Patrick's machines for builds or test installs.

The integration lead owns shared contracts, dependency pins, migration numbering, integration, and merges. Domain agents own only their assigned paths. Propose a change to another agent's interface in the PR; never make it on your own. No direct pushes to main, force pushes, self-merges, or skipped checks. Commit and push explicit changed paths.

Every task maps to PRD sections and acceptance IDs in docs/build/acceptance.json. Deliver working behavior, with tests for the success path and the failure path. Never mark a phase complete from a scaffold, mock, skipped test, or passing documentation checks. Distinguish implemented, tested, and pending.

Use the Go standard library and existing dependencies before adding abstractions or dependencies. Do not cut a PRD requirement to simplify code. Known deliberate shortcuts carry a ponytail comment naming ceiling and upgrade trigger; update PONYTAIL-DEBT.md. Builders don't assume Claude Code slash commands or hooks run; do the equivalent simplification review explicitly and record net line count and debt count.

## Code Review Rules
- Verify assigned requirements and acceptance cases against the actual diff and evidence. Report missing required behavior and tests as findings that name the fix; list unfinished scope apart from regressions.
- Matter walls, roles, and attorney-only redaction must apply in services across UI, API, MCP, search, reports, file access, and module extensions. UI checks alone do not satisfy access control.
- Preserve append-only trust/audit ledgers and immutable file versions; use reversals, typed file relationships, and page/timestamp citations. Respect person-locked Doc Tender fields on reprocessing.

Review a named base SHA and head SHA. A pass applies only to those SHAs; changes require another review. Fail closed on unavailable reviews, invalid output, missing evidence, or unresolved findings. The implementation agent must not write its own passing review. The checkpoint review complements executable tests, visual QC, and final clean-install acceptance.
