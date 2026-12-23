# PASU-11: Authorized assistant context and collaboration acceptance

Planning brief, December 22, 2026. Target: build/pasu. Start only after protected merges of #366 and PASU-10 and a trusted main acceptance lock. No product implementation in this commit.

## Scope

Connect assistants to the firm-owned project through existing revocable grants and approved inference routes. The project defines selected native file revisions, instructions and shared conversation/task references. It grants no extra authority. New project-launched chats and workers explicitly inherit only permitted project context; private chats are excluded. Each execution records the consumed instruction and source revision manifest. Generated output is a separately attributable versioned draft until an authorized person promotes it; no overwrite of originals or silent filing.

## Acceptance

- COLLAB-03: An authorized assistant reads only the workspace's selected, permitted source versions and produces a separately attributable draft through the existing approved inference route and grant. A new chat or worker launched from the project inherits authorized instructions and selected sources, never unrelated private conversations. Record exact consumed instruction revision and source versions; context persists across chat closure/restart/model change, revalidating current authorization for attachments, retrieval, writes and resume. Deny revoked or unauthorized grant, route, source, action and cross-matter access; no unapproved provider fallback. Promotion to canonical shared files requires authorized human action.
- COLLAB-04B: Extend PASU-10's focused two-user synthetic workflow with one authorized assistant run, source revision changes and denial cases. Verify optimistic concurrent-write protection, audit/actor attribution, immutable original and generated versions, current authorization on resume and human promotion, private thread boundaries, and retained canonical handoff/task identity. Reuse existing native CI. Report exact revision, commands/results and any blocked verification. No new acceptance suite unrelated to the shared project.

No new provider, external connector/storage, broad RAG, real-time editor, matter walls, automatic cross-matter aggregation, autonomous filing, migration/export branch work, main promotion, release or deployment. Personal boards, Inbox, private chats and existing role restrictions remain intact.
