# PASU-08: Objective-driven assistants and specialist workers

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-04, PASU-06, PASU-07

## Scope
User states objective; assistant proposes validated task plan, delegates authorized steps, displays progress/results for review. Personal assistant per user; document-summary and scheduling-proposal workers first; draft worker if safe. Existing optional Workflows templates remain callable. No mandatory workflow designer. Workers use core data/document/AI interfaces; no autonomous court filing, client messaging or financial changes.

## Acceptance criteria
End-to-end synthetic office handoff and validated plan, one-time acceptance, queue/worker results and review, blocked/failed states, audit, no duplicate external effects. UI screenshots and console checks.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
