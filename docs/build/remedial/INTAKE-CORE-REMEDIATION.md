# Intake core release blockers

Implementation assignment: `pr:415`. This PR is the core-side implementation target for the three documented Intake release blockers. The acceptance contract in `docs/build/acceptance-locks.json` is authoritative and immutable during this work.

## Required work

1. **Pro-bono matter state.** Make the existing `pro_bono` write field effective on create, update and patch. A true value sets the canonical pro-bono state/marker; false clears it; omitted update fields preserve the current value. Keep `billing_type` independent and preserve all existing billing behavior.
2. **Public contact-address write.** Permit `createContactAddress` through the approved Intake module service-principal path with `contacts:write` and a per-operation rate limit. Public-step use is permitted only when the Intake manifest explicitly declares that operation in `public_operations`. Wrong module, missing scope and undeclared public use remain denied.
3. **Controlled workflow idempotency adoption.** Add an Intake-only operation that transfers completed idempotency records for one workflow from its recorded prior actor to the current verified delegated firm attorney/staff/admin actor. Bind the transfer to exact workflow and request identities; reject pending, changed, foreign, unapproved or conflicting records. Keep core and practice idempotency records consistent and audit the transfer without recording request bodies or client data.

## Verification

- PostgreSQL-backed tests cover pro-bono create/update/patch/readback.
- Tests cover service-principal and public-operation authorization for contact-address creation, including negative cases.
- Tests cover adoption, replay without duplicate writes, idempotent repeat, mismatched identity, pending requests and conflicts.
- Run the full existing core CI suite. No skipped or deleted tests.

No production data migration, payment replay/charge, deployment or release publication is authorized by this PR.
