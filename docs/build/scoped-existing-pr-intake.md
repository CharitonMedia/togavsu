# Scoped Existing-PR Intake

Planning only: enable existing approved PRs 318, 313 and 362–366 through the LawLab controller without clearing global STOPs. No product changes.

The isolated queues are t3 (318, then 313) and pasu (362 through 366).
An operator or the restricted T3 bridge requests an existing PR by number only.
Every tick verifies the trusted contract, fixed head branch and target and respects
that queue's STOP. The two legacy STOP files are never touched. A scoped gateway
URL is admitted only against an active durable run from one of these queues, using
the existing model rules, same budget ledger and existing worker result verification.
T3 cannot dispatch Pasu, supply a prompt, run a shell, edit contracts or merge.
Dot handles the separate reviewed Pasu base-rule sync before its first task.
No automatic correction for an infrastructure failure, a new regression or an
integration conflict; only an independently validated locked-criterion or scope
failure (or approved worker limit rollover), and at most four total lane runs per PR.


Scoped admission uses a dedicated pre-checkout job HMAC, verified GitHub run metadata and the exact durable dispatch
inputs, including the compressed assignment. A one-use job lease in the shared
ledger issues a random scoped bearer credential; the legacy shared credential
cannot authorize scoped inference. Only that admitted workflow may publish.
The original audited main administrator adoption is reused, not generalized to
Pasu. The original history is retained: #313 had at least seven rounds and #362
had extensive earlier corrections with unknown exact accounting. Patrick
explicitly authorized three correction passes apiece under the new locked
contracts on December 21, 2026, starting at the pinned heads. No other reset
is permitted; the controller verifies the two owner comments and administrator identity directly through GitHub, failing closed if unavailable. The five planning-only heads have zero prior corrections.
Any intervening manual head change is held; exact controller-published heads
and clean controller-requested target merges are the only automatic advances.
Independently merged predecessors require verified same-head locked checkpoint,
required CI, administrator/review safeguards and target ancestry before durable dependency completion.
