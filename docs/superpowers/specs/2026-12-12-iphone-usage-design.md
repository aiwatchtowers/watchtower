# iPhone: plan limits and AI spend — design

**Board:** #2819 (tasks #2820–#2824). **Umbrella branch:** `feature/iphone-usage`.
**Mockup (approved, ask #2376):** [`docs/design/mockups/iphone-usage/index.html`](../../design/mockups/iphone-usage/index.html).

## Goal

The owner sees, on the phone, the tower's current subscription limits (Claude and Codex) and what the tower spent on AI — the numbers the Mac shows in Usage → Plans and Usage → Watchtower — without opening the Mac. Read-only.

## Decisions

| # | Decision | Source |
|---|----------|--------|
| D1 | Show plan limits **and** AI spend (today / 7 days / 30 days, by section). | ask #2365 |
| D2 | No forecast lines or history charts on the phone. | ask #2365 (the "+ прогноз" option was not taken) |
| D3 | Read-only: no "Refresh now" from the phone; the Mac's own 5-minute poll is the only fetch. | ask #2365 |
| D4 | Placement: an Apps tile **Usage** opening the Usage screen, plus one line at the top of Inbox (Now's top blocks), tap → the same screen. | ask #2368 |
| D5 | No home-screen widget (#2825 dismissed). | ask #2368 |
| D6 | The Inbox line is shown always (whenever the tower publishes usage), not only near a limit. | ask #2376 |
| D7 | Mockup approved as drawn. | ask #2376 |
| D8 | The spend total is drawn as on the mockup: Watchtower + your automations + chats + workbenches. The Workbenches row keeps its ≈ (its numbers come from agent logs, not the ledger); the total carries no mark, as drawn. | ask #2381 (review: the mockup wins) |
| D9 | The kind is published only under `MobileSync = allowed`. Under the organization's `workbench_only` it is not published, and what `workbench_only` lets out stays as it is. The phone tells "off by policy" from "older Mac" by the heartbeat's existing `inbox: policy_off` capability, which the hub sets exactly under `workbench_only`. | ask #2381 (review) |
| D10 | Tone, as on the mockup: orange from 80 % **or** when a window's projection says it will be reached before it resets (`will_hit`, `hit_at` in the future and before `resets_at`); red at 100 %. The Apps tile's subtitle takes the same tone as the Inbox line. | ask #2381 (review) |

## Architecture

One new hub slice kind, `usage`, with exactly one record (`usage-tower`), built by a new Go source from data the Mac already keeps. No new table, no migration, no new phone action.

Contracts touched: PLANUSAGE-01/02 (the payload carries `PublicStatus` fields only) and LLMUSAGE-01 (no new LLM leaf); both stay green. The MDM `MobileSync` contract is **not** widened: `usage` is an `allowed`-only kind (D9), like the calendar and recordings.

```
plan_usage_status ─┐                        ┌─ Kit UsageSnapshot ─ UsageReplicaModel ─┬─ Inbox line (NowTopBlocks .usage)
codex_plan_usage_* ├─ planusage.ReadStatus ─┤                                          ├─ Apps tile (AppsRoute.usage)
llm_calls + spool  ┴─ Config.Spend (cmd)  ──┴─ source "usage" → publisher → relay ──→  └─ UsageScreen
agentlog.db ───────┘
```

### Go: the source (`internal/hub/slices/sources/usage.go`)

- `Usage(opts UsageOptions) hubslices.Source`, kind `usage`. `UsageOptions{Plans func(ctx, now) []planusage.PublicStatus + enabled, Spend func(ctx, now) (UsageSpend, error), Now, MinGap}`.
  - **Plans** read through `planusage.ReadStatus(store, provider, enabled, now)` for each of `planusage.Sources()` (Claude, then Codex) on the hub's `*db.DB`. It never fetches and never writes. `enabled` is `cfg.PlanUsage.Enabled`, read through a callback, so a change in Feature Manager shows on the next cycle.
  - **Spend** is a func that `cmd` injects (the precedent is `tuning.Deps.LLMUsage`, `cmd/tuning_deps.go:54`). It runs `usageLLMSince` + `buildUsageLLMReport` for `today`, `7d` and `30d` and reduces each report to the payload below. `buildUsageLLMReport` and its pinned JSON (`TestUsageLLM_JSONKeysPinned`) stay as they are.
- **Throttle.** The change watch marks every database kind dirty on any commit (`change.go:115`), and a full diff runs every 60 s. The source therefore keeps its last payload and rebuilds it at most once per `MinGap` (60 s); in between, `Items` returns the cached item. Plans read cheaply, but spend reads the ledger, the spool and `agentlog.db` three times, so the whole payload shares the one gap.
- **Partial failure.** A failed plan read becomes that provider's `error: "storage"`. A failed spend build becomes `spend: null` plus `spend_error` (a class, never the error text). `Items` returns an error, which makes the publisher keep the previous record, only when the payload cannot be encoded.
- **Registration.**
  - `registry.go`: the source joins the `allowed`-only sources and is **not** added to `WorkbenchOnlyKinds` (D9); `ChangeTables` maps `plan_usage_status`, `codex_plan_usage_status` and `llm_calls` to `usage`. A switch from `allowed` to `workbench_only` deletes the published record through the existing path for kinds the mode no longer allows (`TestWorkbenchOnlyRetriesAFailedDelete`).
  - `Config` gains `PlanUsageEnabled func() bool` and `Spend func(ctx, time.Time) (UsageSpend, error)`. Both are filled in `internal/hub/wiring.go` from the hub's options, which `startGoHubFn` in `cmd` builds from `cfg`. A nil `Spend` (tests, a headless host without a ledger) publishes `spend: null, spend_error: "unavailable"`.
- **Kind lists.** `usage` goes into `slices.AllKinds` (appended last, in the Kit's order) and `secure.dataKinds`, in the same change as the Kit's `SliceKind.usage`. It is not urgent.

### Payload (`wire` snake_case, schema 1)

```json
{
  "schema": 1,
  "generated_at": "2026-12-12T14:05:00Z",
  "plans_enabled": true,
  "plans": [
    {
      "provider": "claude",
      "state": "ok",
      "reason": "",
      "plan": "Max",
      "fetched_at": "2026-12-12T14:03:10Z",
      "limits": [
        {"key": "five_hour", "label": "5 hours", "window_mins": 300, "percent": 42, "resets_at": "2026-12-12T16:30:00Z", "primary": true,
         "projection_state": "will_hit", "hit_at": "2026-12-12T16:10:00Z"},
        {"key": "seven_day", "label": "Week", "window_mins": 10080, "percent": 61, "resets_at": "2026-12-15T09:00:00Z", "primary": true},
        {"key": "seven_day_opus", "label": "Week · Opus", "window_mins": 10080, "percent": 12, "resets_at": "2026-12-15T09:00:00Z", "primary": false}
      ],
      "limits_more": 0
    }
  ],
  "spend": {
    "ledger_since": "2026-12-02T08:00:00Z",
    "periods": [
      {"period": "today", "cost_usd": 3.20, "cost_is_estimate": false, "cost_is_lower_bound": false, "tokens": 1200000, "calls": 214,
       "watchtower": 1.10, "own_automations": 0.40, "chats": 1.20, "workbenches": 0.50}
    ]
  },
  "spend_error": ""
}
```

- Field values come only from `planusage.PublicStatus`, which has no raw ids, hashed scope, e-mail or credentials (PLANUSAGE-02), and from the report's totals. `state` is one of `ok`, `off`, `unavailable` and `error`. `reason` is one of the public reason codes (`cli_missing`, `unsupported_auth`, `cloud_bedrock`, …, `storage`).
- `projection_state` and `hit_at` are copied from the limit's `projection` in `PublicStatus` (`idle`, `collecting`, `safe`, `will_hit` or `hit`). They drive the orange tone only (D10); no forecast line is drawn (D2). An unknown state reads as no projection.
- `primary` marks the 5-hour and week windows of the primary bucket. Like the Mac, the phone's line uses them for Claude and, for Codex, the most restrictive bucket: the one at 100 % first, otherwise the highest percent.
- **Caps** (`clip.go`): at most 20 limits per provider, the rest counted in `limits_more`; `label` and `plan` at most 80 characters, with the `<field>_clipped` flag. The record stays far below `secure.MaxEnvelopeBytes`.
- `cost_usd`, `tokens` and `calls` total all four sections (D8): the report's `page_total` plus its `workbenches` section. `cost_is_estimate` is set when any priced part is an estimate. A section cost is `null` when no call in it had a price, as in the CLI; a null section adds nothing. The total sets `cost_is_lower_bound` only when some section's own flag says a call had no price; a section with no calls sets nothing (plan review, ask #2392).

### Kit (`WatchtowerKit`)

- `SliceKind.usage` is appended last (`SliceRecord.swift`). The model is `UsageSnapshot` (Codable, with snake_case keys and a fixture shared with the Go test) in `WatchtowerKit/Sources/WatchtowerKit/Models/Usage.swift`.
- `UsagePresentation` is pure and owns all the copy. It covers:
  - the Inbox line text and tone (D10: normal; orange from 80 % or a window projected to be reached before its reset; red at 100 %);
  - the Apps tile subtitle and its tone, which is the line's tone;
  - the screen's cards and states;
  - staleness: a provider is stale when its `fetched_at` is older than 15 minutes, or the tower is away according to the heartbeat. A stale provider shows "as of HH:mm" with no colour tone.

### iPhone (`WatchtowerMobile`)

- `UsageReplicaModel` (`Features/Usage/`) follows the `CalendarReplicaModel` pattern: one per hub, `ValueObservation` on `kindVersionsRegion`, and undecodable records counted in `skippedRecords` rather than crashing. It is exposed as `env.usageReplica`.
- **Inbox line:** `NowTopBlocks.Block.usage` is appended after `.backgroundAI`. Its text and tone come from `UsagePresentation`. It is a `NavigationLink` to `NowStackScreen.usage`, which pushes `UsageScreen` on the Inbox stack. The line is hidden only when the hub has published no `usage` record (an older Mac, or `workbench_only`).
- **Apps tile:** `AppsRoute.usage` is added after `.settings`. The tile has the title "Usage", icon `gauge.with.dots.needle.33percent` and tile tone `.teal`. Its subtitle "Claude 42% · Codex 18%" is tinted orange or red with the line (D10). With no record the subtitle is "Off by your organization's policy" when the heartbeat says `inbox: policy_off`, otherwise "Not on this Mac yet". Its destination is `UsageScreen().accessibilityIdentifier(ScreenID.usage)`.
- **`UsageScreen`:** the provider cards, then the spend card with a Today / 7 days / 30 days segmented control (local state, Today by default), then the footer "From <tower> · updated N min ago". Pull-to-refresh re-reads the replica only; it sends nothing to the Mac (D3).
- **DemoSeed:** `DemoSeed+Usage.swift` adds `usageRecords(now:)`. **Screenshot tour:** adds the Inbox line, the Apps grid with the tile, the Usage screen, Mac away, an API-key Claude, and plans off. The PNG count assertion is updated to match.

## Failure modes

| # | Failure | What happens | Test |
|---|---------|--------------|------|
| F1 | The Mac sleeps, quits, or the hub stops | The phone keeps the last record in its replica. The heartbeat says away, so the line shows "Limits as of HH:mm" untoned and the screen shows greyed bars with "as of". | `UsagePresentationTests.testAwayTowerShowsAsOfUntoned` (Kit) |
| F2 | Numbers older than 15 min while the tower is online (poll failing) | Same "as of" treatment, per provider. | `UsagePresentationTests.testStaleProviderAfter15Minutes` |
| F3 | The hub crashes in the middle of a publish cycle | The publisher is idempotent per record. After a restart the source's cache is empty, so the first cycle rebuilds and republishes the whole record. The phone may see the old record until then, but never a half-written one, because a record is sealed whole. | `TestUsageSourceRebuildsAfterRestart` (Go: new source instance, same DB → same payload) |
| F4 | The spend build fails (agentlog unreadable, spool broken) | Plans are still published; `spend: null`, `spend_error` set. The screen says "Spend unavailable on the Mac"; the line drops its "today $" part. | `TestUsageSpendFailureKeepsPlans` |
| F5 | A plan status read fails (DB) | That provider gets `state: error, reason: storage`; the other provider and spend are unaffected. | `TestUsagePlanReadFailureIsPerProvider` |
| F6 | Plan limits turned off on the Mac | `plans_enabled: false`. The screen says "Plan limits are off on the Mac"; the line shows only "AI today $…". | `TestUsagePlansOffStillPublishesSpend` + `UsagePresentationTests.testPlansOffLine` |
| F7 | Claude on an API key or cloud provider | `state: unavailable, reason: unsupported_auth` (or `cloud_*`). The card says the plan limits don't apply; the line leaves Claude out. | `UsagePresentationTests.testAPIKeyClaudeLeftOutOfLine` |
| F8 | An older Mac (no `usage` kind) with a new phone | No record: no Inbox line; the tile says "Not on this Mac yet"; the screen explains. | `UsageReplicaModelTests.testNoRecordHidesLine` (mobile) |
| F9 | A new Mac with an older phone (Kit without `.usage`) | The record arrives with an unknown kind. It must be skipped the same way the orchestrator kinds were when they were added (commit `0e912e97a`), without breaking the replica. This is verified, not assumed. | `SliceKindTests.testUnknownKindIsSkipped` (Kit; added if no existing test covers it) |
| F10 | The DB commits often (busy daemon) | The throttle (half the publisher's 60 s full-diff period, 30 s) bounds the rebuilds to two per minute, whatever the commit rate; a change reaches the phone within 90 s (task review, ruling recorded in the SDD ledger). | `TestUsageSourceThrottlesRebuilds` (fake clock, synctest — no wall-clock waits) |
| F11 | A payload bucket list or label is too large | Clipped with `limits_more` / `_clipped`. | `TestUsagePayloadIsCapped` |
| F12 | A record fails to decode on the phone | Counted in `skippedRecords`; the line and tile behave as in F8. | `UsageReplicaModelTests.testUndecodableRecordCounted` |
| F13 | Two Macs are linked | Each hub's replica has its own record; the line, tile and screen follow the active hub (the hub switcher). | `UsageReplicaModelTests.testFollowsActiveHub` |
| F14 | The organization sets `MobileSync = workbench_only` | The hub publishes no `usage` record and deletes the one it had published. The phone shows no line; the tile and the screen say "Off by your organization's policy". | `TestWorkbenchOnlyPublishesNoUsage` (Go, registry) + `UsageReplicaModelTests.testPolicyOffSaysPolicy` |
| F15 | A window is projected to be reached before its reset while under 80 % | The line and the tile subtitle turn orange. | `UsagePresentationTests.testWillHitBeforeResetIsOrange`, `testWillHitAfterResetIsNormal` |

## Writers and races

- **The `usage` slice record** has exactly one writer: the hub's publisher, which is single-writer under `hub.lock` + `hub.sock`. The phone never writes it, because there is no action.
- **The source tables are read only.** `plan_usage_status` and its samples are written by the daemon's poller and the manual refresh, under the per-provider workspace lockfiles. `codex_plan_usage_*` has the same writers. `llm_calls` is written by the daemon's `phaseLLMLedger` and the direct-insert fallback, and the spool by every process. `agentlog.db` is written by the agents.
  - The hub reads each provider in its own read transaction. A poller commit between the Claude and the Codex reads can give one record with Claude from before the commit and Codex from after it. Each provider's numbers are internally consistent (the status row is one upsert), and the next cycle catches up. Nobody "wins" anything, because nothing is written back.
  - A spend build can see the spool before or after the ledger imports it. The CLI merges the spool in memory exactly as the Mac's Usage tab does, so the phone matches the Mac at the same moment.
- **Replica vs presentation on the phone:** `UsageReplicaModel` is the only reader of the replica's `usage` rows; the views read the model. There is no second writer.

## Guard tests

Found with `grep` for the touched files and functions. Each one is listed with whether it fails and how it is fixed.

| Test | Fails? | Fix |
|------|--------|-----|
| `WatchtowerKit/Tests/WatchtowerSyncTests/SliceKindTests.swift::testRawValuesAreFrozen` | Yes: it pins `allCases`. | Append `"usage"` to the frozen list, which is the intended change. |
| `SliceKindTests::testEveryRawValueDecodes` | No (it covers the new case). | — |
| `internal/hub/transport/cloudkit/canary_test.go:115` (seals every `AllKinds`) | Yes, if `dataKinds` misses `usage`. | Add it to `dataKinds` in the same commit. |
| `internal/hub/wiring_test.go::TestWorkbenchOnlyIsTheSourcesList` | No: it iterates `AllKinds`, and `usage` is not in `WorkbenchOnlyKinds`, so it expects `workbenchOnly(usage) == false`. | — |
| `sources/registry_test.go::TestWorkbenchOnlyPublishesNoCalendarOrTranscripts` (pins the `workbench_only` kind list) | No: the list does not change (D9). | — |
| `internal/hub/slices/change_test.go::TestAChangeMarksEveryDatabaseKind` | Yes: it lists every database kind in `AllKinds` order. | Add `usage` at its position. |
| `sources/registry_test.go::TestWorkbenchOnlyKindsIsTheRestrictedSet` | No: the restricted set does not change. | — |
| `sources/registry_test.go::TestChangeTablesCoverTheDatabaseKinds` | Yes. | Map the three tables to `usage`. |
| `internal/planusage/nocredentials_test.go::TestPlanUsage01_NoClaudeCredentialReader` (PLANUSAGE-01, scans every Swift `Sources` tree) | No, provided the phone names no credential store, token header or usage endpoint. | Nothing to fix; it must stay green. |
| `internal/planusage/poller_test.go::TestPlanUsage02_ChildOutputNeverPersisted` (PLANUSAGE-02) | No: the source publishes `PublicStatus` fields and reason codes only. | — |
| PLANUSAGE-03 (`PlanUsageNoticePolicyTests`) | No: the phone posts no notices. | — |
| `internal/llmusage/leaves_test.go::TestLLMUSAGE01_LeavesRecord` and the other LLMUSAGE-01 guards | No: no new LLM leaf, and the hub execs nothing. | — |
| `cmd` `TestUsageLLM_JSONKeysPinned` | No: `buildUsageLLMReport` is unchanged and only called from one more place. | — |
| POLICY-03 (`internal/hub/hub_test.go::TestPolicy03_*`, `resolve_desktop_test.go::TestPolicy03_*`) | No: they cover `MobileSync = off` stopping the hub and wiping. `usage` is one more `allowed`-only kind, and what `workbench_only` lets out does not change. A new test, `TestWorkbenchOnlyPublishesNoUsage`, pins that `usage` stays out of it. | — |
| `WatchtowerMobile/Tests/AppsViewTests.swift:49-52` (tile routes, titles, icons, tones) | Yes. | Append `.usage`, "Usage", the icon and `.teal`. |
| `WatchtowerMobile/Tests/AppsTabHostedTests.swift:54-57` (the Apps stack's destinations) | Yes, if it lists every route. | Add `.usage` → `ScreenID.usage`. |
| `WatchtowerMobile/Tests/NowWiringTests.swift:621` (`NowTopBlocks.blocks` pinned) | Yes. | `[.relayBanner, .outbox, .backgroundAI, .usage]`. |
| `WatchtowerMobile/Tests/InboxRootLayoutTests.swift` | No: the section order is unchanged, and the line lives inside `.nowTop`. | — |
| `WatchtowerMobile/Tests/InboxTabWiringTests.swift:37` (tab list) | No: no new tab. | — |
| `WatchtowerMobile/Tests/ScreenshotTourTests.swift:165-170` (PNG count) | Yes. | Add the new frames to the index rows. |

## Tasks (plan to follow)

1. Spec and mockup — this document (#2820).
2. Go: the `usage` source, payload, caps, throttle and wiring (`Config`, `wiring.go`, `startGoHubFn`); `AllKinds`/`dataKinds`; the Go tests F3–F6, F10, F11, F14 and a fixture-key test against the Kit fixture (#2821).
3. Kit: `SliceKind.usage`, `UsageSnapshot`, `UsagePresentation`, the shared fixture; tests F1, F2, F6, F7, F9 and F15 (#2822).
4. iPhone: `UsageReplicaModel`, the Inbox line, the Apps tile, `UsageScreen`, DemoSeed and the screenshot tour; tests F8, F12, F13 and F14 and the guard updates (#2823).
5. Docs: `mobile-companion.md` (the new kind), `claude-plan-limits.md` (drop "No iPhone plan slice"), `mdm-policy.md` (`usage` is an `allowed`-only kind that `workbench_only` does not publish), the `docs/features/README.md` summaries, and the user guide's phone page (#2824).

## Out of scope

Forecast lines and history charts (D2), a refresh from the phone (D3), the widget (D5), phone notifications, the per-purpose rows under Watchtower, and per-automation rows.
