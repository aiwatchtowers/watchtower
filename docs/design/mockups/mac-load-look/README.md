# Mac load: the new look

Design for target #3905. The first version of the Mac load screens (`docs/design/mockups/mac-load/`, feature note `docs/features/mac-load.md`) shows the numbers as plain text and four thin lines. This mockup proposes how they should look, a new indicator in the window's bottom bar, and the switch on by default.

Open `index.html` in a browser for the page; `look.png` is the same page as a picture. All numbers are made up.

![The new look](look.png)

## What changes

### 1. On by default

`mac_load.enabled` is on for an install that never set it. An install where the owner turned it off stays off.

Why it is cheap enough:

- One read of all counters takes 70 µs (`BenchmarkRead` in `internal/macload`, Apple M3 Max). The background loop does one read a minute; a screen that shows live numbers asks every 2 seconds, and only while it is on screen.
- History on disk has a ceiling of about 5 MB: a minute line is about 155 bytes, 1440 a day, kept 7 days (under 2 MB); an hour line is about 170 bytes, 8760 a year (about 1.5 MB a year, at most two yearly files).

The Year period stays: it costs about 1.5 MB.

### 2. Usage → This Mac

- **Tiles.** Each of the three tiles keeps its big number and gets a second line (CPU: average and peak of the chosen period; Memory: swap and pressure; Disk: used share and size), a meter under it, and the last hour as a sparkline on the right.
- **Charts.** Four cards, two in a row, about twice as high as today. Lines are filled under. Each card has its own header: the name, the legend where there are two lines, and one number of the period (CPU: average and peak with its time).
- **Disk space** is drawn as free gigabytes on a scale that fits the data, not as used percent on 0–100%. On 0–100% the line is flat and shows nothing.
- **Pointing at a chart** shows a vertical rule and the value at that time.
- Unchanged: the tab bar, the period picker, the gap for a time when the Mac slept, the texts for "no history yet" and "the background service is not running".

### 3. The bottom bar of the window

A new group `CPU ▮ 34%  RAM ▮ 64%  SSD ▮ 78%` with small meters, left of the plan limits line. The colours follow the Stream Deck keys: green, orange from 70%, red from 90%; RAM takes its colour from the memory pressure, not from the share. A click opens Usage → This Mac. The group is absent when the load switch is off or the new bar switch is off. Before the first answer, and while the background service does not answer, the group stays with `–` for each number, so the bar does not jump (the third bar in the picture).

"The bottom tray" in the request is read as this bar.

### 4. The menu bar popup

The text line under the plan cards becomes three numbers with meters: CPU, RAM, SSD. Swap stays as a small second line under RAM. A click opens This Mac, as today.

### 5. Settings → General → This Mac

- `Show this Mac's load`: as today, now on by default.
- New: `Show it in the bottom bar`, on by default, only for the bar's indicator. It ships on: the bar's 10 minutes of reads and redraws cost the app 0.42 to 0.53 s of CPU over seven runs, under the 0.6 s the spec allows (`MacLoadBarBenchmarkTests`).

## What does not change

The numbers and where they come from, the history files, the tower commands, the iPhone section and the Stream Deck keys.
