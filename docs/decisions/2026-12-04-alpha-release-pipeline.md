# Alpha release pipeline (Dec 4, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

GitHub Actions builds and pushes all 14 alpha images (core, supervisor and the 12 modules) and never signs. The release key (Cosign) and the one Chariton Media module key (Ed25519) used for all 12 modules stay off GitHub on Render-1, the signing machine; the module key has an encrypted backup on the NLF925. No GitHub Actions secret holds either private key. Image signatures return through the release workflow's attach-signature job, which verifies them before attaching them.

Each module repository's release carries its `<id>.signed.json` package, with the image digest pinned before signing. The core release lists all 12 in `modules.json`. The core embeds the Chariton Media module public key and trusts it by default, so installing these packages needs no key step. The firm admin can remove that trust and restore it through Admin > Modules and the API; removal survives restarts and upgrades, both actions are audited, and the built-in key's name and public key stay fixed. An ordinary local key row with the same public key stays visible and removable.

The `release-index` branch holds `release-index.json` for the public channel and `candidate-index.json` for rc builds. The public channel advances forward only, with an unchanged-digest rerun allowed; candidate builds use the candidate channel. Publishing either index verifies the core image's signature first. Release compose files pin the images by digest and point the supervisor at the matching index; its signature check still guards every update.

Each core release carries `togavsu-setup-skill.zip`, archived from `skills/togavsu-setup` at the release tag. The pipeline is pull request 104 and merges first; the setup skill lands in its own pull request, 106, right after, and both merge before any release tag. Publishing refuses a tag without the skill on purpose. Publish `v1.0.0-alpha.1` as a prerelease with signatures, digests, module packages, the skill zip and release notes attached. Each signed module package is attached to the core release, as the approved plan says, and also to its own module release; the core release's `modules.json` lists all 12 with their hashes. Every linked module repository is public on publish day: the five batch 1 repositories already are, and the nine batch 2 repositories go public then.

The Release checks workflow (`.github/workflows/release-checks.yml`) runs the release test scripts on pull requests and pushes to batch2 and main, using committed fixtures under `scripts/ci/testdata/`. These checks cover workflows, compose rendering, skill packaging, signing and signature attachment.

Release candidates stay draft releases with private images. Publishing `v1.0.0-alpha.1` waits for Patrick's yes; on publish day the 14 images and the nine batch 2 module repositories go public and the drafts are published. The alpha does not use the public marketplace.

## Release details approved Dec 4

The integration lead derived these from the approved plan and the review of pull request 104, and Patrick approved them on Dec 4, 2026 (see Record):

- The firm admin can remove and restore the built-in Chariton Media module key, with removal persisting and both actions audited (REL-06; core PRD 8.7 and 9.3). This keeps the existing rule that the firm admin controls which signers the core trusts.
- A correctly signed package installs from the marketplace only over a secure or local connection: HTTPS, or plain HTTP only to a loopback host or the install's own `togavsu-marketplace` compose service (REL-05).
- The candidate channel, `candidate-index.json`, and the forward-only public channel (REL-07), so the supervisor can update from one candidate to the next as the plan's install test requires.
- The Release checks workflow details (REL-12) and the tag formats (REL-14).

Amended Dec 8, 2026: Patrick's Doc Tender ruling (docs/decisions/2026-12-08-doc-tender-rebuild.md) adds the category model image, togavsu-laya, as a 15th image built, signed and verified like the other 14 (REL-01, REL-02, REL-08, REL-11).

Amended Dec 8, 2026: Patrick added Quick Notes, Today's Docket and Mileage Log to the alpha build list, so the release signs 15 modules: 18 images and 15 signed packages (REL-01, REL-02, REL-03, REL-04, REL-11, REL-13). On publish day the 18 images go public, and the CharitonMedia/togavsu-quick-notes, togavsu-todays-docket and togavsu-mileage-log repositories go public with the nine batch 2 module repositories, so every package URL in modules.json resolves. The three images were made public on Dec 8 on Patrick's word.

This decision replaces the per-module-repository GitHub Actions secret signing described in initial modules PRD section 11.1 and docs/modules/CORE-CHANGES-2.md section 17.5. Core PRD sections 8.7, 9.3 and 11.1 record the admin control, accepted signers and release requirements; REL-01 through REL-14 are indexed in docs/build/acceptance-release.json.

## Record

- Dec 3, 2026, 1:14 AM CT: Patrick approved the Togavsu public alpha release plan ("approved."). Its release lines: "Signed module packages attach to the GitHub release. Core ships the Chariton Media module key as trusted, so installing needs no key step." "Images are signed on Render-1 with the release key that never touches GitHub, the same flow that worked on Nov 15." "Module packages are signed with a new Chariton Media module key, also kept only on Render-1, with an encrypted backup on the NLF925." "The release workflow publishes release-index.json on a release-index branch; compose points the supervisor at it. The signature check still guards every update." "Publish v1.0.0-alpha.1 as a prerelease with signatures, digests, module packages, the skill zip and release notes attached."
- Same plan, also approved Dec 3: "Togavsu v1.0.0-alpha.1 goes public on Dec 15, with Dec 16 and 17 as buffer." "Approving this plan starts the work. Publishing waits for your yes on Dec 14." "Version: v1.0.0-alpha.1, marked as a prerelease on GitHub." "On publish day, the org setting that blocks public packages gets turned on, and the 14 images go public." "Make the nine batch 2 module repos public on GitHub, each as its fresh single commit." "rc1 built, signed, kept private." The install test passes when "the supervisor updates from one candidate to the next through the release index".
- Dec 4, 2026, 3:52 PM CT: Patrick: "merge 104 and 106 when green".
- Dec 4, 2026, 5:29 PM CT, question put to Patrick: "The release pipeline's rules change (PR 108) is held up on four details your plan didn't spell out. The builder would add all four: 1. A firm's admin can switch off trust in the built-in Chariton Media module key, and switch it back on. 2. Test builds update on their own channel, separate from the public one, and public updates only move forward. 3. Modules install from the store only over a secure or local connection. 4. Routine version-number and release-check details."
- Dec 4, 2026, 5:52 PM CT: Patrick: "Yes".
- Dec 8, 2026, 7:25 AM CT, on adding Quick Notes and the two other small modules to the alpha: Patrick: "1. Quick notes - great idea. Add the other two to the build list as well. penny for a pound."
- Dec 8, 2026, 2:45 PM CT, on the three new modules' packages: Patrick: "make the damn things public and stop giving me your homework".
