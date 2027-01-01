# On This Mac Only

The owner ticks **Slack**, **Email** or **Meetings** in Settings → System → AI → **On This Mac Only**. From then on:

- AI calls that see the raw text of a ticked source run on a model on this Mac (Ollama).
- Chats and agents do not get that text.
- Work waits while the model is away, unless the owner allowed sending it to Claude or Codex.
- Text that was already processed stays available.

With the switch off, every call goes the usual way.

Contracts: LOCAL-01 and LOCAL-02 in [docs/inventory/local-only.md](../inventory/local-only.md). Specs: `docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md`; setup and sending: `docs/superpowers/specs/2026-12-25-local-llm-setup-design.md`. For the owner: [privacy](../guide/concepts/privacy.md), [AI providers and cost](../guide/concepts/ai-providers-and-cost.md), [settings](../guide/reference/settings.md).

How a local call runs, what makes work wait, the attempts, and sending while the model is missing: [local-only-calls.md](local-only-calls.md).

## The setting

`ai.local_only` in `config.yaml`: `enabled`, `sources` (`slack`, `email`, `meetings`), `model`, `on_battery`, `when_unavailable` (`wait` or `cloud`; any other value waits). The server address is `ai.ollama_url`. One model serves both tiers.

`watchtower ai local set` (`cmd/ai_local*.go`) is the only writer; `config set` refuses these keys, and `set` is refused under an agent. The Desktop section (`LocalOnlySettingsSection.swift`) calls the same verbs with `--json` and applies each change at once, not through **Save**. `status` never loads a model. The model, the server and the battery switch can be set while the main switch is off; a server elsewhere is refused only while the switch is on or being turned on.

The server must be a real Ollama: the checks use its own endpoints (`/api/tags`, `/api/show`, `/api/ps`, `/api/generate`). LM Studio or vLLM, which the "Ollama / Local" provider accepts, read as "Local server gives no valid answer" here. So does an address ending in `/v1`.

### The marker

`config.yaml.local-only` next to the config remembers that the switch was on, so a lost or damaged section does not read as "off": then every source counts as ticked. Its rules are in [files-outside-db.md](files-outside-db.md).

- **Go and the Desktop judge every file alike,** also one broken in another section. Both test against `internal/config/testdata/local_only_marker.json`.
- **The Desktop's list of config keys** (`ConfigShape+Keys.swift`) is generated from Go: run `go test ./internal/config -run TestDesktopConfigShape -update` after a new key. Its providers are the agent registry's.
- **A file broken elsewhere** holds nothing back for someone who never turned the switch on. The status line then says to correct config.yaml.
- **A file that is there and can't be opened** (no permission, a folder in its place) holds everything, for everyone.

## The commands

All of them take `--json`, which is what the Desktop calls.

| `watchtower ai local …` | What it does |
|---|---|
| `status` | The setting, the state, what waits. JSON has also `download` (`id`, `model`, `name`, `state` `running`, `stopped` or `failed`, `done`, `total`, `error`, `error_kind`; null without one), `model_names` (tag → name of the listed models), `when_unavailable`, `cloud_allowed` (the policy), `cloud_capable` (the provider), `host_waits`, `cloud_from`, `sending`, `sent_week` (null when unreadable), `file_broken`. It looks at the server for at most 5 s |
| `test [--model <name>]` | One short prompt, 5 minutes at most, never through the cloud. `--model` tests another model and saves nothing. JSON: `ok`, `text`, `context_tokens`, `reason` (a reason of the guard, `timed_out`, or empty). A failed test exits 0 with `ok: false` |
| `set` | Every change of the setting, `--when-unavailable` included |
| `models` | The listed models, and whether this Mac and its Ollama can run them |
| `pull <model>`, `pull --cancel` | Downloads a listed model (name or tag), or cancels the download. Refused under an agent |
| `sent` | The calls sent instead of waiting, last 30 days, newest first: `at`, `tag`, `sources`, `provider` |

## Setting up a model

**The list** is `internal/localsetup/models.json`: name, tag, download size, the least memory and Ollama version, one line about the model. A model gets on it only after our tests. **Recommended** is the first one that fits the memory. `models` asks no server when the policy forbids local AI or no model fits.

**The screen** (`LocalModelSetup`, `LocalModelSetupScreen.swift`, a sheet over Settings) goes through Ollama, the model and a test. Only a passed test saves the model. Setup turns on neither the switch nor a tick.

**The download** (`internal/localsetup`) is one per Mac: `ai local pull` holds `ai-local-pull.lock`, writes `ai-local-pull.json` and prints a JSON line at least every second. The files: [files-outside-db.md](files-outside-db.md).

- A second `pull` of the same model follows the running one, and takes it over when its process dies. Another model is refused.
- It needs what is left of the download plus 10 GB of free disk, and checks again with Ollama's own numbers.
- Five minutes without progress end it. If the disk has no room for the rest by then, the error says so: Ollama itself reports no full disk, it repeats the same bytes. After a sleep of the Mac it goes on by itself, with 5 minutes to get the network back. It does not keep the Mac awake.
- The policy is read at every tick, and forbidding local AI ends the download.
- `running` with the lock free means stopped. The next `pull` goes on from what Ollama has, also after Ollama was restarted.
- `error_kind` is `offline`, `stalled`, `policy`, `server` or `other`. Only `other` is Ollama's own text: for the screen, never for a log.

## How a call is decided

Every factory built on `routedGenerator` returns `localonly.Wrap(…)` (`internal/localonly`); the ask guard, the coach and Watchman call the cloud directly, and their rows hold nothing raw. The guard is always there and reads the setting before each call; with the switch off it passes the call through.

1. **What may the call see?** `digest.RawSourcesFor(ctx)` looks up the call's tag in `localCalls` (`internal/digest/local_calls.go`). An untagged call or an unknown tag counts as all three sources. `WithRawSources` names the source of one image (`media.describe` only); `WithCarriedSources` adds what an automation read earlier in its run.
2. **Is one of them ticked?** No: the usual provider, with the usual Claude ↔ Codex reserve. Yes: the whole call goes local. Nothing sorts out what is inside the prompt.
3. **A row with nothing raw that carries ticked text** (a recipe that read it and then asks for a day plan) is refused with `CloudOnly`.

Each row has the sources (or `Why` there are none), the reply shape (`ReplySchema`, `ReplyText`, `ReplyRecipe`), reasoning on or off, and the attempt limit. A JSON call without a schema is refused: without one, a local model may return an empty object that parses.

**Adding an AI call.** Add its row with sources or a `Why`, and a schema built from the type its parser reads (`cmd/local_schemas.go`). Tests fail until both are there. If the pipeline can shorten its prompt for the local model, mark the context with `localonly.WithShortened`, so the short version never goes to the cloud.

## Chats and agents

They stay on Claude or Codex, so the text is kept from them:

- **Read tools** (`internal/tools/rawtext.go`). Refused: `list_messages`, `list_emails`, `get_email`, `get_transcript`. Filtered, with a note about what was left out: tasks' context, ideas, tracks, the Inbox, transcript lists, automation runs, Knowledge. The setting is read for each call. Only an in-process loop whose model was just confirmed to be on this Mac reads the text.
- **Knowledge** (`internal/kb/hidden.go`). Raw messages and mail, and documents that quote them, are left out of search, lists and opening.
- **Prompts.** The meeting chat gets the recap, the idea chat no quotes, an automation card is named without its title and text, a mail card has no subject.
- **Tasks from a message.** Make a Task in the briefing and `inbox task N` name the message without its text while its source is ticked.
- **Connectors.** Slack Live is off while Slack is ticked. The claude.ai connectors for Slack, and for Gmail, Outlook and Microsoft 365 (the whole connector, calendar and files included), are off for their source.
- **Earlier local answers** (`internal/chat/local_turns.go`) are left out of what a cloud model gets, with one line that says so. Titles, coach, suggestions and memory leave them out too.
- **Commands run by an agent** (`cmd/local_only_guard.go`, `aiconsent.UnderAgent`) refuse or leave text out; the list is below. The owner's own terminal is not touched.
- **`watchtower ask`** and the interactive prompt refuse for everybody while anything is ticked.

A running chat is rebuilt on the first turn after a change.

### Commands an agent runs

- **Refused:** `inbox`, `inbox show`, `inbox task`, `meeting-prep transcript show` and `export`, `automations outputs`, `db shell`.
- **Text left out of lists:** `kb search`, `meeting-prep transcript list`, `tracks show`, `actions list`, `show` and `reject`, `automations runs`, `steps` and `dry-run`.
- **`automations show --json`** leaves out a watch's instruction, or a recipe with one of unknown origin.
- **`automations git-status`** leaves out what git or the repository's check printed. With `--compare` main's text is always left out, because nothing here tells its origin; the approved text only when its instruction is of unknown origin or the recipe is not in the app's list (`hideComparison`). The error does not name the command that prints main's.
- **The error of a failed recipe** is left out of `briefing generate`, `day-plan generate`, `tracks generate`, `tracks scan`, `ideas mine` and `reaction-commands list`.

## Automations

- A script's own `tool()` call gets the text of a ticked source. From then on that run's `llm()` stays local, or is sent while the model is missing ([local-only-calls.md](local-only-calls.md)). A cloud `agent()`, `session()` or day plan is refused.
- An **Agent** button on an automation's card creates the task but does not start the session.
- A `shell()` step counts as an agent, so the commands above refuse there too.
- **A run does not wait for the model.** When an `llm()` step needs the local model while it is away and is not sent, the run fails. A scheduled run is not repeated, because its slot is already used. This is deliberate, on the Mac alone and on an always-on host. Built-in jobs such as the briefing do wait and try again.

More in [automations.md](automations.md) and [built-in-automations.md](built-in-automations.md).

## With an always-on host

A linked [always-on host](always-on-hub.md) gets raw Slack messages and mail through the journal, never transcripts. So "on this Mac" then means "on the owner's own computers"; an owner who wants the text on the Mac alone unlinks the host.

The setting goes with the text: the `config` record has a field of its own for it (`Record.LocalOnly`: on, off or unread, the sources and the model), so the host holds the same sources. With Ollama and the chosen model on it, the host works locally. Without them the work of ticked sources waits there, its watermarks do not move, and the Mac does it when it holds the lease again. The host never sends instead: `when_unavailable` is not in the record, and the guard there waits whatever its own file says. Mechanism and all limits: the `config` record section of [always-on-hub.md](always-on-hub.md). What the owner has to know:

- **Update the host first.** An older build ignores the setting and may send ticked text to the cloud.
- **The Mac decides.** `ai local set` on the host refuses the switch, the sources, the model and `--when-unavailable`. `--server` and `--on-battery` are the host's own.
- **A change travels through the relay.** One made while the Mac is offline, or just before it sleeps, arrives when the Mac is back. Until then the host works by the old setting, so a newly ticked source still goes to its cloud model.
- **Damaged settings on the Mac** hold everything on a host that was off. A host that was on keeps its last ticks.
- Work that waits on the host is not shown on the Mac, nor counted when the switch is turned off.

## What is not protected

Text can still reach a cloud model or an outside server this way. The guide's privacy page tells the owner the same, except where another page is named:

- **Already made or sent.** Summaries and their quotes, targets made from a message, titles of meetings; old chats and sessions; a turn or call that was running when the source was ticked. What a recipe put on a card before the tick, or gave a session as its first prompt: an OpenCode start that was held back keeps that prompt (`terminal_sessions.held_prompt`) and types it at the next start. Text it kept in `state` is covered: it carries its source ([automations-tools.md](automations-tools.md#text-kept-in-state)).
- **Single values a recipe kept.** A number, a date, a time or a yes/no that a later run gets with `state.get()` carries no source, so an amount or a deadline read out of a message can reach a cloud `agent()` or `session()`. Cursors are such values, and counting them would stop recipes that send no text. `state.all()` has no such exception: it gives the keys too. (The guide says this in [Automations: safety](../guide/features/automations-safety.md).)
- **Sent by the owner's choice** while the local model was missing. It can't be taken back.
- **Given by the owner.** What the owner types or pastes, artifact comments, "remember" notes, and the owner's own sent messages (`get_writing_style`).
- **Other servers.** Quick Connections, an automation's `mcp()` and `shell()` arguments, meeting-notes connectors on claude.ai.
- **Hints.** A search that finds an idea or a transcript shows that a word occurs in it.
- **An agent that works around the rules**: it clears its environment, names another config file or opens the database itself.
- **A file in a session's folder.** One that holds raw text of a ticked source, such as an export the owner or an agent saved there, can be read by that session's own agent, by a chat with that folder (`folder_read`), and by Watchman's goal chat (`session_file`): nothing marks what a file's text came from. `session_file` reads a `.env` that git tracks, or that `.gitignore` does not name, like any other file. It refuses the diff of a deleted file that `.gitignore` names once the deletion is staged; until then git still tracks the file. (Not in the guide.)
- **What a session's agent wrote.** Watchman's goal chat reads the reply texts of the goal's sessions (`session_replies`, `last_reply`, `session_reply`): when an agent quoted a ticked source, nothing marks that text. (Not in the guide.)
- **A tunnel on Ollama's port.** With `ssh -L` or the like, a server on another computer answers at this Mac's address, and Watchtower cannot tell it from a local one. (Not in the guide.)
- **Sources without a checkbox**: Jira, Linear, Confluence, calendar.

## Other limits

- Images from ticked sources get no description until they are unticked: no local image model is used.
- After an idea changes, search leaves it out until the next index run.
- A work that waited and never runs again keeps its old "waiting since" time and is asked about when you untick.
- "Ready" says that the model can work, also while background AI is paused.
- Memory's own quarantine of Slack windows is not part of "skipped this week".
- In the chat, statements that memory passed over while a source was ticked are not picked up after unticking.
- After a mail account's work was deferred, the other accounts wait for the next cycle too.
