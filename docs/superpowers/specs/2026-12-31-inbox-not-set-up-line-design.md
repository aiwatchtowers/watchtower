# The Inbox line "Not set up": design

**Target:** #1466 (T19 of the quiet start). **Parent spec:** `2026-12-27-quiet-start-design.md` §2.4, D30, C32, P19, P22.
**Status:** approved by the owner (ask #1723).
**Mockup:** [five states of the list panel](../../design/mockups/inbox-not-set-up-line/index.html). State 1 is screen 3 of the approved quiet start mockup; the unfolded states are new.

## What and why

Morning brief, Idea finder and Track my threads put their results into the Inbox and have no tab of their own. Until the owner uses them, the Inbox says so in one quiet line at the end of its list. It offers them where their results would appear and takes no place from what waits.

```
▸ Folded by your rules · 11

Not set up: Idea finder, Track my threads      Show
```

**Show** opens the modules in place, with the same rows as on Home: what it does, **Try**, **Remove**.

## Already decided

- Only these three modules, only on the Mac, not a part of the feed (§2.4).
- Only after the Inbox was set up or setup was skipped. A tower that does not report the setup state gets no line.
- A module the organization closed is left out (D30). Nothing is drawn until the modules' state is known (C32).
- One shared state: Remove here removes the module on Home and in Settings too, and **Bring Back** is in Settings → Features (P19).

## Ours, for the owner to check

| # | Decision | Why |
|---|---|---|
| C160 | The line is the last thing in the list and scrolls with it. While the list is short, it stands at the bottom of the panel | Always visible at the bottom, three open rows would take a third of the list from what waits. The cost: with a long list the line is seen only at its end |
| C161 | Only under the **All** filter | Under Needs approval or a folder the owner looks for something specific. "Folded by your rules" does the same |
| C162 | **Show** scrolls the open rows into view. **Show less**, or leaving the Inbox, folds them | The line is at the very end, so without the scroll a press would seem to do nothing. Home folds the same way |
| C163 | The 15% limit is for the folded line. The open rows may take more | The owner asked to see them. Home's "N more" works the same way |
| C164 | The names wrap to a second line and are never cut. In a narrow panel Try and Remove go under the text | The panel can be 280 pt wide |

## When something changes or fails

- Try turned the module on, or it was set up or removed anywhere: its row and its name go. With none left, the line goes.
- Try or Remove did not land: the reason is in the module's row (state 3), and the buttons work again.
- "Try also brings back Digests." stands in the row before the press, as on Home.
- A press on Home and one here at the same time: the module is busy in both places until the first ends.
- Tune open or closed changes nothing: Tune takes the card's side, the list stays.

## Approaches

1. **At the end of the scrolling list, at the panel's bottom while the list is short (chosen).** Agrees with the mockup and with the plan's "below the folded group".
2. Fixed at the bottom of the panel, outside the scroll. Always seen, but it takes height from the list all the time, and the open rows squeeze it.
3. A card in the feed. The phone would get it too, and it would count as Inbox content. §2.4 rules it out.

## Checks

The plan's eight tests, and: only under All; Show brings the rows into view; no name or sentence is cut at 280 pt; the folded line takes at most 15% of the Inbox in a 1200 × 800 window. Screenshots of every state in light and dark.

**Size:** a small change. One new view, its place in the list panel, and room for the buttons under the text in the shared row. The Home card does not change.
