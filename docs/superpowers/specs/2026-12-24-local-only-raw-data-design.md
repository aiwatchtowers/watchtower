# On This Mac Only: raw data a cloud LLM never sees

Board #1342, spec #1343. Mockup: `docs/design/mockups/local-only-raw-data/` (`index.html`, every state).

## 1. For the owner: one page

**Problem.** Background AI and the chat send raw Slack messages, mail and transcripts to Claude or Codex. A local
model can be chosen today only instead of them, for everything at once.

**What you get.** A new section in Settings → System → AI: one main switch and three checkboxes, **Slack**,
**Email**, **Meetings**. Watchtower sends raw data of a ticked source only to the model on this Mac. The exceptions
are listed below.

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
- An agent in a terminal runs with your rights. Watchtower's own commands refuse it raw content (section 5), but an
  agent that sets out to get around that, for example by clearing its environment, is not stopped.
- `watchtower ask` stops working while anything is ticked, even for other sources: it gives the model the whole
  database, which cannot be split by source. The chat replaces it.
- If the local model fails three times on the same item, say one mail thread, that item is skipped and will be missing
  from digests, memory or ideas. The settings screen says how many were skipped.

**Not in v1.** Jira, Linear, Confluence and calendar checkboxes; per-channel or per-account choice; installing or
starting the local server for you; labelling the data itself.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | A third, private, offline LLM next to Claude and Codex, which the owner can turn on or off | conversation, 2026-12-23 |
| D2 | The choice is by raw data; processed data is left alone for now | conversation, 2026-12-23 |
| D3 | One table "AI call → raw data it may see" and one check; over-inclusion is fine; no per-channel choice | ask #1340 |
| D4 | A separate switch for running on battery | conversation, 2026-12-23 |
| D5 | v1 has three sources: Slack, Email, Meetings. **This departs from ask #1340**, whose text listed Jira too: with this spec Jira text keeps going to the cloud. Reason: Jira, Linear and calendar text is copied into memory pages without AI, so ticking them would need memory cleaned as well | this spec, **for the owner's review** |
| D6 | Local model unavailable → work waits, never the cloud | this spec, **for the owner's review** |
| D7 | Tools for cloud chats and agents hide raw content of ticked sources | this spec, **for the owner's review** |
| D8 | Defaults: main switch off, no source ticked, battery off. On with no source ticked shows a warning | this spec, **for the owner's review** |
| D9 | No reply schema, no local call: a tag whose reply is JSON has a schema before the feature ships | test of 2026-12-23, conversation |
| D10 | Work the app started waits and is retried by itself; an action the owner pressed fails at once with the reason | this spec, **for the owner's review** |
| D11 | Items the local model fails on are skipped after a limit and counted on the settings screen. Mail, channel digests and ideas get a new limit of 3 attempts, for local calls only. **This amends contracts MEM-04 and IDEA-01**, which today never move past a failed mail thread or ideas unit | this spec, **for the owner's review** |
| D12 | `watchtower ask` refuses while any source is ticked | this spec, **for the owner's review** |
| D13 | Turning a source off sends its waiting work to Claude or Codex, after a confirmation | this spec, **for the owner's review** |

If D5 is refused, the extra sources come as a follow-up spec. If D11 is refused, a failing item keeps its place as
today and the status line names the pipeline that is stuck. If any other decision marked for review is refused,
this spec is revised before a plan is written.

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
- **Organization policy.** If `AllowedAIProviders` leaves out `ollama`, local calls are refused and nothing new can be
  ticked. Ticks already saved keep blocking the cloud, so that work waits until the owner unticks them (section 6).
- **Consent.** Local background calls pass the same background-AI consent as today.
- **Settings.** `ai.local_only`: `enabled`, `sources`, `model`, `on_battery`. The server address stays
  `ai.ollama_url`. One model serves both tiers. Keys under `ai.*` already reach a running daemon.

## 4. Running local calls

- **Reply schema.** `internal/ollama` sends `response_format` and `reasoning_effort` per tag. Without a schema the
  tested model returned an empty digest in 2 of 20 runs, so there is no "plain JSON" mode: each row of section 2
  declares either a schema (built from the Go type its parser reads) or "free text" (such as `meeting.notes`). A test
  fails on a row with neither. `automation.llm` uses the recipe's own schema when it has one. Reasoning is on for
  meeting tags and off elsewhere.
- **One at a time on the whole Mac.** The daemon and the commands the app starts share one lock file
  (`fsutil.LockFile`). The 10-minute limit starts when the lock is taken, and replaces shorter per-pipeline limits
  (60 and 120 s), which a normal local call would exceed.
- **The owner goes first.** An action the owner pressed takes a second lock file, "owner waiting". Background work
  checks it before each call and starts nothing while it is held. So a button waits only for the one call already
  running, at most 10 minutes; past that it fails with "The local model is busy".
- **Trouble with the server is not trouble with one item.** The server's trouble makes everything wait. An item's
  trouble must not: it would come back forever and hold the whole pipeline.
  - *Context too small* is a state of the server: the model's reported context is under 32,000 tokens, or is not
    reported. Everything waits and the status line says so.
  - *Item too long*: the context is large enough but this prompt, with room for the reply, does not fit. Local servers
    may cut a long prompt without an error, so the prompt is estimated first and never sent. A batch is split in
    half, down to one item. One item that still does not fit is a failed attempt of that item (limits below). A
    recap that does not fit says "This meeting is too long for the local model".
  - *Timeout*: a one-word check call follows. If the server does not answer it, the server is unavailable and
    everything waits. If it answers, the timeout is a failed attempt of that item.
  - A reply that ended because of the length limit counts as broken.
- **Every local call has a limit.** Some pipelines have none today: they keep their place and repeat the same item. With
  a weaker model one bad mail thread would stop that mailbox for good, and nothing would be counted.

  | Calls | Limit |
  |---|---|
  | `tracks.extract_batch`, `media.*` | today's: 3 attempts |
  | `memory.extract_episodes`, `memory.extract_episodes_batch` | today's: 3 in a batch, then 3 alone (MEM-04) |
  | `customtrack.run`, `briefing.daily`, `people.reduce` | today's: 3 a day, then the next day |
  | `digest.channel`, `digest.channel_batch` | **new:** 3 for one channel's window |
  | `memory.extract_email_episodes`, `ideas.digest_email` | **new:** 3 for one mail thread |
  | `ideas.consolidate` | **new:** 3 for one unit (a digest, a recap, a chat) |

  A failed batch is split in half first, so good items get through and only a single item spends attempts. After the
  third one the pipeline moves past that item, and it is counted as skipped. The new limits apply to local calls only;
  Claude and Codex keep today's behaviour. The plan puts every remaining tag of section 2 into this table (a limit, or
  "nothing to skip" for work that runs once), and a test fails on a tag that is missing.
- **Battery.** On battery with the switch off, calls wait. The power state is read before each call.
- **Where the state lives.** One goose migration adds `ai_local_state`: `kind` (`waiting`, `failing` or `skipped`),
  `tag`, `item`, `attempts`, `at`. Go writes it, from the daemon and the CLI commands; the Desktop only reads it. It
  holds ids, never raw text. A `waiting` or `failing` row goes away when its work succeeds. `failing` rows count the
  new limits. `skipped` rows feed the weekly count and are deleted after 30 days.
- **Turning it off while work waits.** Unticking a source, or the main switch off, sends the waiting work the usual
  way, to Claude or Codex, on the next cycle; the daemon makes waiting recaps the same way. When something waits, the
  app asks first: "Waiting work will go to Claude or Codex." with **Turn Off** and **Cancel**.

| What went wrong | Result | Test |
|---|---|---|
| Server down, model missing, not local, context too small, on battery, policy | Deferred error (`ProviderDeferred`): no attempt spent, watermark kept, tried again on the next cycle | fake cloud generator records zero calls |
| Tracks, memory, media, ideas consolidation do not know "deferred" today | They learn it: tracks stop dropping a digest after 3 tries, ideas does not stamp its throttle | one per pipeline |
| Call timed out | Check call: no answer → everything waits; an answer → a failed attempt of that item | both stubs; a poison item does not hold the watermark forever |
| One item too long for the model | Batch split; a single item that does not fit is skipped and counted at its limit | oversized item between two normal ones: both normal ones are processed |
| Source unticked or switch off while work waits | After the confirmation the work goes the usual way, waiting recaps included | untick with a waiting recap |
| A button pressed while background work is dense | Background starts nothing new; the button runs next | two-process lock test |
| Broken, empty or cut reply | One immediate second try; then a failed attempt, up to the limit in the table above. An item skipped at its limit is counted on the settings screen. Never re-sent to the cloud | broken-JSON stub, then a good reply; for each new limit, one bad item between two good ones: both good ones land, the bad one is skipped and counted after 3, and the same failure on a cloud call still keeps its place |
| A recap the app started after a recording, model unavailable | Transcript is saved; the recap area says "Recap is waiting for the local model". The daemon runs it when the model is back, under the same background-AI consent; **Retry recap** runs it sooner | daemon retry, paused consent, view-model tests |
| An action the owner pressed: meeting notes, chapters, follow-up, Retry recap, style sample, target extraction | Fails at once with the reason where that action shows errors today; nothing is queued | one CLI test per action |
| Daemon and button retry the same recap | The lock serialises them; the second finds the recap done and stops | race test |
| Settings change during a call | The call finishes on the model it started with; the next one uses the new settings | reload test |

## 5. Chat and agents

They run on Claude/Codex, so ticked sources are closed at the tools, the prompts and the printing commands. A tool
binding is treated as cloud unless the in-process local loop marks it local.

- **Refused with a reason:** `list_messages`, `list_emails`, `get_email`, `get_transcript` (use the recap).
- **Filtered inside:** knowledge search, document and recent lists share one `source NOT IN (...)` predicate;
  `get_task_context` drops threads and transcripts; `list_inbox` and `get_idea` keep the row and drop the quoted text.
- **Prompts:** the meeting chat sends the recap instead of the transcript; the idea chat drops quotes.
- **Connectors:** Slack Live is off while Slack is ticked, and claude.ai's Slack and mail connectors are off for
  their ticked source.
- **`watchtower ask`:** its prompt tells the model to query the database for raw messages, so it refuses while any
  source is ticked and points to the chat.
- **Automations:** `agent()` steps get the same filtered tools.
- **Commands run by an agent.** Watchtower commands that print raw content (`meeting-prep transcript show` and
  `export`, `inbox show`, `kb search` and the like) refuse for ticked sources when an agent runs them, recognised by
  the existing `aiconsent.AgentEnvMarkers`. In the owner's own terminal they work as before.

The refusal text is the same everywhere: "<Source> is kept on this Mac, so its raw content isn't available here.
Summaries are." The plan starts with a check of every registered tool, prompt block and printing command; each
`CompanyData` tool is marked raw, filtered or processed, and the existing guard over the registry (READ-01) also
fails on an unmarked one.

**Proof.** One test per path puts a marker string into a ticked source and asserts that nothing handed to a cloud
provider contains it: every raw and mixed tool, the meeting chat, the idea chat, the session brief, Slack Live, the
claude.ai connectors, `ask`, an `agent()` step and each printing command under an agent marker. The same test with
the source unticked must find the marker, so a broken test cannot pass.

## 6. Settings screen

A new section **On This Mac Only** in the existing Settings → System → AI tab, always visible:

- switch **Process selected data on this Mac only**;
- checkboxes **Slack**, **Email**, **Meetings**;
- **Local model** (menu of installed models) and **Local server**; the existing Ollama server field moves here;
- switch **Run on battery power**;
- status line: *Ready*, *Choose at least one source: nothing is protected yet*, *Local server isn't running*, *Model
  isn't installed*, *Server or model isn't on this Mac*, *Local model's context is too small*, *Waiting for power*;
  the last five add *work has been waiting since HH:MM* when something waits;
- under it, *N items skipped this week* when there are any;
- with a policy that forbids local AI nothing here can be turned on, but what is on can be turned off. If the switch
  was on, it and the ticks stay visible and working, and the status line says *Local AI is turned off by your
  organization*, plus the waiting time. If it was off, the section is disabled with *Managed by your organization*;
- a confirmation when a source or the switch is turned off while work waits (section 4);
- button **Test**, which runs one short prompt on the local model and checks its context size.

The main switch cannot be turned on without a model. The user guide page for AI settings is updated.

## 7. Changes to existing behaviour

1. Chats and agents lose raw content of ticked sources; Slack Live and `watchtower ask` stop for them.
2. Briefing, Catch-Up, tracks and the rest of section 2 come from a different model and may arrive later.
3. The Ollama server field moves to the new section.
4. The recap area gains the waiting line.
5. Watchtower commands refuse raw content of ticked sources to agents.
6. Tracks and ideas consolidation learn to wait when the model is unavailable.

All apply only with the main switch on, except the moved field.

**Contracts (`docs/inventory`).** New file `local-only.md`: LOCAL-01 (raw content of a ticked source never reaches a
cloud provider outside the exceptions of section 1; no silent fallback) and LOCAL-02 (every AI call, read tool and
printing command is classified).

| Contract | Effect |
|---|---|
| READ-01, READ-02 | Extended: each `CompanyData` tool also has a raw / filtered / processed mark |
| MEM-04, IDEA-01 | **Amended, needs the owner's approval (D11).** For local calls only, a mail thread or an ideas unit that failed 3 times alone is passed and counted. Unavailable still freezes the watermark and spends no attempt. Cloud calls: unchanged, and today's guard tests stay as they are |
| BGAI-01, BGAI-02 | Kept. A daemon retry of a recap is background work; a pressed button is not |
| LLMTRANSPORT-01 | Kept. "Local" is a declared capability plus the two locks, not a provider name |
| AUTO-01, AUTO-07 | Kept. The filter sits inside the tools a recipe already declares |
| LIVE-01, CHAT-02, QC-01 | Kept. Slack Live is off, with a visible reason |
| MEETPRIV-01, MEETPRIV-02 | Kept. Private recordings stay outside AI, local included |
| POLICY-01, POLICY-03 | Kept. A forbidden provider is refused and saved ticks are not rewritten |
| TRACKS-01 to TRACKS-07 | Not touched: the retry limit is not part of a contract |

No guard test is weakened. If the plan finds one that must change, it stops and asks the owner.

## 8. Order of work

1. Table, check, settings keys, both locks. 2. Reply schemas and reasoning. 3. Waiting in tracks, memory, media,
ideas and recaps; the shared lock; context size; battery. 4. Tools, prompts, connectors and printing commands, with
the marker tests. 5. Settings screen and guide. 6. A trial week next to Claude before recommending it to anyone.

The main switch ships only after steps 1–4: before that it would promise more than it does.
