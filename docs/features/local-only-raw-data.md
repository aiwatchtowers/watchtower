# On This Mac Only

The owner ticks **Slack**, **Email** or **Meetings** in Settings → System → AI → **On This Mac Only**. From then on, AI calls that see the raw text of a ticked source run on a model on this Mac (Ollama), chats and agents do not get that text, and work waits while the model is away, unless the owner allowed sending it to Claude or Codex. Text that was already processed stays available. With the switch off everything works as before, except that tracks, memory, image descriptions and ideas now also wait when Claude and Codex are out of quota.

Contracts: LOCAL-01 and LOCAL-02 in [docs/inventory/local-only.md](../inventory/local-only.md). Specs: `docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md`; setup and sending: `docs/superpowers/specs/2026-12-25-local-llm-setup-design.md`. For the owner: [privacy](../guide/concepts/privacy.md), [AI providers and cost](../guide/concepts/ai-providers-and-cost.md), [settings](../guide/reference/settings.md).

## The setting

`ai.local_only` in `config.yaml`: `enabled`, `sources` (`slack`, `email`, `meetings`), `model`, `on_battery`, `when_unavailable` (`wait` or `cloud`; any other value waits). The server address is `ai.ollama_url`. One model serves both tiers.

`watchtower ai local set` (`cmd/ai_local*.go`) is the only writer; `config set` refuses these keys, and `set` is refused under an agent. The Desktop section (`LocalOnlySettingsSection.swift`) calls the same verbs with `--json` and applies each change at once, not through **Save**. `status` never loads a model. The model, the server and the battery switch can be set while the main switch is off; a server elsewhere is refused only while the switch is on or being turned on.

The server must be a real Ollama: the checks use its own endpoints (`/api/tags`, `/api/show`, `/api/ps`, `/api/generate`). LM Studio or vLLM, which the "Ollama / Local" provider accepts, read as "Local server gives no valid answer" here. So does an address ending in `/v1`.

**The marker.** `config.yaml.local-only` next to the config remembers that the switch was on, so a lost or damaged section does not read as "off": then every source counts as ticked. Go and the Desktop judge every file alike, also one that is broken in another section: both test against `internal/config/testdata/local_only_marker.json`, the Desktop's list of config keys (`ConfigShape+Keys.swift`) is generated from Go (`go test ./internal/config -run TestDesktopConfigShape -update` after a new key), and its providers are the agent registry's. A file broken elsewhere holds nothing back for someone who never turned the switch on, and the status line then says to correct config.yaml. A file that is there and can't be opened (no permission, a folder in its place) holds everything, for everyone. See [files-outside-db.md](files-outside-db.md) for its rules.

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

## A local call, step by step

Reply shape → background consent → organization policy → battery → a button takes its place → load and check the model → lock → policy and battery again, and the model again when the lock was waited for → does the prompt fit → a last "still on this Mac?" check → send.

A call that goes to the cloud asks the setting again before it is sent (`localonly.CheckLeaving` in `sendingGenerator`, the last step of every provider): after the wait for a worker, and before the reserve provider gets the prompt. When its source was ticked meanwhile, the guard decides once more: a text runs on this Mac or waits, an image waits. A one-off command with the reserve off (`cliGenerator`) has neither a pool nor a second provider, but its provider asks too.

- **On this Mac** means two things, checked again before every try (`internal/harness/ollama/local.go`): the address is a loopback address, and Ollama does not mark the model as a cloud model (a `remote_host` or `remote_model`, or a `:cloud` / `-cloud` name). The request uses no proxy, follows no redirect and is dropped unless its peer is on this Mac. The guard, the tool loop and `ai local` reach the server through the facet `internal/harness/localserver` (`Server`), which the Ollama module implements, so this feature adds no name of a harness outside its module (HARNESS-03).
- **Context.** The model must report at least 32,000 tokens. The prompt is estimated at three bytes a token with 8,000 kept for the reply, and is not sent when it does not fit: local servers may cut a long prompt without an error.
- **One at a time.** `ai-local.lock` in the data root (`~/.local/share/watchtower`) is shared by the daemon and the commands the app starts, of every workspace: the model is one for the whole Mac. A lock file that cannot be opened makes the work wait with a text of its own, not with "busy". A pressed button takes `ai-local-owner.lock` before its model loads, and background work starts nothing while it is held. The button waits at most 10 minutes, then fails with "The local model is busy".
- **Time.** 10 minutes from taking the lock, the second try included.

## Waiting and failing

**The server's trouble** (`localonly.Waiting`) makes the work wait: no attempt is spent, the watermark stays, the next cycle tries again. It is a `digest.ProviderDeferred`. The texts are the ones the settings screen shows: "Local server isn't running", "Local server is slow to answer", "Local server gives no valid answer", "Model isn't installed", "Server or model isn't on this Mac", "Local model's context is too small", "Waiting for power", "Local AI is turned off by your organization", "The local model is busy", "The local model takes no images", "The local model couldn't be loaded" (the server has the model and answered that it cannot load it, or did not finish in 5 minutes; one that is gone, overloaded, refuses the call or lost the model during the load reads "Local server gives no valid answer", and neither counts as missing), "Watchtower can't open the local model's lock file", "Watchtower's settings can't be read", "The local model is back. Try again.". Go and Swift hold the same list (`TestReasonTextsMatchTheDesktopList`).

**One item's trouble** (`localonly.ItemError`) must not hold up the rest: "The text is too long for the local model", "The local model took too long to answer", "The local model's answer can't be used". A broken reply gets one second try at once, unless policy or battery stops it by then. After a timeout a one-word call tells whether the server is still there: if not, it is the server's trouble.

An action the owner pressed fails at once with the reason and queues nothing.

**Too long** is handled by kind:

| Work | What happens |
|---|---|
| Batches | halved, down to one item; when an Idea Finder run ends in the middle, the next one starts with the smaller size (in memory only; a backfill of ideas does not share it) |
| A channel's digests (tracks) | split by topics; a topic that cannot be split spends an attempt of its digest |
| A channel's window (digests, memory) | cut at a whole second, the older half first; one run can write several digests for a channel |
| A mail thread (memory) | loses its older half until it fits |
| Ideas consolidation | a short registry, then fewer units; one unit alone also drops the older part of the registry, down to its newest quarter |
| Recap, chapters | given up: "This meeting is too long for the local model" |

**Attempts.** Three for a channel's window or piece, a mail thread, an ideas unit and a reaction command, for local calls only; then the item is passed and counted (MEM-04, IDEA-01, REACT-03). Pipelines that had a limit keep it; tracks count a digest the local model gave up on here too (`internal/tracks/local_limit.go`). Calls marked `LimitOnce` have nothing to skip. The Reactions built-in cancels its run after 2 minutes, less than a call may take, so a run that ends that way while the model has the prompt counts as an attempt too (`localonly.CutAsTimeout`); a stop, the model's load and a call that first waited for the lock do not. Tracks halve a batch down to one digest after a bad reply or a timeout too, before an attempt is spent. A run spends at most 25 calls on such halves (`maxHalvingCalls`). After three timeouts in a row (`maxTimeouts`) it asks about one digest alone, unless one is charged already, and stops if that times out too. The digests it did not get to keep their attempts and follow in the next run. The Track my threads built-in cancels its run after 15 minutes, which one timeout and a second call exceed. So a run cut off after a timeout makes the next one ask about one digest alone first (`cutRuns`, in memory); its failure is counted at once, and digests read by a run that ended before its last batch, from outside or by a wait, are not read again. The other phases of the cycle (inbox, ideas, morning brief) wait for the tracks run: at most 15 minutes for the built-in, and for the legacy phase about 45 when every call of a local run times out. Slow calls that succeed have no common limit there. Nor have the calls of a run that goes to the cloud, planned or unticked: each batch that hangs costs up to 10 minutes.

**Plans while sending is open.** Work that is sized or skipped for the local model asks the guard once per plan where its calls go (`digest.PlanFor`, over `PlanCall`): channel digests, the idea e-mail pass, each input of idea consolidation, mail in memory and a tracks run. Planned for the cloud, it has the usual portions and includes the items the local model gave up on; a tracks run then also takes no lock and leaves `cutRuns` alone. So one that the built-in cuts off after 15 minutes starts over in the next cycle and sends its finished batches again. When the local model can be used again before such a call is sent, the call ends with "The local model is back. Try again." (`localonly.ModelBack`), a `Waiting` like the others: no attempt is spent, the watermark and the retry rows stay, and the next cycle plans anew. Places that only decide what to count or when to rest ask `StaysLocal`.

**State.** Table `ai_local_state` (migration 00272): `waiting`, `failing` and `skipped` rows with ids and codes only. A waiting row also keeps why its last call did not run (`reason`, `reason_at`; `localonly.NoteReason`): `ai local status` never loads the model, so when it finds nothing wrong and the newest reason is `model_not_loaded`, the line says "The local model couldn't be loaded" and since when. An answer of the local model takes that reason off every waiting row noted before it (`localonly.NoteAnswer`: a read, and a write only when there is one), and so do a passed `ai local test` and an `ai local set` with another model or server; the rows and their time stay, since that work still waits. A `waiting` row goes as soon as a call of its tag reaches the model. `failing` and `skipped` rows are deleted after 30 days (`phaseLocalState`), and so are those of `ai_local_sent`. Migration 00274 adds `ai_local_outage` and `ai_local_sent`; both stay on their host (`HostLocal`). The settings screen shows how many items were skipped this week.

**Recaps.** The app marks a recap as waiting before it calls. `phaseWaitingRecaps` makes waiting recaps, then chapters, for about 10 minutes of each cycle; if the recap waits, its chapters wait too. A recap the local model failed at is not repeated by itself; **Retry recap** runs it again. One that timed out locally rests for a day. A result is kept when the transcript was edited meanwhile, and dropped when the recording became private or was deleted. Idea consolidation keeps its mark before a recording whose recap waits, for at most 30 days after the recording (`waitingRecapWindow`, `internal/ideas/consolidate.go`); then it goes on without that meeting's ideas and logs it. A recap given up on holds nothing.

**People cards.** Only a person the batch call had no card for gets a call of their own with raw messages (`people.reduce`). When that one has to wait, the person gets a `waiting` row with the run's window (`internal/guide/waiting.go`) and the others keep their cards. The next cycles try only these people, with no cloud call, and neither the day's stamp nor the one after a history backfill is written before nobody waits. When a call fails otherwise, that person is dropped if somebody else got a card in that run; if nobody did, they stay due and the run counts as failed. A new day runs for everyone again.

**Unticking.** Waiting work goes the usual way on the next cycle. When something waits, the app and `ai local set` ask first.

## Sending while the model is missing

With `when_unavailable: cloud` a call that would wait goes to Claude or Codex with its raw text, once the model has been missing for 30 minutes (`internal/localonly/{outage,send}.go`). The default waits.

**Missing** is one of two answers, found before any sending: nothing listens at the loopback address, or the server says that it has no such model: a valid model list does not have the name, and `/api/show` answers `model … not found` for it. The server knows a model by more names than it lists, so the list alone proves nothing. A model that the call itself has loaded does not count as missing when it is gone a moment later: the call waits. A slow or invalid answer, battery, a small context, a busy model, the policy, unreadable settings, an image, a prompt shortened for the local model and a `CloudOnly` refusal never send.

**All of these must hold** (`SendingAllowed`, `sendingOpen`):

- The switch is on, the source is ticked, the choice is `cloud`.
- The provider can take ticked data (`providers.TakesTicked`: Claude or Codex), by the settings file and by the environment.
- The policy allows the choice (`AllowCloudWhenLocalUnavailable`), local AI, and the main provider. An allowed reserve does not help: the router stops at a forbidden main provider.
- This computer is not an always-on host. A host link that can't be read counts as one.
- The outage is open: 30 minutes long, last seen at most 2 minutes ago, for the same server and model. Names of models are compared as Ollama does, whatever their case (`ollama.SameModel`).

**The count** (`OutageWatch`, daemon only) looks once a minute, also while sync is paused. Any other answer, more than 2 minutes between two looks (sleep), a start or an orderly stop of the daemon and every `ai local set` start it anew. Table `ai_local_outage` has one row: `since`, `seen`, `server`, `model`.

**The call** tries the local model first, takes `ai-local.lock`, and has 10 minutes in all from there, the wait for a pool worker and a try with the reserve included. Right before a provider gets the text, `cloudSend.check` reads the setting, the outage and the provider again and writes a row to `ai_local_sent`: time, tag, ticked sources, provider, outage, reason, no text. Without the row nothing is sent. The reserve's try has a row of its own. A provider the organization forbids by then ends such a call as a `Waiting` too, not with the policy error; so does a forbidden reserve when the main provider is out of quota. A row says that a call was about to be handed over, not that it succeeded.

**Who sends.** Every call that goes through the guard: background work, pressed buttons, waiting recaps, an automation's `llm()`. Consent to background AI is asked before, so paused background AI sends nothing in the background, while a button may still send. **Pause Sync** stops neither the count nor a button. Nothing changes for chats, agents, their tools and images.

**What the owner sees.** In Settings the orange line, the weekly number with its list, and the state line (`cloud_from`, `sending`); and one notification per outage (`account.local_sent`, [notifications.md](notifications.md)). The app looks every 30 s and names the sources ticked at that moment.

**Known limits:**

- The log line `local model: <tag> waits: …` is written when the check finds the model missing, so it can precede a call that is then sent. The list is what counts.
- Automation agents that hold all pool workers can keep a send, and with it the lock for the whole Mac, for up to 10 minutes.
- A terminal whose environment names another server or provider than the daemon's says "waits", though the daemon sends.
- If everything is unticked between the first row and the app's next look (30 s), there is no notification. The list still shows the calls.
- If the settings file is damaged in those 30 s, the notification names all three sources.
- Up to 5 s can pass between the look of `status` and a `set` that follows it.
- After a crash of the daemon an open outage stays good for up to 2 minutes.
- The count misses what comes and goes between two looks: an Ollama that answered for a moment, a hand edit of the file, a change of the provider and back. A clock step of less than 2 minutes counts as time.

## Chats and agents

They stay on Claude or Codex, so the text is kept from them:

- **Read tools** (`internal/tools/rawtext.go`). Refused: `list_messages`, `list_emails`, `get_email`, `get_transcript`. Filtered, with a note about what was left out: tasks' context, ideas, tracks, the Inbox, transcript lists, automation runs, Knowledge. The setting is read for each call. Only an in-process loop whose model was just confirmed to be on this Mac reads the text.
- **Knowledge** (`internal/kb/hidden.go`). Raw messages and mail, and documents that quote them, are left out of search, lists and opening.
- **Prompts.** The meeting chat gets the recap, the idea chat no quotes, an automation card is named without its title and text, a mail card has no subject.
- **Tasks from a message.** Make a Task in the briefing and `inbox task N` name the message without its text while its source is ticked.
- **Connectors.** Slack Live is off while Slack is ticked. The claude.ai connectors for Slack, and for Gmail, Outlook and Microsoft 365 (the whole connector, calendar and files included), are off for their source.
- **Earlier local answers** (`internal/chat/local_turns.go`) are left out of what a cloud model gets, with one line that says so. Titles, coach, suggestions and memory leave them out too.
- **Commands run by an agent** (`cmd/local_only_guard.go`, `aiconsent.UnderAgent`). Refused: `inbox`, `inbox show`, `inbox task`, `meeting-prep transcript show` and `export`, `automations outputs`, `db shell`. Text left out: `kb search`, `meeting-prep transcript list`, `tracks show`, `actions list`, `show` and `reject`, `automations runs`, `steps` and `dry-run`, a watch's instruction, or a recipe with one of unknown origin, in `automations show --json`, the same recipe's approved text and main's text, whose origin nothing here tells, in `automations git-status --compare` (nor does its error name the command that prints main's), what git or the repository's check printed in `automations git-status`, and the error of a failed recipe in `briefing generate`, `day-plan generate`, `tracks generate`, `tracks scan`, `ideas mine` and `reaction-commands list`. The owner's own terminal is not touched.
- **`watchtower ask`** and the interactive prompt refuse for everybody while anything is ticked.

A running chat is rebuilt on the first turn after a change.

## Automations

A script's own `tool()` call gets the text of a ticked source. From then on that run's `llm()` stays local (or is sent as above, while the model is missing), and a cloud `agent()`, `session()` or day plan is refused. An **Agent** button on an automation's card creates the task but does not start the session. A `shell()` step counts as an agent, so the commands above refuse there too. A run does not wait for the model: when an `llm()` step needs the local model while it is away and is not sent, the run fails, and a scheduled one is not repeated, because its slot is already used. This holds on the Mac alone and on an always-on host (ask #1370 of 2026-12-24). Built-in jobs such as the briefing do wait and try again. More in [automations.md](automations.md) and [built-in-automations.md](built-in-automations.md).

## With an always-on host

A linked [always-on host](always-on-hub.md) gets raw Slack messages and mail through the journal, never transcripts. So "on this Mac" then means "on the owner's own computers"; whoever wants the text on the Mac alone unlinks the host.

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
