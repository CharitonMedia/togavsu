# Alpha release order (Dec 3, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The held v1.0.0 release record (release-final, the Nov 15 v1.0.0 draft) is set aside. batch2 merges into main as one pull request, and the first public release is v1.0.0-alpha.1, a prerelease built from main after that merge. Batch 2 work, including the module API update, ships in that alpha instead of as a later signed core update on top of release-final.

This replaces the "Core first" order in togavsu-initial-modules-prd.md section 2, where the core release tags with no module and the module API update then ships as a signed core update, and the batch 2 PRD's matching order. docs/build/AUTOMATION.md, "Batch 2 on its own branch", records the controller side.

## Record

- Dec 3, 2026, 1:14 AM CT: Patrick approved the Togavsu public alpha release plan ("approved."). Its version line: "Version: v1.0.0-alpha.1, marked as a prerelease on GitHub. The Nov 15 v1.0.0 draft and its tag are deleted on publish day; nobody outside has them. The Nov 15 release record is replaced by the alpha's." The plan's schedule, as it reads on Dec 5, lists "batch2-to-main PR opened", then "batch2 merged into main", then "rc1 built, signed, kept private."
- Dec 5, 2026, 8:39 AM CT, question put to Patrick: "Should I open the main PR and push the 7 module repos?" Patrick: "Yes". Pull request #113 (batch2 into main) was opened.
- Dec 5, 2026, 2:32 PM CT, Patrick, on merging: "The two above that I see are the main merge, push and merge form fixes and one-line rule change, and then merge batch 2 into main. Yes".
- Dec 5, 2026, 2:39 PM CT: Patrick merged #116, which records this order in main's docs/build/AUTOMATION.md.
- Dec 5, 2026, 2:46 PM CT, question put to Patrick: "Record your Dec 3 approval in batch2?" Patrick: "yes".
