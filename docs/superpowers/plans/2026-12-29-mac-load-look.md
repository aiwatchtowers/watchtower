# Mac Load: the New Look, the Bottom Bar and On by Default — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Usage → This Mac reads at a glance (tiles with meters and sparklines, filled charts with their own numbers), CPU, RAM and SSD sit in the bottom bar of the main window behind a switch, and the feature is on for an install that never set the switch.

**Architecture:** No new data. The daemon's two commands (`mac_load.get`, `mac_load.history`) stay as they are. All new numbers and texts are pure functions in `MacLoadPresentation` (Core). `MacLoadModel` gets a third viewer (`.bar`) with its own cadence, an hour read for the sparklines and the kept disk size. The views draw from those. The default flips in two places that must agree: Go's `DefaultMacLoadEnabled` and Swift's `ConfigService`.

**Tech Stack:** Go (`internal/config`, `internal/macload`), Swift (`WatchtowerDesktop`: `WatchtowerCore`, `ViewModels`, `Views`, Swift Charts, the design kit). No migration, no tower interface change, no phone, Kit or Stream Deck change.

**Spec:** [docs/superpowers/specs/2026-12-29-mac-load-look-design.md](../specs/2026-12-29-mac-load-look-design.md) (approved, ask #3360)

**Mockup:** [docs/design/mockups/mac-load-look/](../../design/mockups/mac-load-look/README.md)

Umbrella branch: `feature/mac-load-look`. Each lane works in its own worktree on a branch off the umbrella and is merged into it locally; one PR from the umbrella into `main`.

## Global Constraints

- No `internal/tower/api` change: `make gen-interface-check` must stay green without regenerating.
- No test waits on real time: Swift model tests use the model's test clock, as the existing `MacLoadModelTests` do. No `sleep` or polling loops in Bash.
- No existing guard test is relaxed or renamed, except the one rewrite the spec names (§10: `testTheSwitchSurvivesASaveAndAReloadAndLeavesOtherKeys` → `testTheSwitchIsOnByDefaultAndOffSurvivesASave`). If another test fails in a way the spec's §10 does not name, stop and tell the controller.
- Task scope checks only: Go tasks `go test ./internal/<pkg>` and `make lint-diff`; Swift tasks `make test-swift FILTER=<TestClass>` and `make lint-swift`. The full gate is the controller's.
- A failed command is not re-run without a change: find the cause first.
- New views use the design kit only (tokens, cards, tones); read `docs/design/desktop-style-guide.md` and the "Swift / Desktop conventions" of `docs/review/review-rules.md` first. The views follow the mockup; they add no control it does not show.
- Public repo: made-up numbers only in tests, fixtures and docs; no ids, names, paths or numbers from a live install. Never run a repo-built CLI or app on the installed app's database.
- Commits end with the `Co-Authored-By` line the controller gives.

## Lanes

| Lane | Tasks | Files |
|---|---|---|
| A | 1 | `internal/macload` (a benchmark only) |
| B | 2 | `internal/config`, `ConfigService.swift`, `MacLoadModelTests.swift` (the switch cases only) |
| C | 3 → 4 (4 starts after lanes A and B are merged) | `MacLoadPresentation.swift`, `MacLoadModel.swift`, their tests |
| D | 5 (after 4 is merged) | `MacLoadView.swift` (the tab), tab design shots |
| E | 6 (after 4 is merged) | `StatusBarView.swift`, `MacLoadTrayLine`, `MacLoadSection.swift`, bar and tray design shots |
| F | 7 (after 2 and 6 are merged) | `docs/features`, `docs/guide` |

Lanes D and E both touch `MacLoadView.swift` (the tab and `MacLoadTrayLine` live in it). Task 6 first moves `MacLoadTrayLine` and the viewer modifier into a new file `MacLoadTrayLine.swift` in one commit with no other change, so the two lanes merge without a conflict; Task 5 does not touch those two types.

---

### Task 1: The cost gate for the bar, the daemon's side

Target: sub-target "Task 1". Weight: mechanical. Depends on: none. Covers spec §1 (the failure criterion), §2, §2.1.

**Files:** `internal/macload/commands_test.go` or a new `internal/macload/socket_bench_darwin_test.go`.

- [ ] Add `BenchmarkGetOverSocket`: a `tower.Tower` with the package's commands registered over the real `NewReader()` service, served on a Unix socket in `b.TempDir()` the way `internal/tower/socket.go` serves it; one client connection; each iteration writes one `mac_load.get` request line and reads one answer line. Close the listener and the connection in `b.Cleanup`.
- [ ] The benchmark reports CPU, not wall time: read `syscall.Getrusage(RUSAGE_SELF)` before and after the loop and `b.ReportMetric` the user+system microseconds per call as `cpu-µs/op` (the server and the client are in one process, so this is both sides).
- [ ] Run once: `go test ./internal/macload -run '^$' -bench BenchmarkGetOverSocket -benchmem > <log> 2>&1; echo "exit=$?"`.
- [ ] **Pass:** under 1000 `cpu-µs/op`. Report the number to the controller. If it is over, change nothing else: report it; the controller sets the bar's cadence to 30 s in Task 4's brief.
- [ ] `go test ./internal/macload`, `make lint-diff`. Commit.

### Task 2: On by default

Target: sub-target "Task 2". Weight: mechanical. Depends on: none. Covers spec §3, §8 (the three config rows), §10.

**Files:** `internal/config/defaults.go`, `internal/config/config_test.go`; `WatchtowerDesktop/Sources/Services/ConfigService.swift`; `WatchtowerDesktop/Tests/MacLoadModelTests.swift`.

- [ ] Go, red first: change `TestConfig_MacLoadDefaults` to assert that a config with no `mac_load` block is **on**, that `mac_load: {enabled: false}` is off and `true` is on. Run `go test ./internal/config -run TestConfig_MacLoadDefaults`: fails.
- [ ] `DefaultMacLoadEnabled = true`; fix its comment. The test passes.
- [ ] `go test ./cmd -run MacLoad` once (spec §10: expected green, every case writes the value).
- [ ] Swift, red first: rewrite `testTheSwitchSurvivesASaveAndAReloadAndLeavesOtherKeys` as `testTheSwitchIsOnByDefaultAndOffSurvivesASave`: with no `enabled` key `macLoadEnabled` and `savedMacLoadEnabled` are true; flip to off; `savedMacLoadEnabled` stays true and `hasUnsavedEdits` is true; `save()`; `enabled: false` on disk, the saved value is false; `other: kept`, `custom` and `sync` are kept as before; after `reload()` and in a new `ConfigService` it is off.
- [ ] Add `testAnUnreadableConfigReadsAsOn`: one `ConfigService` over a path with no file and one over a file that is not YAML; both read on, both saved values on.
- [ ] `ConfigService`: `macLoadEnabled` and `savedMacLoadEnabled` start as `true`; `adoptMacLoad` uses `?? true`. Fix the comments. `adoptMacLoad` reads the value by Go's weak rules (`0`, `"false"` are off), so the app and the daemon agree. In `testAnUntouchedSwitchIsNotWritten` the other writer writes `enabled: false`, so the test still proves an unrelated save keeps it.
- [ ] Grep the Desktop sources and tests for other readers that assume off (`savedMacLoadEnabled`, `macLoadEnabled`); a test that builds a `ConfigService` without the key and expects no load line, no tab or no tray line is reported to the controller before it is changed.
- [ ] `make test-swift FILTER='MacLoadModelTests|TrayMenuViewTests'`, `go test ./internal/config`, `make lint-diff`, `make lint-swift`. Commit.

### Task 3: Presentation — levels, period numbers, free space, the bar line, tray columns

Target: sub-target "Task 3". Weight: hard. Depends on: none. Covers spec §4.1, §4.2, §5, §6, §8.

**Files:** `WatchtowerDesktop/Sources/WatchtowerCore/Services/MacLoadPresentation.swift`; `WatchtowerDesktop/Tests/Core/MacLoadPresentationTests.swift` (or where the existing presentation tests are).

Everything here is a pure function; every item gets its test first.

- [ ] `MacLoadLevel` (`normal`, `warning`, `critical`) and `MacLoadPresentation.level`: CPU and disk-used percent are normal below 70, warning from 70, critical from 90; memory takes the level of `mem_pressure` (`normal`, `warning`, `critical`; an unknown or absent value is normal). Test the edges 69, 70, 89, 90.
- [ ] Period numbers for the CPU card and tile: the average of the chart's points; the peak and its time (hour, day, week: the highest point; year: the highest `cpu_peak`, shown without a date); nil when there are no points. The tile's second line `average 31% · peak 88%`.
- [ ] Memory tile second line `swap 2 GB · pressure normal` (no swap part when swap is zero or absent); disk tile second line `78% used of 994 GB`.
- [ ] The free-space series: `disk_total × (1 − disk_used_percent / 100)` per point, with a y-range fitted to the data (rounded out to a whole step, never a zero-height range); the header `free, 212 GB` and the change over the period (`−9 GB`, `+2 GB`, nothing for under 1 GB or under 1.5 steps of the history's rounding, which is 0.1% of the disk). With no disk size: nil, and the caller keeps today's used-percent series on 0–100.
- [ ] The sparkline series for the three tiles from hour points (CPU percent, used memory, free space or used percent); empty input gives no series.
- [ ] `MacLoadBarLine` (`Equatable`, `Sendable`): three items, each a caption, a whole percent or nil, a fill 0–1 and a level; plus the VoiceOver sentence `This Mac's load: CPU 34%, memory 64%, disk 78% used`. `barLine(saved:bar:live:)`: nil when the saved switch is off, when the bar switch is off, or when the live state is an answer with `enabled == false`; the line with `–`, empty meters and normal level for the waiting and no-answer states; an absent number gives `–` for that item only. Two reads whose numbers round to the same whole percents give equal lines.
- [ ] Tray columns: `CPU 34%`, `RAM 41 of 64 GB` with the optional second line `swap 2 GB`, `SSD 212 GB free`, each with a fill and a level. Nothing is removed: `trayCPU` and `trayMemory` and their existing assertions stay as they are; the columns reuse them (`trayMemory` is the RAM column's VoiceOver and help text), and the new column cases are added beside them.
- [ ] The chart card headers that are not numbers of the period: Memory `of 64 GB` (installed memory; absent when it was never read) and the Disk speed unit (`KB/s`, `MB/s`, picked by the highest point of the period, the same for both lines).
- [ ] The value under the pointer: `MacLoadChartData.pointer(_ card:diskTotal:)` and its `value(at:)` give the time and text of the step that contains the date (`at <= date < at + step`) for each card (CPU percent, memory used and swap, whole free gigabytes or used percent, read and write speed); nil with no points, before the first point, after the last step and inside a gap, a single missing step included (changed in Task 5's review: the line is broken there too).
- [ ] `make test-swift FILTER=MacLoadPresentationTests`, `make lint-swift`. Commit.

### Task 4: Model — the bar viewer and its cadence, the hour read, the kept disk size

Target: sub-target "Task 4". Weight: hard. Depends on: Task 1 (its number sets the bar's cadence), Task 2 (both edit `MacLoadModelTests.swift`; Task 2 is merged into the umbrella first), Task 3. Covers spec §2.1, §4.3, §5, §8.

**Files:** `WatchtowerDesktop/Sources/ViewModels/MacLoadModel.swift`; `WatchtowerDesktop/Tests/MacLoadModelTests.swift`.

- [ ] Tests first, on the test clock:
  - a `.bar` viewer alone makes exactly one `mac_load.get` per 5 s (30 s if the controller's brief says Task 1 failed) and never a history read;
  - `.bar` together with `.tab` or `.tray`: one request per 2 s, not two loops;
  - the last `.tab`/`.tray` viewer leaves while `.bar` stays: the cadence goes back to 5 s; `.bar` leaves last: nothing is asked;
  - a `.bar` viewer gets the no-answer state when the daemon does not answer in the answer limit, and numbers again on the next answer;
  - the saved switch going off (`setSaved(on: false)`, told by `AppState`) with a `.bar` viewer keeps nothing, and nothing is asked until it is on again;
  - the bar line: N reads with the same whole numbers give zero observation changes of the model's `barLine` (count with `withObservationTracking`), one changed whole number gives one;
  - with the tab on screen and a period other than hour, the hour history is read on the same tick as the period's; with the period hour it is one read, not two; the hour read fails and the period's succeeds: no sparkline data, charts present;
  - the disk size from a live answer is kept after a later answer without it, as installed memory is.
- [ ] Add the `.bar` viewer and the cadence rule (the shortest cadence of the viewers present). One loop, as today.
- [ ] The model publishes `barLine` as a stored value that is assigned only when it differs: `MacLoadPresentation.barLine(saved:bar:live:)` over the saved switch and the live state, with `bar: true`. **The model does not know the bar switch.** The switch is applied by the view (Task 6), so flipping it needs no read and no recompute in the model.
- [ ] The hour read for the sparklines and the kept disk size.
- [ ] `make test-swift FILTER='MacLoadModelTests|MacLoadConnectionTests'`, `make lint-swift`. Commit.

### Task 5: Usage → This Mac — tiles and chart cards

Target: sub-target "Task 5". Weight: hard. Depends on: Tasks 3, 4. Covers spec §4.

**Files:** `WatchtowerDesktop/Sources/Views/Usage/MacLoadView.swift` (`MacLoadView`, `MacLoadContent`, `MacLoadChartList` only); `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+MacLoad.swift`.

- [ ] Tiles: the big number as today, the second line, a meter coloured by `level`, a sparkline of the last hour (absent with no hour points; the CPU second line absent with no charts).
- [ ] Charts: four cards in a two-column grid, one column when narrow, about twice today's height, the area filled under the line. Headers per spec §4.2. Disk space draws free gigabytes on the fitted range, or used percent on 0–100 when the presentation gives no free series.
- [ ] Under the pointer: a rule and the value with its time through `chartXSelection`; nothing without a pointer. The text and the picked point come from `MacLoadChartData.pointer(_ card:diskTotal:)` (Task 3, tested there); the card takes the selected date as a parameter so a design shot can set it: add `mac-load-tab-pointer` with a fixed selected date and look at it.
- [ ] Unchanged and checked by the existing shots: the period picker, the sleep gap, the texts for no history, no service and a failed read.
- [ ] Update the fixtures of `mac-load-tab*`; add a fixture with a year of points and one with no disk size. `make desktop-shots DESKTOP_SHOTS=<dir>` and look at every `mac-load-tab*` picture against the mockup, in light and dark.
- [ ] `make test-swift FILTER='DesignShotsTests|MacLoadPresentationTests'`, `make lint-swift`. Commit.

### Task 6: The bottom bar, the tray popup, the Settings switch, the app's cost

Target: sub-target "Task 6". Weight: hard. Depends on: Tasks 3, 4. Covers spec §2.1 (the app's measurement), §5, §6, §7.

**Files:** new `WatchtowerDesktop/Sources/Views/Usage/MacLoadTrayLine.swift` (moved out of `MacLoadView.swift`), `WatchtowerDesktop/Sources/Views/StatusBarView.swift`, `WatchtowerDesktop/Sources/Views/Settings/MacLoadSection.swift`; design shot fixtures; a small test file for the default of the bar switch.

- [ ] First commit, a move only: `MacLoadTrayLine` and the `macLoadViewer` modifier go to `MacLoadTrayLine.swift`.
- [ ] Bar: a group left of the plan limits with its own divider. Three items with a small meter; a warning or critical item colours its text too. One button for VoiceOver with the line's sentence; a click calls `AppState.openMacLoad`.
- [ ] Who shows and who asks, kept apart so a hidden group can come back:
  - the group is drawn when `@AppStorage("macLoad.showInStatusBar")` is on **and** the model's `barLine` is not nil; SwiftUI redraws on the flip, so the switch applies at once and the group shows the model's current line. That line is never old numbers: the model already forgets the live state when its last viewer leaves (`disappear`: `live = .waiting`, "the next viewer never sees old numbers") and reads at once when a viewer arrives (`appear`), and `barLine` follows the live state. So with the bar switch off and no tab or popup open the line is `–`; on the flip the group shows `–` until the read made at that moment answers (not until the next 5 s or 30 s tick). While a tab or the popup is open the model is reading every 2 s, and the line is fresh;
  - the `.bar` viewer hangs on `StatusBarView` itself, not on the group, and is active while the saved load switch is on **and** the bar switch is on (`macLoadViewer` gets an `active` flag). So while the daemon says `enabled: false` the group is hidden but the model still asks every 5 s, and the group appears when the daemon turns the feature on. With the bar switch off nothing is asked for the bar.
- [ ] Tests for the switch (a `UserDefaults` suite of the test's own, injected with `.defaultAppStorage`; never the real defaults):
  - the bar's group hosted in an `NSHostingView` with a line: flip the key off, the group's button is gone from the accessibility tree; flip it on, it is back, with no model read in between;
  - model, on the test clock: an answered `.bar` viewer goes inactive with no other viewer: nothing more is asked and `barLine` is the `–` line, not the old percents; active again: a read is made at once, without advancing the clock, and its answer gives numbers; `barLine` was not nil in between;
  - the same with the `.tab` viewer present: the reads go on every 2 s and `barLine` keeps fresh numbers while the bar viewer is inactive;
  - the daemon answers `enabled: false`, then with numbers: `barLine` goes nil, the `.bar` viewer keeps asking, `barLine` comes back.
- [ ] Tray popup: three columns with meters from the presentation's tray columns; `swap …` as a small second line under RAM when present; the click and the no-service text as today.
- [ ] Settings: `Show it in the bottom bar` with its caption under `Show this Mac's load`; `@AppStorage("macLoad.showInStatusBar")`; applied at once; disabled while the **saved** value of the first switch is off.
- [ ] Shots: `mac-load-bar`, `mac-load-bar-busy`, `mac-load-bar-no-service`, the updated `mac-load-tray*` and `mac-load-settings`. Look at each against the mockup.
- [ ] The app's cost (spec §2.1). Build a debug app and run it on a scratch workspace, never the installed app's database. With the main window on screen, read the process's CPU time (`ps -o cputime= -p <pid>`) at the start and after 10 minutes, once with the bar switch on and once with it off; the 10-minute wait is one background command that the harness reports when it ends, not a `sleep` in a turn. **Pass:** the difference is under 0.6 s. Report both numbers.
  - **Precondition, or the run does not count:** a daemon built from this branch serves the scratch workspace with `mac_load.enabled` on, and during the "on" run the bar shows numbers that change (take one `make desktop-shots`-style picture or an accessibility read of the group at the start and at the end; both have percents, not `–`). A run with dashes proves nothing and is treated as "cannot be run".
  - Pass: the bar switch defaults to on.
  - Fail: the cadence goes to 30 s (Task 4's constant and its test) and the measurement is repeated once.
  - Fail again at 30 s: the bar switch defaults to **off**; the cadence stays 30 s. The spec's §2.1 and Decisions now name this case (it was only the "alternative" there); it is the session's choice, open to the owner.
  - The build or the daemon cannot be run on a scratch workspace: the bar switch defaults to **off**.
  - In every case but a first-time pass the implementer reports the numbers and the case to the controller, and **the controller tells the owner**: a `record_decision` with the case and the numbers, and one line in the session's final report and the PR description ("the bar reads every 30 s" or "the bar is off by default, because …").
- [ ] A test for the default the task ships with (an empty defaults suite reads the bar switch as on, or as off in the third case).
- [ ] `make test-swift FILTER='DesignShotsTests|MacLoadModelTests|MacLoadPresentationTests'`, `make lint-swift`. Commit.

### Task 7: Docs

Target: sub-target "Task 7". Weight: mechanical. Depends on: Tasks 2, 6. Covers spec §3, §5, §7.

**Files:** `docs/features/mac-load.md`, `docs/features/README.md`; `docs/guide/features/mac-load.md`, `stream-deck.md`, `menu-bar-and-updates.md`, `iphone.md`; `docs/guide/concepts/how-watchtower-works.md`, `concepts/features-on-and-off.md`, `docs/guide/reference/settings.md`.

- [ ] Read `docs/guide/WRITING.md` first.
- [ ] Feature note: line 3 ("Off by default…") and the switch section say on by default and who stays off; the app section describes the tiles, the cards, the bar group with its show rule and cadence, the tray columns and the second switch (`macLoad.showInStatusBar`, its shipped default); the measured numbers from Tasks 1 and 6, or the sentence that the app's side is bounded by tests only. The README summary line follows.
- [ ] Guide page `mac-load.md`: on by default and how to turn it off; the bottom bar and its switch; the Stream Deck keys need plugin 0.5.0.0 or newer, installed by hand. Keep the page under the size cap.
- [ ] The three pages that say "off by default" (`how-watchtower-works.md`, `features-on-and-off.md`, `reference/settings.md`, which also lists the new switch) and the mentions in `stream-deck.md`, `menu-bar-and-updates.md`, `iphone.md`.
- [ ] `go test ./docs/guide`, `scripts/leak-check.sh` over the commit. Commit.

## Gate

Run once by the controller on the umbrella before its PR: `make test`, `go test ./cmd/... -timeout 20m`, `make test-swift`, `make lint-all` (includes `make gen-interface-check`), `go test ./docs/guide`, `scripts/leak-check.sh`, and every other job of `.github/workflows/*.yml` by its own command; a job that cannot run locally is named in the report. No phone change, so no `make mobile-test`.

## Spec coverage

| Spec | Task | Test |
|---|---|---|
| §1 failure criterion, §2.1 daemon side | 1 | `BenchmarkGetOverSocket` |
| §2.1 app side bounded | 3, 4 | equal bar lines; cadence and observation-count cases of `MacLoadModelTests` |
| §2.1 app measured, the default it ships with | 6 | the process CPU measurement; the bar-switch default test |
| §3, §8 config rows | 2 | `TestConfig_MacLoadDefaults`, `testTheSwitchIsOnByDefaultAndOffSurvivesASave`, `testAnUnreadableConfigReadsAsOn` |
| §4.1, §4.2 numbers | 3 | `MacLoadPresentationTests` |
| §4.3 hour read | 4 | `MacLoadModelTests` |
| §4 views | 5 | `mac-load-tab*` shots |
| §5 show rule and states | 3, 4, 6 | `barLine` cases; `.bar` viewer cases; `mac-load-bar*` shots |
| §6 tray | 3, 6 | tray column cases; `mac-load-tray*` shots |
| §7 switch, applied at once | 6 | the hosted-group flip test; the viewer active/inactive case; `mac-load-settings` shot; the default test |
| §4.2 pointer value, card headers | 3, 5 | `pointer(...).value(at:)` and header cases; `mac-load-tab-pointer` shot |
| §8 remaining rows | 3, 4 | as named in the spec's table |
| §9 writers | 2, 6 | one writer each; no new shared data |
| §10 guards | 2, 3, 5 | the named tests |
| Docs | 7 | `go test ./docs/guide` |
