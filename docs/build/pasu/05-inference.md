# PASU-05: Shared inference connection manager and privacy policy

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01; PASU-02 settings contract

## Scope
Expand existing Doc-Tender/core router and AI settings; named multi-instance connections, supported native provider login where verified, API keys and local/custom endpoints. Approved model discovery and account status, secret isolation, per-route admin privacy badges and evidence, no-training vs ZDR vs local vs unverified; fail closed before dispatch and fallback for restricted data. Existing AI callers use shared gateway. Direct API/local first; evaluate provider-native CLI/SDK sign-in with permitted use, isolated account/tool scope. No Tattletail automation or assumed subscription entitlement.


Every bot stage context load and dispatch must use the existing authorization and approved-route policy. A checkpoint may resume with another explicitly permitted model; recheck current scope/classification, privacy and tool grants on resume, with actual route receipts. Limit context to stage inputs/references; no bypass via an external ICM script, RAG or unapproved fallback.

## Acceptance criteria
Fake providers and approved synthetic route: multiple connections, status, cancellation, redacted logs, denied route/fallback, evidence expiry, admin authorization, no regressions in Doc-Tender/module AI routing. Do not mark unverified providers ZDR.


Synthetic two-model resume and route denial test: approved route succeeds using validated checkpoint, unknown or revoked route fails closed, receipts identify actual model, no content/secrets in metadata logs.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
