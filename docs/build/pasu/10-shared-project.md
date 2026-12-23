# PASU-10: Shared project workspace

Planning brief, December 22, 2026. No product implementation or release authorization in this commit. Target: build/pasu. Start only after protected merge of #366 and the trusted main acceptance lock.

## Problem and goal

An attorney and staff need to work on the same engagement without creating individual copies of AI project folders. A matter has a firm-owned Pasu workspace; general office work can have one too. Humans maintain one canonical context that survives chat closure and restarts.

## Scope

Use native matter, document/version, task, chat, audit and policy services. Entity-specific subfolders and tasks within a matter organize multi-entity work. Related-matter references require explicit links and existing authorization; no automatic aggregation. No new matter walls. Maintain client, accountant and attorney-only restrictions and private unfiled drafts/threads. Firm administration retains its authorized oversight. Each private chat, personal inbox, and My Board remains separate. A project task is the same canonical task when it appears on My Board, Firm Board or in an Inbox handoff.

## Acceptance

- COLLAB-01: Two authorized internal staff accounts open the same firm-owned matter workspace; each can add/link an authorized native document and update shared project instructions; both see the same current references, authors and version history. Exercise general office scope and entity organization; project context persists across closure/restart.
- COLLAB-02: Staff contribute to the shared project conversation and hand off linked canonical tasks. The recipient continues from the shared document/context versions without duplicate sources or exposing unrelated private conversations. My Board and personal Inbox remain independent views of canonical tasks and recipients' receipts.
- COLLAB-04A: Simultaneous writes cannot silently overwrite one another; use existing optimistic version handling and audit attribution. Existing role restrictions and private thread boundaries remain intact. Exercise one focused two-user synthetic workflow and negative authorization/concurrent-write cases with existing native CI. Deny unauthorized cross-matter attachments/references and access from client/accountant roles.

No real-time editing, independent document store, external connector, provider changes, RAG rollout, unrelated feature, migration/export branch work, promotion or deployment. Any minimal native schema work follows existing migration allocation and backup/upgrade discipline in the isolated build; no production migration. Assistant-specific execution is PASU-11.
