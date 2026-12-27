# On This Mac Only

The owner ticks **Slack**, **Email** or **Meetings** in Settings → System → AI → **On This Mac Only**. From then on, AI calls that see the raw text of a ticked source run on a model on this Mac (Ollama), chats and agents do not get that text, and work waits while the model is away. Text that was already processed stays available. With the switch off everything works as before, except that tracks, memory, image descriptions and ideas now also wait when Claude and Codex are out of quota.

Contracts: LOCAL-01 and LOCAL-02 in [docs/inventory/local-only.md](../inventory/local-only.md). Spec: `docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md`. For the owner: [privacy](../guide/concepts/privacy.md), [AI providers and cost](../guide/concepts/ai-providers-and-cost.md), [settings](../guide/reference/settings.md).

## The setting

`ai.local_only` in `config.yaml`: `enabled`, `sources` (`slack`, `email`, `meetings`), `model`, `on_battery`. The server address is `ai.ollama_url`. One model serves both tiers.

`watchtower ai local status|test|set` (`cmd/ai_local*.go`) is the only writer; `config set` refuses these keys, and `set` is refused under an agent. The Desktop section (`LocalOnlySettingsSection.swift`) calls the same verbs with `--json` and applies each change at once, not through **Save**. `status` never loads a model. The model, the server and the battery switch can be set while the main switch is off; a server elsewhere is refused only while the switch is on or being turned on.

The server must be a real Ollama: the checks use its own endpoints (`/api/tags`, `/api/show`, `/api/ps`, `/api/generate`). LM Studio or vLLM, which the "Ollama / Local" provider accepts, read as "Local server isn't running" here. So does an address ending in `/v1`.

**The marker.** `config.yaml.local-only` next to the config remembers that the switch was on, so a lost or damaged section does not read as "off": then every source counts as ticked. Go and the Desktop judge every file alike, also one that is broken in another section: both test against `internal/config/testdata/local_only_marker.json`, the Desktop's list of config keys (`ConfigShape+Keys.swift`) is generated from Go (`go test ./internal/config -run TestDesktopConfigShape -update` after a new key), and its providers are the agent registry's. A file broken elsewhere holds nothing back for someone who never turned the switch on, and the status line then says to correct config.yaml. A file that is there and can't be opened (no permission, a folder in its place) holds everything, for everyone. See [files-outside-db.md](files-outside-db.md) for its rules.

## How a call is decided

Every factory built on `routedGenerator` returns `localonly.Wrap(…)` (`internal/localonly`); the ask guard, the coach and Watchman call the cloud directly, and their rows hold nothing raw. The guard is always there and reads the setting before each call; with the switch off it passes the call through.

1. **What may the call see?** `digest.RawSourcesFor(ctx)` looks up the call's tag in `localCalls` (`internal/digest/local_calls.go`). An untagged call or an unknown tag counts as all three sources. `WithRawSources` names the source of one image (`media.describe` only); `WithCarriedSources` adds what an automation read earlier in its run.
2. **Is one of them ticked?** No: the usual provider, with the usual Claude ↔ Codex reserve. Yes: the whole call goes local. Nothing sorts out what is inside the prompt.
3. **A row with nothing raw that carries ticked text** (a recipe that read it and then asks for a day plan) is refused with `CloudOnly`.

Each row has the sources (or `Why` there are none), the reply shape (`ReplySchema`, `ReplyText`, `ReplyRecipe`), reasoning on or off, and the attempt limit. A JSON call without a schema is refused: without one, a local model may return an empty object that parses.

**Adding an AI call.** Add its row with sources or a `Why`, and a schema built from the type its parser reads (`cmd/local_schemas.go`). Tests fail until both are there. If the pipeline can shorten its prompt for the local model, mark the context with `localonly.WithShortened`, so the short version never goes to the cloud.

## A local call, step by step

Reply shape → background consent → organization policy → battery → a button takes its place → load and check the model → lock → policy and battery again, and the model again when the lock was waited for → does the prompt fit → a last "still on this Mac?" check → send.

A call that goes to the cloud and may have to wait on the way asks the setting again before it is sent (`localonly.CheckLeaving` in `policyCheckedGenerator`): after the wait for a worker, and before the reserve provider gets the prompt. When its source was ticked meanwhile, the guard decides once more: a text runs on this Mac or waits, an image waits. A one-off command with the reserve off (`cliGenerator`) has neither a pool nor a second provider, so the guard's own look, right before the call, is the only one.

- **On this Mac** means two things, checked again before every try (`internal/harness/ollama/local.go`): the address is a loopback address, and Ollama does not mark the model as a cloud model (a `remote_host` or `remote_model`, or a `:cloud` / `-cloud` name). The request uses no proxy, follows no redirect and is dropped unless its peer is on this Mac. The guard, the tool loop and `ai local` reach the server through the facet `internal/harness/localserver` (`Server`), which the Ollama module implements, so this feature adds no name of a harness outside its module (HARNESS-03).
- **Context.** The model must report at least 32,000 tokens. The prompt is estimated at three bytes a token with 8,000 kept for the reply, and is not sent when it does not fit: local servers may cut a long prompt without an error.
- **One at a time.** `ai-local.lock` in the data root (`~/.local/share/watchtower`) is shared by the daemon and the commands the app starts, of every workspace: the model is one for the whole Mac. A lock file that cannot be opened makes the work wait with a text of its own, not with "busy". A pressed button takes `ai-local-owner.lock` before its model loads, and background work starts nothing while it is held. The button waits at most 10 minutes, then fails with "The local model is busy".
- **Time.** 10 minutes from taking the lock, the second try included.

## Waiting and failing

**The server's trouble** (`localonly.Waiting`) makes the work wait: no attempt is spent, the watermark stays, the next cycle tries again. It is a `digest.ProviderDeferred`. The texts are the ones the settings screen shows: "Local server isn't running", "Model isn't installed", "Server or model isn't on this Mac", "Local model's context is too small", "Waiting for power", "Local AI is turned off by your organization", "The local model is busy", "The local model takes no images", "The local model couldn't be loaded" (the server has the model and answered that it cannot load it, or did not finish in 5 minutes; one that is gone, overloaded, refuses the call or lost the model reads "Local server isn't running"), "Watchtower can't open the local model's lock file", "Watchtower's settings can't be read". Go and Swift hold the same list (`TestReasonTextsMatchTheDesktopList`).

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

**Attempts.** Three for a channel's window or piece, a mail thread, an ideas unit and a reaction command, for local calls only; then the item is passed and counted (MEM-04, IDEA-01, REACT-03). Pipelines that had a limit keep it; tracks count a digest the local model gave up on here too (`internal/tracks/local_limit.go`). Calls marked `LimitOnce` have nothing to skip. The Reactions built-in cancels its run after 2 minutes, less than a call may take, so a run that ends that way while the model has the prompt counts as an attempt too (`localonly.CutAsTimeout`); a stop, the model's load and a call that first waited for the lock do not. Tracks halve a batch down to one digest after a bad reply or a timeout too, before an attempt is spent. A run spends at most 25 calls on such halves (`maxHalvingCalls`). After three timeouts in a row (`maxTimeouts`) it asks about one digest alone, unless one is charged already, and stops if that times out too. The digests it did not get to keep their attempts and follow in the next run. The Track my threads built-in cancels its run after 15 minutes, which one timeout and a second call exceed. So a run cut off after a timeout makes the next one ask about one digest alone first (`cutRuns`, in memory); its failure is counted at once, and digests read by a run that ended before its last batch, from outside or by a wait, are not read again. The other phases of the cycle (inbox, ideas, morning brief) wait for the tracks run: at most 15 minutes for the built-in, about 45 for the legacy phase when every call times out. Slow calls that succeed have no common limit there.

**State.** Table `ai_local_state` (migration 00271): `waiting`, `failing` and `skipped` rows with ids and codes only. A waiting row also keeps why its last call did not run (`reason`, `reason_at`; `localonly.NoteReason`): `ai local status` never loads the model, so when it finds nothing wrong and the newest reason is `model_not_loaded`, the line says "The local model couldn't be loaded" and since when. An answer of the local model takes that reason off every waiting row noted before it (`localonly.NoteAnswer`: a read, and a write only when there is one), and so do a passed `ai local test` and an `ai local set` with another model or server; the rows and their time stay, since that work still waits. A `waiting` row goes as soon as a call of its tag reaches the model. `failing` and `skipped` rows are deleted after 30 days (`phaseLocalState`). The settings screen shows how many items were skipped this week.

**Recaps.** The app marks a recap as waiting before it calls. `phaseWaitingRecaps` makes waiting recaps, then chapters, for about 10 minutes of each cycle; if the recap waits, its chapters wait too. A recap the local model failed at is not repeated by itself; **Retry recap** runs it again. One that timed out locally rests for a day. A result is kept when the transcript was edited meanwhile, and dropped when the recording became private or was deleted. Idea consolidation keeps its mark before a recording whose recap waits, for at most 30 days after the recording (`waitingRecapWindow`, `internal/ideas/consolidate.go`); then it goes on without that meeting's ideas and logs it. A recap given up on holds nothing.

**People cards.** Only a person the batch call had no card for gets a call of their own with raw messages (`people.reduce`). When that one has to wait, the person gets a `waiting` row with the run's window (`internal/guide/waiting.go`) and the others keep their cards. The next cycles try only these people, with no cloud call, and neither the day's stamp nor the one after a history backfill is written before nobody waits. When a call fails otherwise, that person is dropped if somebody else got a card in that run; if nobody did, they stay due and the run counts as failed. A new day runs for everyone again.

**Unticking.** Waiting work goes the usual way on the next cycle. When something waits, the app and `ai local set` ask first.

## Chats and agents

They stay on Claude or Codex, so the text is kept from them:

- **Read tools** (`internal/tools/rawtext.go`). Refused: `list_messages`, `list_emails`, `get_email`, `get_transcript`. Filtered, with a note about what was left out: tasks' context, ideas, tracks, the Inbox, transcript lists, automation runs, Knowledge. The setting is read for each call. Only an in-process loop whose model was just confirmed to be on this Mac reads the text.
- **Knowledge** (`internal/kb/hidden.go`). Raw messages and mail, and documents that quote them, are left out of search, lists and opening.
- **Prompts.** The meeting chat gets the recap, the idea chat no quotes, an automation card is named without its title and text, a mail card has no subject.
- **Tasks from a message.** Make a Task in the briefing and `inbox task N` name the message without its text while its source is ticked.
- **Connectors.** Slack Live is off while Slack is ticked. The claude.ai connectors for Slack, and for Gmail, Outlook and Microsoft 365 (the whole connector, calendar and files included), are off for their source.
- **Earlier local answers** (`internal/chat/local_turns.go`) are left out of what a cloud model gets, with one line that says so. Titles, coach, suggestions and memory leave them out too.
- **Commands run by an agent** (`cmd/local_only_guard.go`, `aiconsent.UnderAgent`). Refused: `inbox`, `inbox show`, `inbox task`, `meeting-prep transcript show` and `export`, `automations outputs`, `db shell`. Text left out: `kb search`, `meeting-prep transcript list`, `tracks show`, `actions list`, `show` and `reject`, `automations runs`, `steps` and `dry-run`, a watch's instruction, or a recipe with one of unknown origin, in `automations show --json`, and the error of a failed recipe in `briefing generate`, `day-plan generate`, `tracks generate`, `tracks scan`, `ideas mine` and `reaction-commands list`. The owner's own terminal is not touched.
- **`watchtower ask`** and the interactive prompt refuse for everybody while anything is ticked.

A running chat is rebuilt on the first turn after a change.

## Automations

A script's own `tool()` call gets the text of a ticked source. From then on that run's `llm()` stays local, and a cloud `agent()`, `session()` or day plan is refused. An **Agent** button on an automation's card creates the task but does not start the session. A `shell()` step counts as an agent, so the commands above refuse there too. A run does not wait for the model: when an `llm()` step needs the local model while it is away, the run fails, and a scheduled one is not repeated, because its slot is already used. This holds on the Mac alone and on an always-on host (ask #1370 of 2026-12-24). Built-in jobs such as the briefing do wait and try again. More in [automations.md](automations.md) and [built-in-automations.md](built-in-automations.md).

## With an always-on host

A linked [always-on host](always-on-hub.md) gets raw Slack messages and mail through the journal, never transcripts. So "on this Mac" then means "on the owner's own computers"; whoever wants the text on the Mac alone unlinks the host.

The setting goes with the text: the `config` record has a field of its own for it (`Record.LocalOnly`: on, off or unread, the sources and the model), so the host holds the same sources. With Ollama and the chosen model on it, the host works locally. Without them the work of ticked sources waits there, its watermarks do not move, and the Mac does it when it holds the lease again. Mechanism and all limits: the `config` record section of [always-on-hub.md](always-on-hub.md). What the owner has to know:

- **Update the host first.** An older build ignores the setting and may send ticked text to the cloud.
- **The Mac decides.** `ai local set` on the host refuses the switch, the sources and the model. `--server` and `--on-battery` are the host's own.
- **A change travels through the relay.** One made while the Mac is offline, or just before it sleeps, arrives when the Mac is back. Until then the host works by the old setting, so a newly ticked source still goes to its cloud model.
- **Damaged settings on the Mac** hold everything on a host that was off. A host that was on keeps its last ticks.
- Work that waits on the host is not shown on the Mac, nor counted when the switch is turned off.

## What is not protected

Text can still reach a cloud model or an outside server this way. The guide's privacy page tells the owner the same, except where another page is named:

- **Already made or sent.** Summaries and their quotes, targets made from a message, titles of meetings; old chats and sessions; a turn or call that was running when the source was ticked. What a recipe put on a card before the tick. Text it kept in `state` is covered: it carries its source ([automations.md](automations.md)).
- **Single values a recipe kept.** A number, a date, a time or a yes/no that a later run gets with `state.get()` carries no source, so an amount or a deadline read out of a message can reach a cloud `agent()` or `session()`. Cursors are such values, and counting them would stop recipes that send no text. `state.all()` has no such exception: it gives the keys too. (The guide says this in [Automations: safety](../guide/features/automations-safety.md).)
- **Given by the owner.** What the owner types or pastes, artifact comments, "remember" notes, and the owner's own sent messages (`get_writing_style`).
- **Other servers.** Quick Connections, an automation's `mcp()` and `shell()` arguments, meeting-notes connectors on claude.ai.
- **Hints.** A search that finds an idea or a transcript shows that a word occurs in it.
- **An agent that works around the rules**: it clears its environment, names another config file or opens the database itself.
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
