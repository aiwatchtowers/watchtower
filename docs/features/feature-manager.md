# Feature Manager

One switch per product feature. A static registry in Go names each feature, what it costs, which config key turns it on and which other features it feeds. The CLI and Settings → Features read and write the same keys. Contracts FEAT-01..04 are in `docs/inventory/features.md`: off means no AI calls and no locks, off destroys nothing, turning on resumes from now, no silent cascade.

## The registry

`internal/features/registry.go` holds `All()`, `ByID()`, `Dependents()` (every enabled feature downstream, through `FeedsInto`) and `DisabledIDs()`. There is no table.

| Id | Config key | Cost | Feeds |
|---|---|---|---|
| `targets`, `chat` | none, core: no switch | | |
| `secretary-inbox` | `inbox.enabled` | none | `briefing` |
| `knowledge-search` | `knowledge.enabled` | medium | |
| `knowledge-connectors` | `knowledge.connectors.enabled` | none | `knowledge-search` |
| `slack-digests` | `digest.enabled` | heavy | `tracks`, `people-cards`, `ideas`, `briefing` |
| `stream-digests` | `streams.enabled` | medium | `ideas`, `secretary-inbox` |
| `tracks` | `tracks.enabled` | heavy | `briefing`, `memory` |
| `people-cards` | `people.enabled` | medium | `briefing`, `day-plan` |
| `ideas` | `ideas.enabled` | medium | |
| `reaction-commands` | `reaction_commands.enabled` | medium | |
| `memory` | `memory.enabled` | medium | `briefing`, `day-plan` |
| `briefing` | `briefing.enabled` | light | `day-plan` |
| `day-plan` | `day_plan.enabled` | light | |
| `next-step` | `targets.next_step.enabled` | medium | |
| `claude-plan-limits` | `plan_usage.enabled` | none | |
| `approval-cards` | `approval_cards.enabled` | none | |

- The cost is an editorial judgement, not a measurement.
- `digest.enabled` switches Slack digests only. It is not a master switch.
- Automations are not a feature: they are always on, and each recipe has its own pause ([automations.md](automations.md)).
- `memory` also lists sub-toggles: `memory.semantic.enabled`, five sources and five surfaces. They are plain config keys with no cascade and no fast-forward, written with `config set`.

## Off

Every pipeline is always built. The gate is an early return at the top of each daemon phase, before nil checks, throttles, locks and the `pipeline_runs` row (FEAT-01). Keep new phases that way. `claude-plan-limits` is gated at daemon start instead: off starts no poller ([claude-plan-limits.md](claude-plan-limits.md)).

`features disable <id>` writes only that feature's key. Dependents stay on and work with less; `--dry-run` prints them, `--with-dependents` turns them off too (FEAT-04). Any disable also turns off at once the built-in automations whose features are now all off, so nothing queues a run before the daemon restarts; a failure there is a warning. See [built-in-automations.md](built-in-automations.md).

## On: fast-forward

`features enable <id>` runs the feature's hook first and writes the key only after the hook succeeded. The hook moves the feature's watermarks to now, so a feature that was off does not work through the gap (FEAT-03).

- Seven features have a hook in `internal/features/fastforward.go`: `secretary-inbox`, `ideas`, `stream-digests`, `slack-digests`, `memory`, `knowledge-search` and `reaction-commands`. The last one has no watermark: it reads the recent reactions from Slack and records them as seen.
- The others have none by design: their work is limited by a cap, and they continue from their own watermark.
- For a feature that is already on, the hook does not run: it would skip work that is waiting. The command then only resumes a built-in that the daemon stopped (AUTO-08).

## Old configs

`config.MigrateFeatureGates` turns an old `digest.enabled: false`, which once switched everything off, into an explicit off for each feature. It runs at daemon start and before every `features` command, under the config write lock, once per config: the marker `features.migrated`.

- The marker is set on the first contact even when there is nothing to convert. Without it, a later `features disable slack-digests`, which writes the same `digest.enabled: false`, would look like an old install and switch everything off.
- It also writes `automations.enabled: false`. That is only a signal for the daemon's one-time upgrade step (`cmd/automations_upgrade.go`), which pauses the recipes and removes the key.

## Desktop

`FeatureManagerService` is the only writer on the Mac, always through the CLI. The field names of `features list --json` are its contract.

- **Settings → Features** (`FeatureManagerSection`) stages changes in `pending`. Apply runs the calls one by one, restarts the daemon once if anything was written, and always reloads the list. If one call fails, the writes that landed stay. Turning a feature off first shows the dependents from `disable --dry-run --json`.
- **`enableNow` / `disableNow`** are for other screens, such as the offer after a source is connected. They read the live state first, are not staged, and never pass `--with-dependents`.
- **`applySelection(enabled:managed:)`** is for onboarding. It never restarts the daemon: finishing onboarding is the one place that does ([onboarding-v2.md](onboarding-v2.md)). It returns false, with the reason in `loadError`, when the list could not be read, a write failed or another call was running.

**Modules** ([quiet-start.md](quiet-start.md)) stand over the switches. Try turns them on through `AppState.setBuiltinEnabled`; Remove turns them off through `FeatureManagerService.disableNow(_:restart:)`, after a dialog with the dependents of `disable --dry-run --json` (FEAT-04), **Remove only …** or **Remove … and turn off N dependents**. A staged change of the same switch in Settings is dropped by Remove, so a later Save does not turn it on again. The tab of a module that never made anything stays in the menu while its feature is off (FEAT-02).

Onboarding maps the owner's goals to features in `OnboardingFeaturePlan` (WatchtowerCore). Knowledge search and Attention detection are always on. Core features and `unmanagedFeatureIDs` (`knowledge-connectors`, `claude-plan-limits`, `approval-cards`) are left as they are. `OnboardingFeaturePlanTests` reads `registry.go` and fails on a new feature that is in neither list. `OnboardingFeatureSelection` follows the goals until the owner flips a switch on the Customize screen (`FeatureCustomizeView`), then stays as it is until `resetToGoals()`.

## Adding a feature

Add the registry entry, the gate at the top of its phase, a hook if it has a watermark that can fall far behind, and its place in `OnboardingFeaturePlan`.

Tests: `internal/features`, `cmd/features_test.go`, `OnboardingFeaturePlanTests`.
