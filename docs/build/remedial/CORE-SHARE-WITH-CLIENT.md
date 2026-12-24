# Proposed core assignment: one per-document Share with Client control

This planning brief is not implementation authorization. The final acceptance contract will be locked in the core acceptance registry before code changes.

## Scope

Implement the existing core `shared_with_client` field as the single per-document client-visibility control. Add the switch to the matter file list/detail UI and remove `AttorneyOnly` as a hidden second veto. Preserve existing staff authorization for changing the field. Do not add matter-wide walls or another permission layer.

## Acceptance

1. Firm-created, generated and imported files default to `shared_with_client=false` unless an authorized staff action explicitly sets it true.
2. The matter file list and detail view expose one clearly labeled `Share with Client` switch and current state. Authorized firm staff can change it; the action records actor and timestamp.
3. ON exposes only that file to the correct client in the portal and through its normal file URL. OFF removes it from portal listings and denies direct retrieval, including a previously known URL.
4. `AttorneyOnly` must not act as a second client-visibility veto after the switch is ON. No second staff-facing sharing switch and no matter-wide sharing wall.
5. Synthetic API/UI tests cover default OFF, explicit ON, OFF revocation, wrong-client denial, direct URL denial and audit history.

## Non-goals

No role redesign, file-store redesign, module architecture changes, migration execution or deployment. Historical imported files default OFF at cutover.
