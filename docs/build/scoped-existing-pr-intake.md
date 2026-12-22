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
