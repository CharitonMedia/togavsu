# Pasu firm skills

An administrator opens **Pasu → Bots → Firm skills library**, selects **New skill**, enters a lowercase folder name such as `discovery-review`, and imports a file named `SKILL.md` or types Markdown. Describe when the procedure applies, the steps, and how to check the result. Leave client information out. A bot may quote instructions to its users.

Check each authorized bot, then choose **Save skill and assignments**. For a private assistant, ask its owner for the bot ID displayed under its name. Enter that ID under **Additional bot IDs**. A private assistant's history remains private. To revoke access, clear its selection or remove its ID and save. Zero assignments disables a skill without losing its text.

Pasu discovers `skills/<folder>/SKILL.md` in the firm's versioned ICM document store. There is no server folder to mount. Folder names start with a lowercase letter or digit and may also contain underscores and hyphens. The library reads only Markdown. It does not execute scripts or install dependencies. Assigned instructions load in path order for each authorized model call, including retries. A bot needs effective firm read access and the icm.read tool. Combined instructions including context markers are limited to 32,000 characters per bot. Changes cannot recall information already sent to a model.

## Bot drafting

Select an Office turn, describe the procedure, expand **Draft a skill with this bot**, name it and choose **Prepare skill draft**. Review the prompt, select an approved model and run the turn. Inspect the proposed output before approving the write. Bots need icm.write and either personal write access or an administrator operating a firm worker with firm write access.

After approval, open **ICM context** and choose Personal for `skills/<folder>/SKILL.md` or Firm for `skill-drafts/<folder>/SKILL.md`. Copy the draft for administrator review. For revisions, include the existing instructions in the prompt or use a bot already assigned the skill. The administrator edits or pastes the reviewed text into the library and assigns bots separately. Drafting never publishes a skill.

## API

Use GET and PUT on `/api/v1/pasu/bots/icm`. For example, an administrator can create an inactive skill with this body.

```json
{"namespace":"firm","path":"skills/discovery-review/SKILL.md","content":"Compare the count of extracted questions with the source before reporting results.","skill_bot_ids":[]}
```

Read with `?namespace=firm&path=skills/discovery-review/SKILL.md`. When updating, include the returned version as expected_version and the complete list of authorized bot IDs as skill_bot_ids. A stale version requires reloading and reviewing the current skill. Omitting assignments clears them.

## Autonomous learning

In **Pasu → Bots → Runtime budgets and grants**, administrators can set **Private skill learning** to Automatic (default), Ask first or Off. This setting is independent of permission to start unattended bot runs. Off stops both learning and use of private learned skills. Previously saved skills remain available for inspection and deletion. Assigned firm skills are managed separately.

A successful signed-in Office bot turn can trigger a review after a correction, successful retry, approved effect, multi-stage job or lengthy response (400 words). Otherwise the review runs after 20 eligible turns since the last review. Matter-linked and protected runs, explicit skill drafts and API token calls are excluded. The bot needs both ICM tools and its appropriate namespace (user for personal, firm for workers). Learning is private to the combination of user and bot, even on a shared worker.

One review runs at a time per runtime and consumes a regular inference slot. Reviews use the triggering turn’s approved model and can incur additional provider charges. Each request uses up to 800 output tokens within bot and policy limits. Reviews are best effort. Shutdown can drop queued reviews. Changing the policy while work is underway can invalidate a review.

The reviewer gets a restricted vocabulary of procedural cues in order from eligible inputs and outputs, plus current learned instructions. It does not receive the raw transcript, files or contact records. This reduces exposure but loses nuance. Review learned guidance for accuracy. Use Ask first for manual verification. The reviewer may propose one new procedure, revise a matching one, or save nothing.

Open **My learned skills** for the selected bot and refresh after the turn. In Ask first mode, approve or reject proposed changes here. Rollback restores the most recent prior text and discards any pending change. Forget removes a skill and its history. Each user and bot pair can retain 24 skills, each with up to 1,200 characters and five previous versions. Learned instructions are advisory. They grant no tools or permissions. Only an administrator can publish reviewed text through the firm skills library.
