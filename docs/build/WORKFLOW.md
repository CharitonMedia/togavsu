# Parallel build workflow

Implementation agents work in isolated hosted workspaces: Cursor Cloud Agents in Cursor-hosted VMs, or Claude Code lane jobs on GitHub-hosted runners when the controller plan selects the claude-actions backend (see AUTOMATION.md). GitHub holds the canonical source, small PRs, tests and recovery tags. Codex independently reviews the exact base and head revision before merging. The build server holds only the control checkout; do not build or test-install the product on Patrick's machines. Use synthetic data only.

## Launch and ownership
Start with four workers: data/contracts, platform scaffolding, API contracts and QA acceptance mapping. Their assignments and owned paths are in tasks.json. Each starts from the same pushed revision in its own VM and branch. The integration lead owns merges, shared interfaces, dependency pins, migration allocation and router composition. Initially delegate the shared contract files to the data/contracts task; other workers submit proposed shared changes in their PR.

Run `python3 scripts/cursor_agents.py launch bootstrap` with CURSOR_API_KEY available. Agent IDs are saved before submission so an uncertain response can be reconciled without duplicate agents. Rerunning launch reuses IDs; it does not launch replacements. Use `status` to inspect. No agent inherits the build server credentials, MCPs or production access. Use Cursor's configured default model unless explicitly selected.

## Dependency waves
1. Bootstrap contracts, Platform, API and QA work in parallel. Platform may draft against proposed contracts but cannot claim integrated phase completion until reconciled.
2. Identity and Practice follow accepted shared contracts. Their integration establishes phase 1/2 behavior.
3. Billing and Trust follow identity/practice APIs. Calendar can start when its prerequisites pass.
4. Storage, LawCraft and Doc Tender follow file/auth/settings contracts, in separate bounded PRs. UI works against real APIs as they become ready.
5. Module runtime and marketplace separate after their dependencies pass.
6. Release integrates all seven original PRD phases, signed images, updates, backups and clean Docker Desktop acceptance.

Later tasks in tasks.json are assignments, not claims of completion. The persistent controller launches ready assignments after protected dependency merges. Integration assignments must additionally supply their passing phase report and all named product CI jobs. The manual launcher remains a recovery tool; do not run it alongside the controller.

## PR checkpoint
Open a small PR using the template with task ID, PRD sections, acceptance IDs, test commands/results and pending checks. Include screenshots and console checks for every changed page. Do not label scaffolding as shipped functionality.

Setup checks validate metadata only. Platform must add real Go/unit/integration, Postgres and end-to-end CI. Product phases require those executable tests; a metadata pass does not establish product acceptance.

The required Codex checkpoint reads the trusted base instructions and candidate diff in a read-only sandbox with no network access. A result that contains a credential is withheld. Codex reports whether it finished reviewing the exact revisions, the blocking findings and the advisory notes. The validator records a pass for a complete review with no blocking findings, including when advisory notes remain. Those notes stay visible in the Actions summary and artifact. A blocker needs a concrete defect and an explanation of its impact. If the required verification already exists, a missing duplicate note or summary is advisory. Missing or unusable review output still holds the merge. The implementation agent never approves itself.

The integration lead updates the branch against current main, resolves integration issues and merges only when all required checks pass and blocking findings are resolved. The strict branch gate requires retesting after main changes. Never force-push, directly push main, or bypass protection.

The validator records its verdict in the trusted review context. If the live PR check stops the job before validation, the uploaded files can still include the reviewer draft for diagnosis. The controller checks the trusted context first and leaves the draft unread unless the validator recorded a failure. Install the reviewed controller after this policy merges so missing or invalid reports trigger a separate alert and the controller can resume when a valid review arrives.

### Product CI routing

PRs into any branch run format/vet and one Go pass against Postgres. The test policy comes from the exact base revision and classifies the tested merge. It adds Supervisor, backup, API, UI, QA and release packaging checks when the changed paths affect those suites. A required job can report that its suite is outside the PR scope. A routing error or unknown path runs the full suite. Phase-report assignments and integration and release promotions also run the full suite.

Routine PRs exercise the smaller upload and OCR fixtures and run focused race tests where applicable. Scheduled, manual, batch2 and tag runs cover the full race matrix, update under load, large fixtures and clean first-run/demo checks. Phase and signed release acceptance still require evidence from the integrated revision. The Codex checkpoint blocks unrelated behavior changes in the same review that checks assigned behavior.

## Batch 3
Batch 3 (togavsu-features-batch3-prd.md, section 13.2) is built by Claude Code on Patrick's Max plan, and Cursor is not used; Codex reviews but does not build. The integration lead dispatches the core lanes, the b3- assignments in tasks.json, through the Lane agent workflow with the claude worker; they are held in controller-plan.json so the controller never starts one on its own. Module repositories without a lane workflow are built by Claude Code sessions the integration lead runs. Every batch 3 PR, core and module, gets the Codex checkpoint at its exact base and head SHAs (PRD 13.4). PRD 13.4 named Opus through the Claude Code GitHub Action as the reviewer; on Dec 10, 2026 Patrick moved the review back to OpenAI Codex, and that change replaces 13.4's reviewer for batch 3. Core PRs get it from the Codex checkpoint workflow. Module repositories have no checkpoint workflow or review secret of their own, so the integration lead dispatches the Module checkpoint workflow in this repository with the assignment id from docs/build/module-tasks-batch3.json, the PR number and its exact base and head SHAs. It refuses a private repository or a PR whose base or head has moved, runs the same read-only Codex review under docs/build/prompts/module-review.md, and checks the result with scripts/check_review.py. The integration lead records a passing verdict as the "Codex checkpoint" commit status on the module PR's head, and a module PR merges only with that status and its own CI green at the same head. A new push needs a new review. Per-person layouts on module screens (core PRD 8.6, Other pages) use the same Module checkpoint: their assignments are in docs/build/module-tasks-layouts.json, with core PRD sections and core acceptance ids in place of batch 3 ones. When the same issue survives three fix passes, work on it stops and it goes to Patrick. The build sets no time limit or timeout Patrick hasn't approved.

## Phase completion
Run combined acceptance cases on the integrated SHA at each of the original seven phase boundaries. Report PRs, SHAs, acceptance IDs, exact commands/results, UI QC, simplification net line count and debt ledger count in docs/build/reports/phase-N.md and on the tracking issue notifying the integration lead. Tag phase-N only after all assigned criteria pass. Routine milestones do not wait for Patrick.

Final acceptance additionally requires the full suite on a fresh Docker Desktop installation, updater load testing, backup/restore and signed-image verification. Linux Compose CI alone does not verify Windows/macOS Docker Desktop compatibility.

## Simplification
Cursor does not assume Ponytail's Claude Code slash commands or hooks work. Preserve their substance explicitly: reuse existing code and the Go standard library first, review each phase diff for unnecessary complexity, apply only cuts that preserve PRD requirements, rerun tests, and record net lines and PONYTAIL-DEBT.md count. Every deliberate shortcut needs a ceiling, upgrade path and concrete upgrade trigger. Perform a whole-repo audit before the release tag.

## Credentials and cost
The review gate runs OpenAI Codex on Patrick's ChatGPT sign-in, never an API key. The runner on Render-1 (label codex-render-1) runs as togavsu-review, an account that exists only for this review and holds its own Codex sign-in on Patrick's ChatGPT account, with no personal settings, instructions or MCP servers. The Codex checkpoint and Module checkpoint jobs run there at high reasoning effort. The job only checks out code and calls Codex; nothing is built or tested there. A job-started hook on the runner (docs/build/runner-guard/job-started.sh, installed at /opt/github-runner/guard; it refuses on any error) runs a job only when it comes from codex-checkpoint.yml on a pull request into any branch, or module-checkpoint.yml dispatched on main, and that workflow file matches the copy on main, so a pull request cannot change what runs on Render-1. Codex runs inside a bubblewrap sandbox that hides the rest of Render-1 (home apart from the Codex folder, the runner folder, /mnt and the like), and inside that, under the togavsu-ci-review permission profile (docs/build/runner-guard/togavsu-ci-review.config.toml, checked by hash before each run): every command it runs can read only the workspace and basic system files, never the Codex sign-in, with no writes, no network and no MCP servers. Any Codex error stops the job, and a result holding anything shaped like a credential is withheld. The check keeps the name Codex checkpoint so branch protection and the build controller are unchanged.

Product CI, QA bootstrap, release checks, setup checks and core settings run on GitHub-hosted Ubuntu by default. To use LawLab as overflow during GitHub capacity constraints, set the repository Actions variable `TOGAVSU_PRODUCT_CI_OVERFLOW` to `lawlab` for new trusted runs of those workflows. Clear it to restore GitHub-hosted scheduling. Fork PRs always use GitHub-hosted runners. Job names and test gates are the same on both runner pools. Release and publish workflows stay on GitHub-hosted runners.
Keys remain in the control environment or GitHub Secrets. Do not copy local credential files into cloud VMs or the repository.

## Repository enforcement
The source repository is public as required by the PRD. Main requires pull requests, current-base Setup checks and Codex checkpoint success, resolved conversations, and protection for admins; force pushes and branch deletion are disabled. The native Codex app is not required for the Actions-based checkpoint.

## Automatic integration lead
See [AUTOMATION.md](AUTOMATION.md). The persistent controller dispatches corrections, refreshes branches, verifies exact-revision Codex artifacts and all checks, merges through GitHub protection and launches ready assignments. Dedicated cloud integration tasks wire the accepted packages into a running product and test phase behavior. A bounded merge is not full acceptance.
