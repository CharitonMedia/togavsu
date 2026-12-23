# Pasu release integration — approved bounded work

Owner: Patrick Nolan, 2026-12-23. Batch approval: "Approve all five as one batch."

Problem: Pasu implementation is complete on build/pasu, but the default branch has independently advanced. Release packaging lists 16 public modules although CI is passing for 18.

## Approved acceptance (verbatim batch scope applicable to this PR)

- REL-CYCLE-01: Integrate exact Pasu contracts without losing current main behavior.
- REL-CYCLE-03: Package all 18 public modules with release-aligned pins.

This PR covers the core integration and core-side packaging roster. The module repository release pins are separate, bounded module PRs after the core revision is selected.

The existing Pasu contracts and main's locked requirements remain unchanged; verify against the exact reviewed integrated revision using existing CI. Resolve actual merge conflicts only, including the independently allocated migration range, without overwriting main's shipped/applied migrations. Retain the current main controller and the original acceptance registry. The module release list, verifier and signed asset inventory must agree; the two texting modules and PDF are included. No additional product scope.

The binary distribution hold is not cleared by this PR; exact-image evidence and its separate reviewed disposition are step 2. Issues #370–372 are investigated separately; only reproduced defects are eligible for correction. No migration/export changes, model-weight distribution, deployment, branch-protection changes, controller activation, or extra acceptance requirements. No public release or update-index changes until the approved release gates pass.
