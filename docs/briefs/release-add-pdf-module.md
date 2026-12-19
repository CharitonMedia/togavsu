# Add the PDF module (togavsu-pdf) to the release

Branch: `claude/release-add-pdf-module`

## Goal

The new PDF module lives in CharitonMedia/togavsu-pdf (module id `pdf`, GPL-3.0, imports RaioPDF and formbook with credits). Its first release draft is `v1.0.0-rc.1`. The core release signs and verifies every module listed in `deploy/release/modules.txt`, so `pdf` has to be added there before the next core release can carry it. Discovery 1.0.3 (pure-Go stamping, no C library) is also waiting for that release.

## Work

1. Add `pdf` to `deploy/release/modules.txt`.
2. Replace the hardcoded counts with counts derived from `modules.txt` (or update them: 15 modules to 16, 18 images to 19) in `scripts/release/lib-release.sh` (the "15 alpha modules" checks), `scripts/release/local-dry-run.sh`, `scripts/release/verify-release.sh`, `docs/release/README.md`, and `tests/test_release_ci.py`. Deriving them is better, so the next module does not need this PR again.
3. Check anything else that lists module ids or repos (release workflows, marketplace upload helpers, `modules.json` generation, docs) and add `pdf` / `CharitonMedia/togavsu-pdf`.
4. togavsu-pdf is a private repo today. If the release workflow fetches module releases from GitHub, make sure it can read that repo (or note in the PR that Patrick decides at release whether to make it public).
5. `local-dry-run.sh` must pass with 16 modules.

## Rules for this PR

- Delete this brief file in the last commit before merge.
- CI green on the head and listed in the PR body for the Codex checkpoint; fix Codex findings; three failed passes on one issue goes to Patrick.
- No new timeouts. No tag, release or marketplace upload from this PR; publishing waits for Patrick.
