# Togavsu

Togavsu is open-source practice management software for solo and small law firms. Your firm runs its own copy with Docker, and the data stays in your own Postgres database. The website is [togavsu.com](https://togavsu.com).

![Attorney Home screen in the Togavsu public demo, at a sample law firm with made-up clients](docs/images/attorney-home.webp)

The [public demo](https://togavsu.com/demo) resets at the top of every hour.

A file that lands in an open Togavsu matter gets a name like `jones-2026-0117-engagement-letter-2026-11-03.docx` and is filed in the folder for its category, with a Markdown copy beside it for search.

Togavsu is the from-scratch successor to the practice software Patrick Nolan built for his own law firm in Kirksville, Missouri. Chariton Media owns it. A firm pays nothing to run it on its own clients' matters.

## File naming waits for an AI provider

Under Administrative > AI and inference, sign in to Gemini, Claude, ChatGPT, Grok, or OpenCode, paste an API key, or add a model server on your own network. Then pick a model for Everyday work. Until then, files are stored and listed while their jobs wait. Doc Tender sends each file's contents to the model the firm picks for each step; on a local model, they stay on the firm's own equipment.

Doc Tender keeps a PDF page's own text layer when it's usable and sends scanned pages to the OCR model. Phone photos of one multi-page document become a single PDF once the matter goes 10 minutes (by default) without a new photo. Files on a closed matter wait until it reopens.

Only exceptions reach the review queue, which admins, attorneys and staff see. A file Doc Tender can't match to a matter lands there, along with any file type it can't read and any label or category that still failed after its retries. A reprocess leaves alone any name, category, or matter someone picked by hand.

## Togavsu can only add to the trust ledger

The trust ledger is locked in the database before the app first starts, and the core refuses to start without that lock. A correction posts as a reversal entry.

A client's trust balance can go negative. Togavsu posts the entry anyway and raises a flag, which goes by email to every admin and the lead attorney and stays open until an attorney, staff member or admin resolves it with a note.

## An agent works inside one user's role

An agent connects at `/mcp` with a token an admin issues for one user. Each call goes through the same handler as the REST API under `/api/v1`, and the token's scopes can't go past that user's role.

## Admins pick which roles must use two-factor sign-in

The setting is under Administrative > Security. By default, no role needs it.

## Updates install between 2 and 4 a.m. firm time

A release install updates its core each night between 2 and 4 a.m. by default, in the firm's time zone; a source build never updates itself. An admin can move the window or pause updates on the admin page. Staff don't restart anything. Before an update, the supervisor backs up the database and refuses any core image that lacks a valid Togavsu release signature. There's no tested way to update a source build yet.

## Alpha: back up before every update

Expect some bugs and changes. An update can break an install. Test it with invented clients before a real client's file goes in.

By default, Togavsu backs itself up every night at 1 a.m. in the firm's time zone. An admin can change the time on the admin page. Keep a copy of those backups, plus a written copy of the passphrase you set at first-run setup, somewhere other than the Togavsu computer. A restore won't run without that passphrase.

An admin restores a backup and adds backup destinations on the admin page, under Backups and logs. Before a restore starts, everyone signed in sees a countdown so they can save their work. Backups skip any Docker volume a module keeps for its data.

Each backup carries the field encryption key, sealed with that passphrase. The key locks saved secrets such as the mail server password, AI provider keys, and module secrets, so a backup restored onto new hardware opens them. Anyone holding a backup and its passphrase can read them too.

## A firm's install needs Docker on Windows or Linux and free HTTP and HTTPS host ports

A Mac with Docker Desktop is fine for a trial run.

Follow [the install guide](docs/release/INSTALL.md), or have Claude Code or Codex do it with the [setup skill](skills/togavsu-setup/SKILL.md). The guide starts from the install zip on the [release page](https://github.com/CharitonMedia/togavsu/releases) once a signed release is listed there. Until then, it builds from this repository. The agent asks you for every password and passphrase.

- Claude Code: run `/plugin install togavsu-setup --marketplace CharitonMedia/togavsu` (on versions before 2.1.275, run `/plugin marketplace add CharitonMedia/togavsu`, then `/plugin install togavsu-setup@togavsu`), and ask it to install Togavsu.
- Codex: open this repository and ask it to install Togavsu. [AGENTS.md](AGENTS.md) points it at the skill.
- Any other agent: give it the `skills/togavsu-setup` folder from this repository.

## Modules: install ours or build one

Anyone can build a module and [publish it on the Togavsu marketplace](https://marketplace.togavsu.com/publish). A module from a maker who has published there needs no key step, whether you install it from the marketplace or from a file. The maker's signing key only has to be added by hand, under Administrative > Modules and marketplace, when the marketplace doesn't know the maker. Chariton Media's modules are free, and their key is already trusted.

Modules add features such as email, a client portal, intake, and QuickBooks sync. Each signed release of the core carries every module's signed package as `<id>.signed.json`, matched to that core version. Each package is also attached to its own release in its `CharitonMedia/togavsu-<module>` repository. A source build has no signed packages, so it runs without modules until a signed release is out.

Modules install from Administrative > Modules and marketplace. A new install looks for them on the public Togavsu marketplace, <https://marketplace.togavsu.com>, with no setup:

1. Open Administrative > Modules and marketplace and click the module you want, or click **Install several at once** and untick any you don't want.
2. Read what it can see, change, and connect to.
3. Click **Approve and install**. The install keeps going if you leave the page.

The second way is from a file, for a server that can't reach the marketplace or a module that isn't listed there:

1. Download the module's `<id>.signed.json` from the core release page.
2. Open Administrative > Modules and marketplace. Under **Install from a file**, pick the file and click **Install**.
3. Approve its permissions the same way.

## Apache-2.0: free to self-host or host commercially

The original core and public module SDK are licensed under Apache-2.0. Each install serves one firm. There is no software license fee for commercial hosting. Independent modules and third-party components retain their own terms. Optional managed hosting and support are separate services. [LICENSE-SUMMARY.md](LICENSE-SUMMARY.md) explains [LICENSE](LICENSE).

## Report a bug

Open a [GitHub issue](https://github.com/CharitonMedia/togavsu/issues) with your Togavsu version and the steps that cause the bug. Issues are public; keep client names and passwords out. [CONTRIBUTING.md](CONTRIBUTING.md) covers feature requests and pull requests.

## Report a security problem

Follow [SECURITY.md](SECURITY.md) to report it privately.
