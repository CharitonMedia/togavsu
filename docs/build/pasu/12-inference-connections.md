# PASU-12: Connect a provider, then pick a model for each job

Replaces the setup form and picker of [PASU-05](05-inference.md). PASU-05's dispatch gate
stays: live approval, an audit row before any byte is sent, and pinned network peers.

## What an administrator does

1. Connect: sign in on the provider's website, paste a key, bring in an OpenCode settings
   file, or give the address of a model server.
2. Decide with one checkbox whether that connection may read client files.
3. Choose a model for each job. Everyday work covers every job without its own choice.
4. Change it later on the connection's own row: switch the account, replace the key or the
   file, or remove it.

Any connection can do any job. The administrator decides.

## Parts

| Part | Where |
|---|---|
| Sign-in, model list and calls through the providers' own programs | `internal/harness` |
| Connections, client-files choice, jobs, encrypted keys | `internal/pasu/inference` |
| Which model a Doc Tender or module job uses | `internal/doctender/connections.go` |
| Endpoints under `/api/v1/ai/setup` | `internal/core/ai_setup.go` |
| What a model picker offers | `internal/core/ai_picker.go`, `web/static/pasu-picker.js` |
| Screen | `web/templates/admin/ai_setup.html`, `web/static/ai-setup.js` |

| Provider | Sign-in | Key |
|---|---|---|
| Gemini | Antigravity | yes |
| Claude | Claude Code | yes |
| ChatGPT | OpenCode, OpenAI's device page | yes |
| Grok | OpenCode, xAI's device page | yes |
| OpenCode | OpenCode's console, or its settings file | yes |
| OpenRouter | OpenRouter's website makes a key | yes |
| GitHub Copilot | OpenCode, GitHub's device page | no |
| NVIDIA, any OpenAI-compatible service | no | yes |
| A model server on the network | no | optional |

## Rules

- **Programs.** Pinned release and checksum in `internal/harness/programs.go`, downloaded on
  the first sign-in into the core's data volume, never part of an image. Raising a pin means
  running `go test ./internal/harness` with `TOGAVSU_HARNESS_PROGRAMS` set to the new ones.
- **No tools.** A program answers one request. Its file, command, search and agent tools are
  off, and a call that reaches for one is stopped. On Linux, Landlock confines the program to
  its own folder. Conversations are deleted after each answer.
- **Secrets.** Keys and OpenCode's sign-ins are sealed in the settings table. The Gemini and
  Claude programs keep their own sign-in in the core's data volume, which backups leave out, so
  a restore onto new hardware needs those two sign-ins again.
- **New sign-ins prove themselves first.** The account in use stays in use until the new one has
  listed its models. The client-files choice stays with the connection and shows again after
  every sign-in.
- **Accounts.** A provider can have several. Each has its own endpoint (`opencode.xai`, then
  `opencode.xai_2`), its own folder or sealed row, and its own connection. The row names the
  account from what the sign-in left here; xAI and GitHub are asked once.
- **Removing.** One question names the jobs that use the connection. They keep an empty choice
  and wait for a new one, so nothing follows Everyday work or the older settings by surprise.
- **Model pickers.** A picker opens from the saved lists. Every connection is asked for its
  current list at the same time, and the picker looks again when the late ones are in, so no
  provider holds up another. Each connected provider has a line of its own, and long lists stay
  folded. A provider with nothing to offer here is named with the reason.
- **One approval per connection.** Choosing "may read client files" writes one approval that
  covers every model of the connection (`AnyModel`). Approvals for single models from PASU-05
  still count.
- **Older settings.** `ai.primary_*`, `ai.secondary_*` and per-task overrides choose models only
  until Everyday work has one. After that they are never used, so no job falls through to a
  stored key by surprise.
- **Going back a version.** Once a sign-in or a job is saved, an older release can't read the
  connections. Going back needs the backup from before the update.
- **An account's own list.** OpenCode shows a provider's list before the account applies to it:
  every ChatGPT model, or only OpenCode's free ones. The list is read once it stays the same,
  and an OpenCode list of free models alone gets longer to change. Other providers that an
  OpenCode account brings, such as a Go plan, are listed as `opencode-go/<model>`.
- **Speech.** Recordings and the sound of videos go to a model that transcribes. Each
  connection's saved list marks those models, and `no_speech` says why a connection has none.
  Grok comes first: `POST /v1/stt` takes the whole recording, so one speaker keeps one name.
  A Grok sign-in lists it only after xAI accepted one second of silence from that account; an
  xAI key always has it. OpenRouter's transcription models come from its separate list and
  only the ones that give times are shown. Providers with smaller limits get pieces, and a
  speaker's name then says which part it belongs to.
- **Decision model.** The job `decision` takes a model that answers a question with one of the
  choices it gets and a confidence, such as Gemini Decision 2. Providers mark them in their
  lists (OpenCode `type`, NVIDIA `supported_endpoints`, OpenRouter's list for `decisions`).
  OpenCode's program asks for a sign-in; keys go to the provider's own address, in System One's
  form or OpenAI's (`internal/doctender/decision.go`). The model goes before the service in
  `doctender.laya_url`, has no fallback, and below `doctender.review_confidence` the language
  model decides. **Try it** asks about a made-up letter.
- **Transcription through OpenCode.** Its service passes on times for Whisper models alone, so
  only those are listed; a Grok sign-in or an xAI key gives Grok's own, with speakers.

## Acceptance

`TestPGAIGeminiSignIn` (Gemini from sign-in to an answer), the other `TestPGAI*` tests,
`TestAISetupInBrowser` in `tests/ui/run.sh`, and a live sign-in to each provider in a local
test build before a release.
