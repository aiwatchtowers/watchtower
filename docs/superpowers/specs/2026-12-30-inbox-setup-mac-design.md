# The Inbox setup on the Mac (quiet start, Task 7)

Builds screens 1, 2, 9, 10, 11 and 13 of the [quiet start spec](2026-12-27-quiet-start-design.md), §1.5 and §1.7. Those screens and their words stay as approved. This file adds what they leave open and changes three points of §1.5, named below. The new states are drawn in [this task's mockup](../../design/mockups/inbox-setup-mac/index.html), A–L.

## Why

The owner says in their own words what matters, checks what Watchtower understood, and only then does the Inbox change. It must never cost them their words, a message they were on the way to, or a rule they had already chosen.

## Decisions

The owner's, ask #1709:

| # | Decision | Changes §1.5 |
|---|---|---|
| D100 | Before setup, a press that names something (a message, a thread, an idea, the brief, "N more in Inbox") opens the usual Inbox on it, with a line and **Set Up** on top. Opening the Inbox tab by itself shows the setup | adds |
| D101 | Leaving the tab does not end the AI's work. The list waits on the check screen, unsaved. Only **Cancel** and quitting the app end it | "The CLI process is ended" when the owner leaves |
| D102 | A new draft in Tune keeps the saved rules that came from **Important**, until the owner presses Remove. Equal rules are not repeated | "A new draft replaces the shown list" |
| D103 | One line under the check screen's title says what the rules do | adds |

Ours, for the owner to check here:

| # | Decision | Why |
|---|---|---|
| C100 | The unsaved words and marks are kept in Watchtower's own database, in the table that keeps unsent chat messages, not in the app's preferences as the plan said | The words name colleagues. The database is encrypted, the preferences file is not. No migration. The price: with Watchtower's background process down, what was typed since the last successful save is lost if the app quits too |
| C101 | The check screen survives leaving the tab, but not a quit: then screen 1 opens with the words | The words can make the list again; an old list could be out of date |
| C102 | In Tune a **‹** goes one step back: from the words to the rules, from the rules to Tune's chat. Going back to the chat drops a list that is ready and not saved; the words stay. While the AI works, ‹ and ✕ only leave the screen: the work goes on (D101), and Edit comes back to it | Without it the owner who only looked at the words would have to call the AI again to get the list back |
| C103 | With every rule removed the check screen says "No rules. The Inbox shows everything as it is." and Looks Right still works | An empty card looks broken |
| C104 | If the setup itself can't be read, its place shows the reason and **Try Again**. No field, no buttons that could not save | Typing into a screen that cannot save is worse than waiting |
| C105 | **Just show what waits for me** keeps the typed words for later, and Tune shows them | They are not lost, and nothing is made of them |
| C107 | When the kept words can't be written, a line under the field says "Not saved yet: " with the reason, until a write succeeds. The words stay on the screen, and the write is tried again every 5 seconds and at the next change. The check screen shows the same line above its buttons | The owner should know before quitting, not after |
| C108 | When the words changed after the list was made, the check screen says "Your words changed after this list was made. Edit My Words and Set Up Inbox to use them." It also stands beside "The rules changed meanwhile. Look again." when the list now shown was made from other words. Looks Right still works and saves both, since the owner checked the rules and the words are only the source of the next draft | Otherwise the saved words and the saved rules would differ without a word. It happens after ‹ in Tune, and when a chat adds words while the AI works |
| C109 | More than 20 rules: "Up to 20 rules. Remove 2 to go on" stands above the buttons and Looks Right is off until enough are removed. Kept rules count too | The approved rule of §1.1. Keeping rules (D102) makes it likelier, and nothing is dropped silently |
| C106 | A press on a row, a folder or an approval while the usual Inbox is open keeps it open. The setup returns with **Set Up**, or the next time the tab is opened | The owner is in the middle of something |

## What the owner sees

**Which screen (A).** While the state is `new`:

- The Inbox opened by itself (the menu on the left, its shortcut, the app's start, a link to the Inbox without a card): the setup, across the whole tab.
- **Every other way in** opens the usual Inbox: Home, a notification, a step of an automation, the brief, a chat's link to a card, the menu bar. This line is on top:

```
The Inbox is not set up yet. Say what matters to you.        [Set Up]
```

- **Open** in "1 approval waits for you" ("3 approvals wait for you") does the same and shows Needs approval. The line is there on every setup screen while an approval waits.
- The "?" card's question about reactions opens its sheet, as today.

When the state is `rules` or `skipped`, there is no such line, and the Inbox looks as it does now.

**While the AI works (B).** Set Up Inbox shows "Making your rules…" with a spinner and **Cancel** in the place of the buttons. The field and the guesses can be read but not changed. Usually it takes 5 to 50 seconds; after 90 the command gives up by itself, and screen 9 follows. Cancel goes back to screen 1 with the words and marks, without an error.

**The check screen (C, D).** Under the title:

```
This is how I understood you
On top comes first. Folded is kept under one line, without notifications.
Everything else stays as it is.
```

Then the rules, the lines that are not rules, **Looks Right** and **Edit My Words**, as on screen 2.

**In Tune (E, G).** The row says "2 on top, 1 folded", "No rules", "Not set up yet" or "Couldn't read the setup", with **Edit**, **Set Up** or **Try Again**. Edit opens the check screen in Tune's place with a ‹. There is no "Just show what waits for me" there. After Looks Right Tune's chat is back and the row shows the new numbers. When the words changed after the list was made, the check screen says so (I).

**Learned Rules** gets its Inbox section as on screen 11. When it can't be read (J), the section says why with Try Again, and Mutes and Boosts work as before.

## How a new draft meets the saved rules (D102)

The list after a draft is: the draft's rules, then every saved rule on the screen that came from Important or can't be read, unless the draft has the same one. "The same" is the same action, people, channels, projects and kinds; the saved one stays. A saved rule removed on the screen does not come back. A rule that was never saved is replaced like any other.

Saved rules the owner has not had on the check screen yet (they were saved in another window since, or the draft follows Start Over) all stay in the list, whatever they came from: nothing is replaced unseen (`testRulesNotSeenYetAllStay`).

New words can say the opposite of a kept rule: "fold Colleague B" beside "On top: Colleague B". Both are shown, and on top wins until one is removed (as C53 of the quiet start spec).

## When something fails

| What happens | The owner sees | Test |
|---|---|---|
| Watchtower's background process does not answer when the Inbox opens | today's Inbox error; never the setup, since its state is not known | `testNoSetupWithoutAFeed` |
| The Inbox answers, the setup does not (F) | the reason and Try Again | `testUnreadableSetupOffersTryAgain` |
| It stops answering later | the Inbox error over the setup; the words stay | `testFeedFailureKeepsTheWords` |
| The AI fails, is not connected, or gives no answer in 90 seconds | screen 9 | `testDraftFailureKeepsWordsAndOffersGuesses` |
| The command hangs past its own 90 seconds | ended after 100 seconds, with the same line as at 90 | `testWatchdogEndsAHungCall` |
| Cancel while the answer is arriving | screen 1; the late answer is dropped | `testLateAnswerAfterCancelIsDropped` |
| Quit during the call | the command is ended with everything it started; next time screen 1 with the words | `testQuitDuringTheCallKeepsTheWords` |
| Quit right after typing | the last words are written before Watchtower's background process is stopped; the quit waits for that at most 2 seconds | `testQuitWritesTheLastWords` |
| Looks Right fails (K) | the check screen stays, with the reason above the buttons and **Try Again** in the place of Looks Right | `testSaveFailureStaysOnTheCheckScreen` |
| Just show what waits for me fails (L) | screen 1 stays, with "Couldn't save: " and the reason under the field; the same button tries again | `testSkipFailureStaysWithTheReason` |
| The words are too long when **Just show what waits for me** is pressed | it works: the state is saved with the words saved before, and the long ones stay kept with the marks, so Tune shows them | `testSkipWithTooLongWordsKeepsThem` |
| The words are too long on the check screen (after ‹ in Tune, or added by a chat) | Looks Right is off, with "Your words are too long: 4,000 characters at most" above the buttons | `testLooksRightIsOffWithTooLongWords` |
| Looks Right gets no answer | "Try Again"; pressed again, the same save is not made twice | `testRetrySendsTheSameRequest` |
| The answer was lost but the save was made, and then the owner changed the list | "The rules changed meanwhile. Look again." with the saved list. In the first setup this screen stays although the setup is no longer new, until a save works or the owner leaves the tab: else the refusal would look like a save. Just show what waits for me is not offered there: the Inbox is set up already | `testChangedListAfterALostAnswer`, `testARefusedSaveKeepsTheSetupOnTheScreen` |
| The rules changed elsewhere (another Mac, a disconnected account, Learned Rules), and there are saved rules now | the same line, the current list, the words behind Edit My Words; the same in Tune | `testStaleSaveReloadsAndKeepsWords` |
| The same, and there are no saved rules now | screen 1 with that line under the field and the words in it, in the first setup and in Tune; never an empty list | `testStaleFirstSaveOpensTheWords` |
| The kept words can't be read (F) | the reason and Try Again, no field: an empty field would write over them at the first letter. "There are none" is told apart from "could not be read" | `testUnreadableKeptWordsAreNotOverwritten` |
| The kept words are read but damaged (F, second) | "Your unsaved words are damaged and can't be shown." with **Start Over** and no Try Again, which would not help. Start Over removes only the damaged row and opens the field with the saved words, or empty. Nothing is removed without that press, and the saved rules are not touched | `testDamagedKeptWordsOfferStartOver` |
| More than 20 rules, kept ones included | C109 | `testKeptRulesCountTowardsTheLimit` |
| The setup was finished elsewhere while the words are typed | the usual Inbox; the words wait in Tune | `testSetUpElsewhereKeepsTheWords` |
| The kept words can't be written (H) | "Not saved yet: " with the reason under the field; typing goes on, and the line leaves after a write that worked | `testDraftWriteFailureIsShownAndRetried` |
| A trash press in Learned Rules fails | the reason over the list, the rule stays | `testLearnedRulesRemoveFailureKeepsTheRule` |

Before Looks Right or Skip no path calls the save. `testNothingIsSavedBeforeLooksRight` walks through all of them.

## Where the unsaved words live (C100)

One row of `chat_queued_drafts`, key `inbox_setup.draft`: the words and the marks Important and Not really together, as JSON. A mark is the guess's kind and id, never a name. The table needs no change.

| Question | Answer | Test |
|---|---|---|
| Can it show up in a chat, on the iPhone or in a list of drafts? | No. A row is only ever read by its exact key, a chat's key is `<kind>.<id>.<conversation>`, and no chat has the kind `inbox_setup`. The iPhone does not read the table, and it is never sent to the always-on host | Swift `testNoChatReadsTheSetupDraft` |
| Can a chat's cleanup delete it? | No. The four that touch the table (a deleted workbench, a merge, a target's Watchman chat, a deleted target) match the start of other kinds' keys | Go `TestQueuedDraft_SetupRowSurvivesChatCleanups` |
| An account's access is revoked | The words stay: they are the owner's own, as the saved words are. A mark on somebody who is gone comes back from the draft command as a line that says so. So does a mark on a guess that is only not offered now: it stays in the row unseen, enables no button by itself, and goes with the next draft (`testMarkOnAGoneGuessIsSentWithTheDraft`). A save made without a draft (Save My Guesses, or Just show what waits for me) drops such a mark with the row | Go `TestQueuedDraft_SetupRowSurvivesAnAccountPurge` |
| The one-time clearing (T10) | The row stays. **A contract for T10**: its test compares every table and must list this one as unchanged | T10 `TestFreshStart_DeletesExactlyTheList` |
| When is it deleted? | After a successful Looks Right or Just show what waits for me, or when the owner empties the field and the marks. Not by Cancel, ‹, a failure or a quit | `testKeptWordsGoOnlyAfterASave` |
| Two windows of the app | They share one model, so both show the same text at once. Two copies of the app: the last write wins for the words, and the revision decides for the rules | `testTwoViewsShareOneModel` |

## For the builder

- **One model.** `AppState` owns one `InboxSetupViewModel` for the first setup and for Tune, made when the database opens, so leaving the tab changes nothing (D101). Another workspace gets another one. No new stored code goes into `AppState.swift` beyond what an extension cannot hold; at its limit of 2,100 lines, room is made by moving code out.
- **Which screen** is decided in one place, and the setup is the exception, not the rule: it shows only after an explicit "opened by itself" mark, which the menu, its shortcut, the start of the app and a bare link set, and **Set Up** too. Any other change to the Inbox tab, today's or a later one, shows the usual Inbox. Several ways in do not pass through the Inbox's own open methods (a notification about an agent's question, **Open in Inbox** of an automation's step), so a list of special routes would miss some. The mark ends when the Inbox leaves the screen, and also whenever other code sends the app to the Inbox while it is already the open tab: the tab is then set to the same value, so the mark is cleared where it is set, not where it changes. `testOnlyAPlainOpenShowsTheSetup` walks through every way in, each from another tab and with the setup already on the screen. The words typed there stay. `Views/Home` is not changed.
- **The draft's process** is `CodeCLIProcess` with origin `owner`: it has its own process group and ends with it. The words go in on standard input only.
- **The save's key** for `TowerSending.act` holds a digest of what is sent: the client reuses a request id for one key, and an id sent again with another list would be answered with the first save's result.
- **The kept words** go through `chat.draft.save` and `chat.draft.clear`, half a second after the last change and at once before a call. A successful Looks Right or Skip clears them. When there are none, Tune shows the saved words.
- **The line about the clearing** is `InboxFreshStartNotice.line`. The time it was closed for is kept in the preferences for each database; it is a number, not text.
- **The kept words are read** by a call that can fail. `DatabaseDraftMirror.restore` answers nil for a failure too, so it is not used.
- **`changed`** is told by its code, never by its words.
- Files, tests and order of work are in the plan, Task 7, which is changed to match once this is approved.

## What other tasks get

- **T8:** `receive(words:)` puts the words on a new line after those in the field (a second press with the words that already end the field adds nothing), and opens the setup: on the first setup while the state is `new`, in Tune otherwise. A running call goes on (D101); its list then says that the words changed (C108). It calls no AI and saves nothing. A bare `watchtower-nav://inbox` link goes through `openInboxByItself()` in `openNavLink`; T8 edits the same function and keeps that.
- **T10:** the line about the clearing in both states, and its `closedAt`. The clearing must not touch the kept words (the row `inbox_setup.draft`).
- **T19:** its line belongs in the usual list only when the state is not `new`.
- **T20a:** `features/inbox.md` and `features/inbox-tune.md` need the setup, D100–D103 and the two known limits below.

## Contracts of the inventory

None changes. The ones this work stands beside:

- **APPROVAL-01**: an open approval is always in sight; the line above every setup screen is its place there.
- **CHAT-01** (the owner's text is never lost) is about chats. The same promise is made here for the words, with the one exception in C100, which the owner is asked to accept.
- **CHAT-04**: the words reach the command on standard input, never in its arguments.
- **BGAI-02**: Set Up Inbox is the owner's own press, so it works without background AI.
- **INBOX-05**: Learned Rules keeps its sections and their effect; the Inbox section is added.
- **INBOX-10**: the line of D103 says no more than it promises.

## Known limits

- Before setup, reminders that are due are on Home and in the usual Inbox, not on the setup screen.
- A trash press in Learned Rules has no undo, as on the approved screen 11. The words stay, so the next draft from them can offer that rule again; it is on the check screen before anything is saved.

## Not in this work

The **Set Up Inbox** button in chats (T8), the clearing itself (T10), the iPhone, any migration.
