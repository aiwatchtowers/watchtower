# Built-in automations

Watchtower runs some of its own daemon work as automations that ship with the app. A built-in is a recipe embedded in the binary. The automations executor runs it at a fixed place (a "slot") in the daemon's sync cycle, the app shows it in Automations → **Built in**, and the owner can edit it and reset it to the shipped text.

This note covers the engine: the registry, the row, confirmation, runs, primitives, the CLI and the one-time upgrade. Two more notes cover what runs on it:

- [built-in-automations-recipes.md](built-in-automations-recipes.md): Morning brief, Track my threads, Idea finder, Reactions, Waiting for me, Needs approval.
- [built-in-automations-watches.md](built-in-automations-watches.md): watched tracks (Personal recipes at the `custom_tracks` slot) and their move.

Related: [automations.md](automations.md) (the owner's recipes), contracts AUTO-01..14 in `docs/inventory/automations.md`, the user page `docs/guide/features/automations-built-in.md`. Spec: `docs/superpowers/specs/2026-10-22-inbox-built-in-automations-design.md`.

## Registry and slots

- `internal/automations/builtin/registry.go` has one `Entry` per built-in, in card order (`All()`, `Lookup(id)`, `AtSlot(slot)`; each returns clones). The recipes are `recipes/*.md` beside it.
- `Entry.ID` is both the `builtin_id` and the recipe's slug. `Primitives`, `Prompts` and `Parameters` list what the recipe may call and what the card edits; `Pipelines` are the `pipeline_runs` names counted in Costs; `Reads`, `Does`, `Sends` and `When(cfg)` are card copy; `NoRunNowNote` is the CLI's refusal when `RunNow` is false.
- **On/off is the feature config, never the row.** `FeatureIDs` are features-registry ids. `Entry.Enabled(cfg)` is true when any of them is on; a nil cfg or an unknown id counts as off.
- `Entry.DefaultPrompt(name, role)` is the shipped prompt for the owner's role (`prompts.DefaultForRole`). `DefaultPromptFunc(builtinID, name, role)` is the same over the registry; `Backends.DefaultPrompt` holds it.
- `ParamKind` is `hour`, `clock`, `count`, `interval` or `dictionary`.
- Slots are `automations.SyncSlots`: `morning_brief`, `custom_tracks`, `tracks`, `reactions`, `ideas`, `waiting_for_me`. Each slot a built-in uses has a `builtin.Slot` constant. Needs approval has no slot; the approval trigger queues its runs.

## The row

- One `automations` row per built-in: `origin = 'builtin'`, `builtin_id = <id>`, `path = 'builtin:<id>'` (synthetic: there is no file until the owner edits), scope Personal. Owner rows are `origin = 'owner'`. `idx_automations_scope_slug` is unique over owner rows only, so a Personal recipe with a built-in's slug is a separate row.
- `overridden = 1` while the row is indexed from the owner's copy. `builtin_base_hash` is the shipped content hash that the copy was made from, set when `overridden` goes 0 → 1 and kept while it is 1.
- The owner's copy is `<workspace>/automations/.builtin/<id>.md` (`builtin.OwnerCopyPath`). The Personal scanner skips that folder and never treats a built-in row as one of its files.
- `automations.ScopeOf(row)` rebuilds the built-in scope (`Scope{Personal, BuiltinID}`, `String()` = `builtin:<id>`). A database lookup by scope uses the folder scope.
- `Runnable()` is `Confirmed() && Enabled`. `RunsAtSlot()` means the trigger is `sync`: a built-in at its slot, or a watch recipe.

### Who writes the row

- `builtin.Sync` / `SyncOne` (`sync.go`) bring the row in line with its source: the copy when it is a regular file, else the shipped bytes. The copy is checked with lstat and read through `automations.ReadRecipeFile`; links are never followed.
- A copy that is a symlink, a directory or a special file is never read: the shipped text runs and `OwnerCopyNote` says why. A copy that exists but cannot be read is an error, and the row keeps what it holds.
- An unchanged built-in writes nothing (`sameRow`), so the Personal scope's generation stays put.
- `SetBuiltinEnabled` mirrors `Entry.Enabled(cfg)` into the row, except for a row that the runaway stop turned off (below).
- **Folder route.** A built-in whose `Entry.DefaultFolder` is not the root (`RootFolder` = `inbox`) gets a route to that folder only when it has none (`db.SeedInboxFolderRoute`), so the owner's later move is kept. A failed seed is logged and is never the sync's error: the artifacts show in the root and the next sync seeds again.
- Deleting the copy by hand equals **Reset**: the next sync indexes the shipped text, confirmed.

## Confirmation (AUTO-06)

- **Shipped bytes run without the owner's confirmation.** `Sync` calls `db.ConfirmShippedBuiltin` only when the row is unconfirmed, has no parse error and its content hash equals the shipped hash. That function refuses an owner row (`ErrNotBuiltin`), and other bytes or a stale approval hash (`ErrHashMismatch`).
- **The owner's copy is indexed unconfirmed** and runs only after the owner confirms it. A hand edit makes it unconfirmed again; the built-in then stops, it does not fall back to the shipped text. A copy byte-equal to the shipped text is confirmed like it. A name or description edit keeps the confirmation, because those are not hashed.
- Only a built-in scope may declare a `builtin:` capability (`capabilitySpec.builtinOnly`) or `trigger: {sync: <slot>}` (`syncTriggerAllowed`). The one exception is a Personal watch at `custom_tracks`. Anything else is a parse error. The approval hash covers the scope and the slot.
- A built-in's copy must keep the shipped trigger (`Entry.Trigger`): `sync: <its slot>`, or `event: approval` with no `where` for Needs approval. Any other trigger is the row's parse error (`automations.IndexBuiltinRow`), so it never runs.
- A dry run calls no primitive that acts: its steps close `dry_run` (AUTO-12). Read primitives are called.
- The upgrade step is a `ConfirmAutomation` caller: it confirms only a copy it rendered from a prompt that was already running (`TestAuto06_UpgradeConfirmsOnlyCarriedPrompt`).

## Runs in the sync cycle

- Slot runs have trigger `sync` (`db.TriggerSync`) and execute **inline in the daemon's sync goroutine**, on a dedicated slot executor over `slotBackends` that never calls `Run`. `wireBuiltins` (`cmd/builtins.go`) builds it, outside `if automationsOK`, syncs each built-in, runs the upgrade step and calls `d.SetBuiltins(runner, active)`. The daemon never reloads config in process; runner and daemon share one `cfg`.
- The main executor's poll never claims, cancels or resumes a `RunsAtSlot()` run. `Executor.ExecuteBuiltinInline(ctx, runID)` requires `RunsAtSlot() && Confirmed()`, else it cancels the run `not_runnable` (`ErrNotRunnable`). It claims with the per-automation concurrency; `ErrRunNotClaimed` leaves the run queued. Slot runs do not count against `MaxConcurrent`.
- A built-in whose copy does not parse has no trigger, so it is not a slot automation. Whichever executor sees its queued runs first cancels them `not_runnable`. Its live runs stay with the slot sweeps (`slotRunSQL`), so a live inline run ends only past its deadline.
- Each phase first asks the always-on hub's lease (`leaseAllows`, [always-on-hub.md](always-on-hub.md)): without it the slot does not run on this Mac.

### What `Runner.RunSlot(ctx, slot)` does, per built-in in card order

1. Off: its queued manual runs are cancelled `not_runnable` (`db.CancelQueuedBuiltinRuns`); `Skipped = off`. Nothing else is read or written (FEAT-01).
2. `db.MarkStaleBuiltinRuns` ends a stale run (below).
3. Stopped by the daemon (`disabled_reason`): queued manual runs cancelled; `Skipped = disabled`.
4. Unconfirmed: queued manual runs cancelled; `Skipped = not_confirmed`.
5. A queued manual run executes without asking the gate.
6. Background AI paused and the manifest uses AI (`automations.AutomationUsesAI`): `SkippedPaused`, before the gate, a row or a pipeline. The check repeats after the gate read. Waiting for me and Needs approval use no AI and run.
7. `Gate.Due(ctx, e, now)` decides. Only a due built-in gets one `sync` row, executed inline.

A sync run that loses its claim is cancelled, and the next cycle asks again; a manual one stays queued. A database failure is `Status = error`, logged.

**Paused AI, more** ([background-ai-consent.md](background-ai-consent.md)): a Run Now is the owner's gesture and still runs (BGAI-02). Watch slots follow the same order. The fallback phases sit behind `aiPhase` or the same consent read. A `sync` run that ends in `ErrPaused`, or that waits for the local model, is deferred and does not count as an attempt. Reaction runs are queued on an owner-started context, so they run while paused.

### Run Now

- **From the card or `automations run <id>`**: only queues a `manual` row and sends `signalSyncNow`; the slot runs it (`"at_next_sync": true` in `--json`). Needs approval has no slot: the main executor takes its run.
- It is refused when `RunNow` is false, with `--rerun-of`, and when the built-in is off, stopped by the daemon, unconfirmed or not moved yet (no `done` row in `builtin_migrations`). While a built-in is not active, its phase cancels its queued manual runs.
- **From a CLI generate command**: `Runner.RunNow(ctx, id, in)` queues a `manual` run with `event_json = {"builtin": in}` and executes it inline in the CLI, whether or not the built-in is on. A stopped built-in is refused (`ErrBuiltinStopped`). A queued run with other input is refused (`ErrRunNowQueued`).
- A run that this call queued but cannot claim is cancelled while it is still queued (`db.CancelQueuedAutomationRun`), so it never runs later with that input. If the slot claimed it meanwhile, it is left running and the CLI says so.

### How runs end

- **Runaway stop (AUTO-08).** An abandoned run's `DisableRunawayAutomation` sets `enabled = 0` and `disabled_reason`. `db.SetBuiltinEnabled` never turns such a row on. Only the owner does: `features enable <feature>` of one of its features, also when the feature is already on (then without its fast-forward), calls `db.ResumeBuiltin`. Under agent markers it stays stopped. The card's **Turn On** runs that command (`FeatureManagerService.resumeStoppedBuiltin`, no daemon restart), and the daemon's "turned off" notice opens the card, never `automations enable`.
- **Daemon start.** `MarkInterruptedAutomationRuns` (the main executor's sweep) skips slot runs. `db.MarkInterruptedBuiltinRuns` is the daemon's own sweep (`sweepBuiltinRuns`, before `startAutomations`, retried before each slot until it succeeds). Until it has succeeded no slot run starts, because a later sweep would end that run as left by a previous daemon. It ends `sync` and waiting runs at once; a `running` `manual` run (maybe a CLI's) and a dry run end only past their deadline, `started_at` + budget + 1 minute.
- **SIGKILLed CLI.** `db.MarkStaleBuiltinRuns(now)`, before each slot entry and `RunNow`, ends a `running` run past the same deadline that never waited (no pending resume or replay, no ask, session or waiting step, no `{wait}` write). A CLI run killed after a wait is not ended by it and holds the built-in until the next daemon start.
- **Limit.** No column says who holds a `manual` run. A queued Run Now that the daemon itself was executing when it died blocks the built-in until about budget + 1 minute after it started.

## The primitive contract

- Types are in `internal/automations/sdk_builtin.go`: `BuiltinInput{Only, Date, Feedback, Force, Since}`, `PrimitiveCall`, `PrimitiveUsage`, `PrimitiveResult{Status, Fields, Note, Usage}`, `PrimitiveFunc`. `Backends.Primitives` maps names to funcs; `Daemon.BuiltinPrimitives()` fills it.
- `BuiltinModule` defines a primitive (for example `brief.compose`) only when the manifest holds `CapabilityForPrimitive(name)`: `builtin:<name>`, unless `PrimitiveCapability` says otherwise. `builtin.defaultPrompt(name)` and `builtin.input` exist when any `builtin:` entry is present.
- **A composing primitive** `x.compose({prompt})` is one `llm` step named after it: `AllowPrimitive`, argument checks (`ValidationError`), then the func under `MeteredModelCall`. It **must report real usage**: the usage is debited from the run's meter and recorded on the step and the run.
- An error, or a status other than `done`/`skipped`, is `SDKError{PrimitiveFailed}`; uncaught it ends the run `failed`/`backend`. `Note` (for example a prompt that fell back to the default) is journalled on the step, never shown to the script.
- The owner's role is read once per run (`OwnerRole`). `builtin.defaultPrompt` is a pure read, not journalled. A malformed `{"builtin": …}` input fails the run `backend` before any script code.

### Read primitives

- `automations.ReadPrimitiveNames` (`attention.waiting`, `approvals.list`) take no argument, call no model and run as one `tool` step outside the meter (`builtinSDK.callRead`), under the same permission.
- **Raw sources kept on this Mac.** A read primitive returns raw text to the script even then, because the recipe shows it to the owner. `automations.PrimitiveRawSources` names those sources. A later `agent()` step of the same run, resumed ones included (`rawReads`), is refused before it starts unless its model is confirmed to run on this Mac. A script's own `tool()` read follows the same rule ([automations.md](automations.md)).
- A primitive that calls a model after such a read sends its prompt to the local model, or is refused when its call has no local form (only `plan.compose`). The shipped recipes read nothing raw before their model calls, so they run with any source ticked.

## CLI

- `automations reset <id>` (owner only) removes the copy if it is a regular file, then `SyncOne`. Refused for an owner automation, and when `.builtin` is not a real folder.
- `automations save --path builtin:<id>` writes the copy atomically (0600, `.builtin/` 0700), runs `SyncOne`, then `--confirm-hash`. `--expect-content-hash` compares against the copy, else the shipped hash. Refused under agent markers before anything is read.
- `enable`/`disable` point to `features enable|disable`. `delete` and `auto` are refused ("built-ins get no auto grants (AUTO-03)").
- `show <id> --json` adds `builtin` (`null` for owner rows); `list --json` rows add `origin`, `builtin_id`, `overridden`; `validate --against <builtin id>` parses in the built-in scope.
- Authoring: `draft_automation` takes `builtin_id` (parsed in that scope, slug forced). `save_automation` refuses any `builtin_id` ("a built-in is saved from its panel").
- `automations upgrade-builtins` retries failed moves (below).

### The card's data

`builtin.Card` (`card.go`) is the `builtin` block of `show --json`. Fields whose meaning is not in their name:

- `update_available`: overridden, and its base is not the shipped hash.
- `enabled`: the features are on and the daemon has not stopped it.
- `copy_error`: the row's parse error, or an lstat error other than not-exist.
- `costs{usd, days: 7, reported, tokens}` (`db.BuiltinCost`): reported run costs plus the entry's `pipeline_runs` rows from before its first run. `tokens` is input + output. The pipelines report tokens but no cost, so no USD is made up.

The goldens `testdata/show_<id>.json` pin it. Regenerate with `go test ./internal/automations/builtin -run Golden -update`; they embed the default prompts, so a prompt change regenerates them.

## The one-time upgrade step

`upgradeBuiltins` (`cmd/builtin_upgrade.go`) moves a workspace from the plain phases to the built-ins. It runs in `wireBuiltins` after the sync. A built-in is **active** only when its sync succeeded and its move is `done` (`activeBuiltins`); otherwise its plain phases run (`phaseBriefingAt`, `runDayPlanPhase`, `phaseTracks`, `phaseIdeas`, `phaseCustomTrackScan`) for this daemon life. So those phases are a live fallback, not dead code. The step runs under agent markers too, since it only carries content that was already running.

Per built-in, skipped when its `builtin_migrations` row is `done`:

1. `customisedLegacyPrompt` finds, per `PromptRef`, the template the plain pipeline really ran: the role variant first, as `Store.GetForRole` does; the day plan's base row only, because its pipeline never asked for a role (`rolelessLegacyPrompts`). It is carried only when it is `customized`, not blank and has the default's `%s` count (the pipeline ran the default otherwise). A template that changed while it was read is an error.
2. `RenderOwnerCopy` puts the carried prompts into `const __builtinPrompts = {…}` at the top of the script and redirects every `builtin.defaultPrompt(` to it. A prompt not given keeps the shipped default. The result is parsed again in the built-in scope.
3. The copy is written atomically, indexed by `SyncOne`, and exactly those bytes are confirmed.
4. **An existing copy is never overwritten.** One with exactly the rendered bytes (a move interrupted after its write) is indexed and confirmed. Any other is the owner's and is kept, and the prompt store is not carried (logged). A path that is not a regular file, or a `.builtin` that is a symlink or a file, is an error.
5. `RecordBuiltinMigration` writes `done`, or `failed` with the error text. `first_attempted_at` is set on insert and kept; it bounds which watched tracks a Retry may move.

**A failed move** is an Inbox notice "Couldn't move <name> to Automations" with **Retry**: `automations upgrade-builtins` re-runs `failed` entries only. It is owner-only (`TestBuiltinUpgrade_RetryRefusedUnderAgentMarkers`). The Desktop restarts the daemon after a `done`, because the daemon picks its path at start; a Retry while the daemon runs can therefore scan one cycle twice.

**Prompts.** An active built-in uses the recipe's prompt, never the prompt store. `prompts.MovedToBuiltin` lists the moved prompt ids: `prompts show` points to the card and the tuner skips them. The Desktop prompt editors still accept an edit of them, without effect.

## Adding a built-in

1. An `Entry` in the registry with `RunNow` (and `NoRunNowNote` when false), and its recipe under `recipes/`.
2. Its slot in `automations.SyncSlots` and a `Slot` constant, or another shipped trigger.
3. Its primitive names in `automations.BuiltinPrimitiveNames`, and in `ReadPrimitiveNames` for a pure read.
4. A `PrimitiveCapability` entry only when the capability is not `builtin:<name>`; a `syncTriggerAllowed` case only when another scope may use the slot.
5. Its `Gate` in `wireBuiltins`' gate map, and its `PrimitiveFunc`s in `Daemon.BuiltinPrimitives()`.
6. Its `PromptRef`s and `Parameter`s; a new `ParamKind` goes in lockstep with Swift's `Parameter.Kind`.
7. The golden `testdata/show_<id>.json` and the Swift twins below.

## Go ↔ Swift dual paths

- `db.Automation` ↔ Swift `Automation` (`origin`, `builtinID`, `overridden`, `builtinBaseHash`); a schema without the columns reads as owner. `origin` also puts the row in the "Built in" section (`AutomationListSections.make`), never in Personal.
- `builtin.CardInfo` ↔ `BuiltinAutomationDetail`, decoded from the shared goldens (`BuiltinAutomationDetailDecodingTests`). `ParamKind` ↔ `Parameter.Kind`; an unknown kind fails the decode.
- `automations.BuiltinPrimitiveNames` and the slots ↔ `AutomationCardPresentation.permissionLine` and `AutomationTriggerText`. `db.TriggerSync` ↔ `AutomationCardPresentation.triggerLabel`, `AutomationFailureWatch.backgroundTriggers`.
- `Entry.Name` ↔ `BuiltinUpgradeNotice.names` (Swift) and `builtinNames` (`internal/inboxfeed/texts.go`), both with `custom-tracks` = "your watched tracks". A missing `builtin_migrations` table reads as no notice.
- `Entry.Parameters` keys ↔ `ConfigService.saveBuiltinParameters`, their only writer on the Desktop (`ConfigService.save` leaves them alone; one daemon restart). `Entry.FeatureIDs` ↔ the card's Turn On/Off (`FeatureManagerService.enableNow`/`disableNow`).
- `RunsAtSlot()` ↔ `slotAutomationSQL` (`a.trigger_kind = 'sync'`), pinned by `TestAutomation_RunsAtSlotMatchesSlotSQL`.
- Daemon gates ↔ `FeatureReadiness` (`phaseTrackMyThreads`, `phaseWatchSlot`, `phasePeopleCards`: `Tracks.Enabled && Digest.Enabled`; the day plan's hour is `briefing.hour`).

## Desktop

- A built-in row opens `BuiltinAutomationCard` (no Delete). Card models are kept per automation id (`AutomationsViewModel.builtinCard`). The lede (`BuiltinAutomationCardModel.lede`) falls back to `AutomationRowSummary.description(recipeText:)`. **Show in Inbox** opens the folder the artifacts land in.
- The editor's footer is **Save** (on), **Save and Turn On** (off) or **Confirm** (an unchanged unconfirmed copy), never the CLI enable/disable. Its chat gets the default prompts and the instruction to replace `builtin.defaultPrompt("<name>")` keeping every `%s` in order.
- Settings → Features has no rows for the moved features (`FeatureManagerSection.movedToBuiltins`); `BuiltinFeaturesPointer` leads to Automations. Empty states open a card through `EmptyStateAction.openBuiltin`.
- The failed-move notice is part of the Inbox feed (`InboxFeedSnapshot.builtinNotices`), first in the Needs approval folder, with Retry in `ActionStripViewModel.retryBuiltinUpgrade`. Each notice adds one to that folder's `count` (`legacyCounts`, `internal/inboxfeed/counts.go`) but not to `waiting` (`waitingCounts`), so the Inbox badge does not rise for it.

## Limits

- There is no retention of `automation_runs`.
- The daemon's start sweep ends a live CLI generate run that is past its deadline; the CLI then reports the run as failed.
