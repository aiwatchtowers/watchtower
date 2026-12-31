# Watchman is shown once: sub-sessions open as themselves

**Board:** #1509. **Size:** a small project (Go, Mac, iPhone, guide). **Contracts:** additive notes to WATCHMAN-01 and WATCHMAN-04; nothing relaxed.

## Why

The owner hands one session to Watchman. Its sub-sessions are covered with it (`2026-12-29-watchman-manager-design.md` §4.3a). Every covered session with a goal shows the Watchman view in place of its terminal and Workchat (`2026-12-09-watchman-mode-design.md` D9, written before sub-sessions were covered), and the goal is the nearest one up the board. So:

- On the Mac each sub-session opens the same chat and the same progress as its parent. Its own work cannot be reached: there is no mode button, and Take back is refused for it.
- The iPhone lists every covered session in its With Watchman block. One hand-over with two sub-sessions reads as three.

## Goals

1. One hand-over shows one Watchman, on the Mac and on the iPhone.
2. A sub-session opens as its own conversation. The owner can watch it and write in it while Watchman keeps it.
3. Sub-sessions stay out of the way until the owner wants them.
4. Watchman knows what the owner wrote there and does not decide against it.

**Not in scope:** who is covered, what Watchman may do for a sub-session, Take back of one sub-session, the Watchman view itself, nesting of sessions Watchman does not have.

**Would make this a failure:** a goal whose Watchman view cannot be opened from any session; a sub-session that waits for the owner and is hidden without a sign; an owner's line that lifts a hard limit.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Sub-sessions are folded under the umbrella by default; inside one the owner can watch and write | ask #1735 |
| D2 | The umbrella is not hidden: its Watchman view is where the goal, the progress and the chat are | conversation (proposed, then approved with ask #1735) |
| D3 | The Mac and the iPhone follow one rule | conversation (same) |
| D4 | The owner's line goes straight to the agent; Watchman keeps the session and puts that line above its own judgement | conversation (same) |
| D5 | The rule covers sub-sessions only. Top-level sessions Watchman started for tasks of an armed target keep the Watchman view | the review ask of this spec. If refused: the rule of Part 1 is extended to them before the plan |
| D6 | When Watchman cannot read the owner's lines, it retries, then leaves the question to the owner | the review ask of this spec. If refused: it decides without the lines, as today, and says so in the journal |

## Approaches

- **A. Fold, open as itself, writable (picked).** Nothing extra on screen, and no need to decide in advance whether the owner goes in.
- **B. Open read-only.** No double answers, but one correction means going through Watchman's chat or taking everything back.
- **C. Hide sub-sessions, list them only inside the Watchman view.** The cleanest list, but the live work cannot be watched.

## What the owner sees

Mockup: [`docs/design/mockups/watchman-sub-sessions/`](../../design/mockups/watchman-sub-sessions/README.md) (light and dark). Every new state, and the screen of today it changes:

| State | Mockup | Today's screen |
|---|---|---|
| Mac: sub-sessions folded, the default | 1a | sessions panel, always nested open |
| Mac: folded, one waits for the owner | 1b | same |
| Mac: open | 1c | same |
| Mac: folded, a sub-session on screen | 1d | same |
| Mac: a sub-session opened; its strip | 2a | the Watchman view of the parent's goal |
| Mac: the same strip in a split | 2b | same |
| iPhone: umbrella row folded and open, the count is 1 | 3a, 3b | With Watchman block, one row per covered session |
| iPhone: a sub-session's Workchat | 3c | the Watchman overview of the parent's goal |
| Both: a question left because the owner's lines could not be read | 3d | the journal's Waiting for you card, a new reason text |

## Part 1: which session shows the Watchman view

A covered session with a goal shows the Watchman view, **except** when a session above it (`parent_session_id`, any depth, same workbench) is live, shows the Watchman view, and shows **the same goal**. That nearest session is its **umbrella**. A session with an umbrella keeps its terminal, Workchat and mode button.

Consequences, each a test case:

| Case | Shows |
|---|---|
| Sub-session on a task under the parent's goal, or with the parent's target | its own modes |
| Sub-session of a sub-session | its own modes; umbrella = the top session |
| Sub-session with a nested goal of its own | Watchman view (another goal) |
| Parent finished or deleted, sub-session still covered | Watchman view, else the goal could not be opened |
| Two live sub-sessions of a finished parent | Watchman view on both (v1 limit) |
| Sub-session that also has an arming row of its own, same goal | its own modes; its button keeps Take back |
| Parent covered without a goal | as today |
| A loop of parents | ends, no umbrella from the loop |

- **Mac:** `WatchmanArmedState` gains `umbrella: Int64?`, computed in `WatchmanArmingQueries.armedSessions`. `heldSessions` leaves out sessions with an umbrella, so `WorkspaceLayout.reconcile` gives their panes back in the mode they had. Every other reader of `heldSessions`/`heldState` is checked against the new meaning. "Is covered" still comes from `armedState`.
- **Go and the phone:** the `watchman_session` record gains `umbrella_session_id` (omitted when 0). `WatchmanSessionViewModel.screen` is `.watchman` only without an umbrella. An older tower sends none: the phone behaves as today. An older phone ignores it.
- The rule exists in Go and in Swift. One shared JSON fixture of the cases above is written by the Go test and read by the Swift test.

## Part 2: the lists

- Sub-sessions with an umbrella fold under it. Folded by default; the choice is remembered per umbrella on each device.
- The fold line reads `N sub-sessions` and, when any waits for the owner, `· M waiting for you`. **Waiting for the owner** means Watchman left something for the owner (a `parked` or `handed` item without feedback), or an open ask or permission prompt that has no Watchman item queued or being decided. An ask Watchman is about to answer does not count.
- The sub-session on screen stays visible under a folded line, as the finished group's pinned row does.
- ⌘1…⌘9 number visible rows only. The switcher and ⌘K list every sub-session.
- iPhone: a sub-session with an umbrella has no row of its own in With Watchman and is not repeated in the plain sessions list. Any count of sessions with Watchman counts umbrellas.
- When the umbrella goes (Take back, goal reached, finished), its sub-sessions return to today's nesting.

## Part 3: inside a sub-session

- The strip (Mac) and the top of the Workchat (iPhone) show `With Watchman through “<umbrella title>”`. A click opens the umbrella. It takes the place of `↖ from “<parent>”` when both name the same session.
- Take back stays refused there; the existing help text names where to do it.
- In a split the line is the shield icon with the words as its tooltip.
- A sub-session with an arming row of its own keeps the Watchman button (it holds Take back); the line is then the first item of its menu.
- Writing uses today's paths. The existing gates already keep Watchman from typing over the owner's draft (PROJ-12, `HoldIfPromptText`) and from overwriting an answer the owner gave first (WATCHMAN-02).

## Part 4: Watchman reads what the owner wrote

Today the twin's input (`watchman.Item`) has the profile, the instructions and the situation, but not what the owner typed in the session.

- Before each model decision for a covered session, main or sub, the twin reads the owner's own lines from the session's feed: `KindOwner` entries that are not `sessionfeed.TypedByOthers`, written since the hand-over. The newest 10, at most 4,000 characters in all, oldest first, with their times.
- They go into a field of their own, `owner_lines`, redacted like the situation. The prompt says: these are the owner's words in this session; where they conflict with the profile, precedents or instructions, they win; the newest wins among them.
- They never lift a hard limit: those checks run in Go before and after the model and do not read this field (WATCHMAN-01).
- A line counts only in its own session. It is not copied to the umbrella or to siblings.
- **Failure:** the feed cannot be read → the item stays queued and is tried again on later passes. After the third failure it is parked for the owner with the reason `could not read what you wrote in this session`. A session with no owner lines is not a failure.
- A line written while the model is deciding: the twin reads the lines again before it applies the decision. A new one drops the decision and queues the item again, at most twice, then parks it (see Failures).
- The backtest has no session and sends no `owner_lines`.

## Failures and races

| What happens | Result | Test |
|---|---|---|
| The arming cannot be read yet at launch | no session changes its panes until the first read, as today | layout keeps its stored panes while `heldSessions` is nil |
| The umbrella finishes or is taken back while its sub-session is on screen | Take back: the sub-session stays in its own mode, the line goes. Finish: it becomes the goal's Watchman view | `WorkspaceLayout`: both transitions, single pane and split |
| The owner is typing in a sub-session when it turns into the Watchman view | the draft is kept, as at a hand-over today | the draft survives and `SessionLineHint` shows |
| The umbrella is deleted between the click and the open | today's "That session no longer exists." line | the line's click with a missing session |
| The feed read fails once or twice, or three times | queued again; parked with the reason text | twin: 1, 2 and 3 failures |
| The feed read hangs | bounded by a 5 s timeout, counts as a failure | twin with a blocked reader |
| The daemon dies between the read and the apply | the lease ends and the item is decided again with a fresh read, as today | twin: expired lease reads the lines again |
| The owner writes while the model decides | the decision is dropped and queued again, twice at most, then parked with `you wrote in this session while Watchman was deciding` | twin: 1, 2 and 3 new lines |
| The owner writes after the decision was applied | nothing is undone; the next decision reads the line | twin: the line is in the next item's input |
| Take back between the read and the apply | today's rule for an item under way | existing twin test passes unchanged |
| The phone is older than the tower, or the tower older than the phone | today's look | Kit: decode with and without the field |

## Contracts and guard tests

| Contract | Change |
|---|---|
| WATCHMAN-01 | additive: a test that an owner's line asking for a hard-limit action does not lift the limit |
| WATCHMAN-02, PROJ-12 | unchanged; their tests pass as they are |
| WATCHMAN-04 | additive: `owner_lines` are read only for a covered session. Coverage does not change |

Tests that assert a covered sub-session shows the Watchman view are updated to the rule of Part 1 and named in the plan. No `Test<Module>NN_` guard is edited. If one turns out to need it, the work stops and the owner is asked.

Docs in the same change: `docs/features/watchman.md`, `workbench.md`, `mobile-companion.md`; the guide pages `watchman-view.md`, `iphone-watchman.md`, `workbench/sessions.md`.

## v1 limits

- D5: several top-level sessions on tasks of one armed target still show the same Watchman view.
- The owner and Watchman can both write to an agent within seconds of each other. Both lines arrive; the agent sees both.
- The timed report in the goal's chat does not quote the owner's lines from sub-sessions.
- The fold is remembered per device, not synced.

## Left to the builder

Names, view structure, the exact place of the fold line on the iPhone, and how the feed read is cached.
