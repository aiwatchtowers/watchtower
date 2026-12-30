# The short brief (quiet start, Task 18)

Replaces §4.2 of the [quiet start spec](2026-12-27-quiet-start-design.md). Screen 3 of its mockup stays, except the meeting's reason. The states it does not show are in [this task's mockup](../../design/mockups/short-brief/index.html).

## Why

The morning brief is long. The owner wants to open it and see at most three things of their own, each with a reason and one button. The rest stays one press away. The brief must never say that nothing is urgent while something waits.

## What the owner sees

```
Morning brief
Tuesday, December 8

Answer Colleague A about the release review            [Reply]
They asked yesterday and the release is today at 15:00.
Finish DEMO-12                                          [Open]
Due tomorrow
Prepare for "Release planning"                       [Prepare]
You run it, starts at 11:00

What else happened ›
```

"What else happened" opens today's full brief and plan, unchanged, on the Mac and on the phone.

The brief's row in the Inbox list says "3 things for today" ("1 thing for today"), as on screen 3. With no lines it says "Nothing urgent today" or "Nothing due today", as the brief itself; when the brief has no sentence, the row keeps today's words ("2 meetings · 1 urgent"). History rows do not change.

## Decisions

The owner's, ask #1691; D23 is from ask #1624:

| # | Decision |
|---|---|
| D23 | A message folded by a rule does not get into the brief, so it is never a line |
| D80 | Lines come from the stored brief plus the live records. The prompt is not changed |
| D81 | What waits for the owner may be a line: a thread where the next move is theirs, a workbench whose agent asked them something. Digests and people may not |
| D82 | A meeting is a line only when the owner runs it: at most one, the nearest today |
| D83 | On the phone, Open on a personal target shows its details in place. The target is changed on the Mac |

Ours, for the owner to check here:

| # | Decision | Why |
|---|---|---|
| C80 | The brief's own items come first, except that the meeting always has a line of its own. It is the last line: the first when it is alone, the third when there are two or more others. Other live records only fill free lines | The model has weighed the whole day, but it cannot name a meeting. Without its own line Prepare would be missing on every busy day |
| C81 | Free lines are filled in this order: due today, agents' questions, overdue (latest date first), threads (newest first) | Something overdue for months is less likely to be today's work. Any of them still keeps "nothing" from being said |
| C82 | A past day's brief gets no live lines, no meeting and no sentence. With no line left it shows the full brief | It is a record of that day |
| C83 | A record closed after the brief was written gives up its line, and the next item takes it | A line must have a working button |
| C85 | A new sentence for a day with no lines while the Inbox has something waiting | "Nothing urgent" next to "Waiting for you (3)" reads as a mistake |
| C86 | With no lines and a high-priority item left, the full brief is open | An outage in a digest should not be hidden behind a press |
| C84 | A thread where the next move is the owner's may be a line even when a rule folds its message. The message itself never is (D23). Accepted together with this design, ask #1699, not confirmed separately | The rule folds messages, not threads, and the brief's full text may already tell of it (C28) |

## Which items become lines

1. **The brief's `attention` items**, when the record is still open and there is a reason:
   - a message that waits for the owner (`db.OpenInboxClause`, so not a folded one);
   - an open personal target; an open ticket whose key matches one issue;
   - an active thread whose `ball_on` is the owner;
   - a workbench with an open ask.
2. **The brief's `your_day` items**: an open target with a due date, or a thread as above.
3. **Live records**, only today: the meeting (D82, C80), and for free lines (C81) personal targets and the owner's tickets due today or overdue, workbenches with open asks, active threads whose `ball_on` is the owner.

Live records add no messages: those are already in "Waiting for you". So a folded message has no way back into a line.

Inside the brief's part: overdue or due today, then attention by priority, then the rest.

**Reasons.** An attention item keeps its own. Without one, or in a past day's brief, the record's due date gives it: "Overdue since Dec 6", "Due today", "Due tomorrow", "Due Friday, Dec 11". A thread says "The next move is yours", a workbench "2 questions wait for you", a meeting "You run it, starts at 11:00". With no reason there is no line. The one exception to the button: a ticket without a web page has nothing to open and keeps its line without one, because hiding a due ticket would be worse.

**One record, one line.** Records linked to each other (a message, its ticket, its thread, the targets made from them) share one line, the first in order, but when the links join several threads, several tickets or several targets, each one that is a line keeps its own: hiding something that waits is worse than two similar lines.

- With several such targets, the first of them stands for the message, ticket or thread they share.
- Every linked thread and ticket counts as one of several, also one that is no line itself. A target counts only when it would be a line.
- A workbench is one line however many questions its agents asked.
- A key that two accounts have joins nothing: a message does not say which account's ticket it means.
- Known limit: a message about one ticket, linked to a target made from another, may stand beside its own ticket.
- Known limit: a closed Jira or Linear message joins the target made from it with its ticket, but not a target only linked to it.

**A meeting the owner runs:** its organizer is one of the owner's connected addresses, someone else is invited, it is not cancelled or all-day, and it has not started. Known limit: a meeting made on a shared calendar has the calendar as its organizer and is missed.

## When there are no lines today

Every waiting target, ticket, thread, question and meeting named above would have been a line, whether the brief names it or not. So no lines means none of them exists. What can still be left:

| Left | Text | The rest |
|---|---|---|
| Nothing, and the owner is known on every connected Slack, Jira and Linear account | "Nothing of yours is urgent today" | closed |
| Something waits in the Inbox | "Nothing is due today. 3 in your Inbox wait for you." | closed |
| Open messages the Inbox does not show, because the owner turned Waiting for me off | "Nothing is due today." | closed |
| A high-priority item in the brief (a digest, a person), nothing waits | no sentence | open |
| A high-priority item, and one of the two rows above it | that row's sentence | open |
| The owner is not known on a connected account ("Failures and races") | no sentence, whatever else is left | open |

**The number** is the sum of the folders' `waiting`, the same as "Waiting for you". While the Messages card stands in for Waiting for me (before its first run, after a failed one, or when it was stopped), its messages are not in `waiting`, so they are added: the open messages by `db.OpenInboxClause`, each once. A folded message is in neither.

## Buttons

| Record | Mac | Phone |
|---|---|---|
| Message | **Reply** when it can be answered and no reply waits for approval, else **Open** | the same |
| Target | Open: Targets | Open: text, due date and intent in place |
| Ticket | Open: the tracker's page | the same |
| Thread | Open: its card | the same |
| Workbench | Open: its board | Open: the workbench |
| Meeting | **Prepare**: the meeting's page with its preparation | Prepare: the meeting's page |

## Approaches

- **Stored brief plus live records** (chosen). No new model cost, and old briefs work too. The program has to read more tables.
- **Stored brief only**, as planned. Least work, but the brief has no meeting ids and is not asked for due dates, so screen 3 could not be drawn.
- **A new prompt.** Livelier reasons, but it needs a quality evaluation and helps only new briefs.

## How it is built

Go computes the lines in the feed's own read and sends them as `LegacySection.short`: the lines (title, reason, action, record kind and id, link, a clipped detail, start time), the waiting number, and whether the rest is open. Both apps draw that and decide nothing. Prepare's line leaves at the meeting's start: the Mac reads the feed again at that time, and the phone gets the next record from its hub. Until then the line stays and its button still opens the meeting. The meeting's hour is formatted by the client in its own zone. The interface package holds the shared words. No migration, no prompt change.

`ChangeTables` gains `calendar_events`, `linear_issues` and `owner_asks`. This does not make the feed re-read more often. A write by another process already re-reads it whatever the table, because `data_version` cannot tell tables apart; the list only adds the tower's own commands that write these tables. What grows is the cost of one read, so `BenchmarkInboxFeedBuild` is run before and after on a seed with events, tickets and asks.

## Failures and races

| Case | Result | Test |
|---|---|---|
| Older Mac with a new phone | no `short`: the present card | `testNoShortBriefFromAnOlderTowerDrawsTheOldCard` |
| New Mac with an older phone | the phone ignores `short` | wire compatibility test |
| The brief's JSON cannot be read | no `short`: the present card | Go case |
| A live record cannot be read (a database error) | the whole feed read fails, as for any other table: the app keeps the last feed and says it is not current. "Nothing of yours is urgent today" is never made from a failed read | Go case: a missing table gives an error, not an empty day |
| No account names the owner (`db.OwnerKnownTx` is false) | no `short`: the present card, as today | Go case |
| Only some accounts are connected | the brief is short. Threads need the owner's Slack account, tickets their Jira or Linear account, a meeting any connected address. A kind with no account gives no lines, because Watchtower has no such records of theirs | Go cases: only a calendar; only Jira |
| A Slack, Jira or Linear account is connected, but Watchtower does not know who the owner is there (asking for the identity failed, the tickets still came) | the lines it can make are drawn. With no lines there is no sentence, not even "Nothing is due today.", and the full brief is open: a ticket of theirs may be due and cannot be told apart | Go cases: Jira without an identity next to a known calendar; the same for Linear and Slack |
| Today has a plan but no brief | no `short`: the present card with its Make button | Go case |
| The record closes while the line is on screen | the press answers as any press on a closed record; the next feed drops the line | Go case, Mac and phone tests |
| The meeting starts while the brief is open | the line stays until the next read, which the Mac makes at the start time; Go then sends the next line or the sentence | Go case at the start time; Mac test of the re-read |
| The card is over the phone's record budget | `short` stays, the long lists are cut as today | hub test |
| A line of a kind this build does not know | drawn without a button | interface test |

Go and the interface package read the same cases from `internal/inboxfeed/testdata/short_brief_cases.json`.

## Promises and their tests

| Promise | Test |
|---|---|
| At most three lines, each with a reason and a button | shared cases: none, seven, no reason, a ticket without a page |
| "Nothing of yours is urgent today" is never said while something waits | shared cases, each with an otherwise empty day: a thread the brief does not name, an open ask, an overdue target, a waiting message, an approval, a failed read; waiting messages before Waiting for me's first run, after its failed run, after it was stopped, and with it turned off; a connected tracker that does not know the owner |
| A folded message is never a line, its thread may be | shared cases: a message named by the brief, then folded; the thread of a folded message |
| One record, one line | shared cases: attention and `your_day`; brief and live; a target and its message, ticket or thread; a tracker message and its ticket; several threads, tickets or targets of one group; two asks of one workbench |
| The meeting keeps its line on a busy day | shared case: five brief items and a meeting |
| The Mac and the phone draw the same lines | both read the shared cases |
| Every button opens its record | one test per kind on the Mac and on the phone |

## Contracts

`INBOX-10` is used and not changed: a folded item does not wait and is not in the brief's list; its guards stay. No other contract is touched. P28 of the quiet start spec is covered by the table above.

## What Home must keep

Home's look does not change; three of its ways into the Inbox do. Later work on Home keeps them:

- "Whole brief ›" (`HomeInboxDestination.brief`) and the "Day plan" link open the day's card with "What else happened" open, because the full brief and the plan are there. "Briefing" opens the card as it is.
- A message or a reply opened from Home opens "N more threads" when its row is under that fold. Before, the pane said "This card is gone" about an open message. Test: `testHomeReplyOpensTheThreadFold`.
- A message closed meanwhile says "This card is gone" under the list's name, not under the name of the card shown before.

## Not in this work

A personal target screen on the phone and a change to the brief's prompt.
