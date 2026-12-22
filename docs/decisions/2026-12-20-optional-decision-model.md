# Optional decision model (Patrick, 2026-12-20)

New installations do not configure a category service or start Laya. After deterministic rules, Doc Tender uses the model selected under Administrative > AI > Categorizing model (or its task override) through the existing local and remote inference providers.

An administrator can opt into Laya or a compatible internal service by setting the Category model address. Doc Tender keeps confidence checks, deterministic rules, human locks, AI logging and review queue behavior. An unavailable service or an uncertain answer leaves the existing categorizing fallback in place.

A core upgrade keeps explicitly saved settings. Previously configured firms that used the old implicit Laya address retain that address. If an older core still serves after a failed replacement and an administrator resets the address there, the legacy choice survives the next retry. Resetting the address on the new core stores an explicit opt-out. Before replacing an older Compose deployment, follow the installer instructions if the firm wants to keep using Laya.

The signed Laya image contains the runtime only. It does not fetch or copy trained weights, and neither model files nor training data go in the install ZIP. An opt-in firm provides an authorized model via a local mount. Both optional profiles stay out of the default service graph. The release still records and verifies the runtime image digest.

This decision supersedes only the Laya distribution clause of the Dec 8 decision. The binary-distribution hold from PR #353 and independent module licenses are unchanged. Acceptance here does not authorize a binary release.
