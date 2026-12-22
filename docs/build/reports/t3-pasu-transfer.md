# Transfer the existing Pasu runtime assignment to T3

Owner authorization, December 22, 2026: implement and activate the controller-only transfer of PR #364 to T3's external free-first lane while Dot retains both Qwens and all Pasu acceptance contracts and dependency order remain unchanged.

Proposed frozen control acceptance (no implementation in this planning revision):

- TRANSFER-01: T3 can direct only its existing assignments and PR #364 through the authenticated Desk MCP. Transfer #364 within its existing Pasu state only after verification that its prior worker is terminal and has no active lease. Dot cannot dispatch or direct #364 after transfer. Preserve the existing agent, run, result, per-defect correction, and contract history; no duplicate assignment, new product PR, or state reset.
- TRANSFER-02: #364 uses only T3's approved external free-first route, with discounted paid fallback through the existing $39/day shared cap and public code/synthetic inputs. Dot's two distinct local Qwen slots remain available exclusively to Dot's other approved Pasu PRs. Exact scoped gateway admission and worker routing must reject wrong-owner routes and duplicate active jobs.
- TRANSFER-03: Retain P07-01–04 verbatim, the exact branch and target, permitted independent parallel development restrictions and verified predecessor/merge ordering. Preserve all required native CI and independently validated checkpoints, branch protections, both legacy STOP files, all unrelated holds and the migration/deployment prohibitions.
- TRANSFER-04: Verify the reviewed controller and Desk adapter are installed, T3's exact #364 direction is accepted when the existing dependency and review gates allow it, and any launched job has a matching gateway lease. Focused tests cover the authorized handoff and rejected wrong-owner/active/stale cases. Do not synthesize a receipt or bypass a failed check.

Implementation begins only after this approved contract is recorded on trusted main.

## Implementation evidence

- 54 existing and targeted scoped-controller tests passed; new handoff coverage verifies terminal result, stale head rejection, duplicate agent rejection, retained history, route isolation and gateway owner rejection.
- Verified the actual #364 terminal GitHub workflow 51125652955 and matching existing gateway lease using the isolated copy of live state. Same PR head f92aa721afea9f9a6dd99a4361b89bdf923757ed, same agent and original run history; selected approved OpenRouter external route in the copy only.
- No live ownership or gateway changes before protected merge. Dot's #363 current corrective run remains undisturbed. Install the reviewed gateway and adapter only when safe for in-flight jobs.
- Existing dependency gates still hold #364 corrections until #363 is verified merged. No other releases, tests, budgets or product contracts changed.

## Exact checkpoint correction

- Gateway admission checks the worker owner for every scoped assignment and rejects duplicate non-retired assignment records. Scoped dispatch also refuses duplicate records rather than launching on an ambiguous owner.
- At dispatch time #364 rechecks the existing free routes before using a paid route selected during transfer. A route with no approved model is not selected. The existing rollback preserves the prior route if dispatch was not recorded.
- Private checks: 56 scoped intake tests and four gateway tests passed, including duplicate rejection, owner separation and recovering free capacity. No live job, paid provider call, or installation was performed for this revision.
- Protected merge of the exact reviewed revision must precede installation. Post-merge acceptance remains open until the installed checkout and adapter are verified and, once the predecessor and review permit dispatch, the real T3 assignment and matching gateway lease are observed.
