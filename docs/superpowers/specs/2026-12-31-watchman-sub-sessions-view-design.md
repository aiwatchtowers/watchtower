# Watchman is shown once: sub-sessions open as themselves

**Board:** #1509. **Size:** a small project (Go, Mac, iPhone, guide). **Contracts:** additive notes to WATCHMAN-01, WATCHMAN-04, WATCHMAN-10 and PROJ-11; nothing relaxed.

## Why

The owner hands one session to Watchman. Its sub-sessions are covered with it (`2026-12-29-watchman-manager-design.md` §4.3a). Every covered session with a goal shows the Watchman view in place of its terminal and Workchat (`2026-12-09-watchman-mode-design.md` D9, written before sub-sessions were covered), and the goal is the nearest one up the board. So:

- On the Mac each sub-session opens the same chat and the same progress as its parent. Its own work cannot be reached: there is no mode button, and Take back is refused for it.
- The iPhone lists every covered session in its With Watchman block. One hand-over with two sub-sessions reads as three.

## Goals

1. One goal shows one Watchman, on the Mac and on the iPhone.
2. A sub-session opens as its own conversation. The owner can watch it and write in it while Watchman keeps it.
3. Sub-sessions stay out of the way until the owner wants them.
4. Watchman, in its decisions and in its timed check-ins, knows what the owner wrote in a session and does not act against it.

**Not in scope:** who is covered, what Watchman may do for a sub-session, Take back of one sub-session, the Watchman view itself, nesting of sessions Watchman does not have.

**Would make this a failure:** a goal whose Watchman view cannot be opened from any session; a sub-session that waits for the owner and is hidden without a sign; an owner's line that lifts a hard limit.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Sub-sessions are folded under the umbrella by default; inside one the owner can watch and write | ask #1735 |
| D2 | The umbrella is not hidden: its Watchman view is where the goal, the progress and the chat are | conversation (proposed, then approved with ask #1735) |
| D3 | The Mac and the iPhone follow one rule | conversation (same) |
| D4 | The owner's line goes straight to the agent; Watchman keeps the session and puts that line above its own judgement | conversation (same) |
| D5 | One goal, one Watchman view. The rule covers sub-sessions, sessions Watchman started for tasks of the goal, and sub-sessions whose parent is gone | the review ask of this spec (round 1 proposed sub-sessions only). If refused: only sub-sessions with a live parent change |
| D6 | When Watchman cannot read the owner's lines, it retries, then leaves the question to the owner. At night such a question waits until morning. A command or a permission the agent waits on is refused instead, and may be tried again at once | the review ask of this spec. If refused: it decides without the lines, as today, and says so in the journal |
| D7 | When the session with the Watchman view ends, the next one of the goal takes the view. While it holds it, its own work is behind it, as in any handed session today | the review ask of this spec. If refused: the view goes to the target's panel on the board, a larger change with its own mockup |
| D8 | When the owner writes while Watchman is deciding, Watchman waits until the owner has been quiet for 60 s and decides again. The question does not go to the owner for this. A command or a permission the agent waits on is decided again at once | the review ask of this spec. If refused: the decision made before the line stands |
| D9 | A line the owner writes after the review stops Watchman's merge, and its request to the agent to merge, and leaves the merge to the owner, whatever the line says. An agent's own `gh pr merge` gets no pass from Watchman after such a line either | ask #1743, the owner's comment: merges need a rule, with this one as the example; the exact rule is approved by the review ask of this spec. If refused: the merge goes on as today, and that becomes a v1 limit |
| D10 | A line written in a sub-session does not stop its parent agent from merging the sub-session's branch: that agent works by itself, and the owner writes to it. A merge into the default branch by Watchman, or with its pass, sees the line, whether it was written before the approval (the review reads it) or after (Go stops the merge) | the review ask of this spec. If refused: Watchman passes such a line on to the parent agent, a new kind of message with rules of its own |
| D11 | Watchman keeps the owner's lines of the goal's sessions in the database, redacted, until no goal handed over is left above them, also after the session itself was closed or deleted | the review ask of this spec. If refused: a session is not closed by Watchman before its umbrella is merged, so finished sessions stay in the list, and one the owner deletes takes its lines with it |

## Approaches

- **A. Fold, open as itself, writable (picked).** Nothing extra on screen, and no need to decide in advance whether the owner goes in.
- **B. Open read-only.** No double answers, but one correction means going through Watchman's chat or taking everything back.
- **C. Hide sub-sessions, list them only inside the Watchman view.** The cleanest list, but the live work cannot be watched.

## What the owner sees

Mockup: [`docs/design/mockups/watchman-sub-sessions/`](../../design/mockups/watchman-sub-sessions/README.md) (light and dark). Every new state, and the screen of today it changes:

| State | Mockup | Today's screen |
|---|---|---|
| Mac: the goal's other sessions folded, the default | 1a | sessions panel, always nested open |
| Mac: folded, one waits for the owner | 1b | same |
| Mac: open | 1c | same |
| Mac: folded, a sub-session on screen | 1d | same |
| Mac: a sub-session opened; its strip | 2a | the Watchman view of the parent's goal |
| Mac: the same strip in a split | 2b | same |
| Mac: a session of the goal that was also handed over itself: the Watchman button's menu | 2c | the button's menu of today, one more item on top |
| iPhone: umbrella row folded and open, the count is 1 | 3a, 3b | With Watchman block, one row per covered session |
| iPhone: a sub-session's Workchat | 3c | the Watchman overview of the parent's goal |
| Both: a question left because the owner's lines could not be read, or a review left because there are too many of them or a conversation is gone | 3d | the journal's Waiting for you card, a new reason text |
| Both: a merge the owner stopped with a line (a PR, a task) | 4a, 4b | the merge card, which says the merge is the owner's on this project |

## Part 1: which session shows the Watchman view

Take the live sessions of one workbench that Watchman covers and that show the same goal. Exactly one of them, the **umbrella**, shows the Watchman view. The first by this order:

1. a session with an arming row of its own;
2. a session bound to the goal's own target;
3. a top-level session before a sub-session;
4. the lowest session id.

Every other one keeps its terminal, Workchat and mode button, and knows its umbrella.

| Case | Shows |
|---|---|
| Sub-session on a task under the parent's goal, or with the parent's target | its own modes; umbrella = the parent |
| Sub-session of a sub-session | its own modes; umbrella = the top session |
| Session with a nested goal of its own | Watchman view (another goal) |
| Parent finished or deleted, two sub-sessions live | the older has the Watchman view, the other its own modes |
| Target handed over, three sessions on its tasks, none on the target itself | the oldest has the Watchman view, the others their own modes |
| Two sessions of one goal, both handed over themselves | the one on the goal's own target; when neither or both are, the top-level one; when that ties too, the older. The other keeps its own modes and its Watchman button with Take back |
| Covered, no goal | as today |
| A loop of parents | the order never walks parents, so it ends |

**The umbrella can move while the old one is still live:** the owner hands over another session of the goal, or a session is bound to the goal's own target. The order alone decides, nothing is remembered. Then:

- A pane that shows the goal's Watchman view goes on showing it: it switches to the new umbrella, and the chat and progress, which belong to the goal, stay as they are.
- A pane that shows the new umbrella's terminal or Workchat becomes the Watchman view, as at a hand-over today, drafts included. When both were on screen in a split, the split closes to one Watchman view.
- The old umbrella keeps the mode it had before the hand-over for its next opening.
- The iPhone does the same: an open Watchman overview stays on the goal; an open Workchat of the new umbrella becomes the overview.
- The remembered fold moves with the goal: it is kept per goal, not per session.

- **Mac:** `WatchmanArmedState` gains `umbrella: Int64?`, computed in `WatchmanArmingQueries.armedSessions`. `heldSessions` leaves out sessions with an umbrella, so `WorkspaceLayout.reconcile` gives their panes back in the mode they had. Every other reader of `heldSessions`/`heldState` is checked against the new meaning. "Is covered" still comes from `armedState`. `WatchmanArmingQueries.session(showing:)` returns the umbrella.
- **Go and the phone:** the `watchman_session` record gains `umbrella_session_id` (omitted when 0). `WatchmanSessionViewModel.screen` is `.watchman` only without an umbrella. An older tower sends none: the phone behaves as today. An older phone ignores it.
- The rule exists in Go and in Swift. One shared JSON fixture of the cases above is written by the Go test and read by the Swift test.

## Part 2: the lists

- The goal's other sessions fold under their umbrella, sub-sessions or not. Folded by default; the choice is remembered per goal on each device.
- The fold line reads `N sessions` (`1 session`) and, when any waits for the owner, `· M waiting for you`. **Waiting for the owner** means Watchman left something for the owner (a `parked` or `handed` item without feedback), a merge left to the owner that has not landed (a `queued` `merge` item with `owner_merge_since`, whatever left it to the owner), or an open ask or permission prompt that has no Watchman item queued or being decided. An ask Watchman is about to answer does not count.
- The session on screen stays visible under a folded line, as the finished group's pinned row does.
- ⌘1…⌘9 follow the finished group's rule in `docs/inventory/workbench.md` (PROJ-11, numbers): the folded rows are numbered only while the fold is open, and the one row shown under a closed fold gets no number. The switcher and ⌘K list every session.
- iPhone: a session with an umbrella has no row of its own in With Watchman and is not repeated in the plain sessions list. Any count of sessions with Watchman counts umbrellas.
- When Watchman no longer has the goal (Take back, goal reached), the sessions return to today's list and nesting. When only the umbrella ends, the next one takes its place (D7).

| Rule | Test |
|---|---|
| Folded by default, remembered per goal | panel sections: first show, after a toggle, after a restart, after the umbrella moved, a second goal unaffected |
| `N sessions`, singular | presentation: 0 (no line), 1, 2 |
| `M waiting for you` | one row per kind: parked item, handed item, open ask without an item, permission prompt without an item, a merge left to the owner by the setting and by a line count; a merge item Watchman still works on, one that has landed, an ask queued or being decided, a parked item with feedback do not |
| The session on screen stays visible | folded with it on screen, then with another on screen |
| ⌘1…⌘9 | closed fold: neither the folded rows nor the shown one has a number; open fold: all have; ⌘K lists all |
| iPhone block and count | list model: one umbrella with two others gives count 1 and no repeat in the sections |

## Part 3: inside such a session

- The strip (Mac) and the top of the Workchat (iPhone) show `With Watchman · “<umbrella title>”`. A click opens the umbrella. It takes the place of `↖ from “<parent>”` when both name the same session.
- Take back stays refused there; the existing help text names where to do it.
- In a split the line is the shield icon with the words as its tooltip.
- A session with an umbrella and an arming row of its own keeps the Watchman button (it holds Take back); the line is then the first item of its menu.
- Writing uses today's paths. The existing gates already keep Watchman from typing over the owner's draft (PROJ-12, `HoldIfPromptText`) and from overwriting an answer the owner gave first (WATCHMAN-02).

## Part 4: Watchman reads what the owner wrote

Today neither the twin's input (`watchman.Item`) nor the check-in's digest (`watchmangoal.CheckinDigestData`) has what the owner typed in a session.

**What counts as the owner's line.** `KindOwner` entries written since the hand-over that are not `sessionfeed.TypedByOthers`, after `instructions.StripAppStartPrompts`: "Work on target #…" and the like are typed by the app. An entry with nothing left is skipped. The newest 10, at most 4,000 characters in all, oldest first, with their times, redacted like the situation. One function gives them to both readers. A line counts only in its own session and is not copied to the others; the one exception is a review before a merge and that merge ("The merge" below), which read a set of sessions.

**Read result**, three outcomes and never a silent one:

| Feed | Outcome |
|---|---|
| read in full, no owner's line | no lines; not a failure |
| the session never ran a conversation | no lines; not a failure |
| the session ran one, its transcript is missing, and its lines were saved to the end ("Saved lines") | the saved lines; not a failure |
| the session ran one, its transcript is missing, and they were not | failure (today the feed gives an empty result without an error; the reader checks for it) |
| read in part (`Partial`, `instructions.ErrPartialFeed`), an error, or no answer in 5 s | failure |

**Saved lines.** Transcripts do not live as long as a goal: Watchman closes a merged session and its row is deleted, and Claude Code removes old transcripts after about 30 days. So the daemon keeps the lines.

- A new table (one migration) holds, for each session Watchman covers: the session's id and title, its target and parent, the goals over it, the owner's lines (redacted, with their times), and the time up to which the transcript was read in full. It has no foreign key to `terminal_sessions`, so a delete leaves it.
- It is written after any read above, when the agent's turn ends, when the session finishes, and before Watchman closes a session (after a merge or in a check-in). Writing the same lines again changes nothing.
- A close waits for it: a read that fails keeps the session, with today's Kept line and a new try after 5 minutes. A transcript that is already gone does not hold the close; the session is recorded as not read to the end.
- A reader joins the saved lines with the transcript. A deleted session is in the set by its saved parent and by where its saved target is on the board now; when that target was deleted too, by the goals saved with it.
- "Saved to the end" means the transcript was read in full after the session's last turn.
- A session's rows go when no goal handed over is left above it. A goal inside another one that is reached or taken back removes nothing while the outer goal goes on. Nothing else reads them, and they are not sent to the phone.
- After the update the first pass saves every session the goals in hand still have.

**The twin.**

- Before each model decision for a covered session it puts the lines into a field of their own, `owner_lines`. The prompt says: these are the owner's words in this session; where they conflict with the profile, precedents or instructions, they win; the newest wins among them. A merge has no model decision, so it has a rule of its own: any owner's line after the review stops it ("The merge" below, D9).
- They never lift a hard limit: those checks run in Go before and after the model and do not read this field (WATCHMAN-01).
- **When the agent stands and waits for the answer** (a command check, kind `guard`, and a permission prompt, kind `permission`), neither a failed read nor a new owner's line pauses, holds or parks the item:
  - A failed read is tried again at once. After the third the call is refused with `could not read what the owner wrote in this session; try again in a minute`.
  - A new owner's line starts the decision again at once, with the line. After the third start the call is refused with `the owner is writing in this session; try again in a minute`.
  - **These two refusals are not remembered.** Today a refusal of a command check stands for 30 minutes for the same call (`GuardPassFor`); these do not, so the same command run again is checked anew. They never take away a pass the owner or Watchman already gave; the one exception is Watchman's pass for a merge ("The merge" below).
  - A prompt refused this way is journalled as sent back to the agent, not as left to the owner. A request the owner answers first stays his, as today.
  - A command check that fails on the read counts in today's rule of five failed checks in a row (one card to the owner). One refused because the owner is writing does not. The limits on checks per session and hour stay.
  - What is parked for another reason (a hard limit, learning) is parked as today.
- **Every other item:** a failed read is an ordinary failed attempt of the item and counts in today's `MaxAttempts` (3) with every other kind of failure. After a failed read the item waits 30 s, after the second 5 min, so a short fault does not use up the attempts. The attempt that reaches the limit parks the item with the reason of that last failure; for a read it is `could not read what you wrote in this session`.
- The twin reads the lines again right before it applies the decision. A new line drops the decision; an item of any other kind is held until 60 s after the owner's newest line, then decided anew. This is not a failed attempt and has no limit: it lasts only while the owner is writing.
- The backtest has no session and sends no `owner_lines`.

**The merge.** Watchman merges without asking the model, so Go applies the owner's lines itself.

- **One set of sessions** is read by the review before a merge and by the merge itself, so a line is seen by one or the other:
  - a task's branch: its session, its sub-sessions at any depth, the helpers whose approved work waits for this merge (`HelperMergeWaits`) and the session started to make the merge;
  - an umbrella branch: every session on the target that carries the branch and on any target under it, at any depth, with their sub-sessions. Goals do not limit it: a task under the umbrella may have a goal of its own, and its sessions' work lands in the same branch. The Watchman view (Part 1) still goes by the goal.
  - Finished sessions are in the set, and so are closed and deleted ones, by their saved lines. The review and the merge each make the set anew, so a session added in between is read by the merge.
- The review that comes before a merge is a model decision. Its `owner_lines` hold the lines of the whole set, each with its session's title. Its prompt adds: when the owner's words in any of them say to wait or not to merge, and no later line takes that back, do not approve, leave it to the owner. "Thanks" in a finished sub-session stops nothing here: the model judges the meaning.
- This review does not cut the lines to the newest 10. It gets every line no approval of this branch has read, up to 40,000 characters in all. When they do not fit, Watchman does not approve and leaves the review to the owner: `you wrote more in these sessions than Watchman can read before a merge`.
- The re-read right before the approval is applied covers the whole set. A failed read of any session in it is a failed read of the review.
- **A conversation that is gone** and was not saved to the end will not come back, so it is not tried again: the review goes to the owner at once, with `the conversation of “<title>” is gone; check that you did not ask to wait`. His approval covers the whole set, so that session does not stop this branch's merge or its later reviews: a session with no turn after an approval that covers it is not read again. Found first at the merge, such a session parks the merge at once with the same reason; found at the agent's own merge, it makes the check the owner's stop, not a "try again".
- After the approval, any owner's line in the set that no approval of this branch has read makes the merge the owner's. Go does not judge what the line says. It takes the path of today's merge left to the owner (`stopForOwner`): the item waits with its card, nothing is parked, and a merge the owner makes is found by the next pass. It stays the owner's for this approval, whatever the project's merge setting says. The card says why ("The card" below).
- The lines are read at every place where Watchman lands a branch or has it landed:

| How the branch lands | Where the lines are read |
|---|---|
| Watchman merges the PR (a task with no umbrella, or the umbrella into the default branch) | right before the merge call, where the arming is read again |
| Watchman asks the agent to merge a task branch into the umbrella (`notInUmbrellaLine`) | before the request, and again right before it is typed, also when it was held for the session (`fixStillOurs`) |
| Watchman starts a session to make that merge, or tries a failed start again | right before the start (`mergeStillOurs`) |
| The agent runs a merge of a PR into the default branch itself and asks for a pass (`guardMergeCheck`; under `auto_merge: all` Go gives it on green CI, with no model and maybe no review) | before the pass is given, and again when the command takes it (`TakeMergeGuardPass`) |
| The request is already typed or the session started, and the branch has not landed | on each pass that waits for it: a new line makes the merge the owner's, as when the setting changes today |

- The sessions told not to merge are today's: the item's own and the one started for the merge. The line is `Watchman: The owner wrote after the review: do not merge <branch> into <umbrella> unless the owner tells you to.`
- **Which lines an approval has read:** in each session its review had in the set, the lines up to the approval; in a session added later, none. Only approvals of the same branch count: a task approved into the umbrella does not hide its "not into main yet" from the umbrella's review. An approval the owner gave himself has read every line of the set up to it.
- **The agent's own merge** may have no approval to count from. A line counts there when it is newer than the latest of: the hand-over of its session, the last approval of this branch that read its session, the last merge of this branch that landed, the owner's last yes to a merge of this branch. The sessions are the set of the same branch and the one that runs the command.
  - Such a line makes the check the owner's stop, as a project setting that does not cover the merge does today (`guardMergeToOwner`), with `the owner wrote in this session after the last review`. The owner allows it with today's button.
  - A pass Watchman gave before the line is not taken: it is withdrawn, and the command becomes the same stop. A pass the owner gave holds: it is his own yes to this merge.
  - A failed read gives no pass. During the check it follows today's failed read of the pull request (three attempts, a minute apart, then refused, not remembered). When the pass is taken, within the hook's own time limit, the command is refused with `could not read what the owner wrote in this session; try again in a minute` and the pass stays.
- **The card.** `OwnerMergeCard` gets an optional `reason`; its one value is `owner_wrote`. It is stored with the card and stays for this approval. It is set only when the setting alone would leave the merge to Watchman. The Mac (`OrchestratorMergeCardText`) and the iPhone (`WatchmanMergeText`) then write, with today's buttons:
  - a PR: `PR #12 is approved and green. You wrote after the review, so merging into main is yours.`
  - a task: `Task Inbox cleanup is approved. You wrote after the review, so merging it into feature/quiet-start is yours:`
  - The "Not in … yet" and "Checking…" forms do not change. With no reason, an unknown one, or an app older than the field, the card shows today's text. Mockup: 4a, 4b.
- A request to fix a conflict or failed CI is not stopped: it merges nothing into the umbrella or the default branch, and its push goes through a new review, which reads the lines.
- A later review round of the same session approves anew, with the line read, and today's rules give it a merge of its own.
- A failed read is a failed attempt of the merge with today's pause (`mergeRetry`); at the third the merge is parked with the read's reason. Right before typing a request a failed read drops the line, and the next pass starts over. Watchman never merges, and never asks for a merge, on an unread session.
- A branch that has already landed is recorded as merged, as today. A merge already called or made is not undone.

**The check-in.**

- The digest carries each covered session's `owner_lines`, with the same sentence about whose words win.
- For a session whose lines could not be read the digest says so, and Go refuses every act of this turn on that session (`message_session`, `watchman_agent_line`, `answer_ask`, `restart_session`, `stop_session`, `close_session`): `could not read what the owner wrote in this session; report it`.
- Go also refuses these six when the owner wrote in the session after the digest was made: `the owner wrote in this session since this check-in began; leave it`. The next check-in sees the line.
- A refused call does not count in the turn's budget, as today. The list `CheckinActs` does not change.

## Failures and races

| What happens | Result | Test |
|---|---|---|
| The arming cannot be read yet at launch | no session changes its panes until the first read, as today | layout keeps its stored panes while `heldSessions` is nil |
| The umbrella finishes or is taken back while its sub-session is on screen | Take back: the sub-session stays in its own mode, the line goes. Finish: the next session by the order takes the Watchman view | `WorkspaceLayout`: both transitions, single pane and split |
| The owner is typing in a sub-session when it turns into the Watchman view | the draft is kept, as at a hand-over today | the draft survives and `SessionLineHint` shows |
| The umbrella is deleted between the click and the open | today's "That session no longer exists." line | the line's click with a missing session |
| The feed read fails | queued again; at the third attempt parked with the read's reason | twin: 1, 2 and 3 read failures; a mix of two model failures and one read failure, and the reverse: parked at the third with the last one's reason |
| Watchman closed a task's session after its merge, or the owner deleted it | its saved lines still reach the umbrella's review | the set: a line in a closed and in a deleted session; two sub-session levels, the middle one deleted |
| The lines cannot be saved before a close | the session is kept, tried again after 5 minutes; closed at once when its transcript is already gone | close after merge and `close_session`: a failed read, then a good one; a missing transcript |
| Claude Code removed an old transcript | saved to the end: nothing changes. Not saved: one review goes to the owner, and after his approval the branch goes on | the reader: missing with and without the full save; review: left at once, no retries; then approved by the owner: the merge and the next review pass; first found at the merge and at the agent's own merge |
| The goal is over or taken back | its saved lines are deleted, unless an outer goal goes on | upkeep: both, another goal's rows stay; an inner goal reached and taken back under a live outer one: the rows stay, then go with the outer |
| The owner writes "not into main yet" in a session of a goal inside the umbrella's goal | the outer umbrella's review reads it; after the approval the line stops the merge | the set: an inner goal live, reached with its sessions closed, two goals deep; a target moved out of the umbrella is not in it; a deleted target |
| The transcript is missing and was not saved to the end, or was read in part | a failure, never "no lines" | the reader: missing after a run, never ran, partial |
| The app's start prompt is the only "owner" entry | no lines | the reader: start prompt alone, and with the owner's own text after it |
| A command check or a permission prompt cannot read the lines | refused after three tries with no pause, never parked for this; for command checks one card after five in a row | guard and permission: one failure then a read, three failures; guard: five in a row |
| The owner writes "do not merge yet" before the review | the review reads it and leaves the branch to the owner | review: the line is in the input; a decision that leaves it queues no merge |
| The owner writes "do not merge yet" in a sub-session, its parent merges the branch, then the umbrella is reviewed | the umbrella's review reads the line and leaves it to the owner; nothing goes into the default branch | review of the umbrella: a line in a live and in a finished session of the goal, older than the approval; review of a task: a line in its sub-session and in a sub-session of that one; a line written before the task's own approval into the umbrella is in the umbrella's input; a session of a goal that is not under the umbrella's target is not |
| A session joins the goal after the umbrella's approval and has an owner's line | the merge becomes the owner's, also when the line is older than the approval | merge: such a session with an older line, with none |
| More lines before a merge than the review can take | left to the owner, no approval | review: 40,000 characters and one more; the 11th line is still in the input |
| The owner writes anything between the approval and the merge call | no merge call; the owner's card | merge: a line after the approval, a line before it (merges), a line between the first read and the call; a new approved round merges; an umbrella with a line in another session of the goal, live and finished |
| The owner writes after a task was approved, before the agent is asked to merge it into the umbrella | no request, no session started; the owner's card | task merge: a line before the request, one while the request is held for typing, one before the start and before a retried start; no line (asked as today); a line in a helper and in a sub-session |
| The owner writes after that request was typed | the merge becomes the owner's; both sessions are told not to merge | task merge: a line while waiting, in the item's session and in the started one; the branch landed first (recorded as merged) |
| The owner merges after such a stop | found by the next pass, settled as the owner's merge | the gate: a PR and a task landed after the stop; the setting "Watchman merges" does not take it back |
| The agent runs `gh pr merge` itself after the owner wrote | no pass; the owner's stop | merge check: a line after and before each of the four moments, no review at all, a line in another session of the goal for the umbrella's PR; the owner's yes, then the merge goes through |
| The owner writes after Watchman gave that pass, before it is used | the pass is withdrawn; the owner's stop | taking the pass: a line after Watchman's pass, a line after the owner's own pass (holds), no line |
| The lines cannot be read for that merge | no pass is given or taken; the agent is told to try again | merge check: one and three failures; taking the pass: a failure and a timeout, then a read (the pass still works) |
| A folded session has a merge left to the owner | the fold line counts it | the `M waiting for you` test above, on the Mac and the iPhone |
| The card is read by an older app, or has an unknown reason | today's text | Mac and iPhone card text: `owner_wrote` for a PR and a task, no reason, an unknown one; Go: the reason is stored, kept on the next pass, absent when the setting leaves the merge to the owner |
| A session cannot be read before the merge | retried, then parked; no merge call and no request to merge | PR merge and task merge: one failure then a read, three failures; a failure right before typing |
| The same command runs again after such a refusal | checked anew, also within 30 minutes; a pass given before still holds (Watchman's pass for a merge does not after an owner's line, "The merge") | guard: a repeat after each of the two refusals, a repeat after an ordinary refusal (still stands), a repeat with a pass |
| The owner writes during a command check or a permission prompt | decided again at once; refused after the third start, not counted as a failed check | guard and permission: one and three new lines, the failure count unchanged; the owner answers the prompt first |
| The umbrella moves while it is live | the open Watchman view follows the goal; the new umbrella's own pane becomes the view | `WorkspaceLayout` and the phone's session screen: by a hand-over and by a bind; single pane and split |
| A check-in meets an unreadable session, or the owner writes during it | every act on that session is refused, others go on | check-in gate: both refusals for each of the six tools, a second session unaffected |
| The feed read hangs | bounded by a 5 s timeout, counts as a failure | twin with a blocked reader |
| The daemon dies between the read and the apply | the lease ends and the item is decided again with a fresh read, as today | twin: expired lease reads the lines again |
| The owner writes while the model decides | the decision is dropped; decided anew after 60 s of quiet; no attempt is used | twin: one and four new lines in a row, attempts unchanged, never parked |
| The owner writes after the decision was applied | nothing is undone; the next decision reads the line | twin: the line is in the next item's input |
| Take back between the read and the apply | today's rule for an item under way | existing twin test passes unchanged |
| The phone is older than the tower, or the tower older than the phone | today's look | Kit: decode with and without the field |

## Contracts and guard tests

| Contract | Change |
|---|---|
| WATCHMAN-01 | additive: one more condition before a merge, a request to merge or a pass for one (it can only stop one; the pass is still given without a model; the gate and its other checks do not change), and a test that an owner's line asking for a hard-limit action does not lift the limit |
| WATCHMAN-02, PROJ-12 | unchanged; their tests pass as they are |
| PROJ-11 (sessions panel: fold, pinned row, numbers) | additive: a second fold under the umbrella by the same rules; the finished group does not change |
| WATCHMAN-04 | additive: `owner_lines` are read only for a covered session. Coverage does not change |
| WATCHMAN-10 | additive: two more refusals for a check-in's acts on a session; its list, budget and scope do not change |

Tests that assert a covered sub-session shows the Watchman view are updated to the rule of Part 1 and named in the plan. No `Test<Module>NN_` guard is edited. If one turns out to need it, the work stops and the owner is asked.

Docs in the same change: `docs/features/watchman.md`, `workbench.md`, `mobile-companion.md`; the guide pages `watchman-view.md`, `iphone-watchman.md`, `workbench/sessions.md`.

## v1 limits

- D7: when no session holds the goal itself, the oldest session at work shows the Watchman view and its own conversation is behind it. Take back is the way in.
- Starting the next task and closing a task already done on the default branch follow the board, not the conversations: a line in a session does not stop them. Taking the goal back, or changing the task on the board, does. A closed task has Undo, as today.
- Any line after the review stops the merge, a "thanks" too. The owner then merges himself from the card (**Open PR**, **I merged it**), or tells the agent to merge.
- D10: an agent that merges a sub-session's branch into its own does it by itself, without Watchman. A line in the sub-session does not reach that agent; the owner writes to the agent that merges.
- Under `auto_merge: all` one line to an agent makes its next own `gh pr merge` ask the owner, even when the line was "merge it".
- The owner and Watchman can both write to an agent within seconds of each other. Both lines arrive; the agent sees both.
- A session deleted while its agent still works loses the lines of that last turn, unless a read saved them.
- The fold is remembered per device, not synced.

## Left to the builder

Names, view structure, the exact place of the fold line on the iPhone, and how the feed read is cached.
