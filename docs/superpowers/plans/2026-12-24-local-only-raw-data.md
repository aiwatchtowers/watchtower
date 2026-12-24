# On This Mac Only Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Raw Slack, email and meeting text of a ticked source is sent by Watchtower only to a model on this Mac.

**Architecture:** One table says which raw sources each AI call may see. A generator wrapped around `routedGenerator` reads the call's tag, the table and the settings, and picks the local generator or today's one. A local call that cannot run returns a deferred error, which every pipeline treats as "wait". Tools, prompts, connectors and printing commands hide raw text of ticked sources from cloud models.

**Tech Stack:** Go 1.26, SQLite (goose), `google/jsonschema-go` v0.4.3, SwiftUI, Ollama's OpenAI-compatible API.

**Spec:** `docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md` (approved, ask #1346)

## What the code showed (differs from the spec's wording)

| # | Fact | What the plan does |
|---|---|---|
| F1 | Chapters also start by themselves after a recording (`runSaveGenerations`, `cmd/meeting_transcript.go`) | Automatic chapters wait and are retried like the recap; the button fails at once |
| F2 | `media.summarize_link` is retired (KB-04) | No row for it |
| F3 | The app starts the automatic recap with the same "owner" origin as a button | `transcript save` gets an `--auto` flag, which the Desktop passes |
| F4 | Reaction commands retry a failed model call without a limit | Local calls: 3 attempts, then the existing `failed` state. **This amends contract REACT-03 and needs the owner's approval with this plan**; if refused, reactions keep retrying and the rest of the plan stands |
| F5 | Raw text also leaves through `get_meeting_recap` (`SourceText`), `list_transcripts` (search snippet), `get_track` and `list_tracks` (`SourceRefs`), `get_automation_run` (step results), and knowledge documents of ideas (quotes) | All are filtered, Task 12 |
| F6 | A recap error on an opened recording appears not to be shown (`RecordingDetailView`) | Task 17 checks it and makes the message visible |
| F7 | Ollama reports the context size only once the model is loaded, and the number may be lower than what it really reads | The model is loaded first; the number is used as a cautious limit |
| F8 | The image pass picks its generator once per run, before any image's source is known | Images of ticked sources are left out of the pass, and the generator checks again at each call (Tasks 3 and 6) |

## Global Constraints

- Sources are exactly `slack`, `email`, `meetings`. Defaults: switch off, nothing ticked, battery off.
- Main switch off = today's behaviour, byte for byte in prompts and routing.
- A ticked source never falls back to the cloud, whatever the error.
- Minimum context 32,000 tokens. Local call limit 10 minutes, counted from taking the lock.
- New limits are 3 attempts and apply to local calls only; cloud calls keep today's behaviour and guard tests.
- `ai_local_state` and the logs hold ids and counts, never raw text.
- Tool refusal: `<Source> is kept on this Mac, so its raw content isn't available here. Summaries are.`
- UI copy is exactly the spec's section 6 and the mockup. No model names in Swift.
- LLMTRANSPORT-01: no new comparison with a provider name outside adapters; the baseline does not grow.
- Everything lands on `feature/local-only-raw-data` and reaches `main` as one PR, so the switch cannot ship half done.
- Task scope checks: `go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`. The full gate runs once, in Task 19.

## Review Focus

- The owner ticks a source while a cloud call with that source is running → it finishes; the next one is local (Task 6).
- Ollama restarts in the middle of a batch → the batch waits and spends no attempt (Task 7).
- `ai.ollama_url` is `http://localhost.example.com:11434` → not local, refused (Task 4).
- A reply is valid by the schema but empty (`{"items":[]}`) for a busy channel → handled as the pipeline handles an empty reply today; it is not a local failure (Task 5).
- A mail thread was skipped and then gets a new message → it is tried again (Task 9).

## Tasks

### Task 1: Settings key `ai.local_only`

**Depends on:** none

**Files:** Modify `internal/config/config.go`, `internal/config/ai_routing.go`, `internal/providers/config.go` (`RoutingRevision`), `cmd/config.go`; tests beside each.

**Interfaces — produces:**
- `config.LocalOnlyConfig{Enabled bool; Sources []string; Model string; OnBattery bool}` as `AIConfig.LocalOnly` (`mapstructure:"local_only"`)
- `func (c LocalOnlyConfig) Covers(source string) bool` — true only when `Enabled` and ticked

- [ ] Failing tests: `TestLocalOnly_Defaults` (all zero); `TestLocalOnly_CoversNeedsTheSwitch`; `TestValidate_LocalOnlyUnknownSourceIsRefused` (`InvalidValueError`); `TestValidate_LocalOnlyEnabledWithoutModelIsRefused`; `TestRoutingRevision_ChangesWithLocalOnly` for each of the four fields; `config set` refuses `ai.local_only`, every key under it and the parent `ai`, and names `watchtower ai local set` (as it does for `ai.background_runs`).
- [ ] Implement; the published copy clones `Sources`.
- [ ] `go test ./internal/config ./internal/providers` and `go test ./cmd -run 'Config|Routing'` pass. Commit.

### Task 2: Table `ai_local_state`

**Depends on:** none. Follow the `add-migration` skill.

**Files:** Create the next free `internal/db/migrations/NNNNN_ai_local_state.sql`, `internal/db/ai_local_state.go` and its test; modify `schema.sql`, `TestAllTablesExist`, the golden files.

**Interfaces — produces** (table `kind`, `tag`, `item`, `attempts`, `at`; unique on `kind, tag, item`; CHECK on the three kinds):
- `MarkLocalWaiting(tag, item string, at time.Time) error` — keeps the earliest `at`
- `LocalWaiting(tag string) ([]LocalStateRow, error)`; `LocalWaitingSince() (time.Time, bool, error)`
- `RecordLocalFailure(tag, item string, at time.Time) (attempts int, skipped bool, err error)` — the third failure turns the row into `skipped`
- `IsLocalSkipped(tag, item string) (bool, error)`; `ClearLocalState(tag, item string) error`
- `CountLocalSkipped(since time.Time) (int, error)`; `PruneLocalSkipped(before time.Time) error` (30 days, called by the daemon)

- [ ] Failing tests: third failure skips and the fourth changes nothing; success clears `waiting` and `failing`; earliest waiting time wins; prune keeps a 29-day row and removes a 31-day one.
- [ ] Implement, regenerate snapshots, `go test ./internal/db`. Commit.

### Task 3: The table of AI calls

**Depends on:** none

**Files:** Create `internal/digest/local_calls.go`, `internal/digest/local_calls_test.go`; extend `tier_scan_test.go`; modify `internal/media/pipeline.go` (puts the image's source, from `parent_kind`, on the context) and `internal/db/media.go`.

**Interfaces — produces:**
- `type RawSource string`; `RawSlack`, `RawEmail`, `RawMeetings`
- `type LocalCall struct{ Raw []RawSource; Why string; Reply ReplyKind; Reasoning bool; Limit LimitKind }`
- `ReplyKind`: `ReplySchema`, `ReplyText`, `ReplyRecipe`; `LimitKind`: `LimitExisting`, `LimitThree`, `LimitOnce`
- `func LocalCallFor(tag string) (LocalCall, bool)`; `func RawSourcesFor(ctx context.Context) []RawSource` — an untagged call or an unknown tag returns all three
- `func WithRawSources(ctx context.Context, s ...RawSource) context.Context` — called with none it means "known, and nothing raw"
- `func (db *DB) CountHeldMedia(parentKinds []string) (int, error)`

Images: the source comes from `media_items.parent_kind`, which every row has from the start (`kb_source` stays empty until the image is described). `slack` → Slack; `gmail`, `imap` → Email; `confluence`, `chat`, `target` → nothing raw. `ListPendingMedia` takes the hidden parent kinds and leaves their rows out, so they keep their status and cost nothing; `HasPending` uses the same list. If a source is ticked in the middle of a pass, the refused image is put back and the pass goes on with the next one. Held images count as waiting work: once the source is unticked they go to the cloud, so the confirmation of Task 16 comes first.

Rows are the spec's section 2, without F2. Replies: free text for `inbox.style_sample`, `meeting.notes`, `meeting.followup`; the recipe's schema for `automation.llm*`; a schema for the rest. Limits left open by the spec:

| Limit | Tags |
|---|---|
| existing | `memory.extract_episodes*`, `tracks.extract_batch`, `media.describe`, `customtrack.run`, `briefing.daily`, `people.reduce`, `light` (its one immediate retry) |
| three | `digest.channel*`, `memory.extract_email_episodes`, `ideas.digest_email`, `ideas.consolidate`, `reactioncmd.command` |
| once | every `meeting.*`, `inbox.style_sample`, `customtrack.shortlist`, `catchup.compose`, `memory.render_channel_digest`, `automation.llm*` |

Tags with an empty set stay in the cloud; the reason is the table's `Why`. The prompt builders of the people, target and Catch-Up rows were read for this plan. For the memory, day plan and last rows the implementer reads the prompt builder before writing the reason, and a call that turns out to get raw text moves to the raw rows:

| Tags | What they get instead of raw text |
|---|---|
| `people.batch` | counts and situations written by digests; only `people.reduce` adds the person's messages |
| `people.team` | finished people cards |
| `digest.daily`, `digest.weekly`, `digest.period` | finished digests |
| `memory.render_map`, belief, reflect and rewrite calls | memory pages and episodes |
| `day_plan.generate` | briefing, targets, calendar, Jira, people cards |
| `targets.link`, `targets.next_step`, `tasks.generate`, `tasks.update`, `customtrack.compose` | targets, track or digest summaries, the owner's request |
| `catchup.learn` | a finished recap topic, ids and the owner's comment; an inbox item's label is its trigger type |
| `meeting.extract_topics` | text the owner pasted |
| `ideas.digest_jira` | Jira and Linear, outside the three sources (D5) |
| `chat.title`, `terminal.title`, `ask`, `probe`, `prompts.tune`, `watchman.*`, `coach.*`, `instructions.*`, `workbench.*`, review and spec-review calls | chats, sessions, code, documents |

- [ ] Failing tests: `TestLocalCalls_PeopleBatchSeesNoMessages` (a marker in a message reaches the `people.reduce` prompt and not the `people.batch` prompt); `TestLocalCalls_EveryGenerateTagHasARow` (same scan as the tier test, same floors on files and calls walked); `TestLocalCalls_EmptySetHasAReason`; `TestLocalCalls_RawRowHasReplyAndLimit`; `TestRawSourcesFor_UntaggedSeesEverything`; a table test pinning the spec's rows; `TestMedia_TickedSourceIsLeftOut` (Slack ticked: a Slack image is not listed and keeps its status, a Confluence image is described; unticked: both are described; the rows are new, with an empty `kb_source`); `TestMedia_TickDuringThePassSkipsOnlyThatImage`; `TestMedia_EveryParentKindIsMapped` (against the column's CHECK list); `CountHeldMedia` counts only undescribed rows of the given kinds.
- [ ] Implement, `go test ./internal/digest ./internal/media ./internal/db`. Commit.

### Task 4: Ollama client — schema, reasoning, locality, context

**Depends on:** none

**Files:** Modify `internal/ollama/client.go`, `generator.go`, `models.go`; create `internal/ollama/local.go` and its test.

**Interfaces — produces:**
- `type CallOptions struct{ Schema *jsonschema.Schema; Reasoning string }`; `func WithCallOptions(ctx context.Context, o CallOptions) context.Context`
- `func CheckLocal(ctx context.Context, baseURL, model string) (State, error)`
- `State{Reachable, Installed, OnThisMac bool; ContextTokens int}`
- `var ErrCutReply error` — `finish_reason` is `length`

Decisions: schema goes as `response_format: {type: json_schema, json_schema: {name, strict: true, schema}}`; reasoning as `reasoning_effort` (`none` or `medium`); both `omitempty`. `OnThisMac` needs all of: host passes `netsec.IsLoopbackHost`; `/api/tags` and `/api/show` give no `remote_host` or `remote_model`; the name does not end in `:cloud` or `-cloud`. `ContextTokens` comes from `/api/ps` after an empty load call; 0 when unknown.

- [ ] Failing tests with `httptest`: a request without options is byte-identical to today's; schema and reasoning are sent; each cloud mark alone gives `OnThisMac=false`; a remote or look-alike host makes no request at all; context is read after the load; `length` gives `ErrCutReply`.
- [ ] Implement, `go test ./internal/ollama ./internal/agentloop`. Commit.

### Task 5: Reply schemas

**Depends on:** 3

**Files:** Create `reply_schema.go` in `internal/{digest,tracks,guide,memory,reactioncmd,ideas,meeting,briefing,customtracks,targets,catchup}`; create `cmd/local_schemas.go` and its test.

**Interfaces — produces:** in each package `func ReplySchemas() map[string]*jsonschema.Schema` (tag → schema); in `cmd`, `func localReplySchemas() map[string]*jsonschema.Schema`.

Decisions: built with `jsonschema.For[T]` from the type the parser reads, then corrected by hand where that type has `json.RawMessage`, a custom `UnmarshalJSON` or an app-owned field (`converted_target_id` is left out). The root is always an object. A bare-array parser gets one property, `items`, and no sibling: these parsers cut from the first `[` to the last `]`. `reactioncmd.command` allows only the tools its prompt offers.

- [ ] Failing tests: `TestLocalReplySchemas_EverySchemaTagHasOne` (against Task 3); per tag, a full sample reply is valid by the schema **and** its real parser reads every field; a sample without a required key is refused; an empty list is accepted.
- [ ] Implement, run the touched packages. Commit.

### Task 6: The local generator and the choice

**Depends on:** 1, 2, 3, 4, 5

**Files:** Create `internal/localonly/generator.go`, `select.go`, `wait.go` and tests; create `internal/powerstate/battery.go`; modify `cmd/generator.go`.

**Interfaces — produces:**
- `type Waiting struct{ Reason Reason; Cause error }` with `ProviderDeferred() bool` = true, unwrapping to `digest.ErrAICall`
- `Reason`: `ServerDown`, `ModelMissing`, `NotThisMac`, `ContextTooSmall`, `OnBattery`, `Policy`, `Busy`; `func (r Reason) Text() string` gives the spec's status line
- `type ItemError struct{ Kind ItemKind; Cause error }`; `ItemKind`: `TooLong`, `TimedOut`, `BadReply`; `func IsItemError(err error) bool`
- `func Wrap(cfg *config.Config, cloud digest.Generator, d Deps) digest.Generator`
- `func OnBattery() (bool, error)` in `powerstate`

Decisions:
- `Wrap` sits on the result of `routedGenerator`, so a local call takes no cloud worker slot.
- While the switch is on, the bare cloud generator is never handed out. `GeneratorForContext` returns a guard around it, and the guard makes the choice again from the call's own context on **every** `Generate` and `GenerateWithImage`. A caller that resolved its generator early, or without a tag, is therefore still checked.
- The guard has `RoutingPreflight` only when the generator inside has it (two types), because having that method alone changes pipeline behaviour.
- `RoutingPreflight` makes the same choice from the context's tag. For a call that will go local it returns nil without asking the cloud router, so Claude and Codex being out of quota never holds back local work; the local call then does its own checks. An untagged preflight asks the cloud router, as today.
- `GenerateWithImage` for a ticked or unknown source returns `Waiting` and starts nothing: the local provider takes no images.
- `Generate` with no tag counts as "sees everything" and goes local.
- Order of checks: policy, battery, `CheckLocal`, context, lock, prompt estimate (`llmusage.EstimateTokens` plus an 8,000-token reply), call.
- Locks in the workspace folder through `fsutil.LockFile`: `ai-local.lock` for the call; `ai-local-owner.lock` is held by a waiting button. Background work tries the owner lock before each call. A button waits at most 10 minutes, then `Busy`.
- The caller's cancel stops the call; the caller's shorter deadline does not.
- One second try on a bad or cut reply. After a timeout a one-word call decides between `ServerDown` and `TimedOut`.
- An error is never wrapped with `digest.WithCause`: that hides the deferral.

- [ ] Failing tests with fake cloud and local generators: `TestGuard_ImageResolvedWithoutTagIsStillRefused` (resolve through `digest.ImageCapable` with a bare context, then call with a Slack source: zero cloud calls); `TestGuard_ResolvedBeforeTheCallIsStillChecked`; `TestGuard_CloudOutOfQuotaDoesNotHoldLocalWork` (both cloud providers waiting: channel digests and ideas mail run locally when their source is ticked, and wait as today when it is not); `RoutingEnabled` is the same with and without the wrapper; each reason gives zero cloud calls and `digest.ProviderDeferred` = true; each item error is not deferred; switch off returns the very same cloud generator; not ticked → cloud; mixed tag → local; a settings change during a call does not move that call; two processes never overlap; a waiting button runs before the next background call; a caller deadline of 60 s does not cut a 90 s call (fake clock); no battery information counts as "on power".
- [ ] Implement, `go test ./internal/localonly ./internal/powerstate`, `go test ./cmd -run Generator`. Commit.

### Task 7: Pipelines learn to wait

**Depends on:** 6

**Files:** Modify `internal/tracks/pipeline.go`, `internal/guide/pipeline.go`, `internal/memory/{pipeline,extract_budget,gmail_extract}.go`, `internal/media/errclass.go`, `internal/customtracks/pipeline.go`, `internal/catchup/pipeline.go`, `internal/automations/attempt_meter.go`, `internal/daemon/{daemon,morning_brief,builtin_slots}.go`, `internal/reactioncmd/pipeline.go`.

On `digest.ProviderDeferred(err)`:

| Place | Behaviour |
|---|---|
| Tracks | stop the run, charge no digest, keep the watermark |
| Memory, Slack and mail | stop, count nothing |
| People | see "People cards" below |
| Media | defer the item, spend no attempt, also when the cause is a deadline |
| Ideas | do not stamp `lastIdeas`, slot run included |
| Custom tracks | no `RecordFailure`, stop |
| Briefing | both places (`daemon.go`, `trackBrief`) record no attempt |
| Reactions | the released row uses no slot of the run's budget |
| Automations | `modelCallError` keeps the error detectable; the step fails with the reason text |
| Catch-Up, meeting prep | owner action: fails at once with the reason text |

**People cards.** `people.batch` makes the cards in the cloud. `people.reduce`, the local one, is only its fallback for a person the batch failed on or left out. Today any deferred card stops the whole run (`deferredCardError`); that stays for a deferred `people.batch`. A local `Waiting` from `people.reduce` is handled apart:
- Only that person is skipped: no card, no "insufficient data" card, a log line with the count. The run goes on with the others.
- A run that made at least one card ends as done and is stamped, so nothing repeats that day. The person is tried again by the next daily run, as after a failed fallback today.
- A run that made no card returns the batch's own error (failed, or left the person out) as an ordinary failure, not as deferred. It spends one of the 3 daily attempts, so the cloud batch cannot repeat every cycle.
- `guide.Preflight` keeps checking `people.batch` only. No `ai_local_state` row is written, because nothing is queued.

Tests: `TestPeople_LocalWaitSkipsOnlyThatPerson` (three people, the batch leaves out one, local model down → two cards, run stamped, no second batch call in the next cycle); `TestPeople_NoCardAndLocalWaitSpendsAnAttempt` (batch fails, local model down → at most 3 batch calls a day); `TestPeople_DeferredBatchStillStopsTheRun`.

Actions the owner presses never queue. Each returns the reason as its command's error, and the app shows it where that action shows errors today:

| Action | Command | Shown in |
|---|---|---|
| Style sample | `profile style-sample` | the profile screen's error |
| Target extraction (`light`) | `targets extract` | the extract sheet's error |
| Meeting prep | `meeting-prep` | the prep block's error |
| Notes, chapters, follow-up, Retry recap | `meeting-prep transcript …` | the recording page (Task 17) |
| Catch-Up, Scan history | their own commands | the failed run; the scan's error |
| Generate briefing | `briefing generate` | the briefing's error (`generateError`) |
| Find ideas in the past | `ideas mine` | the ideas page's error (`backfillError`); ideas already saved stay |
| Recap from pasted text in the calendar | `meeting-prep recap` | the recap sheet's error |
| Dry run of an automation | `automations dry-run`, `automations preview` | the run's error |

These rows are known today, but the full list comes from the code: `ModelCommands` and the Go list it mirrors name every command that reaches a model. A test walks that list and requires an answer for each command: "local, shown in …", or "never sees raw text" with a reason. A new command without an answer fails it.

The implementer checks in the Desktop code that each place really shows the text, and fixes one that does not (as F6).

Background waits, people cards aside, call `MarkLocalWaiting(tag, "")`; the first success of that tag clears it.

- [ ] `TestLocalOnly_EveryModelCommandHasAnAnswer`, over the whole Go list.
- [ ] One CLI test per command answered "local": local model unavailable → non-zero exit, the exact reason text, zero cloud calls, no `ai_local_state` row, stored data untouched.
- [ ] One failing test per row of the first table, each also asserting that an ordinary error behaves as today.
- [ ] Implement, run the touched packages. Commit per package.

### Task 8: A limit for channel digests and reactions

**Depends on:** 6, 7

**Files:** Modify `internal/digest/pipeline.go`, `internal/reactioncmd/{pipeline,dispatch}.go`, `docs/inventory/reaction-commands.md`.

Decisions: on `IsItemError` `processBatchEntry` recurses on halves, one entry goes to `processSingleEntry`; each entry is counted once. Item id: namespaced channel id + `since`. A skip calls `stampConsidered` with the entry's `consideredThrough`; in a backfill it does not call `markBackfillFailed`. A reaction's third item error on a local call uses the existing terminal `failed`.

**REACT-03 amendment (F4):** today a transient failure is always retried. The dated text adds one exception, for local calls. Unavailable still releases the row, and cloud calls do not change. The reaction part starts only if the owner approved F4.

- [ ] Failing tests: one bad channel among four → three digests, the bad one skipped and counted on the third run; the same failure on a cloud call never skips; a skipped channel is offered again when new messages arrive; a backfill chunk passes a skipped channel; a reaction fails after three local item errors; `TestReact03_CloudFailureStillRetries`; `TestReact03_UnavailableNeverCounts`.
- [ ] Implement, `go test ./internal/digest ./internal/reactioncmd`; existing guard tests unchanged. Commit.

### Task 9: A limit for mail in memory (MEM-04 amendment, D11)

**Depends on:** 7

**Files:** Modify `internal/memory/gmail_extract.go`, `docs/inventory/memory.md`.

Decisions: halve `idxs`; item id is account + thread id + newest message id, so a new message is a new item. A skip sets `done[i]`; skipped threads are filtered out before batching, as `dropQuarantined` does for Slack.

- [ ] Failing tests: `TestMemory04_LocalMailThreadSkippedAfterThree`; `…CloudMailFailureStillFreezes`; `…SkippedThreadWithNewMailIsTriedAgain`; `…OneAccountsSkipDoesNotMoveAnother`.
- [ ] Implement; add the dated amendment to MEM-04 naming ask #1346. `go test ./internal/memory`. Commit.

### Task 10: A limit for ideas (IDEA-01 amendment, D11)

**Depends on:** 7

**Files:** Modify `internal/ideas/{email_digest,consolidate}.go`, `docs/inventory/ideas.md`.

Decisions: mail — halves of the same thread list are called separately, their topics are joined before the single commit, so the floor moves once; item id is `emailThreadTag` + newest message; a skipped thread is left out of the prompt but counts as rendered. Consolidation — a cap on included units halves the input and the first half commits by itself; item id is the string `include` receives; a skipped unit is passed like an oversized one. The Jira pass shares `mineStreamTopics` and does not change.

- [ ] Failing tests: `TestIdeas01_LocalMailThreadSkippedAfterThree`; `…LocalUnitSkippedAfterThree`; `…HalvesCommitOneFloor`; `…CloudFailureStillKeepsTheFloor`; `…JiraPassUnchanged`.
- [ ] Implement; dated amendment to IDEA-01 naming ask #1346. `go test ./internal/ideas`. Commit.

### Task 11: Waiting recaps and chapters

**Depends on:** 6, 7

**Files:** Move generate-and-store from `cmd/meeting_transcript.go` to `internal/meeting/save_generations.go`; modify `cmd/meeting_transcript.go`, `internal/daemon/daemon.go`; create `internal/daemon/waiting_recaps.go`; modify `TranscriptSaveService.swift`.

**Interfaces — produces:** `func (p *Pipeline) GenerateRecap(ctx context.Context, transcriptID int64, skipIfDone bool) error`, the same for `GenerateChapters`; save envelope field `recap_waiting bool`; flag `transcript save --auto`.

Decisions: "done" means `GetMeetingRecapByTranscript` finds a row **or** `summary_json` is set; it is checked again after taking the lock. The daemon phase sits next to `media`, inside `aiPhase`, so background consent applies. With the source unticked it runs the same rows through the cloud generator. A meeting too long is an item error: the row goes away, the message stays with the recap.

- [ ] Failing tests: unavailable → transcript saved, row written, `recap_waiting`; model back → recap stored once, row gone; paused consent → nothing runs; button and daemon at once → one recap; unticked → made by the cloud generator; private and short recordings never get a row; `transcript recap <id>` unavailable → exit with the reason, no row.
- [ ] Implement, `go test ./internal/meeting ./internal/daemon`, `go test ./cmd -run Transcript`. Commit.

### Task 12: Tools and the knowledge index

**Depends on:** 1, 4

**Files:** Modify `internal/tools/registry.go`, `company_data.go` and the tool files below; `internal/kb/{search,scope}.go`; `cmd/{actions_registry,transport_wiring,ai_session,automations_backends,workbench_brief}.go`; `internal/automations/authoring/runs.go`.

**Interfaces — produces:**
- `Tool.RawText RawMark` (`RawRefuse`, `RawFilter`, `RawProcessed`) with `Tool.RawSources`; `Binding.LocalModel bool` (zero value = cloud)
- `Registry.SetHiddenSources(func() []string)`; `Call.Hides(source string) bool`
- `kb.HiddenSources(alias string, sources []string) (sql string, args []any)`; field `Hidden []string` on `kb.Request` and the document options, a parameter of `Recent`

`LocalModel` is set only in the three in-process loops, and only when `CheckLocal` says the model is on this Mac.

| Mark | Tools |
|---|---|
| refuse | `list_messages`, `list_emails`, `get_email`, `get_transcript` |
| filter | `list_transcripts` (snippet), `get_meeting_recap` (`SourceText`), `get_task_context` and its Linear twin (thread text, meeting snippets), `get_idea` (quotes), `list_inbox` (snippet), `get_track`, `list_tracks` (`SourceRefs` text), `get_automation_run` (step results, output bodies and error text, when anything is ticked; status, step names and times stay), `search_knowledge`, `get_knowledge_document`, the inbox tuning overview (card titles) |
| processed | every other `CompanyData` tool, each with a reason; `get_writing_style` and chat history are the exceptions of the spec's section 1 |

Knowledge sources: Slack → `slack`; Email → `gmail`, `imap`; Meetings → `transcript`; an `idea` document is hidden only when that idea has a non-empty quote from a ticked source (`idea_mentions.source`: `slack`; `gmail`, `imap`; `meeting`) or from a chat, whose origin is unknown. Other ideas stay in search. A hidden document answers with the refusal text, not "not found". The brief's recent list uses the same filter, because titles there are raw.

- [ ] Failing tests: the READ-01 guard fails on an unmarked tool; each tool with the source ticked, unticked, and with `LocalModel`; the three SQL paths; with only Email ticked, an idea quoted from Slack is found and one quoted from mail is not; an empty hidden list leaves the SQL unchanged.
- [ ] Implement, `go test ./internal/tools ./internal/kb ./internal/automations/...`, `go test ./cmd -run 'Tool|Brief'`. Commit.

### Task 13: Chat prompts, connectors, `ask`

**Depends on:** 1

**Files:** Modify `MeetingChatSurface.swift`, `IdeaChatSurface.swift`, `TrackChatSurface.swift`, `InboxCardSubject.swift`; `cmd/{ai_session_gate,slack_live,slack_live_chat,ask}.go`; `SlackModePresentation.swift`; read-only `LocalOnlySettings` in `ConfigService.swift`.

Decisions: the meeting chat sends the recap block it already builds and drops the excerpt and the hint to read the transcript; the idea chat and the inbox card drop quotes and snippets, keeping title, link and AI text. One function `effectiveDisabledConnectors(cfg)` replaces direct reads of `DisabledConnectors` and adds Slack and mail connectors for ticked sources; `codexSlackConnector` and `codexSlackLiveProbe` ask the same rule. New Slack Live class `local_only`: "Slack is kept on this Mac, so Slack Live is off." `ask` and the REPL refuse before any model starts and point to the chat.

- [ ] Failing tests: each surface with and without the tick; both Slack Live paths; the Gmail connector hidden **and** refused by the gate; the Desktop maps `local_only`; `ask` refuses with one source ticked and works with the switch off.
- [ ] Implement, filtered Go and Swift tests. Commit.

### Task 14: Printing commands refuse agents

**Depends on:** 1

**Files:** Create `cmd/local_only_guard.go` and its test; modify `cmd/{kb,inbox,meeting_transcript,meeting_transcript_export,tracks,db_shell}.go`.

**Interfaces — produces:** `func refuseRawForAgent(cfg *config.Config, sources ...string) error`; `aiconsent.UnderAgent() bool`, also used by `refuseUnderAgent`.

Decisions: refuse `transcript show` and `export`, `inbox` and `inbox show`; filter `kb search`, `transcript list`, `tracks show`; `db shell` refuses when anything is ticked. The implementer reads the commands the research did not open (`inbox task`, `tracks events`, `actions show`, `automations` run output, `reaction-commands list`, `gmail`, `imap`) and puts every command under `cmd/` that prints synced text into the test's list.

- [ ] Failing tests: per command, agent marker + tick → refusal or no raw text; no marker → today's output; the Desktop's export (markers stripped) still works.
- [ ] Implement, `go test ./cmd -run 'LocalOnly|UnderAgent'`. Commit.

### Task 15: Marker proof

**Depends on:** 6–14

**Files:** Create `cmd/local_only_proof_test.go`, `WatchtowerDesktop/Tests/LocalOnlyPromptProofTests.swift`.

- [ ] Put a unique marker into a Slack message, a mail, a transcript, an inbox item, a track quote and an idea quote. Run every path in the spec's "Proof" paragraph, every tag of Task 3 with a non-empty set, and the paths of F5 against recording fakes of both cloud providers. Add a Slack picture and a mail picture with known bytes: the fakes record image files too.
- [ ] Assert: ticked → no payload holds the marker; unticked → every path's payload holds it (a path that does not is a broken test); server down → no cloud call at all.
- [ ] `go test ./cmd -run LocalOnlyProof`, the Swift filter. Commit. A leak found here goes back to its task.

### Task 16: Settings screen

**Depends on:** 1, 2, 4, 6

**Files:** Create `cmd/ai_local.go`; create `LocalOnlySettingsSection.swift` and `LocalOnlyStatus.swift` (WatchtowerCore); modify `ProviderSettings.swift`, `ConfigService.swift`; shots in `DesignShotFixtures+LocalOnly.swift`.

**Interfaces — produces:** `watchtower ai local status --json` → `{state, text, waiting_since, held_images, skipped_week, models[]}`; `watchtower ai local test --json` (one short prompt plus the context size); `watchtower ai local set …`, which applies at once.

Decisions: `ai local set` is the only writer of `ai.local_only` and calls `refuseUnderAgent`, so an agent in the terminal cannot untick a source or turn the switch off. The Desktop strips the agent markers and is not affected. This stops the ordinary command, not an agent that edits the YAML file by hand. Changes go through the CLI, as `ai.background_runs` does, so they never sit in the unsaved form. The server field moves out of `ollamaSection`. `models[]` leaves out cloud models. Checkboxes use SwiftUI's `.toggleStyle(.checkbox)`, the confirmation `.confirmationDialog`. Under a forbidding policy only turning off is possible. The confirmation appears both for the main switch and for unticking one source, whenever work of the affected sources waits: rows in `ai_local_state` or held images. Held images do not change the status line, because they do not wait for the model.

- [ ] Failing tests: one per state of the mockup with its exact text; turning off, and unticking one source, asks first when a recap waits and when only an image is held; Cancel changes nothing; nothing waiting → no question; the switch cannot go on without a model; a forbidden policy allows only off; a remote URL is refused on save; `ai local set` under each agent marker is refused and the file is unchanged.
- [ ] Implement; `make desktop-shots` for every state, light and dark, compared with the mockup. Commit.

### Task 17: Recap area

**Depends on:** 11

**Files:** Modify `TranscriptSectionView.swift`, `RecordingDetailView.swift`, `MeetingRecorderCenter.swift`.

- [ ] Reproduce F6 with a failing view-model test before changing it.
- [ ] Failing tests: `recap_waiting` shows "Recap is waiting for the local model" with **Retry recap**; too long shows "This meeting is too long for the local model"; the line goes away when the recap arrives; pressed notes, chapters and follow-up show the reason.
- [ ] Implement, shots of both lines, filtered Swift tests. Commit.

### Task 18: Documents

**Depends on:** 7–17

- [ ] Create `docs/inventory/local-only.md` (LOCAL-01, LOCAL-02 with their guard tests); update READ-01/02 and the inventory README; create `docs/features/local-only-raw-data.md` with its summary and the line in `CLAUDE.md`; update the guide's `reference/settings.md`, `concepts/ai-providers-and-cost.md`, `concepts/privacy.md` following `WRITING.md`, exceptions of the spec's section 1 included. Commit.

### Task 19: Gate, review, trial

**Depends on:** all

- [ ] Merge fresh `origin/main` into the branch; full gate: `make test`, `make test-swift`, `make lint-all`, every other CI job by its own command.
- [ ] `debate-review` over the whole branch; fix; a verify round.
- [ ] PR into `main`; merge only with the owner's approval.
- [ ] Trial week on the owner's Mac next to Claude: completeness and errors of digests, tracks, recaps and memory go to the board, not the repository.

## Order

| Wave | Tasks (at most three at once) |
|---|---|
| 1 | 1, 2, 3 |
| 2 | 4, 5, 14 |
| 3 | 6, 12, 13 |
| 4 | 7 |
| 5 | 8, 9, 10 |
| 6 | 11, 16 |
| 7 | 15, 17 |
| 8 | 18, then 19 |

Each task runs in its own worktree from `feature/local-only-raw-data`, is reviewed by a fresh agent, and is merged into that branch locally.
