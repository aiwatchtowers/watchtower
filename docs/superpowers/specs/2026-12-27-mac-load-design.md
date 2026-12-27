# Mac load: CPU, memory and disk on the Mac, the iPhone and the Stream Deck

**Status:** waiting for the owner's review
**Target:** #1437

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

**Budget:** under 0.1% of one core on average with nobody looking. A probe on the owner's kind of machine read CPU, memory, swap and disk space in microseconds; disk speed was not in that probe and is measured during the work.

## 5. What the owner sees

**Mac, tray popup.** One line, refreshed every 2 s while the popup is open:

```
CPU 34%    RAM 41 of 64 GB · swap 2 GB    Disk 212 GB free
```

A click opens the charts. The menu bar label itself does not change.

**Mac, Usage.** A new tab, **This Mac**: the live numbers on top, then CPU, memory with swap, and disk speed over Hour, Day, Week or Year.

**iPhone, Usage screen.** A section with the same numbers and charts. While it is on screen the phone repeats an "I am looking" request, as the session chat does, and the hub publishes new numbers every 5 s over the relay and every 30 s over iCloud. When the screen closes, publishing stops within 2 minutes. The section always says when its numbers were taken. A hub that does not support this shows no section.

**Stream Deck.** Three keys in the bottom row, in the places that are empty today (27, 28, 29), on the workbench screen and the picker:

```
[Logo][Benches][Others][ CPU ][ RAM ][ SSD ][Claude][Codex]
                         34%    64%    78%
```

- They refresh with the plugin's 2 s poll, and only while those keys are drawn and the Mac is unlocked. The plugin asks the daemon's socket and starts no process for it.
- Colour: normal, amber, red. CPU and SSD: amber from 80%, red from 95%. RAM follows the system's own memory pressure (normal, warning, critical), because a high percentage alone is normal on macOS.
- A press opens the **This Mac** tab.
- Without an answer from the daemon the keys show a dash; the rest of the deck works as before.

**The switch.** Settings → General, **Show this Mac's load**, off by default: other users of the app pay nothing for it. Off means no samples, no tab, no tray line, no phone section and dark deck keys. History already collected stays until it ages out.

## 6. Checks

- With nobody looking, exactly one sample a minute; after the last viewer leaves, live sampling stops.
- With the switch off, no sample at all.
- The numbers agree with Activity Monitor within a few percent.
- Restart, sleep and a damaged history file: the daemon starts, the chart shows a gap.
- The daemon's own CPU use before and after, measured over 10 minutes.
- An older phone, hub or deck plugin keeps working beside a newer one.

## 7. Left to the builder

File format and names, command and record names, how a year of points is thinned out for the phone, chart details within the design kit.

## Decisions

- A simple indicator, no list of processes — ask #1521.
- The daemon measures, the others ask it (approach A) — conversation.
- Three keys on the Stream Deck, not one — conversation.
- Shown on the Mac, the iPhone and the Stream Deck, with history — conversation.
- Collecting must not load the Mac or affect the app — conversation.

Proposed by the agent, for the owner to confirm in this review: the switch is off by default; no alerts; 7 days by minute and a year by hour; the colour thresholds; what a press on a deck key does.
