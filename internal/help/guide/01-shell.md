# Home screen, sidebar, and header

## Home screen {#home}
<!-- template: dashboard/home.html | path: /, /home | where: Sidebar > Home | keywords: widgets, layout, edit layout, save as, reset, default layout, page setups, named setups -->
Home is a grid of widgets, 12 columns wide. A widget shows only what your role can read. A matter you're walled off from never shows up here.

Click a widget's title to open its full page with the same filters. Upcoming deadlines, for example, opens the deadlines page. Click a row to open that record. To get back to Home from anywhere, click **Home** in the sidebar or the firm's short name at the top of it.

Click **Edit layout**. Drag a widget to move it, or drag its bottom-right corner to resize it. To put a new one on Home, pick it under **Add widget** and click **Add**. The × on a widget takes it off. Links don't open while you edit. Each change saves as you make it. Click **Done** when you're finished.

**Save as** keeps the current layout under a name, up to 10 by default. Type the name and click **Save layout**. To make it your default, tick Make this my default before you save. The Saved layouts table at the bottom of Home lists each one with **Restore**, **Make default**, **Overwrite**, **Rename**, and **Delete** buttons. Your current default has no **Make default** button.

**Reset** lists your default saved layout first, then your other saved layouts, then your role's starting layout. Pick one and Home goes back to it exactly.

The matter screen and many other staff pages are built from panels instead of widgets. Panels move with buttons: click **Customize** above them, then the buttons on each one. Those pages call a saved layout a setup. Each page keeps its own setups. A setup saved on the matter screen covers every matter and leaves Home alone. The [Matter screen](/help/topics/practice-matter) topic explains **Customize**, **Save as**, **Reset**, **Manage setups**, and the **Page setup** picker. An admin can choose how a page first looks for each role: arrange it in **Customize**, pick a role under **Use as the starting layout for**, and click **Set starting layout**. People with that role who have not arranged the page see it that way, and **Reset** offers it as **Standard layout**.

## Sidebar {#sidebar}
<!-- path: /api/v1/nav/context | where: Every staff screen > left edge | keywords: collapse, sections, badges, report a problem -->
Home, Matters, Contacts, and Calendar sit at the top of the sidebar. The number next to Matters counts open matters. Below them come the sections Communications, Documents, Litigation, Money, Intake, Activity, and System. You see only the entries your role and the installed modules allow, and a section with nothing in it for you doesn't show.

Click a subgroup heading such as Trust to fold it up or open it. The menu button at the left of the header shrinks the whole sidebar to icons. Both choices are saved to your account and follow you to any computer.

**Report a problem** at the bottom opens a box for what went wrong, up to 5,000 characters. Click **Send report**. Togavsu saves the report and emails it to the firm's admins.

## Search {#search}
<!-- template: dashboard/search.html | path: /search | where: Header > Search box (Ctrl-K) | keywords: find, matter number, phone, invoice number, scope -->
Press Ctrl-K (Cmd-K on a Mac) on any screen to jump to the search box in the header. By default, search starts at two characters and shows results once you stop typing.

The menu next to the box sets the scope: All, Matters, People, Invoices, or Files. All shows up to five hits from each scope by default; a single scope shows up to eight. An admin changes these numbers on Administrative > Lists and search.

Matters match by name, number, or case number. People match by name, email, or phone, and invoices by number. Use the arrow keys to move through the hits, Enter to open one, and Escape to close the list. You won't see a hit from a matter you're walled off from, in any scope.

**Customize** above the search box moves or hides the Search and Results panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## Notifications {#notifications}
<!-- template: dashboard/notifications.html | path: /notifications | where: Header > Bell | keywords: unread, mark all read, trust flag -->
The bell in the header shows how many notifications you haven't read. Click it to see the recent ones. Clicking a notification opens its item and marks it read. **Mark all read** clears the count.

You see only your own notifications. They cover trust flags, deadline reminders, replenishment requests, and matter assignment. Admins also get update failures, module alerts, and blocked module connections. Pick which ones reach you, and how, on My settings.

**Customize** moves or hides the Recent notifications and Mark as read panels on this page; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## Timers {#timers}
<!-- template: dashboard/timers.html | path: /timers | where: Header > Timers | keywords: start, pause, stop, running timer -->
**Timers** in the header opens the Timers panel on the right side of the screen. The [Timers panel](/help/topics/billing-timers) topic covers it.

This page lists your running and paused timers, each with its matter and minutes so far. Click **Pause** or **Resume** next to a timer. **Stop and save** pauses it and opens the save review. **Open timers** opens the Timers panel. A timer becomes a time entry only when you save it. **Customize** moves or hides the Shortcuts and Your timers panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## My settings {#my-settings}
<!-- template: dashboard/me_settings.html | path: /me/settings | where: Header > User chip > My settings | keywords: dark mode, text size, reminders, time zone, idle, notification preferences -->
Click your user chip in the header, then **My settings**.

Display sets light or dark mode, the text size, and the time zone Togavsu shows you; light or dark can also follow your device. The two Reminders boxes take whole days before an event and before a deadline. Put a comma between days to get more than one reminder, as in 5, 1. Until you set your own, each box shows the firm's days and follows the firm's setting, so a change there reaches you. Enter other days to set your own; enter the firm's days to follow it again. A blank box means no reminders. Click **Save display** or **Save reminders** under each. The idle sign-out box takes minutes, up to the firm's limit printed next to it; click **Save sign-out**. Each button saves only its panel.

The Notifications grid sets which kinds reach you in the app and by email. Then click **Save notification preferences**. The email for a trust balance below zero is always on.

**Customize** moves or hides the Display, Reminders, Connected calendar, Sign-out, and Notifications panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## My profile {#profile}
<!-- template: dashboard/profile.html | path: /me/profile | where: Header > User chip > My profile | keywords: name, initials, email, phone, picture, password, two-factor, recovery codes, api tokens -->
Click your user chip in the header, then **My profile**. Change your name, initials, or phone and click **Save profile**. To change your email, type the new address and your current password under **Change email** and click **Send token**. Togavsu mails a token to that address; paste it in **Token from the email** and click **Confirm new email**. Your email stays the same until you confirm. Then Togavsu mails your old address to say the email changed. Only an admin can change your roles.

Pick a PNG, JPEG, or WebP picture up to 256 KB and click **Upload picture**. The header shows it in place of your initials. **Remove picture** takes it off.

To change your password, type your current one, then the new one twice. It needs at least 12 characters. Click **Change password**. Your other sessions get signed out.

Use **Set up two-factor** to turn two-factor on or to move it to a new phone. Type your password and click the button. Scan the QR code with your authenticator app. Type the six-digit code it shows and click **Confirm**. If two-factor was already on, your old app keeps working until you confirm.

To replace your unused recovery codes, enter your password under New recovery codes and click **Make new codes**. The new codes show only once. Save them right away.

My API tokens lists the tokens you own. Click **Revoke** to stop one. Admins can issue a token for themselves here, and the page shows its secret only once. Everyone else gets tokens from an admin on Administrative > Agents and API.

**Customize** moves or hides the profile panels. A new token, new recovery codes, or a two-factor setup always shows at the top of the page, since Togavsu shows each only once. See the [Matter screen](/help/topics/practice-matter) topic for setups.

## Quick create {#quick-create}
<!-- template: dashboard/quick_create.html | path: /quick-create | where: Header > Quick create | keywords: new matter, new person, log time -->
Click **New** in the header on any screen. It lists New matter, New person, and Log time, minus any your role can't open. New matter and New person open a blank form. Log time opens the Log time panel on the right side of the screen. **Customize** moves or hides the panels on this page; see the [Matter screen](/help/topics/practice-matter) topic for setups.
