# Doc Tender may use local models for every step (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The firm picks the model for each Doc Tender step on the AI tab, and a local model may do any of them, labeling and categorizing included. A local model's address alone is enough to start Doc Tender; no cloud key is needed.

This supersedes the core PRD rule that labeling and categorizing never run on a local endpoint and that the AI tab doesn't offer one for them (sections 8.7 and 8.21, and acceptance case AC-052), and the setup skill and install guide lines that a local model alone never starts Doc Tender. Defaults are unchanged: labeling and categorizing still start on gpt-6.1-sol once an OpenAI key is set, and on the primary provider's strong model otherwise.

## Record

- Dec 8, 2026, 8:03 AM CT, Patrick, on the help line "Labeling and categorizing never run on a local model": "why? I use local models for this. Let them pick what they what. Togavsu is about freedom, baby"
