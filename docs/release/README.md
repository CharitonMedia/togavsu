# Release (phase 7)

This folder is the release record: how acceptance is decided, what still blocks a tagged release, and how the release is cut once nothing does.

## Scope since the 2026-11-13 split

Patrick approved splitting the core release on 2026-11-13 (control PR #50):

- `release` (the release candidate) merges the integrated core with its 48 assigned criteria passing: every PRD 12 criterion except AC-001, AC-002, AC-017 and AC-041. Its phase cases are `candidate-acceptance` (the 48), `signed-images-updater-load` (AC-013, AC-016) and `backup-restore` (AC-018, AC-040), each run in subset mode. It does not tag, sign or publish anything.
- `release-api-coverage`: AC-002 (every contract operation mounted).
- `release-perf`: AC-017 (p95 performance).
- `release-final` integrates the release tooling through review and product CI.
- `release-certification` is the operator-run check of a specific release tag. It covers all 52 criteria and every release gate.

- [acceptance-evidence.json](acceptance-evidence.json): each of the 52 PRD 12 criteria, the executable checks that prove it, and any gap no check proves yet. Three release gates sit beside them.
- [INSTALL.md](INSTALL.md): the firm's install and operations guide (Docker Desktop install, first-run, updates, backups, restore, removal).
- [simplification-audit.md](simplification-audit.md): the whole-repository simplification review before the release tag.
- [LICENSE](../../LICENSE): the license for Togavsu. [License summary](../../LICENSE-SUMMARY.md) explains its terms.
- The report is [docs/build/reports/release.json](../build/reports/release.json).

## How acceptance is decided

`sh scripts/ci/full-acceptance.sh` runs `scripts/release/full_acceptance.py`. It runs every check in the evidence map once and decides each criterion:

- A criterion passes only when it has at least one check, every check exits 0, and it lists no gap.
- A `go test` check passes only when every test its `-run` pattern names printed `--- PASS`, and none was skipped. A pattern that matches nothing fails.
- A check that prints `PENDING`, or whose prerequisites (Docker, the two Postgres databases, the Postgres 17 client, the core image's wordcraft-cli) are missing, is not a pass.
- The release passes only when all 52 criteria pass, every gate passes, and the working tree is clean. Otherwise the script exits 1.

Subset mode: `TOGAVSU_ACCEPTANCE_IDS=AC-013,AC-016 sh scripts/ci/full-acceptance.sh` (it passes `--ids` to the runner) runs the checks of exactly the listed criteria and decides only those. It decides no release gate, since the gates belong to full release certification. It exits 0 only when every listed criterion passes on a clean tree, 1 otherwise, and 2 when the list is empty or names an id that is not in docs/build/acceptance.json. With the variable unset the script runs all 52 criteria and every gate, as before. `tests/test_full_acceptance.py` covers both modes. `--check ID` runs single checks; `--list` prints them.

`scripts/release/write_report.py PHASE_DIR [--task ID]` writes the report from one subset run per phase case of a release assignment in docs/build/tasks.json (default `release`) to its `report_path`. It refuses runs that aren't exact subset runs of the mapped ids, ran on a dirty tree, or ran at different revisions.

For `release-certification` (`--task release-certification`, a `full_acceptance` assignment) the `full-acceptance` phase must be the full run (`sh scripts/ci/full-acceptance.sh`, all 52 criteria and every gate), not a subset; its other phases (`desktop-install`, `signed-images-updater-load`, `backup-restore`) are subset runs at the same clean revision. The report records the release tag, tested revision and gate results in `docs/build/reports/release-certification.json`. It passes only when a tag is recorded, every phase exited 0, all criteria passed and every configured gate passed. `tests/test_full_acceptance.py` (`FinalReleaseReport`) covers it.

## Code acceptance versus release evidence (owner decision, 2026-12-13)

Code PRs run the required product and release checks and receive independent review. The [Release acceptance workflow](../../.github/workflows/release-acceptance.yml) runs from main after Product CI passes on a release tag, or by manual dispatch from main with `release_tag` set. The workflow validates the tag from public main on a GitHub-hosted runner before the eligibility check hands the exact commit to LawLab. Dispatch the workflow from main. The selected tag must contain the integrated certification tooling. The published `v1.0.0-alpha.1` predates this procedure. The job runs the PostgreSQL preparation, acceptance suite and cleanup from the selected tag. It uploads the acceptance results even when a check fails. Diagnostic runs that reuse same-revision results rerun signature verification and the Docker Desktop check. The historical `release-final.json` records the pending result at its named revision.

### Capture the four certification phases

LawLab's Linux workflow provides automated evidence. Its Docker Engine leaves AC-001 and the Docker Desktop gate pending. The certification report needs a fresh full run from x86-64 WSL 2 against the local Docker Desktop engine. The report checks the run's recorded host, verifies every gate's check results against the tagged evidence map and checks each criterion against its executed tests and operator evidence from the tagged map. Run the full certification phase without `--reuse`. Passing subset runs and published-installer checks cannot change the full run's exit code or gate results.

Run all four phases from an x86-64 WSL 2 Linux distro on a Windows Docker Desktop test host. Enable Docker Desktop's WSL integration and host networking for that distro and confirm `uname -m` reports `x86_64` and `docker info --format '{{.OperatingSystem}}'` reports Docker Desktop. The suite executes the Linux WordCraft binary copied from the core image. Check out the exact release tag in the distro's filesystem with a clean working tree. Install Python 3.11 or later, Go 1.27, GitHub CLI and jq. Use the upstream Cosign v2.4.1 binary for the host platform. Certification checks its pinned SHA-256 before execution. Put it on `PATH` or point `COSIGN_BIN` to that binary. Install Node.js with npm and Chrome or Chromium inside WSL for UI QC. Prepare two disposable Postgres 17 databases with `max_connections=100` and `max_prepared_transactions=100`, the Postgres 17 client, and access to the registry and release assets. Set `TOGAVSU_TEST_DATABASE_URL`, `TOGAVSU_TEST_DATABASE_URL_B`, `TOGAVSU_PG_DUMP` and `TOGAVSU_PSQL` for those databases and tools. The tagged acceptance helper runs in a fresh detached checkout, starts Compose with tagged defaults, and builds an amd64 test image from the tag's Git tree and extracts WordCraft and the editor from that build's image ID. It clears inherited tool paths before running the tagged suite and each phase records its source image ID and editor tool hashes. Wait for Product CI to pass on the selected release tag before recording a passing product-suites gate. The acceptance result and report record the verified workflow run and attempt. The two disposable databases must be reachable from the host-network containers used by the suite. The backup, browser and Word evidence checks require the tagged image ID. Certification runs the supervisor suite in the same test container as Product CI and verifies that the mounted local Docker socket reaches the host's engine. Use a test engine without an installed Matter Clock container. Tagged Matter Clock checks reserve that engine with a stopped container until their fixtures are cleaned up. Compose checks use fresh project names for their disposable stacks, and the updater uses that project's image references. AC-017 records 200 timed requests per endpoint at concurrency four.

From the tagged checkout, run the following in the WSL 2 Linux shell. Set `TAG` to the checked-out release containing the tagged acceptance helper. The phase directory is outside the checkout, and each phase retains its own logs, results and actual process exit code.

```sh
TAG=v1.0.1-rc.1
PHASE_DIR=$(mktemp -d "${TMPDIR:-/tmp}/togavsu-certification.XXXXXX")

capture_phase() (
  phase=$1
  if [ "$#" -eq 2 ]; then
    export TOGAVSU_ACCEPTANCE_IDS="$2"
  else
    unset TOGAVSU_ACCEPTANCE_IDS
  fi
  out="$PHASE_DIR/$phase-run"
  mkdir -p "$out"
  code=0
  TOGAVSU_RELEASE_TAG="$TAG" TOGAVSU_ACCEPTANCE_OUT="$out" \
    sh scripts/ci/run-tagged-acceptance.sh || code=$?
  printf '%s\n' "$code" > "$PHASE_DIR/$phase.exit"
  cp "$out/results.json" "$PHASE_DIR/$phase.json"
)

capture_phase full-acceptance
capture_phase desktop-install AC-001
capture_phase signed-images-updater-load AC-013,AC-016
capture_phase backup-restore AC-018,AC-040
printf 'Certification phase files are in %s\n' "$PHASE_DIR"
```

If the full run reports a pending criterion or exits nonzero, keep its evidence pending and address the reported cause before rerunning. Use the resulting `full-acceptance.json` and `full-acceptance.exit` from the Desktop host in the certification report.

### Collect the published installer and operator evidence

Run the published installer recorder from the integrated tooling on each Docker Desktop host, with Bash, curl, Python 3.11 or later, a clean checkout of the release tag and access to the GitHub assets and the images:

```sh
python3 scripts/release/record_desktop_install.py /path/to/tag-checkout v1.0.1-rc.1 /path/to/phase-results
```

The recorder checks that GitHub lists the exact tag as a published release, then downloads its install ZIP and `digests.json`. It recreates the expected install package using the tagged Compose and deploy files and checks every downloaded ZIP entry against it before starting Docker. It checks the recorded source revision and compares the ZIP's Compose pins with the published digests. It verifies all three signatures with the tagged public key and checks that each signed image embeds the tested commit in its `org.opencontainers.image.revision` label. It starts a fresh Compose project with builds disabled, published defaults and an empty environment file, verifies the running core matches the signed image and that both its label and health response report non-demo mode, opens the localhost first-run setup page without recording its code, and removes that test project. Keep both `desktop-install-windows.json` and `desktop-install-macos.json` in the phase directory. The tag, tested commit, ZIP checksum and three verified digests must agree with each other and with the artifacts recorded by the signed-release check. A missing, failed or mismatched record leaves the Docker Desktop certification gate pending.

For AC-016, the tagged suite must pass the approved checks for rollback cases F2, F3 and F4. The tagged evidence map must list at least one passing check for each case in AC-016's `rollback_checks` mapping. AC-016 stays pending until all three mappings have evidence and its rollback gaps are closed.

For AC-032, keep the passing `go-ui` result from the tagged full run. It must cover the screen and admin-tab inventory, help icon links and role tutorials.

For AC-034, place the completed whole-repository review and all seven phase reports in the phase directory, with an index named `simplification-audit.json`. The index has `release_tag`, `tested_revision`, `debt_count`, a `whole_repository_review` object and a `phases` list with one entry for each phase from 1 through 7. The whole-repository entry and each phase entry have a `report` path relative to the phase directory, the file's hexadecimal `sha256`, and an explicit `review` result. Each phase entry also records its integer `phase` and `debt_count`. A completed passing review records `review` as `pass` only after the operator checks the corresponding report. Start each Markdown report with three lines. Use `# Whole-repository simplification audit` or `# Phase N simplification review` as its heading, followed by `Debt ledger entries: N` and `Review: pass`. For the whole-repository audit, the fourth line is `Tested revision: <commit SHA>` for the same revision as the tag. Include the substantive review below the header. The writer matches each header and debt count to the index, checks the file hashes, and requires eight different review bodies. The overall count must match the tagged run's passing debt audit. The certification report records the verified review paths, SHA-256 hashes and debt counts. Retain the indexed Markdown reviews with the certification results so the report's hashes can be checked after the phase directory is removed. Missing files, changed files, and failed or pending reviews keep AC-034 pending.

Run `python3 scripts/release/write_report.py /path/to/phase-results --task release-certification` from the integration checkout with public main and release tags fetched. The tag must be on public main and include the merged release-final PR #60. The full results must record the verified tag explicitly. The writer checks that both the local and published GitHub tag resolve to the revision tested by all four phases and contain the certification tooling. It reruns signed-release verification from a temporary checkout of the tagged commit. The current images, setup skill and module packages must verify. The verifier downloads each module package and its immutable manifest without release credentials, and the installer checksum and core digests must match the earlier run. Run the writer on a host with Bash, git, Go, GitHub CLI, Docker, Cosign, jq and Python 3.11 or later, and access to the release assets and registry.

### Operator evidence

A few criteria have a part no runner can check, such as AC-041's "opens in Word with no repair prompt". That part stays a gap until the integration lead runs it by hand and records it. A reviewed change then replaces the gap with an `operator_evidence` entry naming:

- `record`: a note under docs/release/evidence/ with the command, its integer exit code and its output, for the passing run and the failure paths;
- `artifact`: the file the manual check ran on, committed beside the note, and its `sha256`;
- `tested_revision`: the full commit SHA the artifact came from;
- `watch`: the paths whose change makes the evidence stale;
- optionally `reproduced_by`: one of the criterion's own checks that makes the artifact again at HEAD and fails unless it is the same file the manual check ran on.

The runner refuses an entry missing any of the first five, or one whose `reproduced_by` is not among the criterion's checks. It passes the criterion only while the evidence holds at HEAD: the record and artifact are tracked at HEAD under docs/release/evidence/, the artifact as committed has that SHA-256, `tested_revision` is an ancestor of HEAD, and `git diff` shows no change under `watch` since then, or, when something under `watch` did change, the `reproduced_by` check passed in the same run. Then HEAD makes the file the manual check ran on, so its verdict still holds, and the results note which watched files changed. Otherwise the criterion is pending with the reason, and the manual check must be repeated. AC-041's record is [evidence/AC-041-word.md](evidence/AC-041-word.md), run with `scripts/release/word-check.ps1`; its reproduction check is `word-evidence` (`scripts/ci/test-word-evidence.sh`).

## Release gates

The full release-verification run evaluates every gate. The signed-release gate needs access to the release artifacts. The Docker Desktop gate needs an operator run on Docker Desktop. The product-suites gate runs the executable suites.


| Gate | Check | Passes when |
| --- | --- | --- |
| signed-release | `scripts/release/verify-release.sh` | HEAD carries a release tag, all 18 release images (core, supervisor, the Laya category model `togavsu-laya` and the 15 modules) and 15 signed module packages verify against the committed keys and `modules.json`, the supervisor ships that same cosign key at `/usr/share/togavsu/cosign.pub`, the core release's `togavsu-setup-skill.zip` contains `togavsu-setup/SKILL.md`, and its `togavsu-install-<tag>.zip` holds `togavsu/compose.yaml`, every `./deploy` file that compose.yaml mounts and both release public keys. |
| docker-desktop | AC-001 subset and `scripts/release/record_desktop_install.py` | The source acceptance check passes. Certification additionally requires the same signed, published install ZIP to reach first-run setup on both Windows and macOS Docker Desktop. Until both platform records and the full Desktop run verify, AC-001 and the desktop-install phase stay pending. |
| product-suites | the Core, API contract, QA harness, Supervisor, Backup integration, UI QC and Compose first-run scripts | Every product CI suite passes at the tested revision, not only the checks a criterion names. |

The verification workflow uses public keys and read access to published artifacts. Run signing-machine verification from the exact tag checkout. Both verification paths check the standalone Compose asset and the install ZIP against the signed image digests. The integration lead runs the clean Docker Desktop installs and records the platform evidence for the tagged revision.

## Release signing

Patrick decided on 2026-11-12:

- The release private key is kept off GitHub, on the integration lead's machine. No repository secret holds it, ever, and no workflow signs.
- The release public key is committed at [deploy/release/cosign.pub](../../deploy/release/cosign.pub). The supervisor image copies it to `/usr/share/togavsu/cosign.pub`, and compose.yaml points `COSIGN_KEY` there, so no install creates or edits a key file.
- Release signatures are not written to the public transparency log. compose.yaml therefore defaults `COSIGN_VERIFY_FLAGS` to `--insecure-ignore-tlog=true`. The supervisor still runs `cosign verify --key` against the release key before every update; nothing skips the signature check (`TestUpdate*` in internal/supervisor, `tests/update/load.sh`).
- The release workflow, [.github/workflows/release.yml](../../.github/workflows/release.yml) (control PR #61), passes actionlint 1.7.7. On a `v*` tag, or a manual run with `operation=publish`, it builds `deploy/core.Dockerfile`, `Dockerfile` and `deploy/laya` (Doc Tender's Laya category model, for the processor) at the tag, pushes `ghcr.io/charitonmedia/togavsu-core:<tag>`, `togavsu-supervisor:<tag>` and `togavsu-laya:<tag>`, and records all three digests in the job summary and in a `digests.json` asset on a draft release for the tag. Before any image is pushed, [scripts/release/fetch-laya-model.sh](../../scripts/release/fetch-laya-model.sh) downloads the Laya model files from the `laya-model-v4` draft release into `deploy/laya/model/`, checks each against `deploy/release/laya-model.sha256` and copies those hashes to `deploy/laya/model.sha256` for the Dockerfile's own check; a missing or changed file, or a listed file the image may not ship, stops the release there. The same draft gets the pinned `compose.yaml`, `togavsu-setup-skill.zip` and `togavsu-install-<tag>.zip`, and its notes open with the alpha notice, say which key signs the images (the release key) and which signs the module packages (the module key), and name the install zip. It never signs and holds no private key.
- Its second job runs only when dispatched by hand with `operation=attach-signature`. It takes one image digest plus a base64 signature and a base64 payload made off GitHub. It runs [scripts/release/attach-signature.sh](../../scripts/release/attach-signature.sh), which refuses unless the digest is one of that tag's recorded images, the payload names that digest, and the signature verifies over the payload with `deploy/release/cosign.pub`. Only then does it run `cosign attach signature` with `GITHUB_TOKEN` (`packages: write`) and verify the image. `scripts/ci/test-release-attach.sh` checks every refusal and the good path against a local registry with throwaway keys; `scripts/ci/update-load.sh` runs it.

## Cutting the alpha release

Use the accepted core revision on the signing machine, Render-1. Both private keys
(the Cosign release key and the one Chariton Media module key) live there, and the
module key's only other copy is its encrypted backup on the NLF925. Prerequisites: Bash, Python 3,
`jq`, `tar`, `gh`, cosign v2.4.1, Docker and `togavsu-module` on PATH (build with
`go build -o /path/on/PATH/togavsu-module ./cmd/togavsu-module`). Private keys stay off GitHub.

1. Confirm the `laya-model-v4` draft release on CharitonMedia/togavsu holds the Laya model
   files and that `deploy/release/laya-model.sha256` at the tag lists their hashes. The
   hashes file is `sha256sum` output with paths relative to the model folder, one
   `<sha256>  ./<path>` line per file: `./model.safetensors`, `./rl_agent_config.json`,
   `./checkpoint_meta.json`, `./encoder/config.json`, `./tokenizer/tokenizer.json`,
   `./tokenizer/tokenizer_config.json` and, if it ships, `./question.json`; no other file
   is accepted. Each release asset is named for its path with `/` written as `__`
   (`./encoder/config.json` is the asset `encoder__config.json`).
   Tag and push core as `v<semver>` (candidate: `v1.0.0-alpha.1.rc.1`). Tag each module
   as `v<manifest version>` or `v<manifest version>-rc.N`. Write a tags file containing
   one `<id> <tag>` line per ID in `deploy/release/modules.txt`, using the tagged versions.
2. Wait for all 16 repositories' `release.yml` publish runs. Each draft release must
   have `digests.json` (core's records `togavsu-core`, `togavsu-supervisor` and
   `togavsu-laya`); core also has pinned `compose.yaml`, `togavsu-setup-skill.zip`
   and `togavsu-install-<tag>.zip`.
   Core, migrate and supervisor images in the release compose use
   `ghcr.io/charitonmedia/togavsu-<image>:<tag>@sha256:<digest>`; the tag stays visible
   while the digest pins the image. Use a new tag for a rebuild.
   The publish job runs `bash scripts/release/package-skill.sh <tag> <out.zip>` from
   the repository root. It uses `git archive` on `skills/togavsu-setup` at that tag
   with the `togavsu-setup/` ZIP prefix, and fails if `SKILL.md` is missing there.
   It then runs `bash scripts/release/package-install.sh <tag> <release compose.yaml> <out.zip>`,
   which zips the release compose.yaml with every `./deploy` file it mounts, read from the
   tag, plus both release public keys, under the `togavsu/` prefix. That zip is what
   [INSTALL.md](INSTALL.md) step 1 downloads.
3. Sign, attach, package, upload and verify from the signing machine:

   ```bash
   core_tag=v1.0.0-alpha.1.rc.1
   bash scripts/release/sign-release.sh "$core_tag" /path/to/module-tags.txt
   ```

   It signs all 18 image digests (the three core release images and the 15 modules)
   and watches every attach-signature run. Reruns skip verified images and
   byte-identical assets; different existing package or index bytes are refused.
   Each module release receives `<id>.signed.json` (for example,
   `documents.signed.json`). Core's `modules.json` records that filename as `package`
   and its `https://github.com/CharitonMedia/togavsu-<id>/releases/download/<tag>/<id>.signed.json`
   download URL as `package_url`, alongside the version, image digest and package hash.
4. Advance the candidate update index, then watch the dispatched run:

   ```bash
   gh workflow run release.yml --repo CharitonMedia/togavsu --ref "$core_tag" \
     -f operation=publish-index -f "tag=$core_tag" -f channel=candidate
   gh run watch <run-id> --repo CharitonMedia/togavsu --exit-status
   ```

   For public alpha, repeat tag/publish/sign with its final core tag and use
   `channel=public`. An older index version is refused unless its digest is unchanged.
5. Run `TOGAVSU_RELEASE_TAG="$core_tag" bash scripts/release/verify-release.sh`:
   all 18 images, 15 package signatures/hashes (each package attached to the core release and its module release) and packaged image digests must verify,
   the supervisor must ship the committed cosign key, and the core release must hold
   `togavsu-setup-skill.zip` with `togavsu-setup/SKILL.md` and `togavsu-install-<tag>.zip`
   with `togavsu/compose.yaml`, every `./deploy` file it mounts and both release keys
   (checked with Python's `zipfile`, without `unzip`). After publication, run the
   tagged certification procedure and collect the Windows and macOS Docker Desktop records.
6. For v1.0.0-alpha.1, publish only on Patrick's yes (REL-13). Mark the core release
   as a prerelease and keep the notes the publish job wrote: they open with
   [alpha-notice.md](alpha-notice.md), Patrick's Dec 5, 2026 early alpha notice, say the
   images and packages are signed, and tell installers to download
   `togavsu-install-<tag>.zip`. Keep every asset above: signatures, digests, the 15
   `<id>.signed.json` packages, `modules.json`, the pinned `compose.yaml`,
   `togavsu-setup-skill.zip` and `togavsu-install-<tag>.zip`:

   ```bash
   gh release edit v1.0.0-alpha.1 --repo CharitonMedia/togavsu --prerelease --draft=false
   ```

   If the notes must change, edit them in place and keep the alpha notice and the
   install zip instruction.

Defaults: `RELEASE_KEY=~/.local/share/togavsu-release/cosign.key`,
`MODULE_KEY=~/.local/share/togavsu-release/module.seed`, `TOGAVSU_MODULE_BIN=togavsu-module`,
`GH=gh`, `ORG=CharitonMedia`, `REGISTRY=ghcr.io/charitonmedia`. Use `COSIGN_PASSWORD` or
cosign's prompt; passwords are never saved. Optional `WORKDIR` must be a new temporary
directory and is removed on exit. Verification defaults to `deploy/release/cosign.pub`
and `deploy/release/module-key.pub`; local tests can override `RELEASE_PUBLIC_KEY`,
`MODULE_PUBLIC_KEY`, `COSIGN_BIN`, `DOCKER` and `COSIGN_REGISTRY_FLAGS`. The verifier also
supports `TOGAVSU_RELEASE_REGISTRY` and defaults to the exact HEAD tag.

Offline tests: `sh scripts/ci/test-sign-release.sh` and
`sh scripts/ci/test-release-workflows.sh` (synthetic in-repo sources in
`scripts/ci/testdata/release-modules`; set `MODULES_DIR` to override; the signing test also
covers the Laya model fetch with synthetic model files) and `sh scripts/ci/test-package-skill.sh` (a temporary
Git repository with a synthetic skill tree). Bash release entry points and release
tests re-exec Bash when invoked through `sh`. On a Docker machine:
`LAYA_MODEL_DIR=/path/to/laya-model MODULES_DIR=/path/to/module-repositories bash scripts/release/local-dry-run.sh`
(or pass the module directory as its sole argument). `LAYA_MODEL_DIR` holds the Laya model
files laid out as `deploy/release/laya-model.sha256` lists them; the dry run serves them as
local `laya-model-v4` assets and fetches and checks them the way the release workflow does.
It builds all 18 images, signs/verifies and reruns
using a temporary loopback registry, throwaway keys and local release directories;
GitHub release calls are replaced with local file operations. Containers use the
`zz-alpha-dry` prefix; the registry and temporary directory are removed on exit. Without
Docker it prints a skip. Image builds still need their normal source/base-image dependencies.
If `skills/togavsu-setup` exists in the worktree, the dry run packages it from HEAD.
Otherwise only the dry run sets `TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK=1` and prints an explicit
skip. Verification requires the skill by default; that flag is refused without
`LOCAL_RELEASES_DIR` and must never be set for a published release.

The Release checks workflow runs these tests plus compose rendering, setup skill packaging,
and real Docker signature attachment on pull requests and pushes to batch2 and main.

### Built-in module key administration

The Chariton Media module key is trusted on fresh installs and upgrades by default.
Admin > Modules > Trusted signing keys offers Remove, then Restore while removed.
Removal persists across restarts and upgrades. Both changes are audited; the built-in
name and public key cannot be edited. A same-key local row remains independently
trusted and removable, as do keys the admin adds.

API clients can list/get `/api/v1/trusted-signing-keys` to find the built-in row
(`built_in: true`, `removed` reflects its state), DELETE its id to remove trust, and
restore it with `POST /api/v1/trusted-signing-keys/{key_id}/restore`
(`restoreTrustedKey`, 200 with the restored row). POSTing the fixed `name` and
`public_key_pem` to the collection also restores it. Remove writes the
`signing_key.removed` core event and restore writes `signing_key.restored`; adding,
editing and removing local keys write `signing_key.added`, `.updated` and `.removed`.
PATCH of the built-in row is forbidden. Marketplace-published keys and local keys remain
independent sources of trust.

## Release verification tests

`tests/test_release_ci.py` checks that Release acceptance selects the same tag at checkout and verification, uses a checksum-pinned cosign, and has read-only repository access. It runs `verify-release.sh` with synthetic artifacts and exercises verification of all 18 image references, untagged and mismatched revisions, invalid signatures, and missing or mismatched public keys.
