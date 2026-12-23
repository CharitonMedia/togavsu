# Add Pasu collaboration to the scoped workflow

December 22, 2026. Planning only; no controller or product code changed.

Pasu #394 (PASU-10, pasu/10-shared-project) and #395 (PASU-11, pasu/11-shared-assistant-context) target build/pasu. The original #362-366 contracts remain unchanged. #394 starts only after #366's independently verified protected merge. #395 starts only after #394's independently verified protected merge.

## Proposed control acceptance

- COLLAB-INTAKE-01: Admit only exact PRs #394 and #395 on their pinned planning heads, branches and build/pasu target, bound to their separately approved immutable trusted-main contracts. Dot owns both on the existing two LawLab local Qwen slots. Do not extend parallel admission to either PR, or T3 mutation authority.
- COLLAB-INTAKE-02: After verified predecessor completion, automatically request the next approved collaboration PR using the existing durable request and preflight checks. Do not dispatch if a lock, branch, head, predecessor, independent checkpoint, required CI, worker ownership or STOP check fails. Preserve history, per-defect correction/recovery budgets, duplicate-run refusal, and exact scoped gateway leases.
- COLLAB-INTAKE-03: Keep both legacy STOP files, unrelated holds, existing branch protections, shared $39/day budget and private/synthetic-only routing restrictions. No migration/export assignment, new provider, arbitrary prompt/dispatch interface, product code, deployment, publication or main promotion. No existing acceptance lock changes.
- COLLAB-INTAKE-04: Reuse existing controller/gateway tests; add focused positive and negative sequential admission, missing lock, wrong head/branch/target/owner, not-yet-merged predecessor, duplicate dispatch and STOP coverage. Install only the independently reviewed protected merge without resetting state or disturbing live work; verify installed controller and gateway and the durable request when eligible. Report pending predecessor honestly.

The product planning heads are 8a508da460d85a86f5936ee87c3411beda8d7958 and f82bb8cafcb465af39d58a204ff56494ab272c78. Keep requests exact; no force pushes. Admission should use the same existing scoped implementation and gateway allowlist, not a new execution path.
