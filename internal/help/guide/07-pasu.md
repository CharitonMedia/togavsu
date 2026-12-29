# Pasu

## Pasu boards and Inbox {#pasu}
<!-- template: pasu/page.html | path: /pasu | where: Sidebar > Pasu (admins, attorneys, and staff) | keywords: kanban, in progress, my board, firm board, inbox, office tasks, assignment, handoff, presets, bots, chat -->
**My Board** shows tasks assigned to you. **Firm Board** shows shared work, including unassigned and general office tasks. Both boards show the same task record wherever it appears. A matter card links to its matter.

### Steps
1. Open **Pasu** in the sidebar and choose a board. Use **New task** to create a card. Pick a matter or choose **General office** for work with no matter. Use **Filter tasks** to narrow the board without changing your saved defaults.
2. When you start on a card, move it to **In progress** so everyone can see it's being worked on. Drag it to that column, or choose the column under **Move to** and click **Move task**. An in progress task still counts as open until you move it to **Done** or **Waived**. To change who owns it, open **Assignment and handoff**, choose a person under **Assign to**, and click **Save assignment**.
3. To hand off an open or in progress task, choose a recipient under **Send to inbox** and click **Send handoff**. In your **Inbox**, click **Accept handoff** to take the assignment. **Forward handoff** sends the same task to another person without accepting it for you or changing your receipt. If the task changed while you were looking at it, reload before trying again.

### Set up your board
Click **Customize** to arrange the panels. Set their size and, on a board, choose default filters, column labels, and order. Click **Save panel preferences** for the panel you changed. Use **Save as** to name a setup and **Page setup** or **Reset** to reopen it. You can mark a setup as your default. Changes to your setup don't affect another user's screen.

An admin can use **Set starting layout** while customizing to set a role's starting layout. For a read-only look at someone else's board or Inbox, select their name under **View a staff workspace** and click **View workspace**. This doesn't change that person's tasks, handoffs, or layout.

### If a tab is missing
In [Administrative > AI and inference](/admin?tab=ai), the Pasu settings control each surface separately. Turning off **Kanban & Inbox** hides the boards and Inbox without deleting tasks, handoffs, or saved setups. Conventional tasks still work. **Bots** and **Chat** may appear when their respective switches are on. Worker runs aren't available from the Bots tab yet.

### AI Chat {#pasu-chat}
**Chat** opens ready to type in. Press **Enter** to send and **Shift+Enter** for a new line. On a phone, Enter starts a new line and the arrow button sends.

1. Pick the model at the top. Everything you've connected is in the list, and you can search it.
2. Before the first message, press **Office** under the box to choose a matter instead. A chat keeps its matter from then on, and only models cleared for client files can be used in it.
3. Your chats are on the left, named after their first message. **Search** looks through names and everything that was said. Point at a chat and press the three dots to rename or delete it.

The three dots at the top of an open chat also let you share it with colleagues you name, file its transcript, or link it to a board task. A deleted chat goes to **Trash** at the bottom of the list, where **Restore** brings it back. Filed transcripts stay in your files either way.

While a model is answering, the arrow turns into a stop button. Under each answer you can copy it, ask for another one, or see which model and connection gave it and how long it took.

- **Other words:** press the pencil under your message, change it and send. The chat goes on from there.
- **Another answer:** press the round arrow under a reply, and pick the same model or another.
- What was there before stays under **Earlier version**. It stays in the filed transcript too, and no model is given it again.

**The plus sign** by the box adds files and saved prompts. You can also drop files on the chat or paste a picture.

- **Files** can be pictures, PDFs, Word files, spreadsheets and text, up to eight and 32 MB each. A model gets a document's words, so a scan has to go through [Doc Tender](/help/topics/doc-tender) first. Later questions in the chat are still about the same files.
- In a matter's chat, new files are saved with the matter's files. In an office chat, only people who can read the chat can open them.
- Every file counts as a client file. Once a chat has one, only connections allowed to read client files can answer in it, and the list of models says which ones are left out for that. An administrator sets this for each connection in [AI and inference](/admin?tab=ai).
- **Saved prompts** are messages you use often. Type **/** in an empty box to open them. An administrator can save prompts for everyone.

**Pin** a chat or **move it to a folder** from the three dots beside it. A folder is made with its first chat and goes when it is empty. Pins and folders are yours alone, even on a shared chat.

**Controls**, the sliders beside the three dots, sets how the model answers in this chat:

- **System prompt** is what the model is told before every message. **What the model is told** shows the finished words, and the line under the box says whose apply.
- **Settings** such as temperature stay on **Default** until you press one. Only the ones your model takes are listed; under them you see which connections take the others.
- **Use this for all my chats** keeps this chat's prompt and settings as your default, for every chat of yours that has none of its own.

An administrator can also write a prompt for the whole firm there. It goes first in everyone's chats, before their own.

## Pasu notice history {#pasu-notice-history}
<!-- template: trust/pasu-history.html | path: /pasu/notices, /pasu/notices/{notification_id} | where: Notifications > My Pasu notice history | keywords: historical notices, dismissed, audit, archive -->
Open **My Pasu notice history** from Notifications to find a notice after it leaves your bell. The archive shows the original notice and its recorded actions. The current item link still follows today's permissions. Administrators can inspect the firm's notices without changing anyone's read state.
