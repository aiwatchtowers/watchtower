# Mac load: CPU, memory and disk (2026-12-28)

How loaded this Mac is, now and over time, on the Mac, the iPhone and the Stream Deck. The daemon measures; the others ask it. It is an indicator, not a monitoring tool: no list of processes, no alerts, no AI. On by default (off by default until #3905).

Spec: `docs/superpowers/specs/2026-12-27-mac-load-design.md`, the new look and the bottom bar `docs/superpowers/specs/2026-12-29-mac-load-look-design.md`; plans: `docs/superpowers/plans/2026-12-27-mac-load.md`, `2026-12-29-mac-load-look.md`; pictures: `docs/design/mockups/mac-load/README.md`, `docs/design/mockups/mac-load-look/README.md`. No migration, no write to the main database, no contract of its own in `docs/inventory/`.

## Parts

| Part | Where |
|---|---|
| Reading the counters | `internal/macload/reader_darwin.go` (cgo; `reader_other.go` answers `ErrUnsupported`) |
| Two readings into one point | `internal/macload/sample.go` (`Between`) |
| Minute loop, live samples | `internal/macload/service.go` |
| History files | `internal/macload/history.go` |
| Tower commands | `internal/macload/commands.go`, types in `internal/tower/api/macload.go` |
| The switch, start and stop | `cmd/mac_load_daemon.go`, started in `runSyncDaemon` |
| Phone: hub side | `internal/hub/mac_load_timer.go`, `internal/hub/slices/sources/mac_load.go`, `internal/hub/actions/handlers/mac_load.go` |
| Phone: app side | `WatchtowerKit/…/Models/MacLoad.swift`, `WatchtowerMobile/Sources/Features/Usage/MacLoadWatch.swift` and `MacLoadSection.swift` |
| Mac app | `MacLoadModel.swift`, `MacLoadView.swift` (tab), `MacLoadTrayLine.swift` (tray columns, bar group, the bar's switch), `StatusBarView.swift`, `MacLoadSection.swift` (both switches), `AppState+MacLoad.swift`, texts, levels and chart data in `WatchtowerCore/Services/MacLoadPresentation.swift` |
| Stream Deck | `streamdeck/com.watchtower.deck.sdPlugin/bin/load.js`, `plugin.js` (`load`), `screen.js` (`measured`, `app`) |

## The switch

`mac_load.enabled`, default true in Go (`DefaultMacLoadEnabled`) and in Swift. **Settings → General → Show this Mac's load** writes it on **Save**, and only when it was changed there. So an install that never touched the switch is on, and one whose config says `false` stays off. A `config.yaml` that is missing or does not parse reads as on when the app first loads it; a later reload that fails keeps the value it had. There is no managed-preferences (organization policy) key for the load.

- The daemon needs no restart: it looks at the config file each time it is asked and once a minute, and reads the file again only when it changed. A config that does not load leaves the switch as it was and is tried again at most once a minute.
- Off: no reading, no tab, no tray columns, no bar group, no phone section, dark deck keys. The loop still wakes once a minute to look at the switch and tidies the history files once an hour, so what was collected ages out.
- Switching off drops the previous readings, so no number spans the time off. The first minute after switching on therefore has no CPU and no disk speed.
- The app follows the saved value, not an unsaved edit. If **This Mac** was the selected tab, Usage shows **Plans**.

## Where each number comes from

System calls only; no helper process. A number that cannot be read is absent, never 0. A reading in which nothing could be read is an error, and no sample is stored for it.

| Number | Source | Notes |
|---|---|---|
| CPU | `host_statistics` ticks of all cores | Busy share between two readings, so a minute's value is its true average. The 32-bit counters are carried into 64-bit totals across a wrap |
| Memory used | `host_statistics64`: internal minus purgeable, plus wired, plus compressor pages | Installed memory from `hw.memsize`, swap from `vm.swapusage` |
| Memory pressure | `kern.memorystatus_vm_pressure_level` | `normal`, `warning`, `critical`; only the deck shows it, as a colour |
| Disk space | `statfs` of `/System/Volumes/Data` | Free is what is available without purgeable files, so Finder can show more |
| Disk speed | IOKit byte counters of the block storage drivers, summed | Physical drives only. A disk image is left out, because its bytes also pass through the drive that holds it. One drive that cannot be read, or that cannot be told from an image, makes the whole sum absent |

`Between` gives CPU and disk speed only for two readings at most 90 s apart whose counters did not go back. The rest is the later reading's own. Memory is shown in units of 2^30 bytes and disk in units of 10^9, both written GB, as macOS does.

## When it measures

- **History:** one sample a minute, at second 30, so that a timer that is a little off still hits the right minute. A baseline younger than 10 s (a daemon that just started) gives no CPU and no speeds.
- **Live:** only when asked. A sample less than 1 s old is shared, and callers at the same moment share one sampling. The reading before serves as the first of the two when it is 0.5 to 10 s old; else the call takes two, half a second apart.
- Live and minute readings are kept apart, so a viewer never changes a minute's average.
- **Sleep:** nothing wakes the Mac or keeps it awake. A time without samples is a gap.
- **A reading that hangs** is given up after 10 s (3 s for a tower command or the hub), and never gets a second one beside it.
- Errors of the measuring itself and of the history files it writes are each logged once an hour at most, with file names but no paths. A history that cannot be read for the Mac's charts is logged once for each read. The tab reads the picked period and the last hour, so that can be two lines a minute while it stays open (and two more at the one quick retry); with **Hour** picked, one read serves both.

## History files

`<workspace>/macload/`, folder 0700, files 0600. One JSON object a line, numbers and times only.

| File | One line | Kept |
|---|---|---|
| `minute-YYYYMMDD.jsonl` (UTC day) | a minute | 7 days |
| `hour-YYYY.jsonl` (UTC year) | an hour: averages, and `cp`, its busiest minute's CPU | a year |
| `phone.json` | what the hub last published to the phones ([go-hub.md](go-hub.md)) | while the switch is on |

Keys: `t` Unix seconds, `c` CPU %, `cp` CPU peak, `m`/`mt` memory used/installed, `s` swap, `p` pressure, `df`/`dt` disk free/size, `r`/`w` bytes read/written a second.

- The `.jsonl` files are only appended to and deleted whole, so a file stays until all it can hold is too old: a little over a week of minutes, up to two calendar years of hours. The charts cut to their period.
- `Tidy`, at start and hourly, first writes the line of each finished hour that has none, then deletes. If the hours cannot be written, nothing is deleted.
- A line that is not a sample is skipped, and a write after a half-written line starts a new one. Two samples for one minute (two daemons at a restart) count once: the first, unless it had no CPU.
- Size: a minute line is about 155 bytes (under 2 MB for the 7 days), an hour line about 170 bytes (about 1.5 MB a year, at most two yearly files). By this estimate the whole history is about 5 MB; no cap is enforced, and expired files are deleted only by a tidy pass whose hourly read and write succeeded.
- The folder is under the data root, so Time Machine leaves it out ([time-machine-exclusion.md](time-machine-exclusion.md)).

## Tower commands

Both only read. Types and `omitempty` rules: `internal/tower/api/macload.go`.

| Command | Switch off | On |
|---|---|---|
| `mac_load.get` | `{"enabled":false}` | `enabled`, `at` and the numbers. `{"enabled":true}` alone: nothing could be read this time, show dashes |
| `mac_load.history` `{period}` | `{"enabled":false}`, no `points` | `start`, `end`, `step_seconds`, `points`; `[]` when nothing was collected |

- `period` is `hour`, `day`, `week` or `year`. At most 180 points, each the average of one step; `at` is the **start** of the step. A step without samples has no point. `cpu_peak` is on year points only.
- `hour`, `day` and `week` come from the minute files. `year` comes from the hour files, and from minutes for hours that have no line yet.
- Refused as `unsupported`: not on macOS, an unknown period, or a daemon too old to know the command.

## The Mac app

### The model

- `MacLoadModel` has three viewers: the tab, the tray popup and the bottom bar. It asks only while one of them is on screen (`macLoadViewer`; a covered or closed window does not count): every 2 s with the tab or the popup, every 5 s with the bar alone. An answer that takes over 4 s counts as none, but is still waited for, so reads never pile up.
- Only the tab starts the charts: the picked period and the last hour (for the sparklines), every minute. With **Hour** picked, one read serves both. The bar never reads history.
- It has a tower client of its own, so a stopped daemon does not disturb the Inbox's client or restart the daemon.
- **Levels** (`MacLoadPresentation.level`, the deck's rules): CPU and disk are normal below 70%, warning from 70%, critical from 90%; memory takes the level of `mem_pressure`, not of its share.

### The bottom bar

- `CPU`, `RAM` and `SSD` (disk used), each with a small meter and a percent, left of the plan limits in `StatusBarView`. A warning or critical item colours its text too. A click opens **Usage → This Mac**; VoiceOver reads the group as one button.
- **Shown when** the saved `mac_load.enabled` and the bar's own switch are on, unless the daemon's last answer says `enabled: false` (`MacLoadPresentation.barLine`).
- **A narrow window:** when the group does not fit beside the bar's other items, it is left out whole and stops asking (`ViewThatFits`). It returns, with an immediate read, when the window is wide enough.
- **No answer yet, or none:** the group stays, with `–` and empty meters.
- **The bar's switch:** **Settings → General → Show it in the bottom bar**, `macLoad.showInStatusBar` in `UserDefaults`, **on by default**. It applies at once, with no **Save**, and is disabled while the saved first switch is off.
- The group is redrawn only when a whole percent or a level changes (`MacLoadBarLine` is `Equatable`).

### The tray popup

Three columns under the plan cards, each with a meter: `CPU 34%`, `RAM 41 of 64 GB` (with a second line `swap 2 GB` when swap is in use) and `SSD 212 GB free`. They are there only while the daemon answers and measures. A click closes the popup and opens the tab.

### What it costs

- One read of all counters in the daemon: 70 µs (`BenchmarkRead`, Apple M3 Max).
- One `mac_load.get` over the tower socket, the daemon's side and a Go caller together: 107 to 193 µs of CPU over several runs (`BenchmarkGetOverSocket`, Apple M3 Max; the pass mark is under 1 ms). The benchmark calls back to back, so the reader's caches are warm, and it leaves out the daemon's own switch check; a call every 5 s on an idle Mac can cost more. At 193 µs a call, one in 5 s is under 0.01% of one core.
- The app's side of the bar, 10 minutes of it (120 reads through the real tower client and model, each followed by a redraw of `StatusBarView`, with all three numbers changing on every read): 0.42 to 0.53 s of CPU over seven rounds, median 0.49 s, 4.1 ms a read (`MacLoadBarBenchmarkTests`, `WT_BENCH=1`, debug build, Apple M3 Max under a load average of 37; the pass mark is under 0.6 s, which is 0.1% of one core). That is why the bar's switch ships on. The margin is small, and one round on a busy Mac can cross the mark: read the spread, not one round. The number is the whole test process's CPU with a stub daemon in the same process and the bar drawn into a bitmap: it leaves out the socket's system calls (in the line above) and the window server's compositing. It was not taken from a running app. Tests also bound it: one request per 5 s with the bar alone, and no observation change for reads with the same whole numbers.

### Usage → This Mac

- **Three tiles** (CPU, Memory, Disk): the big number, a second line (CPU: average and peak of the picked period; Memory: swap and pressure; Disk: used share of the size), a level meter and a sparkline of the last hour. Without hour points there is no sparkline.
- **Four chart cards** over **Hour**, **Day**, **Week** or **Year**: **CPU** (average, and the peak with its time; over a year the peak alone), **Memory** (used and swap), **Disk space** (free GB on a scale that fits the data, with the change over the period; used percent on 0–100 while the disk's size was never read) and **Disk speed** (read and write).
- **Under the pointer:** a vertical rule and the value with its time.
- The cards stand in two columns, in one under 800 pt.
- With an empty history: `History starts now. The first chart appears in a few minutes.`
- **No answer:** dashes, `No live numbers: Watchtower's background service is not running.` and no charts; it asks again every 2 s.
- **The history cannot be read** while the live numbers work: `The history could not be read.` under the period picker, until a read works. It tries once more after 2 s, then every minute. Charts of the same period read before stay, under their own times.
- Kept charts are shown at the next look until they are read again. Their last axis label is then their own end time instead of `now`.

## The iPhone

The hub's slice, its records, cadence, restart and switch are in [go-hub.md](go-hub.md) ("The Mac's load on the phone"). In short: the phone sends `mac_load_request {period}`, which counts for 2 minutes from the **phone's** `created_at`; while one counts, the hub publishes the numbers every 5 s over Relay and every 30 s over iCloud, and the asked chart every minute.

- **When it asks:** at once, on a change of the period, and every minute, while the section is on screen and the app is in front (`MacLoadWatch`). An absence of up to 5 s, such as scrolling past and back, does not end a look: the minute and the count of silence go on. After a longer one it asks at once.
- **How it is sent:** through `ActionOutbox.sendNow`, outside the ordered outbox. A request that cannot be sent is dropped, never queued and never under Not delivered; while the section is still looked at, a new one follows 5 s later, because the network is often not up yet as the app comes to the front. `holdFlushes()` and `drain()` wait for a running one, so none is written after a transport switch or a shutdown ([mobile-companion.md](mobile-companion.md)).
- **When the section is there:** while the heartbeat has the capability `mac_load: "on"`. It stands under the plan limits, and also when there are none or the organization's policy hides them. An older hub, a host that is no Mac and a switch that is off show no section.
- **Status line:** `Updated just now`, `Updated 3 min ago` and so on: the age of the live numbers, never of a chart. `Your Mac is not answering.` is added when nothing new came for 30 s over Relay or 90 s over iCloud; the last numbers stay. `Waiting for your Mac…` stands there only while the phone has no record at all. With charts but no live numbers the tiles show dashes and the line is `Updated … ago` by the chart's end.
- **Charts without live numbers** are shown, with dashes in the tiles. A period never asked for shows a spinner until its chart comes.
- **Times under the charts** are round ones in the phone's time zone: every 15 minutes, every 6 hours, each midnight, each quarter of a year. One too near an end is left out. The last label is `now`, or the chart's own end (a time, or a date on another day) when the chart is over 3 minutes older than the live numbers.
- `MacLoadWatch` is one per hub session, so the numbers of two Macs never mix.

## The Stream Deck

**CPU**, **RAM** and **SSD** on keys 27, 28 and 29, on every screen with the bottom row. CPU and SSD are orange from 70% and red from 90%; RAM takes its colour from the memory pressure: green, orange or red, and a neutral grey when the pressure is unknown; the percentage stays. SSD is the used share. A press opens **This Mac** (navigation type `mac_load`; **Plans** while the switch is off).

- `load.js` asks `mac_load.get` over the daemon's socket every 2 s, beside the poll, only while one of these keys is on a drawn bottom row and the Mac is known to be unlocked. Until the daemon has answered that the switch is on, and again once it answers off, it asks about every 30 s, so the keys can take half a minute to light up after the switch is turned on. The first read is always at once when the keys appear or the Mac is unlocked. A daemon that stops answering after an "on" is still asked every 2 s. A whole read has 1 s. One connection stays open; a failed read closes it, and so does an answer of more than 64 KB without its end.
- **Dark or dashes:** the keys start dark and stay dark until the daemon has once answered that the switch is on. Only after that does a missing answer show dashes. An answer that it is off, or from a daemon without the command, makes them dark again. So a deck whose last answer was not "on" shows nothing, whatever fails.
- **The workspace** comes from the app's preference `streamDeck.workbenchDatabase` (`defaults`), the only process a read can start: for the first read, then at most once a minute, and only after a failed read.

## v1 limits

- **A drive unplugged** while others grow more than it had counted: that one point of disk speed reads low, never high. When they grow less, the point has no speed.
- **The first minute after a sleep** includes up to a minute from before it: the clock that measures the distance of two readings stands still while the Mac sleeps.
- **Disk images** are left out of disk speed.
- **A phone clock more than 2 minutes behind the Mac's** makes every request expired on arrival. The hub answers `applied` and publishes nothing, so the phone keeps saying that the Mac is not answering, or waits. A clock ahead does no harm.
- **A changed workspace** reaches the deck up to a minute after its reads start to fail, half a minute later still while the keys are dark. While the old workspace's daemon still answers, the deck goes on asking it.
- **A daemon that is down when the deck plugin starts** leaves the keys dark, not dashed, also with the switch on. Once it is up, they light up within about half a minute.
- A `phone.json` that is damaged or cannot be read is logged once, by failure class, and counts as missing: the phone's charts go until its next request. After a restart without a readable one, the phone's numbers are the newest collected minute, up to a minute older than they could be.
- Nothing is collected while the daemon is stopped, and only the Mac it runs on is measured. A Linux host is not.

## Tests

- `go test ./internal/macload ./internal/hub/...` and `go test ./cmd -run MacLoad`.
- `make test-swift FILTER='MacLoad'` (model, texts, levels, chart data, the bar), `make kit-test FILTER='MacLoad|ActionOutboxSendNow'`, `make mobile-test MOBILE_FILTER=MacLoadWatchTests`.
- `make deck-test` (`load.test.js`, `plugin.test.js`, `views.test.js`).
