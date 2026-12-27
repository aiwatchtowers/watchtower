# In a split, the ask drawer takes the other pane's place

Board #1435. The owner approved the approach in ask #1497.

## Why

The ask drawer opens inside the pane of the session that filed the ask. With the split on, the other pane stays, so the page becomes `terminal | ask | board` and the terminal shrinks (down to 200 pt). The owner wants the ask in place of the side pane.

```
before:      terminal | ask | board
now:         terminal |     ask
ask closed:  terminal |    board
```

## Approaches

1. **The drawer takes the other pane's slot (picked).** The terminal keeps its place and its width; the covered pane is hidden, not removed.
2. Turn the split off while an ask is open. Rejected: the terminal changes width with every ask.
3. Float the drawer over both panes. Rejected: it hides part of the terminal.

## Behaviour

"Drawer" is an ask, a closed asks list, or the agent browser's panel (one drawer with the tabs Browser | Asks). The "host pane" is the pane that shows the drawer beside itself today: a session's terminal, Workchat, Watchman view, Branch review, or Analytics with the tuning panel.

- **B1.** Two panes on screen and a drawer open: the drawer takes the slot of the pane that is not the host, at that slot's width. The host pane keeps its position and width. A host on the right gets the drawer on the left.
- **B2.** An ask or a closed list with no session has no host: it takes the second (right) slot.
- **B3.** The covered pane stays in the view tree at its size, hidden, out of hit-testing and accessibility, and takes no keyboard (`askDrawerCovers`, `isObscured`). When the drawer closes it is back as it was: scroll, selection, drafts, a running terminal.
- **B4.** Dragging the divider resizes both sides, as in any split. The drawer's own width (`workbench.asks.drawerWidth`) is not used or changed in a split.
- **B5.** A slot narrower than the drawer's minimum (320) grows to it while the drawer is open; the saved divider fraction does not change. The page has room when its own width holds both minimums (320 for the drawer, 200 for the host), wherever the divider is, so a drag never flips it; a host the owner made narrower than 200 stays as it is. Without that room, the drawer covers the page, and nothing opens by itself, as in a narrow single pane today.
- **B6.** Expand covers both panes; collapse returns to B1.
- **B7.** The drawer never opens by itself (a new ask, the agent's browser) while the owner is typing in the pane it would cover: a text field, an editor or a terminal there has the keyboard. SwiftUI's own focus on a list or a card is not typing and does not count. The banner over the terminal, or the browser chip, shows instead. A click on it opens the drawer. The ask is not marked dismissed.
- **B8.** An owner's action that asks for the covered pane (a title row tab, a session in the panel, Go to…, the open-beside command) shows it: the drawer closes, with drafts kept, and the pane is not removed. The title row does not light the covered pane's button. A layout change the owner did not ask for (a reconcile, for example) closes nothing. An answer that reaches one session never closes another ask over that session. A slow action (a session start) closes only a drawer that was open when it began, never one that came meanwhile. The keyboard goes to what was asked for, not back to where the drawer took it from.
  A file link clicked inside an ask asks for Files the same way (the default until ask #1510 is answered): the file shows, the ask closes to its banner with the draft, it never opens over the file by itself, and the session's browser closes to its chip.
- **B9.** Both panes are sessions and both have something to show: an ask or a closed list wins over a browser; between two browsers, the first pane's. Closing one session's ask brings back another session's browser that was open before it.
- **B10.** One pane on screen (no split, or one pane expanded): nothing changes.

## Shape

- One pure decision in `WatchtowerCore`, tested in `Tests/Core`: from the layout and what is open, which pane hosts and which is covered; and the frames of the two slots.
- `WorkbenchesViewModel` exposes it per workbench. Every drawer host reads that one value, so a drawer never shows twice and never zero times.
- `WorkspaceAreaView` / `WorkspaceSplitView` draws the drawer in the covered slot. The in-pane `OwnerAskDrawerHost` stands aside, and stays in the tree so its content keeps its identity.
- `sessionPaneMeasured` / `roomySessions` keep meaning "a drawer may open by itself here"; in a split the room is measured by B5, not from the session pane's own width.

## Failure paths

- The covered pane is closed, or the split is turned off, while the drawer is open: the host stays, also one on the right, and the drawer moves beside it, as today, with its draft.
- The host pane is replaced while the drawer is open: the same rules as today for an ask whose session left the screen.
- The ask is withdrawn or answered elsewhere: the drawer stays with the ask read-only, as in a single pane today; the covered pane returns once the owner closes it.

## Contracts

PROJ-12, PROJ-13 and BROWSER-05 keep their meaning; no guard test is relaxed. BROWSER-05's "only where there is room" gains B7.

## Tests

One per B1–B10 and per failure path; the terminal's and the covered pane's view identity is kept across open and close. Design shots, light and dark: a split with an ask, the same split after it closes, the host on the right.

## Docs

`docs/guide/features/workbench/asks.md`, `agent-browser.md` (guide), and the summaries in `docs/features/workbench.md`.
