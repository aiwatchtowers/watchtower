# The short brief

The Morning brief card starts with at most three things for the day, each with one button; the full brief stands under them, folded. Go decides the lines, both apps draw them. The card itself: [inbox-core-cards.md](inbox-core-cards.md).

Spec: `docs/superpowers/specs/2026-12-30-short-brief-design.md`. Mockups: `docs/design/mockups/short-brief/`.

## What the feed sends

`legacy.short` is a `ShortBrief`: at most three `BriefLine{title, reason, action, ref_kind, ref_id, …}` of a brief day's card, a past `Day` included. `shortbrief.go` (`internal/inboxfeed`) holds the rules and reads nothing; `shortbrief_read.go` reads the records in the feed's transaction, and a failed read fails the feed.

- **Order.** The stored items (`attention`, `your_day`) first: due or overdue, then attention by priority, then the rest. Today's live records fill the free lines: due today, workbenches with an open ask, overdue, threads. The meeting the owner runs is always the last line.
- **One line per thing** (`oneLineEach`). A record and what it was made from are one line, and so are a ticket, its tracker messages and the targets made from either, transitively. A key two accounts have joins nothing, and several threads, tickets or targets of one group each keep a line. No reason, no line.
- A thread whose message a rule folds may be a line: one switch, `foldedThreadMayBeLine`, and one case, `c84_thread_of_a_folded_message`.
- **No lines.** `sentence` is `nothing_urgent`, or `nothing_due` with `waiting` (0 = something waits that the Inbox does not show). It is absent for a connected Slack, Jira or Linear account without its own owner id, for a high-priority item left with nothing waiting, and for a past day. `rest_open` starts the full brief open.
- **Absent** on every other card, on a day whose brief is missing or does not read, and while `db.OwnerKnownTx` is false.
- Today's `day_title` says what it does ("3 things for today", "Nothing urgent today"); a History row keeps the day's own title. The hub keeps `short`, clipped, on a card over the record budget.
- A meeting's line leaves at its `start`, so the client reads the feed again then.
- **Limit.** The owner's addresses are the Google accounts and the mailboxes; a CalDAV login is not one.

## In the apps

The words are `ShortBriefText` in `WatchtowerInterface`: buttons, sentence, and a meeting's hour in the client's zone. Without `short` the pane is the full brief.

**Whether the rest is open** is `ShortBriefRest` (`WatchtowerInterface`), one rule for both apps: Go's change to open opens it, no feed closes it on screen, and one opened and closed unseen is shown closed.

**Mac** (`InboxDayPane`, `InboxShortBriefView`): the header, the lines or the sentence, then "What else happened" over the full brief.

- The open state is one per day in `ActionStripViewModel.briefRest`, in memory only. `InboxRoute.fullDay` (`nav:dayPlan`, Home's Day plan) and Home's Whole brief open it.
- A button goes through `AppState.openBriefLine`. A message or thread opens in the Inbox as Home's cards do. A message no list shows opens at its permalink, or at its ticket's page for a tracker's message, which stores no link and no account: only the one live ticket under its key (`TrackerQueries.fetchOnlyLiveIssue`; with live ones on several accounts none opens).
- "This message is no longer in the Inbox." is for a row that is gone; no page to open or a failed read says "This message could not be opened."
- While a meeting line is shown the pane waits for its start (`InboxBriefWait`, the wall clock checked after sleep) and reads the feed once.

**iPhone** (`InboxShortBrief.swift`): the title and day, the lines or the sentence, then "What else happened", which opens and closes the full brief.

- The phone finds the record behind each button (`InboxBriefLineModel`, `InboxBriefDestination`): Reply is the reply sheet, a message or a thread its row screen, a ticket its link, a meeting `CalendarRoute.event`, a workbench the Workbench tab, a personal target its text and due date in place. Reply reads Open when this phone may not type.
- A record this phone does not hold has "Open on the Mac" ("on your tower") in the button's place, as an older History day does.
- One answered here takes its line with it. When that leaves no line and no sentence the full brief shows until the next feed, the fold untouched.
- What is open is `InboxCenter.briefFolds`, by card, so a new feed and a fold of the phone keep it; a hub switch closes it.

## Tests

- `internal/inboxfeed/testdata/short_brief_cases.json` holds shared seeds, then per case a moment, a zone, SQL, the expected `short` and what it shows. Go builds the whole feed of each (`TestShortBrief_SharedCases`); `ShortBriefTextTests` checks the words, the buttons and the list row.
- `TestShortBrief_ReadsNoHistory` checks the plan of every query of the short brief: none may walk closed messages. The feed's gate fixture seeds what the short brief reads (`feedtest.SeedBrief`).
