# Watchman on the iPhone: design (target #3675), v2

**View:** https://claude.ai/artifact/5d94qfwuGMNoDUyQ5muhAL (add `#light` or `#dark` to fix the theme), or open
`index.html` here. Renders: `phone-watchman-dark.png`, `phone-watchman-light.png`. All data is made up.

![dark](phone-watchman-dark.png)

## The problem

- In the session list a Watchman session has no mark.
- Its screen has the session's own title and a grey card; the chat starts empty.
- The phone cannot start a session with Watchman. A hand-over exists only in the ⋯ menu of an open session.

## The design

1. **One sign: the shield on a purple tint**, the Mac's icon. It replaces the ◈ text mark. (A, B)
2. **List:** a "With Watchman" block above the other sessions: goal, criteria steps, tasks, time. A session is in this
   block or in its state's section, never in both. Asks stay above the block. (A)
3. **Watchman screen:** the header says "Watchman", with the session under it. The panel has the Mac's two bars,
   criteria and tasks. Before the first message it shows the latest journal lines. (B, C)
4. **Launch:** New session gets one choice, "Who runs it: Me / Watchman". A target gets a "Watchman" button that opens
   the same form with Watchman chosen. Watchman drafts the goal and the criteria; the owner can edit them. (E–H)
5. **First time on a project** the form also asks who merges and who approves, as the hand-over sheet does today. (I)
6. **A running session** gets a shield button in its header, which opens today's hand-over sheet. (D)
7. **Goal reached** is green, and the session is the owner's again. (N)

## When it breaks

| Case | What the owner sees |
| --- | --- |
| Mac asleep or closed (K) | "Sent — waits for your Mac". It starts on wake; a request that is too old is refused, not started late. |
| Session started, hand-over failed (L) | The session and the typed goal are kept. Try again repeats only the hand-over. |
| Phone has no right to hand over (M) | The Watchman choice is off and says why. An ordinary start still works. |
| Watchman already works on this target (O) | The Watchman choice is off, with **Open it**. An ordinary start still works. |
| The target's goal is already reached (P) | The goal is empty: write a new one, or tap for a draft. |
| Tower restarted after the session started (Q) | The goal is kept. **Hand to Watchman** opens the filled hand-over sheet. |
| Tower restarted during the launch (R) | The goal is kept. **Show sessions**; the shield of the session opens the filled sheet. |
| Draft failed | Today's line: "Couldn't draft — write them yourself". |

## What this needs outside the phone

- The tower takes the start and the hand-over as **one request**, so a closed phone does not leave it half done.
- The tower drafts a goal before the session exists, from a target or from the typed task. Today it drafts only for an
  existing session.

The spec will settle both, with the races, the restart cases and the tests.

## Versions

- v1, screens A–N: approved.
- v2 adds O–R, the states the spec review found. A–N are unchanged.

## Not in this design

- Progress, task and criterion screens: they stay as they are, only the sign changes.
- What Watchman may decide, and the rights a phone needs.
- The form's title stays "New session on the tower"; the mockup shortens it.
