# Watchman — the journal and the morning feedback

The journal is the record of what Watchman decided, left to the owner or could not do, night by night. It is the built-in **Watchman** entry of the Inbox; Home has a tile for it. The owner judges decisions there, and the twin learns from it. Part of [watchman.md](watchman.md). On the phone: [watchman-iphone.md](watchman-iphone.md).

Specs: `docs/superpowers/specs/2026-11-16-watchman-design.md`, `docs/superpowers/specs/2026-11-21-watchman-tuning-design.md`.

## Where it shows

- **The Inbox entry** (`InboxFolderEntry.watchman`) exists while a workbench was ever turned on or any `watchman_items` row exists. Its row is the Go feed's `watchman` card (`internal/inboxfeed`, `db.WatchmanJournalSummaryTx`, [inbox-core.md](inbox-core.md)): `<n> waiting` over every night (parked and handed items without feedback, failed handover starts) and the newest night's counts.
- **The pane** is `WatchmanJournalView` over the app-wide `WatchmanJournalViewModel` (`AppState.watchmanJournal`): the nights, a workbench scope menu, a session filter, the night. Below `WatchmanJournalContent.splitWidth` it is one column with menus.
- `AppState.openWatchmanJournal(session:)` is the one way in from Home, the tray menu, the session view and the pane of a handed session without a goal. With a session it filters to it.
- The session view's side panel keeps that session's last 8 decisions.

## A night and its sections

- A night runs 12:00 to 12:00 local, built from calendar components so a DST day keeps noon (`WatchmanNight.start(of:)`, `end(of:)`). An item belongs to the night it was created in. A `watchman_gaps` span shows in every night it overlaps (`the Mac slept from <HH:MM> to <HH:MM>, nothing ran`). `WatchmanJournalQueries.nights(db, limit:)` reads the newest 30.
- **WAITING FOR YOU**: first one merge card per open merge on any workbench (`WatchmanJournalQueries.ownerMerges`, `WatchmanMergeCard`; its buttons go through `watchman.merged`, [watchman-merge.md](watchman-merge.md)), then `parked` and `handed` items without feedback.
- **Decided**: every other finished item but checks. An `unsure` item is a full card with the badge. `owner_first` items are lines (`the owner answered first`) and are never counted.
- **Checks nobody ran**: `kind = 'check'` without `check_done_at`.
- Outcome line: `the owner answered first`, `session ended` (`delivery = 'no_session'`), else the decision's outcome.
- **A stall** is its own card: the session's title, the stored `park_reason`, **Open session** and **Mark done** only. It counts as waiting until **Mark done**; Go's `WatchmanWaitingClause` and Swift's `WatchmanNight.waiting` must agree.
- **Autofinish cards**: merge (PR number, base, commit), relevance (the task, the reason, the commit, **Undo**), drive (the target finished or parked). `WatchmanItem.isAutofinish` keeps them out of the feedback.
- **The night rule** (`watchmanStartsNightClause`): guard answers and permission prompts sent back as a rewrite never start a new night and are not counted. They are plain lines under the decided items. A night with nothing else is titled `N commands`, the Inbox entry does not move for it, and the journal does not open on it.

## The busy line

It shows whatever night is open.

- `Deciding: <question>` while an item is `deciding` and its lease still runs, as Go's `CountDecidingWatchmanItems` has it. So a review Watchman died in leaves the line when its lease ends.
- `Waiting for learning (<p>%): <n> questions` while items wait for learning (`waitingForLearningByWorkbench`, Go's `WatchmanWaitingForLearning` rule): the count of the workbenches in scope, at the least learned one's known percent. An unknown percent is left out, not 0.
- `Waiting for learning — background AI is paused` while the consent is paused.
- `Watchman is not running — the daemon is stopped` above the journal when `watchman status --json` says `daemon_running: false` (`WatchmanCenter.daemon`). Unknown shows no line.

On screen the journal rereads on a GRDB observation (`WatchmanJournalQueries.observedTables`) and every 30 s, because the daemon writes from another process.

## Home

- The Watchman tile shows `Night: <n> decisions · <u> unsure` for the newer of tonight and last night that decided or parked anything (`homeNight`), and `N merges wait for you`.
- Quiet night: `Quiet night, nothing to decide.` Failed read: `Couldn't read last night.` with Retry.
- With Watchman on for no workbench (`WatchmanJournalQueries.isOn`) it offers **Turn On** (`AppState.turnOnWatchman()`): the Watchman section of the workbench used last, or the Workbench tab when there is none. An owner who left Home during that read stays where he went.

## Morning feedback

**Who writes.** The feedback columns of `watchman_items` (`feedback`, `feedback_text`, `feedback_at`, `check_done_at`, `owner_done_at`, `correction_sent_at`, `correction_problem`) are the owner's. On the Mac only `WatchmanFeedbackQueries` writes them. The hub's `watchman_feedback` writes the phone's judgement through the same compare-and-set (`db.WatchmanItemFeedback`), with `feedback_device`.

- **OK and Correct…** write only on a finished decision not judged yet: `feedback = ''`, `state = 'done'`, outcome `answered`, `approved` or `changes`, no check, no guard item, no prompt sent back as a rewrite. So learning never reads a non-decision as one (WATCHMAN-03). A second tap writes nothing. A blank correction is refused.
- **That rule is written three times:** `db.WatchmanTwinDecisionSQL`, `WatchmanFeedbackQueries.judgeableSQL` (the same text, `TestWatchmanItemFeedback_SamePredicateAsTheDesktop`), and `WatchmanTwinDecision` in `WatchtowerInterface`, which the Mac's journal and the phone's feed use. Change all three together.
- **Mark done** (`ownerDone`) is for a parked or handed item and a handover whose next session failed to start. The item leaves WAITING FOR YOU and every count, and feedback stays untouched, so nothing is learned. An **OK** there would teach an empty choice.
- **A check** has **Mark done** (`checkDone`, once). A stopped command has **Allow** and **Don't allow…**.
- **Open session** shows only while the session's row exists, and never starts a stopped session. After a correction started one it opens that one, until the app is relaunched.

### Correct…

`WatchmanCorrectSheet` stores the text first, then sends one line: `Watchman decided "<question>" as "<choice>" while I was away. My correction: <text>`.

- It goes through `SessionLineDelivery` (`LineKey.watchmanCorrection(itemID)`, PROJ-12) when the session takes it. With no session, a new session starts on the item's target, or in its workbench, with the line as its first instruction. The journal never arms it; a target the owner armed still covers it.
- `correction_sent_at` is set when the line was submitted or typed, or the session started. A line only copied to the clipboard is not sent.
- A failure shows `Not sent — <reason>` with **Retry**. Retry runs only from there, sets Sending before it awaits, never rewrites the feedback, and may start a session or copy.
- Cancel and Escape are off while the sheet saves. A judgement that lost to another keeps the sheet and the text: `This decision was already judged; your text is kept here.`
- A crash between the send and its mark sends the line again on Retry (at least once).

### The courier: a correction from a phone

A corrected row with `feedback_device` and without `correction_sent_at` is sent by the app on its own (`WatchmanJournalViewModel.deliverUnsentCorrections`). `AppState` starts it at launch, not the journal pane. It sweeps every 30 s once `SessionLineDelivery.hostRunsSettled`.

**What it takes** (`WatchmanJournalQueries.unsentSweep`)

- Phone rows judged within the last day, at most 20 a sweep; rows this run already tried do not count toward the 20. Older ones get the reason `waited over a day`.
- A correction with a stored reason is final for the courier: after a relaunch it still shows Not sent, and only the owner's Retry sends it.
- A correction written on this Mac and left unsent is never the courier's: it shows `Not sent — the app quit before it went` with Retry.
- It backs off when the owner's Retry claimed the correction meanwhile.

**How it types**

- Only into the item's live session, only with bracketed paste, only while the sending phone holds the typing grant. It never starts a session and never touches the clipboard.
- The grants are read (`watchtower hub phones --json`) right before each line and once more inside the delivery after the session's first state read (`deliverLine`'s `freshCheck`). A revoked or unread grant types nothing and stores its reason.
- The session's state is read once more after the grant, so a permission prompt shown meanwhile holds the line (PROJ-12). The short window left before the paste is accepted: another grant read would open the prompt window again.
- The key `LineKey.input("watchman-correction:N")` makes it wait behind the owner's prompt text, and each line passes the same agent-state gate as a phone's line (`AppState.courierLine`, `SessionControl.phoneLineGate`, PROJ-16).

**Held and unsure lines**

- A held line is tried again on the next sweep after a new grant read, only into the run it was held in (`TerminalCenter.runs`). Another run means Not sent.
- A line nobody saw the end of (`SessionLineDelivery.wasCutOff`, a lost host) is never marked sent and never sent again, the courier's and Correct…'s alike. It shows `Session N did not confirm it: it may have been sent. Look at its terminal` with no Retry, and `correction_problem` keeps `WatchmanItem.unconfirmedCorrection` (Go `db.WatchmanCorrectionUnconfirmed`), so a relaunch and the phone say the same.
- A line whose Return the session host holds is stored that way at once and settled when the hold ends (`WatchmanCorrectionSends.heldLineTried`): sent, or Not sent with Retry when the session stopped first.
- Any other reason goes to `correction_problem` (only while `correction_sent_at` is NULL; the send clears it) for the phone. A reason whose write failed is written again on the next sweep.

## Limits

- The hold of a courier's line is in memory. After the app quits, a held correction looks like one never tried, so it may be typed into whatever live run of that session this Mac has then.
- The journal shows a merge only when Watchman recorded it, not one made by hand.
- A card shows no backtest figure for its category.
