# On This Mac Only: raw data a cloud LLM never sees

Board #1342, spec #1343. Mockup: `docs/design/mockups/local-only-raw-data/` (`index.html`, four states).

## 1. For the owner: one page

**Problem.** Background AI and the chat send raw Slack messages, mail and transcripts to Claude or Codex. A local
model can be chosen today only instead of them, for everything at once.

**What you get.** A new section in Settings → System → AI: one main switch and three checkboxes, **Slack**,
**Email**, **Meetings**. Raw data of a ticked source is read by the model on this Mac and by nothing else.

- A call that may see a ticked source goes to the local model **whole**. We do not sort out what is inside it.
- The local model cannot run (server down, model missing, Mac on battery) → the work **waits**. It never goes to
  the cloud by itself.
- The chat and agents stay on Claude/Codex. Their tools stop returning raw content of ticked sources; summaries,
  digests, memory, tracks and recaps stay available.
- Everything not ticked works as today, with the Claude ↔ Codex reserve. Main switch off = exactly today.

**What becomes local besides the obvious.** Digests, mail extraction and meeting recaps are expected. These also
quote raw Slack or mail, so they go local too: tracks, the daily briefing, Catch-Up, meeting prep, custom tracks,
people cards, the style sample, reaction commands, target extraction and the LLM steps of automations. The model
test covered digests, recaps, memory pages and tracks only; tracks came out thinner than Opus.

**What this does not promise (v1).**
- A summary may repeat a short quote, and a target made from a message keeps its text. Both count as processed.
- Data already sent, and raw text already sitting in old chats and agent sessions, is not recalled.
- Images from ticked sources get no description: the local provider takes no images.
- What you type or paste yourself, and Quick Connections you added yourself, are not checked.

**Not in v1.** Jira, Linear, Confluence and calendar checkboxes; per-channel or per-account choice; installing or
starting the local server for you; labelling the data itself.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | A third, private, offline LLM next to Claude and Codex, which the owner can turn on or off | conversation, 2026-12-23 |
| D2 | The choice is by raw data; processed data is left alone for now | conversation, 2026-12-23 |
| D3 | One table "AI call → raw data it may see" and one check; over-inclusion is fine; no per-channel choice | ask #1340 |
| D4 | A separate switch for running on battery | conversation, 2026-12-23 |
| D5 | v1 has three sources. Jira, Linear and calendar text is copied into memory pages without AI, so ticking them would need memory cleaned as well | this spec, **for the owner's review** |
| D6 | Local model unavailable → work waits, never the cloud | this spec, **for the owner's review** |
| D7 | Tools for cloud chats and agents hide raw content of ticked sources | this spec, **for the owner's review** |
| D8 | Defaults: main switch off, no source ticked, battery off | this spec, **for the owner's review** |

If D5 is refused, the extra sources come as a follow-up spec. If D6 or D7 is refused, this spec is revised before
any plan: both define what the feature guarantees.

## 2. The table

`digest.RawSourcesFor(tag) []RawSource` sits next to `TierForSource`. `RawSource` is `slack`, `email`, `meetings`.

| Raw data | Tags |
|---|---|
| slack | `digest.channel`, `digest.channel_batch`, `tracks.extract_batch`, `people.reduce`, `inbox.style_sample`, `memory.extract_episodes`, `memory.extract_episodes_batch`, `memory.render_channel_digest`, `reactioncmd.command` |
| email | `memory.extract_email_episodes`, `ideas.digest_email` |
| meetings | `meeting.recap`, `meeting.notes`, `meeting.chapters`, `meeting.followup` |
| slack, email (inbox snippets) | `briefing.daily`, `customtrack.run`, `customtrack.shortlist`, `meeting.prep`, `light` (target extraction) |
| slack, email, meetings | `catchup.compose`, `ideas.consolidate`, `automation.llm`, `automation.llm.strong` |
| the parent item's source | `media.describe`, `media.summarize_link` (set on the context by the media pipeline) |

Every other tag is listed with an empty set and a reason. `TestTierForSource_EveryGenerateCallIsTagged` is joined by
a test that fails on a tag with no row, so a new AI call cannot ship without an answer.

## 3. The check

- **Place.** A generator wrapped around the result of `routedGenerator` (`cmd/generator.go`), outside
  `WrapGenerator`, which returns early when the reserve is off. It reads the tag, asks the table and the settings,
  and picks the local generator or the existing one. A call with no tag counts as "may see everything".
- **Paths around it.** The ask guard and the coach build their own generators; their tags have empty sets and stay
  as they are. Automation `agent()` steps and chats are covered by section 5.
- **Two locks on "local".** The URL must be loopback (`netsec.IsLoopbackHost`), and the model must not be an Ollama
  cloud model, which a local server would proxy out. Both are checked on save and again on each call; a failure is
  the state "not local", and the work waits. The plan confirms how Ollama marks cloud models.
- **Organization policy.** If `AllowedAIProviders` leaves out `ollama`, the section is disabled with the standard
  organization note. Ticks already saved keep blocking the cloud, so that work waits.
- **Consent.** Local background calls pass the same background-AI consent as today.
- **Settings.** `ai.local_only`: `enabled`, `sources`, `model`, `on_battery`. The server address stays
  `ai.ollama_url`. One model serves both tiers. Keys under `ai.*` already reach a running daemon.

## 4. Running local calls

- **Reply schema.** `internal/ollama` sends `response_format` and `reasoning_effort` per tag. Without a schema the
  tested model returned an empty digest in 2 of 20 runs. Digests, tracks, recaps and memory extraction get full
  schemas; other tags that expect JSON get plain JSON mode and move to a schema one by one. Reasoning is on for
  meeting tags and off elsewhere.
- **One at a time.** One slot per process for local calls. The 10-minute limit starts when the slot is taken, and
  replaces shorter per-pipeline limits (60 and 120 s), which a normal local call would exceed.
- **Battery.** On battery with the switch off, calls wait. The power state is read before each call.

| What went wrong | Result | Test |
|---|---|---|
| Server down, model missing, not local, on battery, policy | Deferred error (`ProviderDeferred`): no attempt spent, watermark kept, tried again on the next cycle | fake cloud generator records zero calls |
| Tracks, memory, media, ideas consolidation do not know "deferred" today | They learn it: tracks stop dropping a digest after 3 tries, ideas does not stamp its throttle | one per pipeline |
| Call timed out | Same as unavailable | timeout stub |
| Broken or empty reply | Counts as a failed attempt under the pipeline's existing rules, so an item can be skipped after its limit; never re-sent to the cloud | broken-JSON stub |
| Meeting recap while the model is unavailable | Transcript is saved; the recap area says "Recap is waiting for the local model"; the existing **Retry recap** runs it | CLI and view-model tests |
| Owner-started action (style sample, target extraction) | Fails at once with the reason; nothing is queued | CLI test |
| Settings change during a call | The call finishes on the model it started with; the next one uses the new settings | reload test |

## 5. Chat and agents

They run on Claude/Codex, so ticked sources are closed at the tools. A binding is treated as cloud unless the
in-process local loop marks it local.

- **Refused with a reason:** `list_messages`, `list_emails`, `get_email`, `get_transcript` (use the recap).
- **Filtered inside:** knowledge search, document and recent lists share one `source NOT IN (...)` predicate;
  `get_task_context` drops threads and transcripts; `list_inbox` and `get_idea` keep the row and drop the quoted text.
- **Prompts:** the meeting chat sends the recap instead of the transcript; the idea chat drops quotes.
- **Connectors:** Slack Live is off while Slack is ticked, and claude.ai's Slack and mail connectors are off for
  their ticked source.
- **`watchtower ask`:** its prompt tells the model to query the database for raw messages, so it refuses while any
  source is ticked and points to the chat.
- **Automations:** `agent()` steps get the same filtered tools.

The refusal text is the same everywhere: "<Source> is kept on this Mac, so its raw content isn't available here.
Summaries are." The plan starts with a check of every registered tool and prompt block; each `CompanyData`
tool is marked raw, filtered or processed, and the existing guard over the registry (READ-01) also fails on an
unmarked one.

## 6. Settings screen

A new section **On This Mac Only** in the existing Settings → System → AI tab, always visible:

- switch **Process selected data on this Mac only**;
- checkboxes **Slack**, **Email**, **Meetings**;
- **Local model** (menu of installed models) and **Local server**; the existing Ollama server field moves here;
- switch **Run on battery power**;
- status line: *Ready*, *Local server isn't running*, *Model isn't installed*, *Server or model isn't on this Mac*,
  *Waiting for power*; the last four add *work has been waiting since HH:MM* when something waits;
- button **Test**, which runs one short prompt on the local model.

The main switch cannot be turned on without a model. The user guide page for AI settings is updated.

## 7. Changes to existing behaviour

1. Chats and agents lose raw content of ticked sources; Slack Live and `watchtower ask` stop for them.
2. Briefing, Catch-Up, tracks and the rest of section 2 come from a different model and may arrive later.
3. The Ollama server field moves to the new section.
4. The recap area gains the waiting line.

All four apply only with the main switch on, except the moved field.

## 8. Order of work

1. Table, check, settings keys, both locks. 2. Reply schemas and reasoning. 3. Waiting in tracks, memory, media,
ideas and recaps; the slot; battery. 4. Tools, prompts and connectors. 5. Settings screen and guide.
6. A trial week next to Claude before recommending it to anyone.

The main switch ships only after steps 1–4: before that it would promise more than it does.
