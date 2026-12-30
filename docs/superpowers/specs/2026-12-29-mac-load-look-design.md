# Mac load: the new look, the bottom bar and on by default

**Status:** built (PR #1384); the bar switch ships on — the app's cost was measured and passed (§2.1)
**Target:** #3905
**Mockup:** [`docs/design/mockups/mac-load-look/`](../../design/mockups/mac-load-look/README.md) (approved by the owner in the session)
**Builds on:** [`2026-12-27-mac-load-design.md`](2026-12-27-mac-load-design.md), feature note [`docs/features/mac-load.md`](../../features/mac-load.md)

## 1. What and why

The first version shows the Mac's load as plain text and four thin lines, and it is off until the owner finds the switch. The owner's verdict: it looks poor, there is nothing to see in the charts, and the numbers should be in sight in the main window.

**Goals**

- Usage → This Mac reads at a glance: tiles with meters and a sparkline, filled charts with their own numbers, a value under the pointer.
- CPU, RAM and SSD sit in the bottom bar of the main window, and the owner can hide them.
- The feature is on for an install that never set the switch.

**Not in this change:** what is measured, the history files, the tower commands, the iPhone section, the Stream Deck keys, alerts, a list of processes.

**It would be a failure if** the bar's numbers made the app or the daemon busier in a way the owner can notice, or if an owner who turned the feature off got it back on.

## 2. Cost, measured

- One read of all counters in the daemon: 70 µs (`BenchmarkRead`, `internal/macload`, Apple M3 Max). The daemon reads once a minute; a viewer asks every 2 s.
- **Not measured when this was written (the result is in §2.1):** the app's side of the bar, which is new: a request to the daemon and a redraw while the main window is on screen. Before this change a request was made only while the tab or the popup was open. The session could not measure it on the owner's running daemon. Task 1 measures it and is a gate (§2.1).
- History on disk: a minute line is about 155 bytes, 1440 a day, kept 7 days (under 2 MB); an hour line is about 170 bytes, 8760 a year (about 1.5 MB a year, at most two yearly files). The ceiling is about 5 MB. The Year period stays.

### 2.1 The cost gate for the bar

The bar is built so that it costs little, and task 1 proves it before the rest is built:

- The bar alone asks every **5 s**. With the tab or the popup on screen the model asks every 2 s, as today, and the bar takes those numbers.
- The bar draws from one `Equatable` value of whole percents and levels (`MacLoadBarLine`). A read that gives the same whole numbers changes nothing on screen.
- **Measured in task 1, the daemon's side:** `BenchmarkGetOverSocket` in `internal/macload` (a tower socket, the real reader, one connection). **Pass:** under 1 ms of CPU per call, daemon and a Go caller together, which is under 0.02% of one core at one call in 5 s. This benchmark does not see the Swift client or SwiftUI.
- **Bounded by tests, the app's side** (tasks 3 and 4): on the test clock a `.bar` viewer alone makes exactly one request per 5 s; N reads with the same whole numbers give zero observation changes of the bar line (`withObservationTracking` count), so SwiftUI has nothing to redraw.
- **Measured in task 6, the app itself:** a debug build of the app on a scratch workspace (never the installed app's database), main window on screen for 10 minutes, the process's CPU time with the bar switch on and with it off. **Pass:** the difference is under 0.6 s of CPU in 10 minutes (0.1% of one core). The two numbers go into the report and the feature note. If the session cannot run this build, the bar is not shipped on unproven: the bar switch (`macLoad.showInStatusBar`) then defaults to **off**, the report names the check as not run, and the feature note says the app's side is bounded by tests only. The load switch itself stays on by default: its cost is the daemon's, measured in §2 and task 1. Task 6 has a test for the default it ships with.
- **The result (review round 25):** 0.42 to 0.53 s of CPU for the bar's 10 minutes over seven rounds, median 0.49 s (120 reads a round, each with a redraw, all three numbers changing on every read; `MacLoadBarBenchmarkTests`, `WT_BENCH=1`, a debug build on a Mac under a load average of 37). Every round is a pass, so the bar switch ships **on**; the margin is small. The run was not the one described above: the Mac's screen was locked, and a covered window asks nothing. The test hosts the real `StatusBarView`, model and tower client over a stub daemon and a stub window that reports itself visible, and counts the whole test process's CPU. It leaves out the socket's system calls (task 1's number) and the window server's compositing.
- **If either measurement fails:** the bar's cadence goes to 30 s, numbers in the bar are then up to 30 s old, and the owner is told in the report. This fallback is the session's choice (see Decisions).
- **If the app's measurement fails again at 30 s:** the bar switch ships off by default (the load switch stays on), the cadence stays 30 s, and the owner is told in the report.

## 3. On by default

- Go: `DefaultMacLoadEnabled = true` (`internal/config/defaults.go`).
- Swift: `ConfigService.adoptMacLoad` reads an absent `mac_load.enabled` as `true`, and the two properties start as `true`, so a `config.yaml` that is missing or does not parse (where `adoptMacLoad` is never reached) also reads as on, as Go's default does.
- The two defaults must agree: the daemon and the app read the same file and neither writes the default into it.

Who gets what:

| `mac_load.enabled` in `config.yaml` | Before | After |
|---|---|---|
| absent (never touched) | off | **on** |
| `true` | on | on |
| `false` (the owner turned it off after turning it on) | off | off |

The app writes the key only on **Save** and only when the switch differs from the saved value, so an absent key means the owner never changed it. Turning it off writes `false`, as today.

Consequences the owner sees without touching anything, after the update: the This Mac tab, the tray popup's load line and the bottom bar's indicator. The iPhone's section shows too, on a phone app that has it. The Stream Deck's three keys show only with plugin 0.5.0.0 or newer, and the plugin is installed by hand (`docs/features/stream-deck.md`): an older plugin has no such keys, whatever the switch says. The guide page says so (task 7).

A host that is not a Mac (`reader_other.go`) answers `ErrUnsupported` on every read, as today when the switch is on there; this change adds no new path for it.

## 4. Usage → This Mac

All of it is `MacLoadView.swift` and `MacLoadPresentation.swift`; the data comes from the two commands that exist.

### 4.1 Tiles

Each tile: the big number (as today), a second line, a meter, and a sparkline of the last hour.

| Tile | Second line | Meter | Sparkline |
|---|---|---|---|
| CPU | `average 31% · peak 88%` of the picked period | CPU percent | CPU, last hour |
| Memory | `swap 2 GB · pressure normal` | used of installed | used memory, last hour |
| Disk | `78% used of 994 GB` | used percent | free space, last hour |

- The second line of CPU is absent while the picked period has no charts.
- The sparkline is absent while the hour has no points.
- **Meter colours** (one function, `MacLoadPresentation.level`): CPU and disk are normal below 70%, warning from 70%, critical from 90%; memory takes the level of `mem_pressure` (`normal`, `warning`, `critical`), not of its share. These are the Stream Deck's rules.

### 4.2 Charts

Four cards in a two-column grid (one column when the window is narrow), each about twice today's height, the line filled under.

| Card | Header | Drawn |
|---|---|---|
| CPU | average, and the peak with its time (over a year: the peak alone, a year's step is about two days) | percent, 0–100 |
| Memory | legend `used`, `swap`; `of 64 GB` | bytes, 0 to installed memory (as today) |
| Disk space | `free, 212 GB`; the change over the period | **free gigabytes on a scale that fits the data** |
| Disk speed | legend `read`, `write`; unit | bytes per second (as today) |

- **Peak.** Hour, day and week: the highest point of the chart (a point is the average of its step). Year: the highest `cpu_peak`.
- **Free gigabytes** are `disk_total × (1 − disk_used_percent / 100)`. `disk_total` comes from the live numbers; the model keeps the last one, as it keeps installed memory. With no size ever read, the card draws used percent on 0–100 as today.
- **Under the pointer:** a vertical rule and the value with its time (`chartXSelection`). No pointer, no rule.
- Unchanged: the period picker, the gap for a time when the Mac slept, the texts for no history, no service and a failed read, the times under the charts.

### 4.3 The last hour for the sparklines

The model reads the `hour` history too, on the same loop and timer as the picked period's charts (once a minute, only while the tab is on screen). When the picked period is `hour`, it is the same read (`sharedHistory` joins them).

## 5. The bottom bar

`StatusBarView`: a new group left of the plan limits line, with its own divider.

```
CPU ▮ 34%   RAM ▮ 64%   SSD ▮ 78%
```

- Three labels, each with a small meter and a percent: CPU busy, memory used of installed, disk used. Colours by `MacLoadPresentation.level` (§4.1); a warning or critical item also takes the colour for its text.
- A click opens Usage → This Mac (`AppState.openMacLoad`). VoiceOver reads it as one button: "This Mac's load: CPU 34%, memory 64%, disk 78% used".
- **Shown when** the saved switch is on **and** the bar switch (§7) is on, **unless** the daemon's last answer says `enabled: false`. One rule, one function: `MacLoadPresentation.barLine(saved:bar:live:)` answers nil for hidden.
- **A narrow window** (added in Task 6's review): when the bar's other items and the group do not fit in one line, the group is left out whole and stops asking; the other items lay out as before the feature. It returns, with an immediate read, when the window is wide enough. This is layout, not the rule above: `StatusBarView` picks between the bar with the group and the bar without it (`ViewThatFits`). Tests: `testANarrowWindowHidesTheGroupAndAsksNothing`, `testTheGroupIsAsWideForDashesAsForAnyNumber`.
- **Before the first answer and while the daemon does not answer** the group is shown with `–` for each number, empty meters and no colour. So the group does not blink at launch, and the bar's other items do not jump when the daemon stops and starts. The mockup shows this state.
- The bar is a third viewer of `MacLoadModel` (`.bar`), counted through the existing `macLoadViewer` modifier, so it asks only while its window is on screen. Cadence: §2.1. It never starts the charts.

## 6. The tray popup

`MacLoadTrayLine`: the text line becomes three columns, each a caption, the number and a meter: `CPU 34%`, `RAM 41 of 64 GB`, `SSD 212 GB free`. Swap stays in sight as today: when there is swap, the RAM column has a second small line, `swap 2 GB`. The click and the no-service text stay.

## 7. Settings

`MacLoadSection`:

- `Show this Mac's load`: as today (config, applied on **Save**), now on by default.
- New: `Show it in the bottom bar`, caption `CPU, RAM and SSD at the bottom of the window, when it is wide enough.` Stored in the app's preferences (`UserDefaults`, key `macLoad.showInStatusBar`, default on; off if the app's cost could not be measured, §2.1 — it was measured and passed, so it ships on), applied at once, with no **Save**. It is disabled while the **saved** value of the first switch is off: an unsaved flip of the first switch changes nothing yet, here as on every screen.

The two switches differ on purpose: the first one changes what the daemon does and goes through the config file and **Save** like the rest of the page; the second one only hides a view.

It is a preference of this app's window, not of the daemon, so it is not in `config.yaml`.

## 8. Failures

| Path | What happens | What the owner sees | Test |
|---|---|---|---|
| The app has just started, no answer yet (bar) | `live` is `.waiting` | The group is there with `–`, then numbers; no blink | `MacLoadPresentationTests` (`barLine` for `.waiting`) |
| The daemon is stopped or does not answer in 4 s (bar) | `live` is `.noAnswer` | The group stays, each number is `–`, meters empty, no colour | `MacLoadPresentationTests` (`barLine` for `.noAnswer`); `MacLoadModelTests` (a `.bar` viewer gets `.noAnswer`) |
| The daemon starts again | The next read answers (within 5 s for the bar alone, 2 s with the tab or the popup) | Numbers return; nothing to restart | `MacLoadModelTests` (no answer, then an answer) |
| The switch is turned off while the bar shows | Saved value changes; the model is dropped as today | The group leaves the bar at once | `MacLoadModelTests` (drop keeps nothing); bar visibility rule in `MacLoadPresentationTests` |
| The app's switch is on, the daemon says `enabled: false` (old daemon binary still running, or the config did not load there) | Answer without numbers | The group is hidden; the tab shows what it shows today for this answer | `MacLoadPresentationTests` (`barLine` is nil for `enabled == false`) |
| One number could not be read | That field is absent | That item shows `–` with an empty meter; the others show | `MacLoadPresentationTests` |
| The hour read fails, the picked period's read succeeds | Sparklines have no data | No sparklines; the charts show | `MacLoadModelTests` |
| The picked period's read fails | As today (`historyFailed`) | As today; the CPU tile has no second line | `MacLoadModelTests` (existing) |
| The window goes off screen or closes | The viewer count drops | Nothing is asked for a hidden window | `MacLoadModelTests` (viewer counting with `.bar`) |
| The app quits mid-read | Nothing is written by a read | Nothing to recover | none needed: reads only |
| `config.yaml` has no `mac_load` block | Both sides read `true` | The feature is on | `TestConfig_MacLoadDefaults` (Go); `MacLoadModelTests.testTheSwitchIsOnByDefaultAndOffSurvivesASave` (Swift) |
| `config.yaml` says `false` | Both sides read `false` | Off, as the owner left it | the same two tests |
| `config.yaml` is missing or does not parse (app side) | `adoptMacLoad` is not reached; the properties keep their start value `true` | On, as on the Go side's default | `MacLoadModelTests.testAnUnreadableConfigReadsAsOn` (new) |
| Only the bar is on screen | The model asks every 5 s; with the tab or the popup, every 2 s | Numbers at most 5 s old | `MacLoadModelTests` (cadence by viewers, on the test clock) |

## 9. Writers

| Data | Writers | Race |
|---|---|---|
| `mac_load.enabled` in `config.yaml` | Only the app's `ConfigService`, on **Save**, when the switch changed | None: one writer. The daemon only reads, and follows the file within a minute |
| `macLoad.showInStatusBar` in `UserDefaults` | Only the new toggle | None: one writer, one process |
| History files | Only the daemon | Not touched by this change |
| `MacLoadModel` state | The model's own tasks on the main actor | The existing rule holds: one pending read per kind (`pendingGet`, `pendingHistory`), a later viewer joins it |

## 10. Guard tests and other checks that read what changes

| Test or check | Fails? | Fix |
|---|---|---|
| `internal/config` `TestConfig_MacLoadDefaults` | **Yes**: asserts an absent block is off | Assert on for an absent block, and off for an explicit `false` |
| `cmd/mac_load_daemon_test.go` | **Yes**: `TestSyncDaemon_TowerAnswersMacLoad` writes no `mac_load` key and expects `{"enabled": false}` | The test writes `mac_load: enabled: false` into its config; its assertions do not change. Run `go test ./cmd -run MacLoad` once |
| `internal/hub/...` mac load tests | No: they inject the service | Run the touched packages once |
| `MacLoadPresentationTests` | **Yes** where tray text helpers change | Update with the new helpers; add level, bar and stats cases |
| `MacLoadModelTests.testTheSwitchSurvivesASaveAndAReloadAndLeavesOtherKeys` | **Yes**: three assertions (`macLoadEnabled` is false "off by default", `savedMacLoadEnabled` is false after the flip, `hasUnsavedEdits`) | Rewritten as `testTheSwitchIsOnByDefaultAndOffSurvivesASave`: on with no key, flip to off, the saved value stays on until Save, then `enabled: false` on disk and after a reload; the other keys are kept as before |
| `MacLoadModelTests.testAnUntouchedSwitchIsNotWritten` | No, but it stops proving its second half: the other writer wrote `enabled: true`, which is now the default | The other writer writes `enabled: false`; the test asserts `false` on disk after an unrelated save and in both properties |
| `MacLoadConnectionTests.testItAsksForTheNumbersAndThePickedPeriod` | Yes: it compares the exact list of commands, and the tab now also reads the hour (§4.3) | The list gains the hour read; nothing else in the test changes |
| The other cases of `MacLoadModelTests`, `MacLoadConnectionTests` | No | Add `.bar`, cadence and hour cases |
| `NotificationRouteTests` | No: it only lists `mac_load` among the push types that route somewhere | None |
| `DesignShotsTests` / `DesignShotFixtures+MacLoad.swift` | Compile break if view inits change | Update fixtures; add `mac-load-bar`, `mac-load-bar-busy`, `mac-load-bar-no-service` |
| `TrayMenuViewTests` | No: no load cases | None |
| `go test ./docs/guide` (page size cap, front matter) | Only if the page grows past the cap | Keep `docs/guide/features/mac-load.md` under it |
| `make gen-interface-check` | No: no `internal/tower/api` change | None |
| `streamdeck` tests, Kit tests | No: nothing there changes | None |
| `docs/inventory` | No entry covers Mac load or the bottom bar | None |
| `make lint-swift` (design kit rules) | New views must pass | Use kit tokens, cards and tones only |

## 11. Tasks

| # | Task | Weight | Depends on | Covers |
|---|---|---|---|---|
| 1 | Cost gate: `BenchmarkGetOverSocket`, its number in the report and in the feature note; the fallback cadence if it fails | mechanical | none | §1 (the failure criterion), §2, §2.1 |
| 2 | Default on: Go default, Swift default and start values, the Go test, the rewritten and the new Swift test | mechanical | none | §3, §8 |
| 3 | Presentation: `level`, period stats (average, peak, change), free-space series, `barLine` and tray texts; Core tests | hard | none | §4.1, §4.2, §5, §6, §8 |
| 4 | Model: `.bar` viewer and its cadence, hour read for sparklines, kept disk size; model tests | hard | 1, 3 | §2.1, §4.3, §5, §8 |
| 5 | This Mac tab: tiles, chart cards, pointer value; design shots | hard | 3, 4 | §4 |
| 6 | Bottom bar group, tray line, Settings toggle; design shots; the app's CPU with the bar on and off (§2.1) | hard | 3, 4 | §5, §6, §7 |
| 7 | Docs: feature note (its line 3 "Off by default…", the switch section, the app section, the measured cost), its README summary, guide page `mac-load.md` (on by default, the bar, the hand-installed deck plugin), mentions in `stream-deck.md`, `menu-bar-and-updates.md`, `iphone.md`; the three pages that say "off by default": `concepts/how-watchtower-works.md:74`, `concepts/features-on-and-off.md:16`, `reference/settings.md:19` (also the new bar switch there). Checked by grep and not changed: `guide/README.md:68`, `features/plans.md:62`, `concepts/privacy.md:205` (none states the default). `go test ./docs/guide` after the edits | mechanical | 2, 6 | §3, §5, §7 |

Tasks 1, 2 and 3 may run in parallel; 5 and 6 may run in parallel after 4.

## Decisions

- Make it look good: real charts, not thin lines — conversation.
- On by default if it costs nothing — conversation; the cost is in §2.
- Numbers in "the bottom tray", and it can be turned off — conversation; read as the bottom bar of the main window, shown in the approved mockup.
- The mockup as a whole (tiles, 2×2 charts, bar group, tray columns, two switches) — conversation, "норм, Делаем так".
- The Year period stays — conversation: the owner asked how much a year of data takes, the answer was about 1.5 MB, and the mockup he then approved has the Year button. **Open to the owner in this review:** say so if Year should go.
- The bar switch lives in the app's preferences and applies at once; the first switch stays under **Save** — session's choice: only this app's window reads the bar switch. **Open to the owner.**
- The bar alone asks every 5 s, and its cost is measured before the views are built (§2.1) — session's choice. **Open to the owner.**
- The pass numbers of the cost gate (1 ms of CPU per call; 0.1% of one core in the app) and the fallback to one read in 30 s when a measurement fails — session's choice; the alternative is to ship the bar off by default. **Open to the owner.**
- If the app's CPU cannot be measured in the session, the bar switch ships off by default and the load switch stays on by default — session's choice: the owner tied "on by default" to the cost, and an unmeasured bar is not on. **Open to the owner.**
- If the app's CPU measurement fails at 5 s and again at 30 s, the bar switch ships off by default — session's choice, by the same reasoning: a bar that costs more than the gate allows is not on by itself. **Open to the owner.**
- With no answer from the daemon the bar group stays with `–` instead of leaving — session's choice, so the bar does not jump; shown in the mockup. **Open to the owner.**
- Swap stays visible in the tray popup, as a second line of the RAM column — keeps today's behaviour.
