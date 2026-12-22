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


Scoped admission uses a GitHub-signed job identity and the exact durable dispatch
inputs, including the compressed assignment. A one-use job lease in the shared
ledger issues a random scoped bearer credential; the legacy shared credential
cannot authorize scoped inference. Only that admitted workflow may publish.
The original audited main administrator adoption is reused, not generalized to
Pasu. The prior correction history cannot be reset: #313 has at least seven
rounds, #362 has unverified extensive corrections (held conservatively), and
the five planning-only heads are pinned at zero. Unknown heads are held.
