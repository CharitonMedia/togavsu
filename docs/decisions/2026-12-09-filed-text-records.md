# Filed texts are kept as records (Dec 9, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The texting module files every text it receives or sends in full, with all of its transmission coding, as a core file on its matter. The core guarantees that a file filed this way can't be edited or deleted afterwards. A file is created as a record with an optional flag. Only creation sets it, and nothing clears it.

A record file's content never changes: no new version and no restored version, from any route. It can't be moved to the trash, emptied from the trash, or moved to another matter, by anyone, admins included. Its name and folder can still change, so Doc Tender can name and file a text. A matter that holds record files is closed and reopened as before. The core has no matter delete; if one is added, or an automated purge, it must refuse a matter with record files and skip record files. The service layer refuses each change with a plain sentence, and a database guard refuses the same changes, so no route can get around it.

The batch 3 PRD has no section for this. The b3-file-records assignment in docs/build/tasks.json carries the scope, and the criteria below are its acceptance cases.

## Acceptance

REC-01 A core file can be created as a record through publishFile and files:bulk (staff API and a module's files:write token), the matter Files page upload and the pkg/modulekit helper. Only creation sets the flag, no route clears it, and the file's JSON shows it.
REC-02 Every route that would change a record file's content or remove it is refused with a plain sentence, for every caller, admins included: a new version, a restored version, trash, purge and a move to another matter, through the API, the pages, MCP tools, modules, Doc Tender, the editor and the drop folder. Renaming it and moving it between folders still work, and the usual role and client-scope rules apply to reading it.
REC-03 A matter that holds record files can be closed and reopened as before. Deleting such a matter is refused, and any automated purge skips record files.
REC-04 A database guard refuses a raw delete of a record file or its versions and a raw update that changes its content, matter, trash or purge marks, or clears the flag. The file's row and page show "Kept as record" and hide the delete, purge, replace and new-version controls.

## Record

- Dec 9, 2026, Patrick: "I would want to make sure that any text received cannot be deleted. We had an occasion where a person sent a threatening text via iPhone and "unsent" it cause it to be deleted from my system."
- Dec 9, 2026, Patrick: "In 15 years I have never deleted a matter electronically. I have archived them, but the texts should be in the matter documents."
- Dec 9, 2026, Patrick: "Yes filed in full with all transmission coding (for proof if needed)"
