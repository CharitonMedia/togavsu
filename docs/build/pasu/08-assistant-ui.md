# PASU-08: Objective-driven assistants and specialist workers

Status: planning draft; implementation pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-04, PASU-06, PASU-07

## Scope
User states objective; assistant proposes validated task plan, delegates authorized steps, displays progress/results for review. Personal assistant per user; document-summary and scheduling-proposal workers first; draft worker if safe. Existing optional Workflows templates remain callable. No mandatory workflow designer. Workers use core data/document/AI interfaces; no autonomous court filing, client messaging or financial changes.


Assistant translates a natural-language objective into a small validated ICM plan: stage contracts specify input references, action, outputs, checks and permitted capabilities. Number only sequential stages; maintain stable reference material separately from per-run drafts. Generate proposed plans from authorized data, let staff review/edit/accept; system validates schema, scope, dependencies and approvals before execution. Kanban displays linked status and review artifacts; failed check pauses or requests review. Initial pilot may use a simple stage template and bounded objective-to-plan; richer automatic ICM architecture generation is follow-on, not a Dec 31 blocker. Never overwrite original matter documents or bypass approval.

## Acceptance criteria
End-to-end synthetic office handoff and validated plan, one-time acceptance, queue/worker results and review, blocked/failed states, audit, no duplicate external effects. UI screenshots and console checks.


Synthetic task handoff creates a reviewable scoped plan; a fresh authorized worker can orient from the checkpoint/contracts without prior conversation, complete allowed stage, stop on failed check and resume with another approved model; staff can review/edit artifacts before next stage. No unapproved action, permission escalation or duplicate task.

## Validation
No implementation or tests have been performed. Before ready for review, provide actual test commands and results, failure paths, UI QC where applicable, exact revision, simplification/debt review and pending checks. Do not merge a planning-only draft as completed functionality.
