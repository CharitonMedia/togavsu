# Doc Tender rebuild (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Doc Tender is rebuilt to work the way the staff portal's doc-tender works, inside Togavsu's existing Go service and tables. The plan Patrick approved is at https://claude.ai/artifact/PWqk4YZVXzfsPSfvtc4VuV. Core PRD section 8.21, the AI tab and Containers lines, and acceptance cases AC-043 and AC-048 record the result.

What changes:

- Files are renamed in place with the firm's naming pattern. Doc Tender no longer moves files into category folders.
- A summary shows on every document link: on hover with a mouse, on press and hold on a phone.
- A PDF page with a good text layer is used as it is, with no model. A scanned page goes to the OCR model, then Tesseract, then the second vision model, and each page is saved as it finishes.
- One label call, with a format check and a fallback model. The second checking model on every step is dropped.
- Categories come from two rules first (a Zoom recording is a call or meeting; mail from courts.mo.gov is a court notice), then the Laya category model when it is at least as sure as the confidence setting (default 0.955), then the categorizing language model. The answer is applied. Only a total failure reaches a person.
- Video and audio get chunked frames, a transcript and one write-up, and the report and transcript are filed as their own PDFs.
- After an edit Doc Tender waits 2 minutes, reads the file again and writes a new summary only past a 10% change. Edits never rename.
- Each step gets a try at once and then after 1 minute, 10 minutes and 1 hour, the last on the fallback model. What still fails is marked Needs attention: a badge in lists and on the file, one email at 7:00 a.m., Process and Re-run buttons, and a banner if the email stops for 26 hours (the 7:00 a.m. run or its send failing; a quiet day with nothing open sends nothing and raises no banner).
- Files already present at install are inventoried, and run only when someone presses Process.
- Historical packaging decision, superseded by [the December 20 decision](2026-12-20-optional-decision-model.md): Laya ships in the alpha release as a 15th image, togavsu-laya, built by the release workflow and signed and verified like the other 14 (core PRD 11.1: REL-01, REL-02, REL-08 and REL-11). The image holds only the model files the service needs to answer.
- Togavsu keeps its hidden-prompt screen, spend tracking and admin tab, and also saves discovery tags, reads spreadsheets and tries a repair on PDFs whose page count won't read.

This supersedes, in PRD 8.21 and its acceptance cases: an independent check model on every content-reading step, two-model agreement on high-tier categories, filing into category folders, review below 0.90 confidence, the daily summary email with spend, Word and spreadsheet count checks, OCR of pages that already have a text layer, and the rule that categorizing never runs on a local model.

## Record

- Dec 8, 2026, Patrick: "it's a decision model not a generative model", about Laya, the category model.
- Dec 8, 2026, Patrick: "ship it with Togavsu and include a help page on how to train it if it slips." Laya ships with Togavsu, runs on the processor when a computer has no graphics card, keeps its model folder as a setting the firm controls (TOGAVSU_LAYA_MODEL_DIR), and never packages training data or client documents.
- Dec 8, 2026, Patrick approved the plan document: "go".
- Dec 7, 2026, 10:45 PM CT (Dec 8, 04:45 UTC), Patrick, when asked whether Laya could go in the alpha release: "We just decided to include it 3.5 hours ago." Laya's image is built and signed like the other 14.
- Testing runs on a test matter on LawLab with real models, never on a client matter.
