# Stream Deck: one workbench at a time, a picker, a screensaver

Design for target #3730. The [spec](../../../superpowers/specs/2026-12-27-stream-deck-bench-screens-design.md) wins where they differ. Open [index.html](index.html) in a browser: its keys can be pressed and it runs at the plugin's own four frames a second. Existing keys are drawn by the plugin's own `draw.js`; the new ones are drawn in the same way. Sample data only.

## Inside a workbench

![Inside a workbench](bench.png)

1. What waits for the owner in this workbench.
2. Its sessions. When there are more than eight, the last key shows the count and opens all of them on the deck, with Back.
3. Its automations that can be run now. One that asks for confirmation runs on a second press within five seconds.
4. The bottom row, the same on every screen except an open ask and the screensaver.

## The states of an automation

![The states of an automation](automation-states.png)

Added with the spec, after the approval of the first drawings. Row 1: a run that waits for the owner, ready to start, running, a personal one, one of another workbench, and **More**. Row 2: what a key shows after a press. The deck has no such screen; it is a sheet of all states.

## The picker

![The picker](picker.png)

Workbenches on rows 1 and 2, each with its live sessions and an amber count of open asks. Automations on row 3, each with the name of its workbench.

## The bottom row

- **Watchtower logo:** brings the app to the front, or starts it.
- **Benches:** opens the picker.
- **Others:** the number of open asks outside the workbench on screen. It glows amber, and blinks when a new one arrives. A press goes straight to the newest one's session; the Mac and the deck both switch to that workbench.
- **Claude and Codex:** the weekly limit of each.

An open ask keeps today's full-deck layout, because its options need the rows.

## The screensaver

![Small logos](screensaver-small.png)
![One big logo](screensaver-big.png)

While the Mac is locked, small logos light up across the deck, go out from the edges, and one big logo appears over three columns with a searchlight crossing it. Then it starts again. Presses do nothing.

When the Mac is fully asleep the plugin does not run. What the deck shows then is not documented and has to be checked on the device.

## To decide with this design

How the deck knows which workbench to show:

- **A, proposed and drawn here:** the deck follows the workbench open on the Mac, and choosing one on the deck opens it on the Mac. When the Mac shows something else, the deck keeps its last workbench.
- **B:** the deck keeps its own choice and the Mac does not affect it.

Proposed, not asked for by the owner: Watchtower's built-in automations are not shown, because they only run at the next sync; there is no analytics key.
