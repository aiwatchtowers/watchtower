# Watchman — what the owner wrote in a session

The owner can type into any session Watchman covers, at its terminal, in its Workchat or from the phone. The line goes straight to the agent. Watchman reads it too before it decides for that session, merges its work or acts on it in a check-in. Part of [watchman.md](watchman.md). Which session has the Watchman view: [watchman-view.md](watchman-view.md). Guide: [watchman-sub-sessions.md](../guide/features/watchman-sub-sessions.md).

Spec: `docs/superpowers/specs/2026-12-31-watchman-sub-sessions-view-design.md`. Contracts WATCHMAN-01, 04, 10 in [docs/inventory/watchman.md](../inventory/watchman.md).

## Rules

- **The owner's words win** over the profile, the precedents and the instructions. They never lift a hard limit.
- **A failed read is never "the owner wrote nothing".** `ErrUnread` means try again; `ErrGone` means a transcript is missing and lines in it may be lost. Both leave the decision undone or to the owner.
- **Only covered sessions are read** (WATCHMAN-04). Lines count from the hand-over on.

## Which lines count

`internal/ownerlines` reads the transcript of each conversation of the session through `sessionfeed.ReadMainFrom`, for every agent kind ([session-chat-feed.md](session-chat-feed.md)).

- **Left out**: what an agent, an automation, the Watchman chat or the app typed (`TypedByOthers`), and a session's first prompt when one of them wrote it. `terminal_sessions.start_prompt_sha256` keeps the hash of such a prompt, never its text; `workbench session start` takes `--agent-brief` and `--automation-run` for it, and every start of Watchman's own (`watchmanStarts`) keeps one. A prompt the app types itself (Work on It, the plan-first sentence, the set-up of a new workbench, the fix of a board drift, an umbrella's brief) goes only as a whole line (`StripWholeAppStartPrompts`): words that merely begin like one are his.
- **In doubt**: a line that mixes the owner's words with others', or whose author cannot be told, is kept behind `sessionfeed.DoubtMark`. It can only make Watchman more careful.
- A line queued while the agent works counts at once, in doubt until the agent takes it. So do the words typed at a refused tool call, in Claude Code's main conversation.
- Secrets are redacted before a line is stored or shown. A decision gets the newest 10 lines, at most 4,000 characters (`Newest`); a longer line keeps its two ends.

## Saving

Transcripts go away: a close, a cleanup, a `/clear`. So the daemon saves the lines (`Reader.SaveDue`) at its start, with each pass of the twin and every 60 s: after a turn ended, after a finish, after a hand-over that reaches further back, and when a transcript grew (by 1 MB while a turn runs). A failed save is tried again after 5 min.

- **A close saves first**: a check-in's or the chat's `close_session` and the close after a merge. When that fails the session stays, with `could not save what you wrote in this session`.
- **A missing transcript** is no loss when it was saved to its end, or when the agent never started that conversation. Otherwise the session reads as gone. A later line of the owner in that session settles it, and so does what he does with the item left to him; for a review or a merge only his approval does.
- **The prune** (`PruneOwnerLines`, in the upkeep) keeps the rows while the session is covered or a handed-over goal stands over it, and for as long as a Take back can be undone. What the owner's own approval had read covers every session of its branch, so that row stays longer: while any session of the workbench is kept by the same rule.

| Table | Holds | Writers |
|---|---|---|
| `watchman_owner_sessions` | per session: its place under the goal, its conversations with their cursors, how far it was read | the save; the prune deletes |
| `watchman_owner_lines` | the redacted lines | the save; the prune deletes |
| `watchman_owner_reads` | per approved round: how far each session of the set was read | the approval's transaction, Watchman's or the owner's |

The daemon and the CLI may save one session at once. Each write is one transaction that starts from the stored cursors, and lines are unique by session, conversation and record, so the later save adds and never loses.

## Before a decision for one session (`owner_lines.go`)

An ask, a document review, a handover and a `check` ask read the lines before the model and once more before the answer is written.

- **The prompt** is `watchman.decide` with the field `owner_lines`. "Wait for me" gives `owner_only`. A `check` ask has a fixed answer and gets a sentence that the owner's word in the session comes first.
- **The owner is writing**: a line newer than the first read puts the item back until 60 s after the newest line, with its attempt given back.
- **The read failed**: again after 30 s, then 5 min. The third failure parks with `could not read what you wrote in this session`.
- **A conversation is gone**: parked at once with `the conversation of “<title>” is gone; check that you did not ask to wait`.

### Checks of commands and permission prompts (`owner_wait.go`)

The agent stands and waits, so these do not park for a bad moment.

- Three failed reads refuse the call: `could not read what the owner wrote in this session; try again in a minute`. Three new lines in a row: `the owner is writing in this session; try again in a minute`. Neither answer is remembered, so the same call is checked anew. Failed reads count among the five failures after which the owner is told; his writing does not.
- A conversation that is gone makes the call the owner's: a stop card with **Allow once** and **Don't allow…**, or the prompt itself.

## Before a merge

One approval lets the work of several sessions through. So a review that can end in a merge reads the **merge set** (`db.WatchmanMergeSet`): every session whose work lands with the branch. Finished, closed and deleted ones count too. It starts from the session of the branch and, for the agent's own merge, the one that runs the command.

| Tie | In the set |
|---|---|
| sub-sessions of a session in the set, at any depth | yes |
| a restart of a session in the set, and what it was restarted from | the whole chain, with the sub-sessions of each |
| a session above one in the set | when it, or one of its restarts, worked on the branch or its row is gone; then with all its sub-sessions |
| a helper whose approved work waits for a session in the set; a session started to fix the branch's merge | yes |
| a target that carries the branch, an umbrella's or a task's own (none for the default branch) | every session on it and under it |
| the same branch, no other tie | only while Watchman covers the session |

"Worked on the branch" goes by its name, in the session's worktrees or an approval that read the session; `main` and `master` tell nothing. A restart by Watchman or from the chat writes `terminal_sessions.restarted_from` (`linkRestartTx`); **Start the agent again** on the Mac starts a new session with no link. The column is no foreign key and is saved with the lines, so it still leads on when a session of the chain was deleted.

**The review** (`review_owner_lines.go`) gives the model every line of the set, up to 40,000 characters, and reads it again before the approval or the request for changes. The approval's own transaction stores how far each session was read. These leave the review to the owner:

| The card says | When |
|---|---|
| `could not read what you wrote in this session` | three failed reads, of any session of the set |
| `the conversation of “X” is gone; check that you did not ask to wait` | a transcript is missing and was not saved to its end |
| `“X” is not handed to Watchman; check that you did not ask to wait there` | a session of the set is not covered, so it is not read |
| `you wrote more in these sessions than Watchman can read before a merge` | over 40,000 characters |

**The merge step** (`merge_owner_lines.go`): a line in the set that no approval of the branch has read makes the merge the owner's, whatever **Who merges** says. It looks before the merge call on a pull request, before it asks an agent to merge, right before that line is typed, before it starts a session for it, and on each pass while it waits.

- The merge card's JSON then has `reason: "owner_wrote"`, and the card says "You wrote after the review, so merging into `<base>` is yours." (`WatchmanMergeReason`, one copy for both apps; an unknown reason shows the card's usual words). `reason` can be stored before the card is up, with `owner_merge_since` still empty.
- The agents are told once: `Watchman: The owner wrote after the review: do not merge <branch> into <umbrella> unless the owner tells you to.`
- Fix requests for a conflict or red CI go on. They merge nothing.
- A read that failed is a failed attempt, tried again after 10 min; the third parks.
- A session that is gone or not handed over, first found here, parks the merge at once with the words of the table above.
- **The card stays for that approval**, whatever the setting becomes. The owner merges, or a later round that Watchman approves, with the line read, gets a merge of its own.

**The owner's approval** (`db.ApproveReviewRoundOn`, from the Mac's **Approve** and `review approve`) counts as having read the whole set up to that moment, so nothing written before it stops a later merge. Only it settles a session that is gone or not handed over: it then also queues the merge that waited for that, when the work is still handed over, the approved tree is the branch's head, no parent works on the same branch and the card was not marked done. The merge step applies **Who merges** and every gate of [watchman-merge.md](watchman-merge.md). After any other reason his approval queues no merge.

### The agent's own merge

Under `auto_merge: all` an agent's `gh pr merge` can run on a pass of Watchman ([watchman-passes.md](watchman-passes.md)). After a line of the owner it gets none (`OwnerWroteBeforeMerge`, one copy for both looks).

- **From when a line counts**: this merge may have no approval, so a line counts when it is newer than the latest of four moments: the hand-over of its session, the last approval of the branch that read the session, the last merge of the branch that landed, and the owner's last yes to a merge of it.
- **The daemon** looks after the GitHub reads, right before it gives the pass. A line makes the merge the owner's stop, and the agent reads `Watchman: the merge of pull request #N waits for the owner: the owner wrote in this session after the last review. Continue with other work.` A session that is gone or not handed over does the same, with the words of the table above; only the owner's approval settles it, and what came after that approval too while the pull request's head is the one he approved. A failed read is tried again each minute, three times in all; then the agent is told to try again.
- **The hook** looks once more before the pass is taken. A line, or a session that is gone or not handed over, turns the unused pass into the owner's stop (`WithdrawMergePass`). A failed read leaves the pass, and the agent reads `Watchman: could not read what the owner wrote in this session; try again in a minute.`
- **The owner's own pass** (**Allow once** on that stop) is taken first and without a read: that one merge runs, whatever he wrote. A commit pushed after his yes makes another merge, which Watchman checks itself: his yes is one of the four moments, so only a line after it stops that one.
- **The hook's time**: an agent ends a hook after 5 s, and a hook that is ended refuses nothing. So the read gets 1 s and the whole answer 3.5 s; past that the call is refused with `Watchman cannot check this now. Try again in a minute, or do it another way.` A call already refused has until 4.5 s to write the owner's card; past that there may be no card, and a line on the hook's stderr says so. No pass is taken with half a second or less left.

## In a check-in

The prompt carries `owner_lines` of each session, or `owner_lines_unread`. Six acts on a session ask the gate (`internal/orchestrator/checkin_owner.go`): `message_session`, `watchman_agent_line`, `answer_ask`, `restart_session`, `stop_session`, `close_session`.

- Refused with `could not read what the owner wrote in this session; report it`, or `the owner wrote in this session since this check-in began; leave it`. A refusal does not count in the turn's budget.
- What the turn had read is in `orchestrator_turns.grants` as `owner_lines:7=3,12=0,15=unread`, counted from a time before the read, so a line written in between is seen as new. A rerun of the slot renews it.
- A stop, a restart and a close ask again right before they act; a close also after its save, which may be the first to read a line. A finished session whose transcript is gone may be closed.
- A new line of the owner makes a slot not quiet. The owner's own Retry or Regenerate has no gate.

## Limits

What stops more than needed:

- Any line stops the merge, a "thanks" too.
- A session of the set that Watchman does not cover leaves the review to the owner. When its last turn has no known time, it is named in each new round.
- After an update that brings this, a branch approved before it may show its merge card once. A review already waiting for the owner queues no merge after his approval.
- After a Take back the session is not read. A turn in it since then leaves the merge to the owner as "not handed to Watchman", for as long as the session exists or until his own approval.
- An agent that merges itself can be told "try again in a minute" more than once, while the daemon has not yet read a very long conversation.
- While a read before a held line is typed hangs, Watchman's other work waits for it, up to a minute.
- Two quick `/clear` in a row can read as a lost conversation once.
- When a prompt's author is not known (a session from before the update, or one the Mac app started without the CLI), the owner's first message stays in doubt.
- The brief of a tuning session (**Tune** in Analytics) is the app's text, with the workbench's name and figures in it. Nothing knows it, so it reads as the owner's words.
- An OpenCode log that stays a hole after a good export (full, or behind) is exported at each read. An export longer than the read may take (5 s, 1 s at a merge) leaves the session's item to the owner.

What is not noticed:

- An agent that merges a helper's branch into its own branch itself does not see what the owner wrote to the helper. Watchman sees it before the whole goes further.
- An agent that merged in the branch of a session with no tie of the table: that session is not looked at.
- A session tied by the branch alone is not looked at when it is not handed over (the old one after **Start the agent again** on the Mac can be such a session), nor once it is deleted.
- A pull request whose branch has another name than the local one: for the agent's own merge only the session that runs it, its sub-sessions and its restarts are looked at. Approvals of the local branch are not found either, so a line they have read still stops the merge, until his **Allow once**.
- Watchman's pass for a pull request whose branch is not recorded in it: the same sessions only. GitHub names the branch whenever a pass is given, so this is not expected.
- A line written during the last look before the agent's own merge, about 1.5 s.
- A line written after the owner's own approval whose turn the agent's state hook did not report: it is seen at the next save, up to a minute later. A merge in that minute goes on.
- An answer that was already being decided at a Take back is still given (WATCHMAN-04), and a line written after the Take back does not hold it.
- A restart from the chat made before the update that brings this is not followed.
- Starting the next task and closing one follow the board, not the lines.
- Words typed at a refused tool call are read in Claude Code's main conversation only.
- When an agent's message and the owner's comment after it arrive as one record, the comment is left out.
- A session deleted in the middle of a turn loses the lines of that turn.
- OpenCode's plugin that stopped in the middle leaves a log that looks whole; lines after that are not seen.
- A check-in compares the number of lines, and does not list finished sessions.

What the owner may have to do by hand:

- His approval with uncommitted changes in the tree, or from a folder whose branch cannot be told, queues no merge.
- A helper's work he approved himself, whose parent ended without landing it, gets no merge and no card.
- While the transcript of a running conversation is missing, its permission prompts are refused with "try again in a minute", and nothing tells the owner until the turn ends.
- The iPhone has no journal card for what is parked, whatever the reason. A parked diff review is not shown there at all. A parked document review stays an open ask, without the reason; a parked question is a closed ask whose answer carries it (`Parked for the owner: …`). Merge cards show their reason.

## Code and tests

`internal/ownerlines/`, `internal/db/watchman_owner_lines.go`, `internal/db/watchman_merge_set.go`, `internal/watchmanact/` (`owner_lines.go`, `owner_wait.go`, `review_owner_lines.go`, `merge_owner_lines.go`, `twin_guard_merge.go`), `internal/db/watchman_merge_pass.go`, `cmd/workbench_watchman_guard.go`, `internal/watchmangoal/owner_lines.go`, `internal/orchestrator/checkin_owner.go`. Tests beside them: `TestUnread_*`, `TestMergeSet_*`, `TestRestart_StaysInTheMergeSet`, `TestMergeOwnerWrote_*`, `TestSinceMergeMoment_*`, `TestGuardMerge_*`, `TestCheckinOwner_*`, `TestWATCHMAN01_OwnerLineDoesNotLiftAHardLimit`.
