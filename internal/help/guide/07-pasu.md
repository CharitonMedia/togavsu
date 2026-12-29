# Pasu

## Pasu boards and Inbox {#pasu}
<!-- template: pasu/page.html | path: /pasu | where: Sidebar > Pasu (admins, attorneys, and staff) | roles: admin, attorney, staff | keywords: kanban, to-do list, todo, my board, firm board, inbox, office tasks, assign a task, assignment, delegate, handoff, presets, due date, priority, lane | summary: Your task boards and Inbox: make tasks, move them, assign them, and hand them to a colleague. -->
**My Board** shows tasks assigned to you. **Firm Board** shows shared work, including unassigned and general office tasks. Both boards show the same task record wherever it appears. A matter card links to its matter.

### Make, move, assign, or hand off a task
1. Open **Pasu** in the sidebar and choose **My Board** or **Firm Board**. Use **New task** to create a card. Pick a matter or choose **General office** for work with no matter. Use **Filter tasks** to narrow the board without changing your saved defaults.
2. To change a card's state, choose a value under **Move to** and click **Move task**. To change who owns it, open **Assignment and handoff**, choose a person under **Assign to**, and click **Save assignment**.
3. To hand off an open task, choose a recipient under **Send to inbox** and click **Send handoff**. In your **Inbox**, click **Accept handoff** to take the assignment. **Forward handoff** sends the same task to another person without accepting it for you or changing your receipt. If the task changed while you were looking at it, reload before trying again.

### Set up your board
On **My Board**, **Firm Board**, or **Inbox**, click **Customize** to arrange the panels. Set their size and, on a board, choose default filters, column labels, and order. Click **Save panel preferences** for the panel you changed. Use **Save as** to name a setup and **Page setup** or **Reset** to reopen it. You can mark a setup as your default. Changes to your setup don't affect another user's screen.

An admin can use **Set starting layout** while customizing to set a role's starting layout. For a read-only look at someone else's board or Inbox, select their name under **View a staff workspace** and click **View workspace**. This doesn't change that person's tasks, handoffs, or layout.

### If a Pasu tab is missing
An administrator turns each part of Pasu on or off in [Administrative > AI and inference](/admin?tab=ai). **Kanban & Inbox** is the boards and Inbox, **AI Assistants & Workers** is **Bots**, and **AI Chat** is **Chat**. Turning one off hides its tabs. It deletes no tasks, handoffs, chats, or saved setups. If all three are off, Pasu leaves the sidebar. Accountants and clients don't have Pasu.

## AI Chat {#pasu-chat}
<!-- where: Sidebar > Pasu > Chat | roles: admin, attorney, staff | keywords: chatgpt, claude, gemini, grok, ask ai, model, system prompt, temperature, attach a file, saved prompts, folders, pin, share a chat, transcript, stop, retry | summary: Ask a model you've connected, about the office or one matter, with files, saved prompts, and your own instructions. -->
**Chat** in Pasu opens ready to type in. Press **Enter** to send and **Shift+Enter** for a new line. On a phone, Enter starts a new line and the arrow button sends.

1. Pick the model at the top. Everything you've connected is in the list, and you can search it.
2. Before the first message, press **Office** under the box to choose a matter instead. A chat keeps its matter from then on, and only models cleared for client files can be used in it.
3. Your chats are on the left, named after their first message. **Search** looks through names and everything that was said. Point at a chat and press the three dots to rename or delete it.

While a model is answering, the arrow turns into a stop button. Under each answer you can copy it, ask for another one, or see which model and connection gave it and how long it took.

### Share, file, or delete a chat
The three dots at the top of an open chat let you share it with colleagues you name, file its transcript, or link it to a board task. A deleted chat goes to **Trash** at the bottom of the list, where **Restore** brings it back. Filed transcripts stay in your files either way.

### Change a message or ask for another answer
In a chat, press the pencil under your message to change it and send it again. The chat goes on from there. For another answer, press the round arrow under a reply and pick the same model or another.

What was there before stays under **Earlier version**. It stays in the filed transcript too, and no model is given it again.

### Add files and saved prompts to a chat
In a chat, the plus sign by the box adds files and saved prompts. You can also drop files on the chat or paste a picture.

- **Files** can be pictures, PDFs, Word files, spreadsheets and text, up to eight and 32 MB each. A model gets a document's words, so a scan has to go through [Doc Tender](/help/topics/doc-tender) first. Later questions in the chat are still about the same files.
- In a matter's chat, new files are saved with the matter's files. In an office chat, only people who can read the chat can open them.
- Every file counts as a client file. Once a chat has one, only connections allowed to read client files can answer in it, and the list of models says which ones are left out for that. An administrator sets this for each connection in [AI and inference](/admin?tab=ai).
- **Saved prompts** are messages you use often. Type **/** in an empty box to open them. An administrator can save prompts for everyone.

### Pin a chat or put it in a folder
Press the three dots beside a chat in the list, then **Pin** or **Move to a folder**. A folder is made with its first chat and goes when it is empty. Pins and folders are yours alone, even on a shared chat.

### Change how the model answers
In a chat, **Controls**, the sliders beside the three dots, sets how the model answers:

- **System prompt** is what the model is told before every message. **What the model is told** shows the finished words, and the line under the box says whose apply.
- **Settings** such as temperature stay on **Default** until you press one. Only the ones your model takes are listed; under them you see which connections take the others.
- **Use this for all my chats** keeps this chat's prompt and settings as your default, for every chat of yours that has none of its own.

An administrator can also write a prompt for the whole firm there. It goes first in everyone's chats, before their own.

### Ask how Togavsu works
Type the question in a chat, the way you'd ask a colleague: "How do I void an invoice?" or "Where do I add a court date?" Pasu looks it up in this guide and in the guides of the modules your firm has turned on, answers in steps, and links to the screen or the Help page. It knows your role, so it says when a step needs an administrator. If the guide has no answer, it says so. It reads the guide only for this, not your matters or settings.

## Bots {#pasu-bots}
<!-- where: Sidebar > Pasu > Bots | roles: admin, attorney, staff | keywords: assistant, personal assistant, firm worker, ai worker, agent, agents, automation, skills, budgets, run a bot, approve, plan | summary: Your personal assistant and the firm's workers: give one a job, approve what it wants to save, and see its earlier runs. -->
A bot is an assistant with a name, a role, and its own instructions. Everyone at the firm starts with a **Personal Assistant** that only they can see. An administrator can also make **Firm worker** bots and publish them to staff.

### Give a bot a job
1. Open [Pasu > Bots](/pasu?view=bots) and pick a bot in the list.
2. Check the model beside its name. You can pick another one you've connected.
3. Under **Workspace scope**, keep **Office (general)** or choose a matter. A matter's work goes only to connections allowed to read client files.
4. Type the job under **Turn input** and click **Run turn**.

The answer shows under **Runs and queue**. Each run stands alone: the bot doesn't read its earlier runs. For a back and forth, use [AI Chat](/help/topics/pasu-chat).

### Approve what a bot wants to save
On Pasu's Bots tab, a run that saves something stops first and shows **Approval needed**. Read the output, then click **Approve action** or **Deny action**. Nothing is saved before you approve. **Cancel** stops a run that's waiting or working. **Retry run** and **Resume from checkpoint** show on a run that failed.

### Make a bot
On Pasu's Bots tab, open **New assistant or worker**. Give it a **Name**, a **Role**, and **Instructions**, then click **Create bot**. An administrator also chooses the **Kind** and can tick **Publish firm worker to staff**. **Disable** pauses a bot. **Archive** takes it off the list and keeps its history; tick **Show archived** to see it.

### Plans with stages
On Pasu's Bots tab, **Propose an assistant plan** splits a job into stages: a summary of a document, a scheduling proposal, or a draft. Nothing runs until you accept the plan and click **Start stage**. Each finished stage waits for you to record a review.

### Skills and limits an administrator sets
On Pasu's Bots tab, an administrator has two more sections. **Firm skills library** holds written procedures and the bots allowed to use each one. **Runtime budgets and grants** limits how many jobs run at once, how long, and how much they may write, and sets **Private skill learning** to **Automatic**, **Ask first**, or **Off**. Under **My learned skills** you can read, roll back, or forget what your bot has picked up from you.

### If a bot won't run
- **Choose an approved model before running a turn.** No model is picked, or an administrator hasn't connected one in [Administrative > AI and inference](/admin?tab=ai).
- The bot is disabled or archived. Its owner turns it back on; for a firm worker, that's an administrator.
- You chose a matter, and the model's connection isn't allowed to read client files. Pick another model.
- The run is queued. Bots share a limit on jobs at one time, so it starts when another one ends.

## Pasu notice history {#pasu-notice-history}
<!-- template: trust/pasu-history.html | path: /pasu/notices, /pasu/notices/{notification_id} | where: Notifications > My Pasu notice history | roles: admin, attorney, staff, accountant | keywords: historical notices, old notifications, dismissed, audit, archive | summary: Find a Pasu notice after it leaves your bell. -->
Open **My Pasu notice history** from Notifications to find a notice after it leaves your bell. The archive shows the original notice and its recorded actions. The current item link still follows today's permissions. Administrators can inspect the firm's notices without changing anyone's read state.
