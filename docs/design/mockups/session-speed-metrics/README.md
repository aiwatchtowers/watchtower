# Diagnostics on the iPhone — session timings (target #4099)

Mockup: [index.html](index.html) · page to open: https://claude.ai/artifact/EESDMZ57y1CACU9kdcr1Gm · shot: [screen.png](screen.png)

![Proposed and today's screen](screen.png)

Every number in the mockup is an invented sample.

## What exists today

Settings → Diagnostics (`DiagnosticsView.swift`) shows one card, "Action → result on screen · 7 days": one row per transport (Relay, iCloud) with the count, the p50/p90 of the result and the p50/p90 of the tower's answer. Under it is the Battery section. The phone also stores two more timings that no screen shows: the return to the app (`wake_ms`) and the tap-to-confirmation of board changes and ask answers (`confirm_ms`).

## What the mockup adds

1. **Tap → shown on this iPhone · 7 days** (new card). One row per action: Start a session, Send to a session, Open a session chat, Board change, Answer an ask, Run an automation. The count is on the right. Each row has one line per transport that has samples (`Relay: p50 … · p90 …`). A row with no samples is not shown. With no samples at all the card is not shown.
   - Start a session: from the tap on Start to the moment the session opens.
   - Send to a session: from the tap on Send to the moment the line is in the session's feed.
   - Open a session chat: from the tap on the session to the first content shown.
2. **Return to the app → data read · 7 days** (new card). One row per transport, the count ("96 returns") and one p50/p90 line.
3. The footer "Measured on this iPhone only. Nothing is sent anywhere." moves under the last timing card. Its text does not change.

## Not changed

- The first card, its texts and its numbers.
- The loading, empty, "needs an updated tower" and error states. The new cards are hidden in them.
- The Battery section.
- The row layout: the same `SettingsCard`, the same title, count and grey lines; at the largest text sizes the count drops under the title, as today.
