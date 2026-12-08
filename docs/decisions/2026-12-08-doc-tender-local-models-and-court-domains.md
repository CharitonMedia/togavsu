# Doc Tender: local models, court email domains and a training-set guide (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The firm picks the model for each Doc Tender step on the AI tab, and a local model may do any of them, labeling and categorizing included. A local model's address, with local picked as the primary provider, is enough to start Doc Tender; no cloud key is needed.

This supersedes the core PRD rule that labeling and categorizing never run on a local endpoint and that the AI tab doesn't offer one for them (sections 8.7 and 8.21, and acceptance case AC-052), and the setup skill and install guide lines that a local model alone never starts Doc Tender. Defaults are unchanged: labeling and categorizing still start on gpt-6.1-sol once an OpenAI key is set, and on the primary provider's strong model otherwise.

The court-notice rule is no longer tied to Missouri. Mail from a court email domain the firm lists on the Doc Tender tab (setting doctender.court_email_domains, empty by default) is filed as a court notice; nothing names courts.mo.gov or any other state's courts in the code. This follows his standing rule that Togavsu gives the attorney options and never hard-codes a legal rule. The court_notice category's description says "online case record page" in place of Case.net for the same reason.

This amends the alpha-doc-tender assignment in docs/build/tasks.json and docs/build/controller-plan.json to match, and adds the shared help Markdown renderer (internal/help/markdown.go and its test) to that task's paths so the agent prompt below can render as one block to copy. That task's code PR, not this record, changes the setup skill, README and install guide to match, and drops the locked ai.labeling_allow_local and ai.categorizing_allow_local settings, so the docs never describe behavior the shipped code refuses.

The retraining help gains a prompt the firm can hand to its own AI agent, with a short guide to choosing or building the training set.

## Record

- Dec 8, 2026, 8:03 AM CT, Patrick, on the help line "Labeling and categorizing never run on a local model": "why? I use local models for this. Let them pick what they what. Togavsu is about freedom, baby"
- Dec 8, 2026, 8:06 AM CT, Patrick, on "Two rules come first: a Zoom recording is a call or meeting, and an email from courts.mo.gov": "not everybody will be in Missouri." And: "Add to the training section - Give this to your AI agent and give them a prompt and guide to selecting or creating training data set."
