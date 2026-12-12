# iPhone plan limits and AI spend — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the hub publishes one `usage` record (Claude/Codex plan limits plus the tower's AI spend for today, 7 days and 30 days), and the iPhone shows it as a line at the top of Inbox, an Apps tile, and a Usage screen.

**Architecture:** a new Go slice source in `internal/hub/slices/sources` reads plan status through `planusage.ReadStatus` and gets spend from a func that `cmd` injects (`buildUsageLLMReport`). It caches the payload for 30 s (half the publisher's full-diff period). The Kit decodes the record and owns all the copy and tone in a pure `UsagePresentation`. The phone reads the replica through a `UsageReplicaModel` (the `CalendarReplicaModel` pattern).

**Tech Stack:** Go 1.26 (hub, `wire`, synctest), Swift (WatchtowerKit, SwiftUI iOS 17, GRDB replica).

**Spec:** `docs/superpowers/specs/2026-12-12-iphone-usage-design.md` (approved in ask #2385; mockup in `docs/design/mockups/iphone-usage/index.html`, approved in ask #2376).

**Umbrella:** `feature/iphone-usage`. Each task runs in its own worktree on a branch cut from the umbrella and is merged into it locally after the full local CI (CLAUDE.md "Inside an umbrella"). There is one PR, umbrella → main.

## Global Constraints

- The kind name is `usage`, with one record `usage-tower`. Payload keys are snake_case, `schema: 1`.
- `usage` is published only under `MobileSync = allowed`; it is never added to `sources.WorkbenchOnlyKinds` (D9).
- Spend total = Watchtower + own automations + chats + workbenches. The Workbenches row is marked ≈; the total carries no mark (D8).
- Tone (D10): orange from 80 % or when a window is projected to be reached before its reset; red at 100 %. The Apps tile subtitle takes the line's tone. A stale provider is untoned.
- Stale = `fetched_at` older than 15 minutes, or the tower is away.
- Read-only: nothing on the phone sends anything to the Mac (D3). Pull-to-refresh re-reads the replica only.
- Caps: at most 20 limits per provider (the rest counted in `limits_more`); `label` and `plan` at most 80 characters, with a `<field>_clipped` flag.
- Throttle: rebuild at most once per 30 s (`MinGap`, `FullDiffEvery/2`; changed from 60 s in Task 1 review — a 60 s gap equal to the full-diff period let a change wait two periods). Tests use a fake clock or synctest, never wall-clock waits.
- No free text from the Mac on the phone: no `last_error`, no error strings, only codes (`spend_error` is a class).
- Copy (exact): "Usage"; "Not on this Mac yet"; "Off by your organization's policy"; "Limits as of HH:mm"; "Plan limits are off on the Mac"; "Spend unavailable on the Mac"; "Counted since d MMM"; "From <tower> · updated N min ago"; segments "Today", "7 days", "30 days"; spend rows "Watchtower", "Your automations", "Chats", "Workbenches".
- Public repo: fixtures use `acme` / `Acme Mac` and made-up numbers only.

## Review Focus

1. **The spend build is slow on a big ledger and runs on every commit's dirty mark.** Expected: one rebuild per minute at most; a commit storm causes no extra builds. → Task 1, `TestUsageSourceThrottlesRebuilds`.
2. **The Mac never fetched plan limits (fresh install, no status row: `ReadStatus` returns nil, nil).** Expected: the provider shows "unavailable" with reason `not_fetched`, not a crash and not an empty card. → Task 1, `TestUsageNoStatusRowIsNotFetched`; Task 2, `testNotFetchedProviderCopy`.
3. **The 7-day or 30-day window is wider than the ledger's history.** Expected: "Counted since d MMM" under the total. → Task 2, `testCountedSinceWhenLedgerIsYounger`.
4. **A limit with no reset yet (`resets_at` null, window not started).** Expected: a bar with no "resets" text, and no tone from the projection. → Task 2, `testLimitWithoutResetHasNoResetText`.
5. **Switching the active Mac while the Usage screen is open.** Expected: the screen redraws from the new hub's record (or its "not on this Mac" state), never the old hub's numbers. → Task 3, `UsageReplicaModelTests.testFollowsActiveHub`.

---

### Task 1: Go — the `usage` source, payload, wiring (#2821)

**Depends on:** none.

**Files:**
- Create: `internal/hub/slices/sources/usage.go`, `internal/hub/slices/sources/usage_test.go`, `internal/hub/slices/sources/testdata/usage_tower.json` (the shared fixture)
- Create: `cmd/hub_usage.go`, `cmd/hub_usage_test.go`
- Modify: `internal/hub/slices/kinds.go` (`KindUsage`, appended last in `AllKinds`)
- Modify: `internal/hub/secure/record.go` (`dataKinds` += `usage`)
- Modify: `internal/hub/slices/sources/registry.go` (`Config` fields; register in the `policy.MobileAllowed` block; `ChangeTables`)
- Modify: `internal/hub/hub.go` (`Options` fields), `internal/hub/wiring.go:291-307` (pass them on)
- Modify: `cmd/sync.go:1640` area (set the two options)
- Modify (guards): `internal/hub/slices/change_test.go` (`TestAChangeMarksEveryDatabaseKind`), `sources/registry_test.go` (`TestChangeTablesCoverTheDatabaseKinds`), `internal/hub/transport/cloudkit/canary_test.go` only if it lists kinds by hand

**Interfaces — Produces:**
```go
// internal/hub/slices/kinds.go
const KindUsage Kind = "usage"

// internal/hub/slices/sources/usage.go
type UsageSpend struct {
    LedgerSince time.Time          // zero = nothing recorded yet
    Periods     []UsageSpendPeriod // "today", "7d", "30d", in that order
}
type UsageSpendPeriod struct {
    Period                       string
    CostUSD                      *float64 // nil = no priced call
    CostIsEstimate, CostIsLowerBound bool
    Tokens, Calls                int64
    Watchtower, OwnAutomations, Chats, Workbenches *float64
}
type UsageOptions struct {
    DB           *db.DB
    PlansEnabled func() (bool, error) // nil = enabled
    Spend        func(ctx context.Context, now time.Time) (UsageSpend, error) // nil = spend_error "unavailable"
    Now          func() time.Time
    MinGap       time.Duration // 0 = FullDiffEvery/2 (30 s)
}
func Usage(o UsageOptions) hubslices.Source

// sources.Config gains:
PlanUsageEnabled func() (bool, error)
UsageSpend       func(ctx context.Context, now time.Time) (UsageSpend, error)

// hub.Options gains the same two fields, passed through in wiring.go.

// cmd/hub_usage.go
func hubUsageSpend(cfg *config.Config) func(context.Context, time.Time) (sources.UsageSpend, error)
func usageSpendPeriod(r usageLLMReport) sources.UsageSpendPeriod
```

**Payload rules** (they extend the spec's sample; the spec's `five_hour`/`seven_day` keys were illustrative):
- `plans[]`: one entry per `planusage.Sources()` provider (`claude`, then `codex`).
  - `state` comes from `PublicStatus.State`: `ok` and `stale` → `ok` (the phone judges staleness from `fetched_at`); `unavailable` → `unavailable`; `error` → `error`; `disabled` → `off`.
  - A nil status → `unavailable` with reason `not_fetched`. A read error → `error` with reason `storage`.
  - `reason` = `PublicStatus.Reason`; `plan` = `PublicStatus.Plan`; `fetched_at` = `PublicStatus.FetchedAt` (null when nil). `LastError` and `Breakdown` are never copied.
- `limits[]`:
  - `key`, `label`, `percent` (rounded to an int) and `resets_at` are copied; `window_mins` = `WindowDurationMinutes` (null when nil).
  - `primary` = key is `session` or `weekly_all`.
  - `projection_state` and `hit_at` are copied only when `Projection.Drawable`; otherwise `""` and null.
- `plans_enabled` = `PlansEnabled()`. An error reads as `true`, because a config read failure is storage, not feature-off. This copies the existing rule of `watchtower usage plans` (`cmd/usage_plans.go:82`). Then `ReadStatus` gets `enabled=true` and the stored numbers stay visible. Reading it as `false` would hide real limits behind a false "Plan limits are off". Test: `TestUsagePlansEnabledErrorReadsAsOn`.
- Plans are still read when `plans_enabled` is false: `ReadStatus` gets `enabled=false` and returns state `disabled` → `off`.
- `spend`: null when `Spend` is nil or fails. `spend_error` is then `unavailable` (nil func) or `failed` (an error); the error text is logged on the Mac, never published.

- [ ] **Step 1: Write the failing tests** in `usage_test.go`, over a real temp DB (`db.Open` on `t.TempDir()`) with `plan_usage_status` rows written through the planusage store helpers the planusage tests use:
  - `TestUsageSourcePayloadMatchesFixture`: a Claude `ok` row (session 42 %, weekly_all 61 %, weekly_scoped:opus 12 %, a drawable `will_hit` projection on session) and a fake `Spend`. The marshalled payload equals `testdata/usage_tower.json` byte for byte; the fixture is written with `-update`. Kind = `usage`; one item, ID `tower`.
  - `TestUsageSpendFailureKeepsPlans` (F4): `Spend` returns an error → `"spend": null`, `"spend_error": "failed"`, and plans are present.
  - `TestUsagePlanReadFailureIsPerProvider` (F5): the Codex table is dropped (`DROP TABLE codex_plan_usage_status`) → Codex `state: error, reason: storage`; Claude and spend are intact.
  - `TestUsagePlansOffStillPublishesSpend` (F6): `PlansEnabled` returns false → `plans_enabled: false`, the provider states are `off`, and spend is present.
  - `TestUsageNoStatusRowIsNotFetched`: empty tables → both providers `unavailable` / `not_fetched`.
  - `TestUsagePlansEnabledErrorReadsAsOn`: `PlansEnabled` returns an error → `plans_enabled: true`, and the stored Claude row is published as `ok`.
  - `TestUsagePayloadIsCapped` (F11): 25 limits and a 120-character label → 20 limits, `limits_more: 5`, and the label is clipped to 80 with `label_clipped: true`.
  - `TestUsageSourceThrottlesRebuilds` (F10): inside `synctest.Test`, with a counting `Spend`, call `Items` 5 times within 59 s → 1 spend call; advance to 61 s and call again → 2.
  - `TestUsageSourceRebuildsAfterRestart` (F3): two source instances over the same DB give equal payloads, and the second builds on its first `Items`.
  - `TestWorkbenchOnlyPublishesNoUsage` (F14, in `registry_test.go`): `registryKinds(t, policy.MobileWorkbenchOnly)` lacks `usage`, and `registryKinds(t, policy.MobileAllowed)` contains it.
- [ ] **Step 2: Run them and see them fail.** `go test ./internal/hub/slices/sources -run 'Usage'` → FAIL (undefined `Usage`).
- [ ] **Step 3: Implement `usage.go`.** Reads go through `readTx`. The cache is a mutex-guarded `{built time.Time; item hubslices.Item}`. Clip with `clip.go`'s helpers, and marshal through `wire.Marshal` with `wire.Time`.
- [ ] **Step 4: Register.**
  - Add `KindUsage` last in `AllKinds`, and `usage` in `dataKinds`.
  - Add `Usage(UsageOptions{DB: c.DB, PlansEnabled: c.PlanUsageEnabled, Spend: c.UsageSpend, Now: now})` inside the `c.Mode == policy.MobileAllowed` block.
  - Add `ChangeTables` entries `"plan_usage_status"`, `"codex_plan_usage_status"`, `"llm_calls"` → `{slices.KindUsage}`. Check the exact table names with `grep -n "CREATE TABLE.*plan_usage\|CREATE TABLE llm_calls" internal/db/schema.sql`, and append to an existing key when a table is already in the map.
  - Update the guard lists (`TestAChangeMarksEveryDatabaseKind`, `TestChangeTablesCoverTheDatabaseKinds`).
- [ ] **Step 5: Wire `cmd`.**
  - `hubUsageSpend` runs `usageLLMSince(p, now)` + `buildUsageLLMReport(cfg, p, since)` for `today`, `7d` and `30d`. `LedgerSince` is parsed from the report's `ledger_since`.
  - `usageSpendPeriod` sets:
    - `Watchtower` = `r.Watchtower.Totals.CostUSD`, `OwnAutomations` = `r.OwnAutomations.Totals.CostUSD`, `Chats` = `r.Chats.CostUSD`, `Workbenches` = `r.Workbenches.Totals.CostUSD`;
    - `CostUSD` = the sum of the non-nil ones (nil when all four are nil);
    - `CostIsLowerBound` = any section's own `CostIsLowerBound` (that is, some call had no price: `noPrice > 0`). A section whose `CostUSD` is nil only because it had no calls adds nothing and sets no flag. The spec's "a null section … sets `cost_is_lower_bound`" is narrowed to this;
    - `CostIsEstimate` = any section's estimate flag;
    - `Tokens` = Input+CacheRead+CacheWrite+Output over `PageTotal` plus `Workbenches.Totals`;
    - `Calls` = `PageTotal.Calls + Workbenches.Totals.Calls`.
  - In `cmd/sync.go`, next to `o.Activity`: `o.PlanUsageEnabled = planUsageEnabled; o.UsageSpend = hubUsageSpend(cfg)`.
- [ ] **Step 6: Test `cmd`.** `cmd/hub_usage_test.go::TestUsageSpendPeriodSumsFourSections`:
  - Sections 1.10 / 0.40 / 1.20 / 0.50 → `CostUSD` 3.20 (compare within 1e-9); the token and call sums match.
  - Chats with 0 calls (`CostUSD` nil, own flag false) → 2.00 and `CostIsLowerBound` **false**.
  - Chats with calls but no price (`CostUSD` nil, own `CostIsLowerBound` true) → 2.00 and `CostIsLowerBound` true.
  - All nil → `CostUSD` nil.
- [ ] **Step 7: Run the inner loop.**
  - `go test ./internal/hub/... ./internal/planusage` → PASS.
  - `go test ./cmd -run 'UsageSpend|UsageLLM|Hub'` → PASS (`TestUsageLLM_JSONKeysPinned` is unchanged).
  - `make lint-diff` → no new issues.
- [ ] **Step 8: Commit.** `feat(hub): usage slice — plan limits and AI spend for the phone (#2819)`

---

### Task 2: Kit — `SliceKind.usage`, `UsageSnapshot`, `UsagePresentation` (#2822)

**Depends on:** Task 1 (the fixture `internal/hub/slices/sources/testdata/usage_tower.json`).

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Sync/SliceRecord.swift` (`case usage = "usage"` after `orchestratorChat`, with a doc comment: "`usage-tower`: plan limits and AI spend; only under `allowed`.")
- Create: `WatchtowerKit/Sources/WatchtowerKit/Models/Usage.swift` (`UsageSnapshot` and its nested types)
- Create: `WatchtowerKit/Sources/WatchtowerKit/Models/UsagePresentation.swift`
- Create: `WatchtowerKit/Tests/WatchtowerKitTests/UsageSnapshotTests.swift`, `UsagePresentationTests.swift`
- Modify (guard): `WatchtowerKit/Tests/WatchtowerSyncTests/SliceKindTests.swift::testRawValuesAreFrozen` (append `"usage"`)

**Interfaces — Produces:**
```swift
public struct UsageSnapshot: Codable, Equatable, Sendable {
    public let schema: Int
    public let generatedAt: Date
    public let plansEnabled: Bool
    public let plans: [Plan]
    public let spend: Spend?
    public let spendError: String
    public struct Plan: Codable, Equatable, Sendable { provider, state, reason, plan: String; planClipped: Bool?; fetchedAt: Date?; limits: [Limit]; limitsMore: Int }
    public struct Limit: Codable, Equatable, Sendable { key, label: String; labelClipped: Bool?; windowMins: Int?; percent: Int; resetsAt: Date?; primary: Bool; projectionState: String; hitAt: Date? }
    public struct Spend: Codable, Equatable, Sendable { ledgerSince: Date?; periods: [Period] }
    public struct Period: Codable, Equatable, Sendable { period: String; costUsd: Double?; costIsEstimate, costIsLowerBound: Bool; tokens, calls: Int; watchtower, ownAutomations, chats, workbenches: Double? }
}

public enum UsageTone: Equatable, Sendable { case normal, warning, critical, stale }

public struct UsageContext: Sendable { public let now: Date; public let towerAway: Bool; public let policyOff: Bool }

public enum UsagePresentation {
    /// nil = no line (no snapshot).
    public static func inboxLine(_ s: UsageSnapshot?, _ c: UsageContext) -> (text: String, tone: UsageTone)?
    public static func tileSubtitle(_ s: UsageSnapshot?, _ c: UsageContext) -> (text: String, tone: UsageTone)
    public static func providerCard(_ p: UsageSnapshot.Plan, _ c: UsageContext) -> UsageProviderCard
    public static func spendCard(_ s: UsageSnapshot, period: String, _ c: UsageContext) -> UsageSpendCard?
    public static func limitTone(_ l: UsageSnapshot.Limit, now: Date) -> UsageTone
}
public struct UsageProviderCard: Equatable, Sendable { title, planLine, statusLine: String?; rows: [UsageLimitRow]; tone: UsageTone }
public struct UsageLimitRow: Equatable, Sendable { label: String; percent: Int; resetText: String?; tone: UsageTone }
public struct UsageSpendCard: Equatable, Sendable { total: String; meta: String; countedSince: String?; rows: [(label: String, value: String)] } // rows in the order Watchtower, Your automations, Chats, Workbenches (≈ prefix)
```
Decode through `RelayCoder.makeDecoder()` (snake_case keys, ISO dates).

**Copy rules (from the mockup, frame 2 "line states"):**
- **Provider parts.**
  - A provider is *shown* when its state is `ok`.
  - It is *stale* when `fetched_at` is more than 15 minutes old or `towerAway`. Staleness is per provider (F2).
  - Fresh Claude → `"Claude 5h N% · week N%"` from `session`/`weekly_all`.
  - Fresh Codex → `"Codex N%"`, from the most restrictive limit: the first at 100 %, else a drawable will_hit, else the highest percent. This matches the mockup's `Codex 18%` and the Mac menu bar. If Claude is not shown or is stale, Codex uses Claude's long form `"Codex 5h N% · week N%"` (F7).
  - A provider with a limit at 100 % → `"<Provider> <window> 100% · resets HH:mm"` for that limit. `<window>` is `5h`, `week`, or `Nh`/`Nd` from `window_mins`. `· resets HH:mm` is left out when `resets_at` is null. Mockup: `"◔ Claude 5h 100% · resets 16:30 · Codex 18%"`.
  - A stale provider → the short form `"<Provider> N%"`, where N is the highest percent of its primary limits, or of all limits when it has no primary one.
  - **Staleness wins over 100 %.** A stale provider always takes the short form, untoned, even when a limit read 100 %, because its reset may already have passed. The 100 % form, its `.critical` tone and the dropped spend part come only from a *fresh* provider at 100 %.
- **Line.** Built as `"◔ " + parts.joined(" · ")`:
  1. Every shown provider is stale → `["Limits as of HH:mm"]` (oldest `fetched_at` among them), then each provider's short form. No spend part. Tone `.stale`. Mockup: `"◔ Limits as of 14:05 · Claude 42% · Codex 18%"`.
  2. Otherwise the provider parts in order: Claude, then Codex. A stale one among fresh ones gets its short form with `" as of HH:mm"`; it is untoned and adds nothing to the line's tone. Then `"today $X.XX"` when spend is present and no provider is at 100 %. The mockup drops spend in the reached state.
  3. No provider shown (plans off, `not_fetched`, `unavailable`, `error`) and spend present → `"◔ AI today $X.XX"`. Mockup frame "Plan limits off on the Mac, or no numbers yet".
  4. No provider shown and no spend → no line.
- **Tone:** the line's tone is the maximum `limitTone` over the shown fresh limits.
  - `.critical` if percent ≥ 100.
  - `.warning` if percent ≥ 80, or `projectionState == "will_hit"` and `hitAt > now` and (`resetsAt == nil` or `hitAt < resetsAt`).
  - Otherwise `.normal`.
- **Tile subtitle**, always the line's tone:
  - At least one fresh provider → `"Claude N% · Codex N%"` over the shown providers, in that order. Claude = max(session, weekly_all); Codex = the most restrictive. A stale one among fresh ones is listed as `"<Provider> N% as of HH:mm"` and adds nothing to the tone, the same rule as the line.
  - Every shown provider stale → `"Limits as of HH:mm"`, `.stale`.
  - No provider shown, `plans_enabled` false → `"Plan limits are off on the Mac"`.
  - No provider shown, plans on → `"AI today $X.XX"` when spend is present, else `"No numbers yet"`.
  - No snapshot → `"Off by your organization's policy"` when `policyOff`, otherwise `"Not on this Mac yet"`, `.normal`.
- **Spend card:**
  - `total` = `"$X.XX"`, with no prefix (D8).
  - `meta` = `"1.2M tokens · 214 calls"`, plus `" · some calls have no price"` when `cost_is_lower_bound`, plus `" · partly estimated"` when `cost_is_estimate`.
  - A null `cost_usd` with calls → total `"—"` and meta `" · no price"`.
  - The rows use the same `$X.XX` format. A null section shows `"—"`. The Workbenches row is prefixed `"≈ "`.

- [ ] **Step 1: Write the failing tests.**
  - `UsageSnapshotTests.testDecodesTheGoFixture`: read `../../../internal/hub/slices/sources/testdata/usage_tower.json` via `#filePath` (the `GoldenRoundTripTests` precedent); assert Claude session 42 % `primary`, `projectionState == "will_hit"`, and the today total 3.20.
  - `UsagePresentationTests`, each with fixed dates:
    - `testLineNormal` → `"◔ Claude 5h 42% · week 61% · Codex 18% · today $3.20"`, `.normal`;
    - `testEightyPercentIsWarning`;
    - `testHundredIsCritical` → `"◔ Claude 5h 100% · resets 16:30 · Codex 18%"`, `.critical`;
    - `testWillHitBeforeResetIsOrange` / `testWillHitAfterResetIsNormal` (F15);
    - `testAwayTowerShowsAsOfUntoned` (F1) → `"◔ Limits as of 14:05 · Claude 42% · Codex 18%"`, `.stale`;
    - `testOneProviderStaleKeepsTheOther` (F2): Claude fetched 2 min ago, Codex fetched 20 min ago → `"◔ Claude 5h 42% · week 61% · Codex 18% as of 13:40 · today $3.20"`; the tone comes from Claude only;
    - `testStaleProviderAfter15Minutes` (F2: 14 min → normal, 16 min → stale);
    - `testPlansOffLine` (F6) → `"◔ AI today $3.20"`;
    - `testAPIKeyClaudeLeftOutOfLine` (F7) → `"◔ Codex 5h 18% · week 33% · today $3.20"`;
    - `testNotFetchedProviderCopy`: both `not_fetched` with spend → line `"◔ AI today $3.20"`, tile `"AI today $3.20"`; the card's status line names "not fetched yet";
    - `testCountedSinceWhenLedgerIsYounger` (30d with `ledgerSince` 2 Dec, now 12 Dec → `"Counted since 2 Dec"`);
    - `testLimitWithoutResetHasNoResetText`;
    - `testTileFollowsLineTone`;
    - `testTilePolicyOffAndOldMac`;
    - `testHundredWithOtherStale`: Claude fresh at 100 %, Codex fetched 20 min ago → `"◔ Claude 5h 100% · resets 16:30 · Codex 18% as of 13:40"`, `.critical`; tile `"Claude 100% · Codex 18% as of 13:40"`, `.critical`;
    - `testStaleHundredIsShortAndUntoned`: Claude stale at 100 %, Codex fresh at 18 % → `"◔ Claude 100% as of 13:40 · Codex 5h 18% · week 33% · today $3.20"`, `.normal`. Codex takes the long form because Claude is not fresh;
    - `testTileWithSnapshotButNoNumbers`: plans off → `"Plan limits are off on the Mac"`; all stale → `"Limits as of HH:mm"`, `.stale`; plans on, nothing fetched, no spend → `"No numbers yet"`;
    - `testLowerBoundAndEstimateShowInMeta`: `cost_is_lower_bound` → meta ends `" · some calls have no price"`; `cost_is_estimate` → `" · partly estimated"`; the total keeps no prefix;
    - `testSpendRowsOrderAndWorkbenchMark` (Workbenches value starts with `"≈ "`; the total has no `≈`).
  - F9 is already covered by `SliceKindTests.testUnknownKindIsStoredButNotSurfaced`; add nothing for it.
- [ ] **Step 2: Run them and see them fail.** `make kit-test FILTER='UsageSnapshotTests|UsagePresentationTests|SliceKindTests'` → FAIL.
- [ ] **Step 3: Implement** the `SliceKind` case, `Usage.swift` and `UsagePresentation.swift`. Format money as `$%.2f` and tokens as `1.2M`/`840K`; the time format follows `CalendarFormat`'s locale handling.
- [ ] **Step 4: Run tests and lint.** The same `make kit-test` filter → PASS; `make lint-swift` (or `swiftlint` on the Kit tree) → clean.
- [ ] **Step 5: Commit.** `feat(kit): usage slice model and presentation (#2819)`

---

### Task 3: iPhone — replica model, Inbox line, Apps tile, Usage screen, demo, shots (#2823)

**Depends on:** Task 2.

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Usage/UsageReplicaModel.swift`, `UsageScreen.swift`, `UsageInboxLine.swift`
- Create: `WatchtowerMobile/Sources/App/DemoSeed+Usage.swift`
- Modify:
  - `App/Hubs/HubSession.swift` (`let usageReplica = UsageReplicaModel()`) and `App/Hubs/HubSession+Inbox.swift` (`usageReplica.start(store: store)`);
  - `App/AppEnvironment.swift` (`var usageReplica: UsageReplicaModel { activeSession.usageReplica }`);
  - `Features/Now/NowSections.swift`: `Block.usage`, `blocks = [.relayBanner, .outbox, .backgroundAI, .usage]`;
  - `Features/Now/NowStackRoute.swift`: `case usage` in `NowStackScreen`, `UsageRoute` resolve, `ScreenID.usage = "screen.usage"`, destination;
  - `App/AppNavigation.swift`: `AppsRoute.usage` after `.settings`;
  - `Features/Apps/AppsModel.swift`, `Features/Apps/AppsView.swift`;
  - `App/DemoSeed.swift:119-126` (`+ (try usageRecords(now: now))`, primary hub only).
- Modify (guards):
  - `Tests/AppsViewTests.swift:49-52`;
  - `Tests/AppsTabHostedTests.swift:54-57`;
  - `Tests/NowWiringTests.swift:621`;
  - `Tests/ScreenshotTourTests.swift:165-170` and the tour itself.
- Create tests: `WatchtowerMobile/Tests/UsageReplicaModelTests.swift`, `UsageScreenHostedTests.swift`

**Interfaces:**
- Consumes: `UsageSnapshot`, `UsagePresentation`, `UsageContext`, `UsageTone` (Task 2); `SliceKind.usage`.
- Produces:
  - `struct UsageRoute: Hashable {}`;
  - `UsageReplicaModel.snapshot: UsageSnapshot?` and `.skippedRecords: Int`;
  - `UsageContext` built from `env.activeSession.heartbeat`: `towerAway` = the heartbeat's existing away/offline rule used by the Inbox freshness line; `policyOff` = `heartbeat?.capabilities?.inbox == InboxCapability.policyOff` (use the existing constant).
- `UsageTone` → `PhoneTone`: normal → `.secondary`, warning → `.orange`, critical → `.red`, stale → `.gray`.

- [ ] **Step 1: Write the failing tests.**
  - `UsageReplicaModelTests`, over an in-memory `ReplicaStore` as in the calendar replica tests:
    - `testNoRecordHidesLine` (F8): snapshot nil, `UsagePresentation.inboxLine` nil;
    - `testUndecodableRecordCounted` (F12): payload `{}` → nil and `skippedRecords == 1`;
    - `testPolicyOffSaysPolicy` (F14): no record and a heartbeat with `inbox: policy_off` → the tile says "Off by your organization's policy";
    - `testFollowsActiveHub` (F13 / Review Focus 5): two `HubSession`s with different records, switch the active one → `env.usageReplica.snapshot` is the second's.
  - `UsageScreenHostedTests`:
    - tapping the Inbox line pushes `ScreenID.usage` on the Inbox stack;
    - tapping the Apps tile pushes `ScreenID.usage` on the Apps stack;
    - the segment control switches the total ($3.20 → 7 days' sample value).
  - Guard updates:
    - `AppsViewTests`: the routes become `[.calendar, .recordings, .macs, .settings, .usage]`, the titles end with "Usage", the icon is `gauge.with.dots.needle.33percent`, the tone is `.teal`;
    - `AppsTabHostedTests`: `.usage` → `ScreenID.usage`;
    - `NowWiringTests:621`: the new blocks list.
- [ ] **Step 2: Run them and see them fail.** `make mobile-test MOBILE_FILTER='UsageReplicaModelTests|UsageScreenHostedTests|AppsViewTests|AppsTabHostedTests|NowWiringTests' MOBILE_DEST='platform=iOS Simulator,name=iPhone 18 Pro,OS=26.4'` (run it in the background) → FAIL.
- [ ] **Step 3: Implement.**
  - `UsageReplicaModel` copies `CalendarReplicaModel`'s `start`/`receive` shape with `ResilientObservation(name: "usage")`. It decodes the single `usage-tower` payload with `RelayCoder.makeDecoder()` and counts failures.
  - **`UsageInboxLine`:** a `NavigationLink(value: UsageRoute())` row in the `.backgroundAI` row's style (`TypeScale.meta`, tone colour). It is drawn only when `inboxLine` is non-nil.
  - **`UsageScreen`:**
    - A `List` with one card per plan (`providerCard`), each card's rows a label, a `ProgressView(value:)` tinted by the tone, and `resetText`.
    - Then a spend section: a `Picker` with `.segmented` style over `today`/`7d`/`30d` (`@State`, default `today`), the total, meta, an optional "Counted since…" line, and the four rows.
    - Then a footer "From <hubName> · updated N min ago".
    - Empty and off states use the Kit copy. `.refreshable {}` only re-reads; it sends nothing.
  - **Apps tile:**
    - `AppsTile(route: .usage, title: "Usage", subtitle: …, systemImage: "gauge.with.dots.needle.33percent", badge: nil, tone: .teal)`, with the subtitle tinted by its tone.
    - `AppsView`'s destination is `UsageScreen().accessibilityIdentifier(ScreenID.usage)`.
- [ ] **Step 4: Demo and shots.**
  - `DemoSeed+Usage.swift`: `usageRecords(now:)` returns the fixture's numbers with `Acme Mac`.
  - Screenshot tour frames: `inbox-usage-line`, `apps-usage-tile`, `usage-screen`, `usage-away`, `usage-api-key`, `usage-plans-off`. Raise the PNG count in `ScreenshotTourTests` by the frames added.
  - Run `make mobile-shots SHOTS_ONLY=usage SHOTS_DIR=<scratchpad>` (in the background) and look at each PNG against the mockup.
- [ ] **Step 5: Run tests and lint.** The Step 2 filter plus `ScreenshotTourTests` → PASS; `make lint-swift` → clean.
- [ ] **Step 6: Commit.** `feat(mobile): usage line in Inbox, Apps tile and Usage screen (#2819)`

---

### Task 4: Docs (#2824)

**Depends on:** Tasks 1–3.

**Files:**
- Modify: `docs/features/mobile-companion.md` (the `usage` kind: payload, `allowed` only, the throttle, the phone surfaces)
- Modify: `docs/features/claude-plan-limits.md` (replace "No iPhone plan slice" with a pointer to the `usage` kind; the phone is read-only)
- Modify: `docs/features/mdm-policy.md` (`usage` is an `allowed`-only kind; `workbench_only` does not publish it)
- Modify: `docs/features/README.md` (the summaries of those three notes)
- Modify: the user guide's phone page under `docs/guide/` (find it with `grep -rln "Apps" docs/guide | grep -i phone`), following `docs/guide/WRITING.md`

- [ ] **Step 1: Edit the docs.**
- [ ] **Step 2: Run the guide checks.** `go test ./docs/guide` → PASS (the 8 KB page cap).
- [ ] **Step 3: Commit.** `docs: iPhone usage — plan limits and AI spend (#2819)`

---

## Gate (controller, before each merge into the umbrella and before the umbrella PR)

- `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (`OS=26.4`), `scripts/leak-check.sh`, and every other job in `.github/workflows/*.yml` run locally. A job that cannot run locally is named in the report.
