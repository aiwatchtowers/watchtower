# Mac load: CPU, memory and disk on the Mac, the iPhone and the Stream Deck

**Status:** approved (ask #1530)
**Target:** #1437
**Mockup:** [`docs/design/mockups/mac-load/`](../../design/mockups/mac-load/README.md) (approved in ask #1528; [all screens on one page](https://claude.ai/artifact/3SqcskoY6jxNqCdK4is2GG), private to the owner). Where it and this spec differ, this spec wins

## 1. What and why

The owner wants to see at a glance how loaded the Mac is, now and over time. It is a side feature: a simple indicator, not a monitoring tool.

**Goals**

- CPU, memory and disk on three surfaces: the Mac app, the iPhone, the Stream Deck.
- History as charts: hour, day, week, year.
- All surfaces show numbers from one source.
- Collecting is not noticeable, neither to the Mac nor to the app.

**Not in this feature:** which process or session uses the resources, alerts, killing anything, temperature, GPU, network, Linux hosts.

**It would be a failure if** collecting showed up as load itself, slowed the app or the main database, or kept the Mac awake.

## 2. Approaches

| | What | Trade-off |
|---|---|---|
| **A. The daemon measures, the others ask it (chosen by the owner)** | One minute sample for history; live numbers only on request | No numbers while the daemon is stopped |
| B. Each surface measures for itself | The deck works without the daemon | The same code in three languages, numbers that differ |
| C. The app measures | Least code | Holes in history and a blind deck and phone while the app is closed |

## 3. What is measured

| Number | Meaning |
|---|---|
| CPU | Busy share of all cores, 0–100%. The system's counters are cumulative, so a minute's value is its true average, not a spot check |
| Memory | Used = app memory + wired + compressed, out of the installed memory. Swap in use is shown beside it |
| Disk space | Used share and free space of the data volume. Free space excludes purgeable files, so Finder can show more |
| Disk speed | Bytes read and written per second, all physical drives together. Charts only |

Everything is read through system calls. No helper process is started.

## 4. Collecting and history

- **History:** one sample a minute in the daemon. If nobody is looking, that is all that runs.
- **Live:** a new read-only tower command returns the current numbers; a second one returns a chart for a period. A live read samples on the spot. The first one after a pause waits about half a second, because CPU needs two readings.
- **Storage:** small files of their own in the workspace folder, written by the daemon only. The main database is not touched and gets no migration. Minute samples are kept 7 days, hourly averages with the hour's CPU peak for a year.
- **Sleep:** the timer never wakes the Mac or keeps it awake. A time without samples is a gap in the chart, not a zero.
- **Errors:** a number that cannot be read is absent, never 0. A failed history write is logged and does not affect the daemon's other work.

**Budget:** under 0.1% of one core on average with nobody looking. With the deck on somebody looks all the time the Mac is unlocked, so that case has its own limit: the daemon and the plugin together use at most 0.5% of one core more than before, measured with the deck connected. A probe on the owner's kind of machine read CPU, memory, swap and disk space in microseconds; disk speed was not in that probe and is measured during the work.

## 5. What the owner sees

**Mac, tray popup.** One line, refreshed every 2 s while the popup is open:

```
CPU 34%    RAM 41 of 64 GB · swap 2 GB    212 GB free
```

It sits below the plan cards. A click opens the charts. Without an answer from the daemon the line is not shown. The menu bar label itself does not change.

**Mac, Usage.** A new tab, **This Mac**: the live numbers on top, then CPU, memory with swap, disk space and disk speed over Hour, Day, Week or Year. Just after turning on it shows the numbers and says that history starts now. When the daemon does not answer it shows dashes, says that the background service is not running, and asks again every 2 s. The tab is shown only while the switch is on; if it was the selected tab when the switch goes off, Usage shows Plans.

**iPhone, Usage screen.** A section with the same numbers and charts. While it is on screen the phone repeats an "I am looking" request every minute, and the hub publishes new numbers every 5 s over the relay and every 30 s over iCloud. The idea is the session chat's, but the term is this feature's own: a request counts for 2 minutes, not 5, so publishing stops within 2 minutes after the screen closes. The section does not depend on the plan limits: it is also there when no limits were published or the organization's policy hides them, where the screen is empty today. The section always says when its numbers were taken: before the first answer it says it waits for the Mac, and when the Mac stops answering the last numbers stay with their age. A hub that does not support this shows no section.

**Stream Deck.** Three keys in the bottom row, in the places that are empty today (27, 28, 29), on every screen that has that row: a workbench, all its sessions, the picker:

```
[Logo][Benches][Others][ CPU ][ RAM ][ SSD ][Claude][Codex]
                         34%    64%    78%
```

- They refresh with the plugin's 2 s poll, and only while those keys are drawn and the Mac is unlocked. The plugin asks the daemon's socket and starts no process for it.
- They look like the Claude and Codex keys beside them: a ring, a percentage, a name. CPU and SSD use the same colours as those (orange from 70%, red from 90%). RAM follows the system's own memory pressure (normal, warning, critical), because a high percentage alone is normal on macOS.
- A press opens the **This Mac** tab. It is navigation only, like a press on the Claude key.
- Without an answer within 1 s the keys show a dash, once the daemon has answered that the switch is on. Before that they are dark. The question is asked beside the poll, so a slow daemon never delays the rest of the deck.

**The switch.** Settings → General, **Show this Mac's load**, off by default: other users of the app pay nothing for it. Off means no samples, no tab, no tray line, no phone section and dark deck keys. History already collected stays until it ages out.

## 6. When something fails

| What fails | What happens | Test |
|---|---|---|
| The daemon is stopped or hangs | Mac: dashes and a line of text; tray: no line; deck: dashes once the daemon has answered that the switch is on, dark keys before that; phone: the last numbers with their age. Each asks again by itself | Each surface against a socket that is absent and one that never answers |
| One number cannot be read | That number is absent, the others are shown | A reader that fails for one number |
| A history file is damaged or cut short | Readable samples are kept, bad lines are skipped, the chart has a gap | A file with a half-written last line and one with garbage |
| The disk is full or the write fails | The sample is lost and logged once an hour at most; live numbers go on | A writer that fails |
| The daemon stops while it thins out old samples | The old file stays whole until the new one replaces it | A stop between the two steps |
| Two daemons overlap at a restart | A minute stored twice counts once | Two samples for one minute |
| The clock jumps back, or the Mac slept | No negative or huge values: a pair of readings that makes no sense gives no sample | Counters and clock moved back; a gap of hours |
| The phone disappears without saying so | Publishing stops within 2 minutes of its last request | A watch that is never repeated |
| Several viewers at once | They share one live sample when it is less than a second old | Three readers at the same moment |

## 7. Checks

- With nobody looking, exactly one sample a minute; after the last viewer leaves, live sampling stops.
- With the switch off, no sample at all.
- The Mac falls asleep on its own while the daemon collects and the deck is connected, and the daemon holds no power assertion for this feature.
- With the deck connected, the limit of section 4, measured over 10 minutes.
- The deck's bottom row is the same on its three screens (the existing test, extended).
- The numbers agree with Activity Monitor within a few percent.
- The daemon's own CPU use before and after, measured over 10 minutes.
- An older phone, hub or deck plugin keeps working beside a newer one.

## 8. Contracts

No contract in `docs/inventory/` changes and no guard test is relaxed. Near this work:

- AGENT-07, PROJ-12, PROJ-21, AUTO-09 (the deck): the new keys only show numbers and open a screen; they decide nothing and send no signed message.
- FILES-01: logs get no names or text; the history files hold numbers and times only.
- BACKUP-01: the history files are in the workspace folder, which stays out of Time Machine.
- PLANUSAGE-01 to 04: the plan limits are neither read nor changed.

## 9. Left to the builder

File format and names, command and record names, how a year of points is thinned out for the phone, chart details within the design kit.

## Decisions

- A simple indicator, no list of processes — ask #1521.
- The daemon measures, the others ask it (approach A) — conversation.
- Three keys on the Stream Deck, not one — conversation.
- Shown on the Mac, the iPhone and the Stream Deck, with history — conversation.
- Collecting must not load the Mac or affect the app — conversation.
- The screens as drawn: the tray line, the **This Mac** tab, the phone's section, all four charts on the Mac and on the phone — ask #1528.
- Deck colours as on the plan keys, RAM by memory pressure — ask #1528.
- A press on a deck key opens the **This Mac** tab — ask #1528.

### Proposed by the agent

The owner confirms these in the review of this spec. If one is refused, only the last column changes.

| Proposal | If refused |
|---|---|
| The switch is off by default | It is on by default, for every user |
| History: 7 days by minute, a year by hour | Other periods; the files grow or shrink |
| The phone refreshes every 5 s over the relay, every 30 s over iCloud | Slower refresh, less traffic; faster costs the Mac more |
| Load limit: 0.1% of one core with nobody looking, 0.5% with the deck connected (daemon and plugin together) | With a lower limit the deck keys refresh less often than every 2 s |
| No alerts | A separate feature with its own spec |
