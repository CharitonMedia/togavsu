# Home screen, sidebar, and header

## Home screen {#home}
<!-- template: dashboard/home.html | path: /, /home | where: Sidebar > Home | roles: admin, attorney, staff, accountant | keywords: widgets, layout, edit layout, save as, reset, default layout, page setups, named setups, dashboard, front page, start page, customize, panels, rearrange, add a widget, move a panel | summary: Home is a grid of widgets you arrange yourself, and this topic also covers Customize and saved setups on every other page. -->
### What Home shows
Home is a grid of widgets, 12 columns wide. On a phone they stack in one column. A widget shows only what your role can read.

Click a widget's title to open its full page with the same filters. Upcoming deadlines, for example, opens the deadlines page. Click a row to open that record. To get back to Home from anywhere, click **Home** in the sidebar or the firm's short name at the top of it.

Until you change it, Home uses your role's starting layout, which an admin can set on [Administrative > Home screen](/admin?tab=home_screen).

### Widgets you can put on Home
- Every role, accountants included: **Unbilled time**, **AR aging**, **Trust alerts**, and **Replenishment requests**.
- Admins, attorneys, and staff also have **My time today and this week**, **Running timer**, **My open matters**, **Upcoming deadlines**, **Today's calendar**, **Recent activity**, and **Pending conflict checks**.
- Admins also have **Module alerts**.

Installed modules can add more. The **Add widget** list holds only the ones your role can use.

### Add, move, or remove a widget on Home
1. On Home, click **Edit layout**.
2. Drag a widget to move it, or drag its bottom-right corner to resize it.
3. To put a new one on Home, pick it under **Add widget** and click **Add**. The × on a widget takes it off.
4. Click **Done**.

Links don't open while you edit. Each change saves as you make it. Only your own Home changes.

### Save a Home layout, make it your default, or go back to an old one
**Save as** keeps the current layout under a name, up to 10 by default. Type the name and click the Save layout button. The Saved layouts table at the bottom of Home lists each one with **Restore**, **Make default**, **Overwrite**, **Rename**, and **Delete** buttons.

**Reset** lists your default layout first, then your other saved layouts, then your role's starting layout. Pick one and Home goes back to it exactly. Making a layout your default puts it first in that list; it doesn't change what Home shows now, so click **Restore** if you want it.

If Togavsu says you've reached the most layouts allowed, overwrite or delete one first.

### Rearrange the panels on other pages with Customize
The matter screen and many other staff pages are built from panels. Click **Customize** above them. Each panel gets **Move up**, **Move down**, **Move to side column**, and **Hide**. Hidden panels collect under Hidden panels, each with a **Show** button. Every click saves right away, and nobody else's screen changes. Click **Done** when you're finished.

If a panel you expect is missing from a page, you may have hidden it, or an admin's starting layout hides it. Click **Customize** and look under Hidden panels, or click **Reset** and pick **Standard layout**.

### Page setups on other pages
Those pages call a saved layout a setup. Click **Save as**, type a name, and click the Save setup button. Pick a setup in the **Page setup** list and click **Open** to switch. **Manage setups** lists each one with **Open**, **Make default**, **Overwrite**, **Rename**, and **Delete**. **Make default** also opens that setup right away.

Each page keeps its own setups, up to 10 by default. A setup saved on the matter screen covers every matter and leaves Home alone.

### Set how a page first looks for a role
This is for admins. Open the page, click **Customize**, and arrange it. Pick a role under **Use as the starting layout for** and click **Set starting layout**. People with that role who haven't arranged the page see it that way, and **Reset** offers it to them. Someone who already arranged the page keeps their own arrangement. Home has its own form, on [Administrative > Home screen](/admin?tab=home_screen).

## Sidebar {#sidebar}
<!-- path: /api/v1/nav/context | where: Every staff screen > left edge | roles: admin, attorney, staff, accountant | keywords: collapse, sections, badges, report a problem, menu, navigation, left menu, side menu, numbers next to, hamburger, phone, mobile, bug report | summary: What the sidebar lists, what its numbers count, how to fold it, and how to report a problem. -->
### What's in the sidebar
**Home**, **Pasu**, **Matters**, **Contacts**, and **Calendar** sit at the top. Below them come the sections, each with its links:

- Communications: **Notes**.
- Documents: **Doc Tender**.
- Money: **Time Entries**, **Billing / Generate**, **Invoices**, **Payments**, and, under Trust, **Trust Ledger**, **Trust Balances**, and **Trust Replenishment**.
- Activity: **Activities Feed**.
- System: **Administrative** for admins, and **Help & Training**.

Litigation and Intake show when an installed module adds something to them. Modules can add links to the other sections too. You see only the links your role and the installed modules allow, and a section with nothing in it for you doesn't show. If a link you expect is missing, see [Who can do what](/help/topics/roles).

### What the numbers in the sidebar count
- Next to Matters: open matters.
- Next to Doc Tender: files waiting for review.
- Next to Invoices: draft invoices.

A module can put its own count beside its link, such as unread messages.

### Fold or shrink the sidebar
Click a subgroup heading such as **Trust** to fold it up or open it. The menu button at the left of the header shrinks the whole sidebar to icons, and brings it back. Both choices are saved to your account and follow you to any computer.

### Use Togavsu on a phone
On a phone the sidebar is hidden until you tap the menu button at the left of the header. It opens over the page with every link you have on a computer, and **Report a problem** near the bottom. Tap a link, or tap beside the menu to close it.

A bar at the bottom of the screen holds Home, Pasu, Matters, Calendar, and Time. Matters opens a search of matters.

### Report a problem
1. Click **Report a problem** near the bottom of the sidebar. On a phone, or if the sidebar is shrunk to icons, click the menu button at the left of the header first.
2. Type what went wrong, up to 5,000 characters, and click **Send report**.

Togavsu saves the report with your name and the page you were on, and emails it to the firm's admins, or to whoever an admin picked under **Problem report recipients**. It goes to your own firm, not to Togavsu's makers. If the email can't go out, Togavsu says so; the report is still saved on [Administrative > System](/admin?tab=system).

## Search {#search}
<!-- template: dashboard/search.html | path: /search | where: Header > Search box (Ctrl-K) | roles: admin, attorney, staff, accountant | keywords: find, matter number, phone, invoice number, scope, look up, lookup, find a client, find a file, full text, ctrl-k, search bar, no matches | summary: How to find a matter, person, invoice, or file from the search box in the header. -->
### Find something from any screen
1. Press Ctrl-K (Cmd-K on a Mac), or click the search box in the header.
2. Type at least two characters. Results show once you stop typing.
3. Click a result, or press Enter to open the first one. The arrow keys move through the list, and Escape closes it.

To see results on a page of their own, use the [Search](/search) page.

### What the header search looks through
- Matters: name, number, or case number.
- People: name, alias, email, or phone. Type a phone number as digits only, such as 6605550100.
- Invoices: invoice number.
- Files: the file's name and the text Doc Tender read from it. A file on a matter opens that matter's files page with the search filled in.

The menu next to the box limits the search to **Matters**, **People**, **Invoices**, or **Files**. **All** shows up to five results of each kind by default, and a single kind shows up to eight. An admin changes these numbers on [Administrative > Lists and search](/admin?tab=lists_search).

### If header search doesn't find what you want
- Pick one kind in the menu next to the search box, because **All** shows only the first few of each.
- To find a matter by its client, search the person, then open the matter from the Matters panel on their contact screen.
- Notes and calendar events aren't in this search. Look for a note under [Communications > Notes](/practice/notes).
- Accountants can search invoices only.

## Notifications {#notifications}
<!-- template: dashboard/notifications.html | path: /notifications | where: Header > Bell | roles: admin, attorney, staff, accountant | keywords: unread, mark all read, trust flag, bell, alerts, notices, reminders, red number, clear notifications, email alerts | summary: The bell in the header, which notices Togavsu sends, and how to read and clear them. -->
### Read and clear your notifications
The bell in the header shows how many notifications you haven't read. Click it to see the recent ones. Clicking a notification opens its item and marks it read. **Mark all read** clears the count.

The [Notifications](/notifications) page lists them all. **Unread only** narrows the list, and **Older notifications** goes further back. You see only your own notifications.

### What Togavsu notifies you about
- Trust flags, for admins and the matter's lead attorney, and replenishment requests, for the lead attorney.
- Deadline reminders, for deadlines you're responsible for, and event reminders, for events you're on.
- Court dates waiting for review, and files waiting in Doc Tender's review queue.
- Payment plan and autopay problems.
- Pasu tasks and handoffs, in the bell only.
- For admins, update failures, module alerts, blocked module connections, and the monthly reminder to reconcile trust.

Installed modules can add their own kinds. [My settings](/help/topics/my-settings) says which of these you can turn off.

### Find an old Pasu notice
On the Notifications page, **My Pasu notice history** keeps Pasu notices after they leave your bell. Admins also see **Firm Pasu notice history**. [Pasu notice history](/help/topics/pasu-notice-history) has more.

## Timers {#timers}
<!-- template: dashboard/timers.html | path: /timers | where: Header > Timers | roles: admin, attorney, staff | keywords: start, pause, stop, running timer, stopwatch, clock, track time | summary: A plain list of your running and paused timers, with buttons to pause, resume, or save each one. -->
### The Timers page
This page lists your running and paused timers, each with its matter and minutes so far. Click **Pause** or **Resume** next to a timer. **Stop and save** pauses it and opens the save review. A timer becomes a time entry only when you save it.

To start a timer, click **Open timers** here, or click **Timers** in the header on any screen. Both open the Timers panel on the right side; the [Timers panel](/help/topics/billing-timers) topic covers it. On a phone the header has no Timers button, so open this page instead.

Accountants don't log time, so they have no **Timers** button.

## My settings {#my-settings}
<!-- template: dashboard/me_settings.html | path: /me/settings | where: Header > User chip > My settings | roles: admin, attorney, staff, accountant | keywords: dark mode, text size, reminders, time zone, idle, notification preferences, font bigger, night mode, turn off emails, stop emails, sign me out, preferences, larger text | summary: Your own display, reminder, sign-out, and notification choices, which change nothing for anyone else. -->
### Change dark mode, text size, or time zone for yourself
1. Click your user chip in the header, then **My settings**.
2. In the Display panel, pick **Light or dark**: **Firm default**, **Light**, **Dark**, or **Follow the device**.
3. Pick a **Text size**: **Small**, **Medium**, or **Large**.
4. Leave **Display time zone** blank to use the firm's, or type one such as America/Chicago.
5. Click **Save display**.

### Set your reminder days
In the Reminders panel on My settings, each box takes whole days before an event or a deadline. Put a comma between days to get more than one reminder, as in 5, 1. Leave a box blank for no reminders. Click **Save reminders**.

Until you set your own, each box shows the firm's days and follows the firm's setting. Enter other days to set your own; enter the firm's days to follow it again. Deadlines already made keep the days they have, so change those on the deadline itself.

### Pick which notifications and emails you get
In the Notifications panel on My settings, tick **In-app** for the bell and **Email** for mail, one row for each kind. Then click **Save notification preferences**.

If you turn off both ticks for **Deadline reminders**, nobody is reminded of the deadlines you're responsible for, so leave one on. The Reminders panel sets how many days ahead they come. Event reminders have no row here: they follow that panel alone.

Some ticks can't be changed or do less. The trust below-zero email always goes out. **Pasu tasks** show in the app only. For notices from modules, your ticks decide the email. **Matter assignment** has a row, but Togavsu doesn't send that notice yet. If no email comes at all, ask an admin to check the mail server on [Administrative > Notifications and mail](/admin?tab=notifications_mail).

### Sign out sooner when you're idle
The Sign-out panel on My settings takes a number of minutes, up to the firm's limit printed beside it. Click **Save sign-out**. Togavsu then signs you out after that long with no mouse or keyboard use. You can't set a longer time than the firm allows; an admin changes that limit on [Administrative > Security](/admin?tab=security).

### Connect your Google or Outlook calendar
The Connected calendar panel on My settings links to [Connected calendars](/calendar/connected), where you pick your own calendar if the firm uses calendar sync.

## My profile {#profile}
<!-- template: dashboard/profile.html | path: /me/profile | where: Header > User chip > My profile | roles: admin, attorney, staff, accountant | keywords: name, initials, email, phone, picture, password, two-factor, recovery codes, api tokens, photo, avatar, change my password, 2fa, mfa, authenticator, new phone, login email, my account | summary: Your own name, email, picture, password, two-factor, recovery codes, and API tokens. -->
### Change your name, initials, or phone
Click your user chip in the header, then **My profile**. Change your name, initials, or phone and click **Save profile**. Initials are up to three letters. Only an admin can change your roles.

### Change the email you sign in with
1. On My profile, under Change email, type the new address and your current password. Click **Send token**.
2. Togavsu mails a token to the new address. Paste it in **Token from the email** and click **Confirm new email**.

Your email stays the same until you confirm. The token works once and expires after 15 minutes by default. After the change, Togavsu mails your old address to say so. An admin can also change your email on [Administrative > Users and roles](/admin?tab=users_roles).

### Change your password
On My profile, type your current password, then the new one twice, and click **Change password**. It needs at least 12 characters and can't be a repeated character, a common guess, or your email. Your other sessions get signed out. If you've forgotten the current one, see [When something goes wrong](/help/topics/problem).

### Turn on two-factor sign-in for yourself, or move it to a new phone
1. On My profile, under **Set up two-factor**, type your password and click the button.
2. Scan the QR code with your authenticator app, or type in the key shown under it.
3. Type the six-digit code the app shows and click **Confirm**.

The first time, Togavsu then shows ten recovery codes. Save them; they show only once. If two-factor was already on, your old app keeps working until you confirm. You can't turn two-factor off again here, only move it.

### Get new recovery codes
On My profile, enter your password under New recovery codes and click **Make new codes**. Save them right away, because they show only once. Your old unused codes stop working. Each code signs you in once if you lose your authenticator app.

### Add or remove your profile picture
On My profile, pick a PNG, JPEG, or WebP picture up to 256 KB and click **Upload picture**. The header shows it in place of your initials. **Remove picture** takes it off.

### See or stop your API tokens
My API tokens, on My profile, lists the tokens you own. Click **Revoke** to stop one. Admins can issue a token for themselves here with **Issue token**, and the page shows its secret only once. Everyone else gets tokens from an admin on [Administrative > Agents and API](/admin?tab=agents_api).

## Quick create {#quick-create}
<!-- template: dashboard/quick_create.html | path: /quick-create | where: Header > Quick create | roles: admin, attorney, staff, accountant | keywords: new matter, new person, log time, new button, plus button, add, create, new client, new case | summary: The New button in the header, for starting a matter, a person, or a time entry from any screen. -->
### Use the New button in the header
Click **New** in the header on any screen. It lists:

- **New matter**, which opens a blank form for a matter.
- **New person**, which opens a blank form for a contact.
- **Log time**, which opens the Log time panel on the right side of the screen you're on.

Installed modules can add their own entries above these. The [Quick create](/quick-create) page holds the same list.

You see only what your role can add. Accountants add none of these, so they see no **New** button unless a module gives them one.
