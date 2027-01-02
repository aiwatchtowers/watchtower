# Built-in automations: the shipped recipes

What each built-in does, when it is due and what it writes. The engine that runs them (slots, confirmation, run ends, primitives, the upgrade step) is in [built-in-automations.md](built-in-automations.md).

| Built-in (`id`) | Trigger | Primitives | Features | Prompts | Parameters |
|---|---|---|---|---|---|
| Morning brief (`morning-brief`) | `sync: morning_brief` | `brief.compose`, `plan.compose` | `briefing`, `day-plan` (either) | `briefing.daily`, `day_plan.generate` | `briefing.hour`, `day_plan.working_hours_start`/`_end`, `day_plan.max_timeblocks`, `day_plan.min_backlog`, `day_plan.max_backlog` |
| Track my threads (`track-my-threads`) | `sync: tracks` | `tracks.extract` | `tracks` | `tracks.extract_batch` | none |
| Idea finder (`idea-finder`) | `sync: ideas` | `ideas.consolidate` | `ideas` | `ideas.consolidate` | `ideas.mine_interval_hours` (1–24) |
| Reactions (`reactions`) | `sync: reactions` | `reaction.compose` | `reaction-commands` | `reactioncmd.command` | `reaction_command_map` |
| Waiting for me (`waiting-for-me`) | `sync: waiting_for_me` | `attention.waiting` | `secretary-inbox` | none | none |
| Needs approval (`needs-approval`) | `event: approval` | `approvals.list` | `approval-cards` | none | none |

Every built-in has Run Now except Reactions ("Reactions run for each reaction you place"). The capability of each primitive is `builtin:<primitive>`.

Order in `runSync`: `phaseWatchSlot` → `phaseTrackMyThreads` → `phaseInbox` → `phaseWaitingForMe` → `phaseIdeaFinder` → `phaseMorningBrief`. A static parser test pins the watch slot, tracks and ideas part.

## Morning brief

The daily briefing, then the day plan, in one run.

- **Recipe.** Budget 400 000 tokens / 15 minutes. It calls `brief.compose`, then `plan.compose`, each with `builtin.defaultPrompt(name)`. A failed brief does not stop the plan; the first failure fails the run.
- **Phase.** `phaseMorningBrief` (`internal/daemon/morning_brief.go`) resolves the cycle owner once (`dayPlanOwner`), runs the slot, then `runDayPlanConflictPhase`, which is Go and runs every cycle. When the built-in is not active it cancels the queued Run Now rows of the built-in and runs `phaseBriefingAt` and `runDayPlanPhase` behind `aiPhase` instead; the conflict phase still runs, also while background AI is paused.
- **Gate.** `MorningBriefGate` is due when `briefDue(now) || planDue(now)`.
- `briefDue`: the feature is on, there is an owner, and `shouldRunBriefingAt` agrees (one per calendar day after `briefing.hour`, 3 attempts a day, no hour check for a fresh install).
- It is false for a date whose brief the clearing of the Inbox deleted (`briefRemembered`, a row of `inbox_fresh_seen`, true on either host). Kept are the deleted briefs of the day before the clearing to the day after, because the two hosts may be in different time zones. Run Now asks no gate.
- It is false for an hour after a sync brief that found no data (`briefingNoDataBackoff`). While no briefing was ever made (`briefingFresh`), `briefing.Pipeline.HasMaterial(date)` replaces that backoff: nothing to summarize is not due and writes no run, data is due at once. So a fresh install's first brief comes in the first cycle after its first digests.
- `planDue`: the feature is on and `shouldRunDayPlan(now, owner)` agrees. It uses `briefing.hour`; a leftover `day_plan.hour` in `config.yaml` is ignored.
- **Primitives** (`morningbrief.go`): each returns `skipped` when `Input.Only` leaves it out or, in a sync run, when its own gate says not now. `brief.compose` → `briefing.RunForDateWith`. `plan.compose` → `dayplan.Run` with the owner, `Feedback` and `Force` (feedback implies force). Both report usage and `LastPromptNote`: a prompt with the wrong `%s` count falls back to the default, and the note says so.
- **Tracking** (hooks `trackBrief`/`trackPlan`): `pipeline_runs` rows `briefing` and `day_plan`, `last_briefing.txt` (today only), `lastDayPlanDate`, and the attempt files `briefing_attempts.txt` and `day_plan_attempts.txt`. Only a `sync` run charges an attempt. A sync brief with no owner is a benign once-a-day skip; a manual run returns `db.ErrNoOwner` (OWNER-02).
- **Limit.** The plan pipeline does not read the three counts on the card.

**CLI.** `briefing generate` and `day-plan generate [--date --force --feedback]` call `RequireOwner`, then `runMorningBriefNow`.

- After the move: `SyncOne`, both features forced on in a copy of cfg (the commands work with the features off), `newCLIBuiltinRunner` (own executor, no gates, no attempt budget, no `pipeline_runs`), and `RunNow` with `Only` set to one primitive. SIGINT/SIGTERM end the run.
- Before the move is `done`: `runMorningBriefLegacy`, the pipelines straight with the prompt store and no automation run.
- It refuses, with its own sentence each, a stopped built-in, an unconfirmed copy, a copy with an error, a live run and a queued run.

## Track my threads

- **Primitive.** `tracks.extract` → `tracks.Pipeline.RunWith(RunOptions{Prompt})` through `ThreadsHooks.Track` (the `pipeline_runs` "tracks" row). Usage is read after the call, because the pipeline resets its counters per run. A prompt that does not keep the default's verb count falls back to the default with a note (`LastPromptNote`).
- **Gate** `TrackMyThreadsGate`: tracks on, digests on, a pipeline, a known owner and `tracks.HasMaterial()` (new digests since the last tracks run, or owed retry digests). A quiet cycle writes neither an `automation_runs` nor a `pipeline_runs` row. A failed `HasMaterial` read is logged and counts as due.
- The `TrackContext` injection and the rollups stay in `phaseTrackMyThreads` and run even when extraction is not due.
- Turning the feature off also stops the watched tracks (FEAT-01).
- A failed owner copy waits for a digest newer than the failed attempt. That mark lives in memory, so a daemon restart allows one more attempt.
- **CLI.** `tracks generate` runs `RunNow` inline, refused with Slack Digests off; before the move, the plain pipeline.

## Idea finder

- **Primitive.** `ideas.consolidate` → `ideas.Pipeline.RunWith`, after `IdeaHooks.Lock` (`ideas.AcquireBackfillLock`). `ErrBackfillLockHeld` is `skipped`; any other lock error fails the call. Usage is the delta of `AccumulatedUsage`.
- **Gate** `IdeaFinderGate`: ideas on, the throttle (`ideas.mine_interval_hours`, default 6; the stamp advances whenever the pipeline ran, errors included, but not after a run that only waited for the model) and no fresh `BackfillLockFresh`.
- **CLI.** `ideas mine` without flags runs stage 1, then `RunNow` with `AcquireBackfillLock(ws, "cli")`; a held lock prints the lock-held line and writes no run.
- `ideas mine --from`: `builtin.CapturePrompts` takes the prompt from the current recipe (confirmed copy only, by a `DryRunInMemory` that stops at model calls), and the multi-cycle drain runs in Go under the "CLI backfill" lock. **It writes no `automation_runs` row**, so a per-run token budget never cuts a long backfill.

## Reactions

One run per reaction the owner places; the ledger, budget and tool routing are in [reaction-commands.md](reaction-commands.md).

- **Seam.** `reaction.compose` goes through `internal/reactioncmd` (`Dispatch`, `Outcome`, `Dispatcher`, `SetDispatcher`, `SetDispatchPaused`, `DispatchWith`). The pass keeps the tool routing, the budget, the claim and the cap of 25 per run; the dispatcher composes.
- **Result.** The primitive returns `{status: done, outcome: dispatched, action_id}`. Any other outcome is stored in `builtin.ReactionSlot` and the call errors, because the SDK admits only `done|skipped`. The pass reads the Outcome from `ReactionSlot.End`, **not from the run status**. `Begin` refuses a second pending entry for one run (`ErrReactionRunBusy`); `End` of a run that ended mid-compose returns a strand outcome.
- **Usage** rides on `Outcome.Usage`, dispatched or not, so the run row, Costs and the recipe's 20 000-token budget count it.
- **No gate.** Each claimed ledger row gets its own `sync` run (`Runner.EnqueueSync`, `ExecuteRun`) from `Daemon.setReactionDispatch` / `builtin.ReactionDispatch`, shared by the daemon and the CLI poll.
- **Unconfirmed or stopped copy** pauses claiming (`SetDispatchPaused`). Polling, seeding and `slack.reaction_added` events go on, and those reactions fire once after the confirmation (cap 25). `reaction-commands poll` does the same and prints why.
- **Failures.** A dispatch refused before the script ran releases the row (REACT-03: nothing composed, nothing lost), and so does a cancelled pass. A transient executor failure after the claim finalizes `failed`.
- **Desktop.** The card embeds `ReactionDictionaryEditor` under **When**. **New reaction automation** opens the `on-reaction` template in Personal. That template shows message text only for the channel's latest 200 messages; an older one gets a card with the channel id and ts, without a link, because the event holds ids only.

## Waiting for me

One living Inbox artifact, key `waiting`: every open attention item that no Inbox rule of the owner folds, the raised ones first, then newest first. How the Inbox shows it (pinned in the root, native row actions, Reply, the Messages stand-in) is in [inbox-folders.md](inbox-folders.md).

- **Read.** `builtin.WaitingPrimitives` → `attention.waiting()` over `db.OpenInboxItems(ctx, now, 200)` (`internal/db/inbox_open.go`), the Go twin of `HomeFeedQueries.openMessageClause`: pending, actionable, not archived, a feed trigger, not snoozed past now, its Jira issue not deleted, not folded by a rule of the owner ([inbox-rules.md](inbox-rules.md)). Order is `OpenInboxOrder`: the raised items first, then `MAX(created_at, mentioned_at)`, then id.
- **Item.** `{id, who, where, text, trigger, permalink, at, age, age_hours, count, count_label}`; who and where are worded as `HomeFeedQueries.who`/`whereText` do. The permalink is there only when it is an http(s) link that a row accepts.
- **Size.** The snippet is one line of at most 300 characters. All rows share about 100 KB evenly, so 200 long non-Latin rows stay under the 128 KB block document cap; a link too long for its share is dropped.
- **Age has no minutes** (`< 1 h`, `3 h`, `2 days`), so the content hash moves at most once an hour and a rewrite does not clear the card's read state every cycle.
- **Script.** One list block, `ref {kind: inbox_item, id}` per row, tone `warning` from 24 hours. With nothing open it still writes the artifact ("Nobody is waiting on you"). No model call (`TestWaitingForMe_ShippedRecipeHasNoLLM`).
- **Gate** `Daemon.WaitingForMeGate`: due when what the list would show changed. `builtin.WaitingFingerprint` hashes the shown fields and the warning tone with the recipe's hashes, and is compared with the last succeeded slot run's. It is kept in daemon memory, so a daemon start runs once. Any failed run forgets it, and a failed read is due, so the next cycle retries.
- The gate applies only to the shipped recipe. An owner's copy runs every cycle, because it may show what the fingerprint does not cover.
- A native row action queues no run: the Desktop's render-time check hides the closed row and the next cycle rewrites the list. Until the built-in is active, its queued Run Now is cancelled; there is no plain phase to fall back to.
- **Failure.** A read error fails the run and leaves the earlier artifact (AUTO-04); the Inbox then shows the Messages entry in its place.
- **Fixture.** `internal/inbox/testdata/open_items.json`, loaded by `db.SeedTestOpenItemsFixture`, is read by `TestOpenInboxItems_SharedFixture` and `TestWaitingForMe_WritesOneRowPerOpenItem`.
- **Limit.** While items are open, an hour's age change alone makes one run an hour (zero tokens).

## Needs approval

One living Inbox artifact per open approval: an `agent_actions` row that waits on the owner, or a reminder that came due. The folder, the native fallback (APPROVAL-01) and the approval hook's Desktop half are in [inbox-folders.md](inbox-folders.md).

- **Queued by** the approval trigger only (`builtin.Fire`: the approval hook, the daemon's sweep, and the hidden CLI verb `inbox approvals changed`, which the apps do not call) and by Run Now. The main executor's poll takes the runs, never a slot. A burst of changes is one run (`Fire` merges into the queued one, AUTO-05).
- **Read.** `approvals.list()` over `db.ReadApprovalsView(ctx, automationID, now, 50)`, one read-only transaction. The open set is `openActionClause` / `openReminderClause`, the Go twins of `AgentActionQueries.awaitingOwnerClause` and `ReminderQueries.fetchDue`. Order is `created_at`, actions before reminders, then id: the same set, order and cap (`MaxOutputsPerRun`) that the sweep's `ApprovalDriftOf` expects.
- It also returns `remove` (every `action:`/`reminder:` key whose approval is closed or gone), `count` (every open approval) and `truncated`.
- **An action's card.** Title: the tool's name in words. Text: the first of the args `text`, `summary`, `title`, `body`, `message`, `essence`, `note`, `query`, `project_key`, with an issue `key` in front; empty when the args are not JSON, and the action is still drawn. A failed one has `Failed: <error>` with tone `danger`. An automation's proposal carries its run label (`db.AutomationRunLabels`, the twin of `AutomationQueries.runLabels`), built from the proposing run whatever reason the recipe gave.
- **A reminder's card.** Its note, `Due <remind_at>` and its Slack web link.
- **Budget.** Each approval has a fixed 2 KB share (`approvalShareBytes`, `clipJSON`), so 50 long ones stay under the SDK result cap and a card never changes because other approvals opened or closed.
- **Script.** Per approval `output.inbox` with key, title, text and one row with `ref: {kind, id}`, then `output.remove` for every key in `remove`. Every markdown character of the text is escaped, so the proposer's words never become a link. No model call (`TestNeedsApproval_ShippedRecipe`).
- An unchanged card is rewritten byte-identical, so `changed_at` and the read state stay. `written_at` moves, and that is what the sweep compares.
- **Failure.** A read error fails the run and leaves every earlier card (AUTO-04); the Desktop draws the native cards meanwhile.
- **Off.** `features disable approval-cards` writes the key and turns the row off at once (as for every built-in whose features are now all off), so `Fire` queues nothing.
- **Fixture.** `internal/automations/builtin/testdata/open_approvals.json` (actions in every status, unknown-outcome calls, reminders in every state) is read by `TestApprovalsList_FixtureOpenSet` and `TestNeedsApproval_RunWritesOpenKeysWithRefRows`.
- An Inbox Reply proposal is an approval on both sides; the strip leaves out only the one-press `apply_track_action` rows.
- **Limit.** With more than 50 open approvals, the 50 oldest get a card and the rest show natively.
