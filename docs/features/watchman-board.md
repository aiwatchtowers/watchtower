# Watchman — board writes, tasks elsewhere and decisions from the goal chat

The goal chat can create and change targets under its goal, move tasks that the sessions already work on under another target, and record a decision of the owner. This note covers the rules of those writes, for the owner's own turn and for a check-in.

Overview: [watchman.md](watchman.md). The chat: [watchman-chat.md](watchman-chat.md). Check-ins: [watchman-checkin.md](watchman-checkin.md). Spec: `docs/superpowers/specs/2026-12-29-watchman-manager-design.md`.

## `create_targets` and `update_target`

Code: `tools.checkGoalCreate`, `tools.checkGoalUpdate`. Trust is seeded `execute` by migration 00279, so both run without a card, under the goal's target only. A phone's turn needs the Typing grant.

- **Every turn**: a new target with no parent goes under the goal. Refused: a target or parent outside the goal, status `done` or `dismissed`, full progress, and a text that names a hard limit. The owner's own turn may change the other fields and move a target within the goal.
- **No write closes a target above it.** When the last open child would leave a parent, or a closed one join it, and the status rollup (PROJ-05) would make that parent or any ancestor `done` or `dismissed`, the call is refused, in the owner's turn too, even when a later step of the same call would open it again. A `done` target above may follow the rollup to `dismissed`, but not over a target that is open when the call is done.
- `withGoalRollup` reads the status history the write left in its own transaction and rolls it back. Only a move the write itself makes is judged: a target above that was already dismissed stays dismissed over the new open work.

### In a check-in

- **Fields**: `update_target` writes only the title, the intent, the priority, and status `todo` or `blocked` with the block. Any other status, `column`, `parent_id`, `progress`, images, `branch`, `pr` and `folder` are refused (`checkinFields`), on the goal's own target too: with its branch cleared, a goal would count as reached before the branch landed. New targets carry no images; they may name a branch, PR and folder.
- **The owner's status wins.** The goal must be handed over. The check-in leaves the status of a target whose last move is the owner's, puts no block back that the owner took off, and puts nothing under a closed target. A write whose rollup would change the status of an ancestor the owner moved last is refused. Every check runs again inside the write transaction. The status history records the write as the agent's; the `agent_actions` row names Watchman.
- **Once per subject**: one `create_targets`, and one `update_target` per target (`checkinOncePerSubject`). A rerun of the slot has the same turn id and gets "already done in this check-in" with the stored result. A call that is a card, has not run, or whose process died (`InterruptedReason`) is refused in its own words, never called done.
- **A refusal after the row exists** leaves the row `failed` and dismissed (`Permanent`, `refusalOf`): no Inbox card and no Retry, which would run without the check-in's bounds. A tool says "refused" by the error's type (`tools.ValidationError`, `workbenchfolders.Refusal`). Another failure (a locked database, a silent host) keeps its card. In the owner's own turn a refused session or ask call keeps its row.

Limits of a check-in:

- It may replace the title, intent and priority even where the owner wrote them.
- It cannot add a task under a target the owner moved last when that would change its status; it reports the task instead.
- It cannot change the status of a task that stands in a board column, whoever put it there, and reports it. It may add a task under such a leaf when no status changes; the column stops showing until that task goes.
- A new task blocked by a plan hold gets the block after the create, by the plan-hold pass ([watchman-blocks.md](watchman-blocks.md)).
- The look it takes before it closes a session (`checkinCloseLook`, `checkinCleanLook`) does not tell "not merged" from "could not be read": both leave the row failed and dismissed with the reason, and the next check-in decides again.

## Tasks under another target

When the goal's sessions are bound to a target outside the goal, the tasks there are a **group** (`db.WatchmanGroups`, `watchmangoal.Elsewhere`, `internal/tools/watchman_adopt.go`). A bound target with children is its own group; a bound leaf's group is its parent; a loose leaf is itself; never higher. A comment-only link (`status_at` NULL) binds nothing. Progress names at most three, the most open leaves first (`elsewhere`), and no count has them; every turn's data lists them as `tasks_elsewhere`.

- **Clean** means a top-level group with no other goal's session or goal in it, while the goal has no task yet, and the goal's sessions are bound to the group itself or to two or more of its leaves that are not dismissed. Finished sessions count as foreign too; shells do not.
- **The move** is `update_target` with `parent_id` = the goal. A clean group moves without a card in the owner's turn and in the start turn (`Binding.StartTurn`, `startTurnMovesGroups` in `cmd/mcp.go`; an unreadable answer is no, so a card). A later check-in, or a group that is not clean, files a card; when the goal has tasks, the card says how many each side has and asks to check for doubles. What a move without a card needs is read again in the write transaction. A group already under the goal is refused as such, so a rerun moves nothing twice.
- **The parent it closes**: when the group is the last open task of its parent, the rollup closes that parent and maybe more above. The card names them (`tryAdoption` makes the move and rolls it back), and Approve closes only what the card named (`group_closes`). When the board changed and the move would close another target too, the row is refused (`db.WatchmanMoveStaleMsg`, `GroupMoveStale`) and Watchman files a new card. A move with no card never closes a target. A move that would close the goal is refused before any card is filed.
- **Who wins**: the row keeps the group's parent and every target above it (`group_parent_id`, `group_above`, added by `normalizeAdoption`, never by the model). Approve compares them with the board in its write transaction: a group the owner moved after the card was filed stays where it is and the row closes for good with a plain line, as does one whose chain above changed at any level. The owner's own turn moves a clean group whose card waits and closes that card in the same transaction (`settleAdoptionCards`).
- **No doubles**: `create_targets` in Watchman's own turn is refused ("The tasks exist under #N. Move that group first.") while a card of any group waits, also of one no longer named as long as a bound target is still inside (`db.WatchmanGroupHolds`), or while a named group is clean and not moved (`WatchmanGroup.Unsettled`). A group that is not clean and has no card holds only the start turn, which must file it.
- A declined card, or a move the owner undid, settles the group: new tasks may go under the goal and Watchman files no second card. The owner's own turn may always create, and may get a second card because he asked for it.

## Owner decisions

`watchman_decision_record(decision, owner_quote)` (`internal/watchmangoal`, trust seeded `execute` by 00285) writes a `session_decisions` row with `decided_by = 'owner'`, no session, a fixed `why` and the chat's goal target.

- It runs in the owner's own turn only. A check-in, another unattended turn and a turn of the live Slack chat are refused.
- A decision is up to 200 characters. The same text again (case and spaces folded) returns `already_recorded`.
- The quote is kept only when it is the owner's whole message of the turn, or one whole answer on a card, at most 300 characters, with no line the app added, no marked paste and no agent's line. Otherwise the decision is recorded without a quote.
- A decision recorded from the goal's chat shows on its card and in the "You: …" timeline row in the model's wording; the owner's own words are the stored quote (`owner_quote`, [session-decisions.md](session-decisions.md)).
