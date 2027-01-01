# The fresh start (quiet start, Task 10)

Completes §1.7 of the [quiet start spec](2026-12-27-quiet-start-design.md) and Task 10 of its [plan](../plans/2026-12-27-quiet-start.md). What is deleted and what is kept does not change (D5, D8). This page says what the code showed to be wrong or missing there. On approval both documents are corrected with it.

The new states are in [the mockup](../../design/mockups/quiet-start-fresh-start/index.html), screens 1–7.

## What happens

After the update the Inbox is cleared once, at the daemon's start, in one transaction:

| Deleted | Kept |
|---|---|
| Inbox items; automation cards in the Inbox, closed ones too; briefs; the owner's folders and routes | approvals and reminders, targets, chats, asks, tracks, ideas, decisions, day plans, automations and their reports, learned rules, the owner's words and rules, the unfinished setup draft, everything synced |

There is no archive and no undo. Before the clearing the Inbox says it will come; after it, that it was done (§1.5, already built).

## Decisions

| # | Decision | Source |
|---|---|---|
| D140 | Tracks and ideas that did not change since the clearing are folded into a closed group "Older · N" at the end of Track my threads and Idea finder. They are not counted as unread or to judge. One that gets something new goes back up | ask #1724 |
| D141 | Today's brief is deleted with the others and the next one comes tomorrow. In its place stands "No brief for today yet." with **Make today's brief**. No AI runs without the owner | ask #1724 |

Ours, for the owner to check here:

| # | Decision | Why |
|---|---|---|
| C140 | **Changes an approved rule (P13).** A run that started before the second of the clearing loses its Inbox card; one that started in that same second keeps it. The spec said the same second counts as before | The daemon starts automations right after the clearing, often within that second. The old rule would lose a new card without a word. It is now the rule Slack messages already follow (C70) |
| C141 | Cards that Watchtower itself writes about a run stay, whenever the run started: "the outcome of this action is unknown", "a connection is unavailable" | They tell of something the owner must check, and they are written after the clearing |
| C142 | **Changes the Slack sync.** A search page gets its storing time inside its write transaction, after the write lock is taken, as a history page already does. The spec said `internal/sync` is not changed | A page stamped before the clearing and written after it would pass for an old one, and a new message would be lost. `/sync` in the REPL takes no lock, so "do not clear during a sync" could not be promised. With the stamp under the lock the order is right for every process |
| C143 | Day plans are not hidden. Today's stays on its card, past ones stay in History | They have no other screen. The spec was wrong about that. The owner was told so in ask #1724 |
| C144 | The page of a card that left the Inbox says "This card is no longer in the Inbox", always, not only after the clearing. It replaces both lines of today ("This card is gone", "It was handled on another device or closed by its automation."). Pressing a button on such a message or automation card answers "it's no longer in the Inbox"; opening a brief that is gone stays silent, since the apps mark it read by themselves. Tracks, ideas, reminders, plan items and approvals are never cleared and keep their words | The Mac does not know why a card left. The new words are true in every case. The price: on an ordinary day the hint about another device or an automation is gone; it was a guess |
| C145 | Until tomorrow's brief Home says "Next brief tomorrow at 8:00 AM", not "Brief at 8:00 AM", on any day whose brief was already made and is not there. The brief's own page says "No brief for today yet." also when there is no plan, in place of "No briefings yet" | Both texts would promise the wrong thing on the day of the clearing |
| C146 | The clearing remembers which briefs of yesterday, today and tomorrow were made, beside the other things already seen, and the daemon of either host makes no second one for those dates. The button still does. An install that was cleared is never taken for a new one, so tomorrow's brief waits for its hour, on both hosts and in the Mac's texts | A new install makes its first brief at once, at any hour, and it is known by having no brief and no note. The note "made today" is a local file. When the always-on host made the brief and the Mac cleared it, or the host took over after, the other machine would have made it again, with AI |
| C147 | The clearing may hold the database for 4 seconds at most. Past that it is undone and fails as in the table below | The app and the command line wait 5 seconds for the database, then show an error. The short hooks of Workbench sessions wait only 0.5 to 2 seconds: during a longer clearing one of them may fail, as with any long write today. The commit comes after the last check of the time and is short. The whole step with 200,000 remembered rows took 0.7 seconds in a test, 1.9 with an always-on host linked |
| D148 | Two rare losses of a new Slack message for the Inbox are a known limit. They need an always-on host that syncs Slack itself, which the usual setup does not have (condition added after the answer, from the code) | ask #1729 |

## Older tracks and ideas

```
Track my threads                                   Idea finder
TODAY                                              WAITING FOR YOU
  Pricing page review        2 new                   Weekly metrics digest
EARLIER                                            EARLIER
  Hiring plan                                        Merge the two trackers
> Stopped · 3                                      > Older · 41
> Older · 28
```

- A group like today's "Stopped": last, closed, opened with a click; it closes again when the card is left. No group when it would be empty.
- **Old** means nothing new since `T`: for a track found by Watchtower, its last update; for a custom watch, its creation, its newest event and its newest related digest (content folded into a watch writes no event; its `updated_at` moves on every scan, news or not); for an idea or decision, its last update. In the second of `T` or later is new.
- An old row has no unread mark, and the card's "N unread" and "N to judge", the count of the Inbox root and Home leave it out (the badge never counted tracks or ideas). Opening it, judging it, and a track's buttons work as before. Judging an idea is a change, so it leaves the group.
- A stopped track stays in "Stopped", old or not.
- A card with only old rows stays in the list, among the earlier ones, with no count.
- Go decides: `LegacyItem` gets an optional `older`. The Mac draws the group. The iPhone's cards have no groups that open and close, so there "Older · N" is the last section of the card, always open, as "Stopped · N" is today. An iPhone app from before draws these rows among the others, unmarked and uncounted.
- Before a clearing, and on a new install, nothing is old and nothing changes.
- Two known limits. A digest made before `T` and folded into a custom watch after it is not news, so the watch stays in Older. An old digest that is made again gets a new date and lifts its watch out of Older with nothing new in it.

## The clearing, step by step

The step runs when this process begins to hold the writer lease, before any gated work, and then calls `RematchInbox` whatever its result.

1. Nothing is done unless `fresh_start` is `pending`, this Mac is not the always-on host (a link that cannot be read counts as the host), and this process has not tried yet.
2. `BEGIN IMMEDIATE`. `pending` is read again, then the lease is asked again, with its epoch. Lease lost: nothing is written, it does not count as a try, nothing gated runs until the step was tried again, and the next hold tries.
3. `T` = now, whole seconds.
4. A marker with `T` is written to `inbox_fresh_seen`, then what is stored, in key order, through `internal/freshstart`. `inbox_setup` reaches the always-on host in another record than the deletions, so the marker tells it `T`. This goes before every deletion: the always-on host receives rows in the order they were written, and must know what is old before the old cards go. The briefs dated yesterday, today and tomorrow, if there are any, are remembered by their dates (C146): the two hosts may be in different time zones.
5. Links are copied into `track_events`; then items, cards, briefs, routes and folders (children first) are deleted; the folder revision goes up; `fresh_start = 'done'`.
6. Commit.

The error text stored after a failure names the step and SQLite's reason, never the owner's data: it is shown on screen and sent to the host.

## When something goes wrong

| Case | Result |
|---|---|
| A statement fails, the disk is full | rolled back, the old Inbox stays, the reason is shown; the next daemon start tries again |
| The Mac loses power, or Watchtower is quit, midway | the same, without a reason: quitting is no failure |
| Two daemons at once | the second one waits for the lock, reads `done` and does nothing |
| Slack is syncing in this or another process | a page written before the clearing is old, one written after it is new, whatever moment it was fetched |
| Another process writes for a long time | the clearing waits 5 seconds for the lock, then fails as above |
| The clearing holds the database for more than 4 seconds | undone, the old Inbox stays, the reason is shown, the next start tries again. No button press or sync page fails because of it: they wait 5 seconds. A database so large or slow that every try is too long keeps its old Inbox, and the Inbox keeps saying why. The time is measured in this task, also with an always-on host linked, and again on the copy (Task 20) |
| The always-on host holds the lease | nothing happens until it is handed back; the Inbox says the clearing will come |

**Known limits.**

- The Mac's clock is set back right after the clearing: messages stored until it catches up may be missed by the Inbox. They stay in search and digests.
- The Mac falls asleep right after the clearing, before its changes reached the always-on host, and the host takes over: it works with the old cards for that time, and a few that changed there may come back. They are ordinary cards: nothing says why they are back, and Done or Dismiss closes them for good. It takes the lid closed within a minute or so of the first start after the update.
- With an always-on host **that syncs Slack itself**, a new Slack message may be missing from the Inbox in two rare cases around the clearing (accepted by the owner, ask #1729). Only its place in the Inbox is lost: the message is in Slack, in Watchtower's database and in its search. Without an always-on host neither case exists.

  In the usual setup neither exists either: Slack syncs only on the Mac, and the host's sign-in has no Slack (`cmd/aoh_signin.go`). Messages the host got from the Mac are not enough. For the second case the Mac then has the message already. For the first, a message the Mac stored after the clearing comes later in the journal than the deletions, so a host that has it has no old card left. The host does sync Google, and mail has neither case: each mail gets an item of its own and is looked up by its id.
  - **A message in an old card.** All of this must happen:
    1. The Mac clears the Inbox and sleeps or goes offline before the host learns of it.
    2. The host takes over and still has the old cards. A new message comes to a conversation whose old card is open there, and the host adds it to that card.
    3. The Mac comes back. It deleted that card, so the host's change to it is dropped, and the message has no card.
    4. The message was stored more than half an hour before the host's last Inbox pass, so the Inbox does not look at it again.

    The longer the Mac is away, the likelier this is.
  - **A message from just before the clearing.** All of this must happen:
    1. The host stores a message before `T` and has made no card of it yet.
    2. The host's lease expires, with no orderly hand-back.
    3. The Mac takes over and clears the Inbox before that message reaches it.
    4. The message arrives with the host's storing time, before `T`, and is taken for old. The Mac's own Slack sync saves it only if both that sync and an Inbox pass ran before the host's copy arrived.

    Mail is not affected by this one: it is looked up by its id.
- A `watchtower inbox` run by hand at the same moment may add one old card (decision 70).

**Proved by a test:** a card the host wrote into a folder that the Mac deleted did hold up the hand-back. A card that is new on the Mac now goes by its route or to the main Inbox; one the Mac already holds stays in its folder.

## Contracts

- `INBOX-11`, new: the clearing runs once, whole or not at all, and never touches an approval.
- `FOLDER-01`: a one-time exception, already approved (ask #3265). Its guards do not change.
- Checked and not changed: `APPROVAL-01`, `INBOX-02`, `INBOX-05`, `INBOX-09`, `INBOX-10`, `AOH-01`, `BGAI-01`, `PURGE-02`.

## The guide

Handed to Task 20a, which owns those pages: `inbox.md` (the clearing, a card no longer there), `tracks.md` and `ideas-and-decisions.md` (Older), `briefings.md`, `day-plan.md`, `home.md` and `no-briefing-or-day-plan.md` (tomorrow's brief).

## Tests

The list of Task 10 stays, with these changes and additions:

| Test | Proves |
|---|---|
| `TestFreshStart_RunStartedBefore` | started one second before `T`: no card, a journal line; started in the second of `T`: the card stays; a system card always stays |
| `TestSearchPage_StampedUnderTheLock` | a page fetched before `T` and written after it arrives; so does one whose write waits while the clearing runs |
| `TestSearchPage_OldMessageSyncedAgain` | a message stored before `T` and synced again after it does not become new |
| `TestFreshStart_LeaseLostInside` | nothing written, no error stored, the next hold clears |
| `TestFreshStart_SeenBeforeDeletes` | in the host journal the remembered rows come before the deletions |
| `TestFreshStart_SetupDraftStays` | the unfinished setup draft is there after the clearing |
| `TestApply_CardIntoADeletedFolder` | the host's card arrives and the hand-back does not wait |
| `TestFeed_DayPlansStayAfterT` | today's plan and past plans are listed |
| `TestFeed_OlderTracksAndIdeas` | replaces `TestFeed_NothingOldIsDrawnAfterT`: last news one second before `T`, at `T`, no clearing; a custom watch scanned after `T` with no news is old; the counts and the card's time; a new event brings a track back |
| Mac `testOlderGroupIsLastAndClosed`, phone `testOlderGroupOnTheCard` | the Mac's group opens and an old row opens; the iPhone's section is last |
| `TestDaemon_NoSecondBriefAfterTheClearing`, Mac `testNextBriefTomorrowLine`, `testNoBriefForTodayYet` | no AI run that day, also when the brief was made on the other host and there is no local note, on the Mac and on the host after a handover; a day with no brief yet gets one; the button works; the two texts |
| `TestBriefing_ClearedIsNotANewInstall`, Mac `testClearedIsNotANewInstall` | the next day at 00:10 and 7:59 with no brief and no local note: none is made; at 8:00 one is; a real new install still gets its first at once. The Mac says the same hours |
| `TestInbox11_WholeOrNotAtAll` ("too long", "a sync outwaits it"), `TestFreshStart_TimeOf200k` | the limit of 4 seconds, and that a sync waiting for the lock loses no write; the measured time, linked and not |
| Mac `testOpenCardGoneAfterFreshStart`, `TestAct_GoneCard` | the pane's and the button's words, also for a card closed on another device |
