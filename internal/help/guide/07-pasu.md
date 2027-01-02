# Pasu

## Pasu boards and Inbox {#pasu}
<!-- template: pasu/page.html | path: /pasu | where: Sidebar > Pasu (admins, attorneys, and staff) | roles: admin, attorney, staff | keywords: kanban, in progress, to-do list, todo, my board, firm board, inbox, office tasks, assign a task, assignment, delegate, handoff, presets, due date, overdue, late, priority, urgent, lane, colors, comment, find a task, clear finished tasks | summary: Your task boards and Inbox: make tasks, change them, move them, assign them, find them, and hand them to a colleague. -->
**My Board** shows tasks assigned to you. **Firm Board** shows shared work, including unassigned and general office tasks. Both boards show the same task record wherever it appears.

A column's color says where a task stands: blue is **Open**, purple is **In progress**, green is **Done**, and gray is **Waived**. Red and orange only mean that something needs attention: it is late, due today or tomorrow, or urgent. Each person has initials in a color of their own. In every column, what is due first stands first.

### Make, move, assign, or hand off a task
1. Open **Pasu** in the sidebar and choose **My Board** or **Firm Board**. To add a task quickly, type it into **Add a task** at the top of the Open column and press Enter. **New task** also asks for the matter, the person, the due date, how urgent it is, and details. Pick a matter or choose **General office** for work with no matter.
2. When you start on a card, move it to **In progress** so everyone can see it's being worked on. Drag it to that column, or press **Move** on the card and pick the column. An in progress task still counts as open. Press the circle on a card when the task is done, and press it again if it isn't done after all. **Undo** in the message at the bottom takes a move back.
3. To change a task, press its card. You can fix the name, the person under **Who does it**, the due date, how urgent it is, and the details, and write a comment. Click **Save** to keep it all. If somebody changed the task in the meantime, the page says so and keeps what you typed.
4. To hand off an open or in progress task, press its card, open **Hand off**, choose a recipient under **Send to inbox** and click **Send handoff**. In your **Inbox**, click **Accept handoff** to take the assignment. **Forward handoff** sends the same task to another person without accepting it for you or changing your receipt.

### Give a task back with a question
On Pasu's board, press the card. Type the question under **Write a comment**, change **Who does it** to the other person, and click **Save**. The bell tells them that a task was assigned to them, but not what you asked, so they have to open the card. A comment alone tells nobody.

**Hand off** is for giving the work away: the task becomes theirs only when they accept it in their Inbox.

### My Board, Firm Board, or Inbox?
In Pasu, **My Board** is what you have to do. **Firm Board** is what everybody has to do, and what nobody has taken yet. Your **Inbox** holds only the tasks that a colleague sent you with **Hand off**, and they aren't yours until you accept them. Comments and notices don't go there; those are under the bell.

### Find a task on a board
On My Board or Firm Board, type part of the task, the matter, or the person into **Find a task**. On the Firm Board, press somebody's initials to see only their tasks, or the question mark for tasks that nobody has. **Late** and **Due this week** show just those. **Show all** brings everything back.

**Filter** narrows the board by matter, state, lane, priority, or assignment without changing your saved defaults. A lane is a label of your own, set in the task. Finished columns show the latest tasks, and **Show older tasks** goes further back. **Waived** is folded to a strip at the side. Press it to open it. A task that was cleared is on the page of cleared tasks. On a phone, one column shows at a time, and the colored buttons switch between them.

### Clear finished tasks off the board
1. To take one finished task off the board, press **Clear** on its card in Done or Waived.
2. To empty a whole column, press **Clear all** at the top of Done or Waived. It takes everything that column shows, older tasks included, so with a filter on it takes only what the filter shows. It is hidden while you search or have a person picked.
3. **Undo** in the message at the bottom brings back what you just cleared.

Clearing takes a task off the board for everyone, because My Board and the Firm Board show the same task. Nothing is deleted: the task, its comments, and its history stay on record. To see cleared tasks, press **Show cleared** with its number at the bottom of the column. There you can search them, open them, and press **Put back** to return one to the board. A cleared task that is moved to another column comes back by itself. A task that isn't finished can't be cleared.

### Set up your board
On **My Board** or **Firm Board**, press the button with two sliders at the top right, then click **Customize** to arrange the panels. In your **Inbox**, **Customize** is above the panels. Set their size and, on a board, choose default filters, column labels, and order. Click **Save panel preferences** for the panel you changed. Use **Save as** to name a setup and **Page setup** or **Reset** to reopen it. You can mark a setup as your default. Changes to your setup don't affect another user's screen.

An admin can use **Set starting layout** while customizing to set a role's starting layout. For a read-only look at someone else's board or Inbox, press the same button on a board, select their name under **View a staff workspace** and click **View workspace**. This doesn't change that person's tasks, handoffs, or layout.

### If a Pasu tab is missing
An administrator turns each part of Pasu on or off in [Administrative > AI and inference](/admin?tab=ai). **Kanban & Inbox** is the boards and Inbox, **AI Assistants & Workers** is **Bots**, and **AI Chat** is **Chat**. Turning one off hides its tabs. It deletes no tasks, handoffs, chats, or saved setups. If all three are off, Pasu leaves the sidebar. Accountants and clients don't have Pasu.

## AI Chat {#pasu-chat}
<!-- where: Sidebar > Pasu > Chat | roles: admin, attorney, staff | keywords: chatgpt, claude, gemini, grok, ask ai, model, system prompt, temperature, attach a file, saved prompts, folders, pin, share a chat, transcript, stop, retry, voice, voice typing, microphone, mic, talk, speak, dictate, dictation, speech to text, picture, image, video, presentation | summary: Ask a model you've connected, about the office or one matter, with files, saved prompts, and your own instructions. -->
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

### Talk instead of typing
Press the microphone beside the send button, talk, and press **Done**. Your words come into the box. Read and fix them, then send them like any other message. Nothing is sent before you do. This works in every chat, with a bot or without, on a computer and on a phone.

- The first time, your browser asks whether the page may use the microphone. Say yes. If you said no before, allow it in the browser's settings for this site.
- One recording can be up to 15 minutes. Stop and start as often as you like: new words go where the cursor is.
- If the words don't come, the recording stays on the page, and **Try again** sends it once more. Togavsu keeps no recording.
- If the page says that voice typing has no model yet, an administrator picks one under **Voice typing** in [AI and inference](/admin?tab=ai).
- In a chat about a matter or with a file, the microphone works only if the connection for voice typing may read client files. If it may not, the page says so before you talk.

It can mishear names, and it doesn't learn them. Fix them in the box before you send. Speak a little slower for a name, or type it.

To turn a long list in your head into tasks, open a chat with a bot, talk it all through and send it. The bot answers with one card for each thing. See [When a bot offers to do something](/help/topics/pasu-bot-chats).

### Add files and saved prompts to a chat
In a chat, the plus sign by the box adds files and saved prompts. You can also drop files on the chat or paste a picture.

- **Files** can be pictures, PDFs, Word files, spreadsheets and text, up to eight and 32 MB each. A model gets a document's words, so a scan has to go through [Doc Tender](/help/topics/doc-tender) first. Later questions in the chat are still about the same files.
- In a matter's chat, new files are saved with the matter's files. In an office chat, only people who can read the chat can open them.
- Every file counts as a client file. Once a chat has one, only connections allowed to read client files can answer in it, and the list of models says which ones are left out for that. An administrator sets this for each connection in [AI and inference](/admin?tab=ai).
- **Saved prompts** are messages you use often. Type **/** in an empty box to open them. An administrator can save prompts for everyone.

### Make a picture or a short video
In a chat, choose **A picture** or **A video** at **Ask for** under the box, such as for a presentation.

1. Pick a shape and, for a video, a length of up to 15 seconds.
2. Describe it. The button shows about what it costs. Press it.
3. You can leave the page while it works. The chat shows the result, or says why there is none.

After each one the box goes back to asking for a reply. **Change it** asks for a new one with your changes. **Make a video from it** starts a video with that picture. **Download** gives you the file. **Save to files** puts a copy in the office files or in an open matter.

Until you save it, a picture or video stays in its chat, and only people who can read the chat can open it. A saved copy has "AI picture" or "AI video" in its name, and Doc Tender doesn't read it. Google puts a hidden mark in everything it makes that says AI made it. The mark can't be seen, but others can check for it, so don't present a picture as a real photo.

In a chat about a matter or with a file, this works only if an administrator lets the Gemini key read client files. Otherwise, keep client details out of what you ask for. If no model is chosen yet, the chat says so.

### Find a picture or a video you made
It's in the chat where you made it; there is no page with all of them. Search your chats for words from what you asked for. If you pressed **Save to files**, a copy is in the office files or on the matter, with "AI picture" or "AI video" in its name.

### Pin a chat or put it in a folder
Press the three dots beside a chat in the list, then **Pin** or **Move to a folder**. A folder is made with its first chat and goes when it is empty. Pins and folders are yours alone, even on a shared chat.

### Change how the model answers
In a chat, **Controls**, the sliders beside the three dots, sets how the model answers:

- **System prompt** is what the model is told before every message. **What the model is told** shows the finished words, and the line under the box says whose apply.
- **Settings** such as temperature stay on **Default** until you press one. Only the ones your model takes are listed; under them you see which connections take the others.
- **Use this for all my chats** keeps this chat's prompt and settings as your default, for every chat of yours that has none of its own.

An administrator can also write a prompt for the whole firm there. It goes first in everyone's chats, before their own.

### Look things up in CourtListener, PACER, and other services
When your administrator has [connected a service](/help/topics/admin-connections), Pasu uses it by itself when it helps to answer. Just ask: "Is Smith v. Jones still good law?" Above the answer you see each look-up. Click **What was sent** to read exactly what went out and what came back.

In a chat about a matter, or with a file in it, Pasu shows you the words first. Click **Yes, look it up**, **Change it** to take something out, or **No**. It asks the same way before anything that costs money or changes something at the service. A yes can't be taken back, because the words have gone out.

**Connections**, under the box you type in, turns each one off or on for that chat. Your administrator can see what was sent to a service, by whom and when. Check what comes back, the same as anything else that AI brings you.

### Ask how Togavsu works
Type the question in a chat, the way you'd ask a colleague: "How do I void an invoice?" or "Where do I add a court date?" Pasu looks it up in this guide and in the guides of the modules your firm has turned on, answers in steps, and links to the screen or the Help page. When the first look doesn't find it, it goes to [Start here](/help/topics/start) and opens up to three pages at a time, so that answer takes a little longer. It knows your role, so it says when a step needs an administrator. If the guide has no answer, it says so.

It also reads [your firm's own help](/help/topics/admin-help), over a connection that may read client files. It reads the guide only for this, not your matters or settings.

## AI and your clients' information {#ai-privacy}
<!-- where: Pasu > Chat and the bots, and Administrative > AI and inference | roles: admin, attorney, staff | keywords: privacy, confidential, privileged, privilege, client files, who can read my chat, chatgpt training, where does it go, bar rules, ethics, hallucination, fake cases, citations, check the answer, cost, monthly bill, spending limit | summary: Where what you type goes, who can read it, what AI knows, what it costs, and what to check yourself. -->
### Where does what I type to AI go?
To the company whose model you picked at the top of the chat, or to your own server if the model runs there. Togavsu sends your message, what was said before in that chat, and the files in it. A bot's chat also sends the notes that the bot goes by. The chat itself is kept in Togavsu.

If your firm [connected other services](/help/topics/admin-connections), such as CourtListener, the words of a look-up go there too. Administrators can see those words.

A chat about a matter, or with a file in it, goes only to connections that an administrator lets read client files. A chat under **Office** with no file can go to any connected model, so don't put a client's name or story in one. Choose the matter first.

What a company may do with what it gets is in your firm's agreement with it. Whether a use fits privilege or the bar's rules is the attorney's call. Togavsu can't tell you that.

### Who can read my chats?
Only you, until you share one. Nobody else at the firm can open a chat you haven't shared, not even an administrator. Your chats with a bot are the same.

When you share a chat, the colleagues you name can read all of it, and so can every administrator. Only you can write in it. A transcript that you file on a matter can be read by everyone who can open that matter.

A job that you give to one of the firm's bots on the Bots page is different: administrators can see it. If the bot saw your tasks and dates, they can't see what it wrote.

### What does AI know about a matter?
Less than people expect. **AI Chat** knows only what you type and the files you add, in a matter's chat too. Choosing the matter decides which models may answer and where files go. It doesn't show the model the matter.

A bot in a matter's chat reads that matter's bot notes and its open tasks. It doesn't see the parties, the calendar, the bills, or what's in the files. Add the files you want it to read with the plus sign, up to eight at a time.

A bot's [job](/help/topics/pasu-bot-jobs) can also see tasks, deadlines, and the calendar, if you pick that under **It sees**.

### Can I trust what AI writes?
Check it, as you would a new assistant's work. A model can make up a case, a statute, a quote, or a date and sound sure of it. Togavsu doesn't check citations. Look up every one in your legal research service before you use it, and read a draft all the way through before it leaves the firm.

For questions about Togavsu itself, a bot answers from this guide and links the page it used. If a button it names isn't there, open that link: your role, a panel you hid, or an add-on that's off can be the reason. Tell an administrator if the guide is wrong.

### What AI costs, and how to limit it
Each connection is billed by its own company, on the account you connected. Your own server costs nothing per question. Togavsu has no monthly total and no spending limit, so set a limit on the company's own billing page.

- The **AI call log** on [AI and inference](/admin?tab=ai) lists calls for documents, staff meetings, add-ons, pictures, and videos, with the cost of each when its price is known. Chat replies, bot jobs, and voice typing aren't in it.
- The [Doc Tender settings page](/admin/doc-tender) adds up the cost of documents by day, matter, and file type.
- Pictures and videos show about what they cost before you press the button.

### Keep client information off outside AI
An administrator does this on [AI and inference](/admin?tab=ai).

- To stop one company: untick "may read client files" on its connection. If the connection still does a job that needs it, choose another model for that job first.
- To keep everything in the building: connect only your own server, and no other company. Recordings and voice typing then need a speech server of your own. Pictures and videos aren't possible that way.
- To stop AI Chat or the bots: turn them off under **Other AI settings**.

## Your bots {#pasu-bot-chats}
<!-- template: pasu/rail.html | path: /pasu?view=chat | where: Pasu > the left side of every page | roles: admin, attorney, staff | keywords: bot, bots, assistant, avatar, face, picture, chat with a bot, pause a bot, personal assistant, brain dump, list of tasks, ramble | summary: The bots at the left of every Pasu page: chat with one, make your own, and give it a face. -->
The bots stand at the left of every Pasu page. Press one to open a chat with it. Under **Mine** are the bots that only you can use. Under **Firm** are the ones that everyone can.

### Chat with a bot
1. On any Pasu page, press a bot at the left. Its last chat opens, or a new one if you haven't talked yet. Write what you need and press **Enter**.
2. To give work about a matter, press **Office** under the box before the first message and choose the matter.
3. **New chat** starts over with the same bot. Your chats with a bot stay with that bot. The other chats are under **Chat** at the top.

A bot also answers questions about Togavsu itself, such as "How do I void an invoice?", from this guide. See [AI Chat](/help/topics/pasu-chat).

### Your Personal Assistant
Everybody who uses Pasu has a bot named **Personal Assistant** under **Mine**. It's yours alone. It has no special subject, so ask it anything: how to do something in Togavsu, what to put on your board, or help with a text.

For a question about Togavsu it starts from [Start here](/help/topics/start), opens the pages of this guide that it needs, and answers with a link. It also reads what your administrator wrote as [your firm's own help](/help/topics/admin-help).

It can offer to add a task, change one, remember something, or listen to a staff meeting, and does it when you press **Yes**. It can't send email or texts, enter time, change the calendar, or file documents. You do those, and it can tell you how.

You can rename it, give it another face, or tell it how to work with the pencil beside its name.

### How is a bot different from AI Chat?
- **AI Chat** answers what you ask and does nothing else. It reads no notes and makes no offers.
- Your **Personal Assistant** also reads your notes and the firm's, knows today's date, sees your open office tasks if its model may read client files, and offers tasks on cards.
- The other bots are the same kind, each with one job written into it, such as **Letters** or **Lookout**. You make those with the plus sign, from a list of ready-made ones or from nothing.
- A bot under **Firm** is set up by an administrator and used by everyone. Your chats with it are still your own.

All of them answer questions about Togavsu.

### Stop a bot that is writing or working
While a bot or AI Chat writes an answer, press the square button where the arrow was. What it wrote so far stays. A job on the Bots page has **Stop** beside it while it waits or works. **Pause** on a regular job only keeps the next ones from starting.

### What the marks on a bot mean
A number beside a bot counts the answers that you haven't seen. **Working on it** means that it is writing. **Needs you** means that a piece of work waits for your yes or no, and pressing the bot takes you there.

### Make a bot or change one
On any Pasu page, press the plus sign over the list of bots. Give the bot a name and a job, and say what it should do and how. Pick a face and a color, or press **Use a picture** to use one of your own. To change a bot later, open its chat and press the pencil beside its name.

**Pause** keeps a bot from answering until you start it again, and **Archive** takes it off the list. Its chats stay either way. Only an administrator can make or change a bot for the whole firm. The button beside the plus sign shows only the faces, for more room.

### Start from a ready-made bot
Press the plus sign over the list of bots. In the box for a new bot, **Start from** offers bots for a law office. Picking one fills in its name, its face and how it works. Change what you like, then press **Save**.

- **Planner** plans your day, and **Lookout** speaks up only when a deadline or a hearing is close. Each comes with a regular job that you still set up yourself, on the page that opens.
- **Letters** drafts letters to clients in plain words. **Second reader** lists what doesn't agree in a draft.
- **Intake** sorts out the notes of a first call, with the names to check for a conflict.
- **Estate planning** and **Family law** put the facts in order and list what to ask.

They mark what a lawyer has to confirm with [check]. Read their work before you use it, as you would a new assistant's.

### When a bot offers to do something
Ask a bot to put something on your list, to mark a task as done, or to remember how you like things, and it answers with a card. The card shows exactly what would happen. **Yes** does it, **No** leaves everything as it is, and nothing happens without your answer.

- A task goes on your board. In a matter's chat it is on that matter.
- A change marks a task as done, moves its due date or renames it.
- Something to remember goes in your own notes, which all your bots read. In a matter's chat it goes in the matter's notes instead. A chat with a client's file in it, outside a matter, makes no such offer.

A bot can also listen to a staff meeting. See [Staff meetings](/help/topics/pasu-meetings).

Tell it several things at once, typed or [spoken](/help/topics/pasu-chat), and each one gets its own card, up to 25. Press **No** on the ones you don't want, then **Yes to all** for the rest.

**Undo** takes it back. A task that was added is then marked as waived, because tasks are never deleted. If somebody changed the task in the meantime, change it on the board instead.

### What a bot can see and do
A bot reads the firm's notes, your own notes and, in a matter's chat, that matter's notes. In a matter's chat it also sees that matter's open tasks. In an office chat it sees your own open office tasks, if the model that you picked may read client files. It sees nothing that you couldn't open yourself. Work about a matter goes only to connections that may read client files, which an administrator sets in [AI and inference](/admin?tab=ai).

### If there are no bots
An administrator switches **Bots** on in [AI and inference](/admin?tab=ai). Chats with them need **Chat** as well.

## Jobs for bots {#pasu-bot-jobs}
<!-- template: pasu/bots.html | path: /pasu?view=bots | where: Pasu > Bots | roles: admin, attorney, staff | keywords: bot job, run, approve, save a note, plan, steps, learned, archived bots, automation, background, schedule, regular job, every day, morning | summary: Give a bot a piece of work that it does by itself, once or on a schedule, and approve what it wants to save. -->
A chat is for talking with a bot. A job is for work that it does by itself: you can leave the page and come back to the result.

### Give a bot a job
1. Open **Pasu** and press **Bots** at the top.
2. Say what should be done. Pick who does it under **Who**, and a matter under **About** if it is for one.
3. Press **Start**. The job shows under **Jobs**, where **Read what it wrote** opens the result.

### Approve what a bot wants to save
On Pasu's Bots page, tick **Save what it writes** when you give the job, pick where, and give it a name. The bot shows you the text first. It is saved only when you press **Yes, save it**. A job that waits for you stands first in the list, and the bot at the left says **Needs you**.

### If a regular job didn't run
On Pasu's Bots page, find the job under **Regular jobs**. Its card says when it ran last and why it didn't, if it didn't.

- The bot may not work by itself: press **Allow it**, or ask an administrator to tick **Bots may do regular jobs** in [AI and inference](/admin?tab=ai).
- The last one isn't finished, or waits for your yes: answer it. Until then the next ones are skipped.
- The bot is paused or archived: start it again.
- The model is gone, or may not read client files: press **Change** and pick another.
- It failed three times in a row: it paused itself. Fix the reason, then start it again.

If Togavsu was off at that time, the job runs once when it's back. **Do it now** tries it at once.

### If a bot's job broke off
On Pasu's Bots page, a job that broke off has a button to try again or to carry on where it stopped. If a model that you picked can't be used any more, the page says so and starts nothing. No other model takes its place.

### What a job sees
In a job, a bot knows only what you write, its notes and, under **It sees**, as much of your work as you pick: your own open tasks, deadlines and calendar for today, or for 3, 7 or 14 days, with what is overdue. If the job is about a matter, it sees that matter's instead. Such a job runs only over a connection that may read client files.

A model can still put a date beside the wrong thing. **Check it against your tasks and dates** under the result opens the list that the bot was given. Go by that list and your calendar.

### Give a bot a regular job
A bot can do a job again and again by itself, such as telling you each morning what is due. You set it up on Pasu's Bots page.

1. Write the job as usual and pick how often under **When**, with the day and the time. The time is the firm's.
2. Under **Tell me**, pick **Each time**, or **Only when I need to know or do something** to hear nothing on a quiet day.
3. If the bot may not work by itself yet, press **Allow it**. An administrator first ticks **Bots may do regular jobs** in [AI and inference](/admin?tab=ai).
4. Press **Set it up**. It stands under **Regular jobs**, with its next time.

The bell in Togavsu tells you when it is finished, when it needs your yes and when something went wrong. Anything that it would save still waits for your yes, and the next time is skipped while one waits. After three failures in a row it stops and says why. **Do it now** tries it at once. **Pause**, **Change** and **Delete** are beside it.

A regular job works with your rights as they are at that moment, and only you see it. What a bot wrote from your tasks and dates is only for you too, even when the bot is the firm's.

### Jobs in steps
On Pasu's Bots page, under **Jobs in steps**, say what you need and press **Show me the steps**. You get steps to look over: summing up a document, suggesting dates, or writing a draft. Press **Yes, use these steps**, then **Start the job**, and start each step when you are ready. A step that needs your check waits until you say that it is right.

### What a bot knows and learned
The last part of Pasu's Bots page says what the bot in **Who** reads, where it can save, and what it learned from your corrections. You can make it forget a lesson or go back to an earlier one.

### The notes that bots go by
On Pasu's Bots page, **Notes** holds what bots go by. Pick whose: yours, the firm's, or one matter's. Bots read two of them before every answer: **What to know** is for facts and wishes, and **How to work** is for ways of doing things. The others are what jobs saved, for you to read.

Press **Change** to correct a note and **Take it out** to empty it. **How it was before** shows the last five versions, and **Go back to this** brings one back. Only an administrator changes the firm's notes.

### Bring back an archived bot
At the end of Pasu's Bots page, **Archived bots** lists the bots that were taken off the list. **Bring back** returns one with its history.

## Staff meetings {#pasu-meetings}
<!-- template: pasu/meeting.html | path: /pasu/meetings, /pasu/meetings/{meeting_id} | where: Pasu > My Board or Firm Board > Staff meeting | roles: admin, attorney, staff | keywords: meeting, meeting mode, staff meeting, listen, minutes, action items, assignments, who has what, meeting notes, transcript, record a meeting, microphone, voices, speaker | summary: Have a bot listen to a staff meeting in the room and put each assignment on the board for whoever has to do it. -->
A bot can listen to a staff meeting through a phone or a computer in the room. While you talk, it puts each assignment on the board for whoever has to do it. At the end you see who has what.

### Have a bot listen to a meeting
1. Tell a bot in a chat that a staff meeting is starting, and press **Start listening** on its card. Or press **Staff meeting** on a board and choose who should listen. The menu with the plus sign in a bot's chat also has **Start a staff meeting**.
2. Put the phone or computer in the middle of the table and keep the page open. The first time, your browser asks whether the page may use the microphone. Say yes.
3. Go around the table once. Each person says "I'm" and their name, so that the bot knows the voices. Then press **That's everyone**. **Skip** works too, but then the bot goes only by the names that are said aloud.
4. Talk as you always do. About a minute after an assignment is said, its card is on the page and on the board.
5. Press **End meeting**. The bot reads all of it once more, adds what it missed, and writes down what was said and decided. Everybody who got a task is told once.

A meeting can be up to 5 hours long.

### Who gets a task from a meeting
A name that is said counts first: "Dana, please call the clerk" goes to Dana. If somebody says "I'll do it", it goes to whoever's voice that was. When the bot isn't sure, the card still goes on the board, marked **Maybe**, and says what isn't clear. It never guesses a person.

- Under **Who said**, choose whose voice it is. What that voice took on goes to that person.
- On a card, choose who does it, press **It's right** to take the mark away, or press **Not a task** to take it off the board. **Put it back** brings it back.
- **Take all off the board** takes back everything that the meeting put there.
- Something that was on the board before gets a comment and no second card. If the meeting changes or calls off a task, its card follows. If a person changed the task since, it only gets a comment.

Each card on the board has a link, **Read what was said in the meeting**, that opens the place it came from.

### Fix a task from a meeting, or add one it missed
To give a task to somebody else, change who does it on the meeting's page, under Who has what. Only the person who started the meeting or an administrator can do that there. Everybody else opens the card on the board and changes **Who does it**.

To add something the bot missed, make a task on the board. A meeting that is over takes no new ones, and what it wrote down can't be edited.

### Use it for a Zoom or phone meeting
The bot hears only through the microphone of the phone or computer that has the page open. It doesn't join Zoom, Google Meet, or a phone call. It hears a call only if the call plays out loud in the room. It's made for your own staff: it puts assignments on your board, so don't use it for a meeting with a client.

### If the phone sleeps or the connection drops
The page keeps the sound on the phone or computer until Togavsu has it. Without a connection the bot goes on listening, and sends the rest when the connection is back. After a crash, open the meeting again on the same device: the rest is sent, and **Go on listening** picks it up. Sound that comes up to two days after the end is still written up.

A phone that is locked can't hear, so leave the page open and in front. When you unlock it, the bot listens again by itself and says how long it heard nothing. The page keeps the screen on by itself where the browser allows it. A meeting that nothing is heard from for 45 minutes ends by itself.

### Read or delete a meeting
**Staff meeting** on a board lists the meetings so far. The person who started one, administrators, and everybody who was heard in it or got a task from it can read it. Only the person who started it and administrators can change it. Togavsu deletes the sound as soon as it is words. **Delete what was said** deletes the words too, and the tasks stay on the board.

### If a meeting can't start
A meeting needs two models: the one for **Recordings** hears it, and the one for **Staff meetings** finds the assignments. If you choose none for **Staff meetings**, the model for everyday work does it. An administrator picks them in [AI and inference](/admin?tab=ai), and both connections must be allowed to read client files. Grok is the best choice for recordings here, because it tells voices apart. With a model that doesn't, only names that are said aloud count.

## Bring in your old records {#pasu-move-in}
<!-- template: pasu/move_in.html | path: /pasu/move-in | where: The setup page, part 4, or the plus menu in a bot's chat > Bring in your old records | roles: admin | keywords: move in, migrate, migration, import, export, MyCase, Clio, PracticePanther, old program, switch, spreadsheet, csv, backup, trust balances, open invoices, practice run, practice copy, take it all out, undo the move, column headings | summary: Hand your bot the export from your old program. It works out what is in it, shows a practice run, and brings it in on your yes. -->
Your own bot can move the firm in from another program. An administrator does it, on [Bring in your old records](/pasu/move-in). It brings in people, companies, cases, documents, notes and coming dates, then trust balances, open invoices and time that hasn't been billed. Older money history is kept as a spreadsheet on its case.

### Move your firm in
1. Pick the program you come from. The page says where its export is.
2. Drop in the files or whole folders it gave you, in any order, and press **That's everything**. CSV, Excel and ZIP files all work, with or without column headings.
3. The bot says what it found and asks about anything it can't tell, with a few rows to look at. Press an answer, or press the button above the questions to take all of its guesses at once. **See the matches** shows every column, and you can change any of them.
4. It loads everything into a practice copy and shows the totals beside your old program's. Nothing is in your Togavsu yet.
5. Press **Yes, bring them in** for people, cases, documents and dates. Togavsu makes a backup first.
6. The money has its own yes. Name the trust bank account and the day the balances are from, look at trust client by client, and press **Yes, bring in the money**.
7. The bot reads every record back and compares it. **Save the report** keeps the result.

If a trust figure is off by a cent anywhere, no money goes in, and the page says which client it is. People and cases can still go in.

### What nobody hears about
Clients get no message, no card is charged, and nothing goes to an outside calendar. Each open invoice keeps its number and comes in for what is still owed on it.

### What the AI sees during a move
Togavsu itself does the reading, the loading and the arithmetic. When the bot has to ask about a column, the AI can suggest an answer from what kind of things are in it, such as dates or amounts, and from its heading. It never gets names, rows, amounts, file names or documents. **What the AI got for this** shows every word. Without an AI, the move works the same and asks a little more.

### Take it all out again
**Take it all out** puts Togavsu back to the backup from just before the move. It asks for your backup passphrase, and it counts what your people added since, because that goes too. The export stays, so you can start again. Once you are settled in, **Delete the export** removes those files.

### If it says there is no place for a practice copy
Togavsu makes that place when it updates. Run `docker compose up -d` on the server to make it now.

## Pasu notice history {#pasu-notice-history}
<!-- template: trust/pasu-history.html | path: /pasu/notices, /pasu/notices/{notification_id} | where: Notifications > My Pasu notice history | roles: admin, attorney, staff, accountant | keywords: historical notices, old notifications, dismissed, audit, archive | summary: Find a Pasu notice after it leaves your bell. -->
Open **My Pasu notice history** from Notifications to find a notice after it leaves your bell. The archive shows the original notice and its recorded actions. The current item link still follows today's permissions. Administrators can inspect the firm's notices without changing anyone's read state.
