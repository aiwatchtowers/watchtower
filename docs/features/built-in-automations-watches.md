# Built-in automations: watched tracks

A watched track collects events for one instruction the owner gave. It is not a built-in: it is a Personal recipe that runs at the daemon's `custom_tracks` slot on the built-in engine ([built-in-automations.md](built-in-automations.md)). Spec: `docs/superpowers/specs/2026-10-22-inbox-built-in-automations-design.md` §5 and §6.3.

## The recipe

- The file is `<workspace>/automations/watch-<track id>-<slug>.md`, rendered by `watch.Render` from `internal/automations/watch/template.md`: `trigger: {sync: custom_tracks}`, `permissions: [track:scan]`, no outputs, budget 200 000 tokens / 10 minutes. The script has two lines: `const instruction = "<JSON>";` at column 0, and a `track.scan({instruction})` call.
- `track:scan` and the slot go together: a Personal recipe may use the slot only with that permission, the permission needs that trigger, and both are refused in workbench scopes (AUTO-06).
- `track.scan` → `customtracks.Pipeline.ScanBound`. The instruction arrives as `PrimitiveCall.Prompt`. Extra items are `Args["extra"]` (`[]automations.TrackScanItem`, at most 40, source slack/email/jira/linear, text up to 4096 bytes), kept only inside the scan window `(watermark, until]`. `since` comes only from the run input (`BuiltinInput.Since`, RFC 3339, UTC), **never from the script**. The scan reports its tokens, on the error path too.
- The forward scan keeps its dedup, because an overlap after a cap hit would duplicate events. Only the two-stage shortlist is backfill-only.
- The system prompts (`customtrack.run`, `.shortlist`, `.compose`) stay in Go. The owner's editable text is the instruction.

## Binding, and who writes what

- `tracks.automation_id` binds a track to its recipe: a unique partial index, and no SQL foreign key. `db.BindWatchTrack` also copies the recipe's `enabled` to the track. `EnsureWatchTrack` creates the track for a hand-written recipe. `UnbindRemovedWatchTracks` unbinds and pauses the tracks of removed recipes. `GetCustomTracksDueForScan` skips bound tracks.
- **Collecting/Paused is the recipe's `enabled`.** The SQL trigger `trg_automations_enabled_watch_track` mirrors it to `tracks.enabled`. `trg_automations_delete_watch_track` unbinds and pauses the track when the recipe row is deleted. Every reader (the briefing, MCP) relies on them, so **a rebuild of `tracks` or `automations` must create both triggers again**. Auto-disable after repeated failures pauses the track too.
- **The instruction is recipe text.** The track's `instruction` column mirrors the recipe line on every scan, only for a run of the current `approval_hash`.
- **Swift never writes `tracks.enabled` or `tracks.instruction` of a bound track.** Collecting goes through `automations enable|disable`, the instruction through `tracks instruction`. `Track.automationID` is read-only in Swift; only `WatchTrackControls` sets its own copy, then reads the row again.

## Runs

- **Gate.** `phaseWatchSlot` runs before Track my threads and needs `tracks.enabled && digest.enabled`: turning Track my threads off stops the watches (FEAT-01). `NewWatchGate` is `Pipeline.Due` and `HasScanActivity` (digests, auto tracks, inbox). A failed probe reads as **not** due.
- So a hand-written watch that gathers `extra` through read tools does not run in a cycle without such activity.
- `ExecuteBuiltinInline` refuses an unconfirmed or disabled watch.
- **Run Now** is the manual run with **Scan from** (`automations run <id> --since <RFC 3339>`; `--since` on anything else is refused). It queues `{"builtin":{"since":…}}` and wakes the daemon. A queued run with another Scan from is refused. "All history" sends `1970-01-01T00:00:00Z`: a full backfill, bounded only by what Watchtower holds and the scan's caps.

## Hiding an instruction that may quote a local-only source

The script words the instruction, so it can quote what the recipe read. The rule for sources ticked in On This Mac Only ([local-only-raw-data.md](local-only-raw-data.md)):

- While a ticked source is one the recipe may read now, could read in any earlier run, or noted for a value it keeps in `state`, a notice replaces the instruction in `get_track`, `list_tracks` and, under an agent, `automations show --json` (`tools.HideWatchInstruction`, `automations.RecipeRawSources`). The recipe text itself is not hidden by this.
- A track **without a recipe** keeps its last instruction, which nothing can judge any more. It is hidden while any source is ticked.
- **Start Watching** puts that instruction into a new recipe that reads nothing itself, so `watch.Start` marks it `instruction_origin: unknown`. The recipe then counts as every source for its track, and `get_automation` and, under an agent, `automations show --json` hide its text and script too (`automations.InstructionOriginUnknown`). A mark in an earlier run's snapshot counts as well, so an edit that drops it changes nothing once the recipe has run.
- **No mark** for a watch made by `tracks create` or `tracks watch`, for a track without an instruction, and for a collecting track in the first attempt of the custom-track move (before the move only the CLI made and ran watch recipes, and deleting one pauses its track, so a paused one is marked).
- Editing the instruction keeps the mark, and the app's edit form carries the key over (`FrontmatterKeptKeys`). A build that does not know the key gives the recipe a parse error and does not run it.
- The recipe editor's chat follows the same rule for a model that is not on this Mac: the notice replaces the recipe and the panel's draft (`AutomationEditorChatSurface.sourcesHidingRecipe`, `AutomationQueries.instructionOriginUnknown`).
- The track card's **Edit** starts from the recipe's line and is off until `show` has read it, because the track's column can hold a quote even while the recipe has the template's one instruction line.

Limits: an agent that opens the recipe file itself is not stopped. A recipe's own runs refuse nothing because of this rule. A script edit, or a chat that writes the recipe anew, can leave the key out before the first run. A track paused by a recipe deletion and turned on again before the move is not marked. A recipe that could once read a source is judged by it for good. The app's own screens are not touched.

## CLI

- `tracks scan [<id>] [--since]`: a bound track runs only through `Runner.RunWatchNow`. An unbound custom track is refused after the move ("track #N is not watched — run `watchtower tracks start N`") and scanned the plain way before it.
- `tracks start <id>` (owner only) writes, binds and confirms the watch (`watch.Start`).
- `tracks instruction <id> --text|--text-file` (owner only) rescans the file, requires a confirmed recipe, rewrites only the instruction line, writes and confirms. The owner's press is the confirmation. A watch edited into another shape is changed only in the chat.
- `tracks enable|disable <id>` toggles the track's own recipe; `enable` is owner-only.
- `tracks create|watch` write a watch and confirm it, except under agent markers (`"confirmed": false`). The confirmation window is asked before the compose call, so the Desktop's launch grant is still live; a denial writes nothing.
- Every owner verb that confirms goes through `refuseUnderAgent`, then `confirmWithOwner` (AGENT-07); `OwnerConfirmGrants` grants the Desktop's launches. `confirmBound` confirms a bound, unconfirmed recipe only while its text is the untouched template render.
- `automations show --json` adds `watch` (`track_id`, `instruction`, `template_shaped`); `list --json` adds `track_id`.

## The `custom-tracks` move

`upgradeBuiltins` ends with `upgradeCustomTracksOnce` (`cmd/builtin_upgrade.go`).

- Every live custom track (`ListUnboundCustomTracks`, not dismissed) created at or before the move's first attempt gets one confirmed recipe from `watch.Start(Confirm: true)`. Collecting/Paused, history and the linked target stay. Dismissed tracks stay unbound; `tracks restore` of one prints the `tracks start` hint.
- A recipe edited since it was rendered (`ErrEditedSinceRendered`) is logged and left unconfirmed; that is not a failure.
- A start error after the bind gets one more `Start` in the same attempt. A Retry also visits tracks bound earlier whose recipe is still unconfirmed and was written at or after the first attempt, so an agent's `tracks create` is not visited. One that an agent binds in the same second as the first attempt counts as the move's, and is confirmed only while it is the untouched template.
- Until the move is `done`, `phaseWatchSlot` runs `phaseCustomTrackScan` for unbound tracks and the recipes for bound ones, so nothing is scanned twice.

## Desktop

- **+** → **Watch for something** opens the editor chat with "Watch for " prefilled (Personal only).
- `TrackWatchMode` in `TrackDetailView`: `.watched` (Collecting switch, instruction with **Edit**; a watch changed in the chat shows it read-only with **Edit in Chat**), `.notWatched` (unbound after the move: **Start Watching**, no Scan) and `.legacy` (before the move).
- Approving a `create_track` card runs `tracks start` (`AgentActionFeed.approve`); a failure shows "Approved, but the track is not watched yet: …". A track applied with no press shows "Not watched yet.".
- `CustomTrackManagementSheet` serves the Targets screens.
