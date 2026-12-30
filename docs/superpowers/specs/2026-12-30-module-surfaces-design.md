# Modules on Home, in the menu and in Settings (quiet start, Task 12)

Completes §2.3 and §2.4 of the [quiet start spec](2026-12-27-quiet-start-design.md). It replaces screen 4 of that spec's mockup; screens 5, 12, 30 and 31 stay. The new states are in [this task's mockup](../../design/mockups/quiet-start-modules/index.html), screens 1–9.

## Why

Since Task 14 the onboarding goals start unchosen, so most modules are off after setup. The owner must be able to see what the app has, start any of it with one button, and put away for good what they do not want. Suggestions stay a small part of the screen: at most 15% of Home.

## What the owner sees

```
NOT SET UP                                                      11 more
Connect your sources              [Connect] | Workbench    [Try] Remove
Slack, mail, a calendar or a tracker…       | Coding agents work in a…
```

- **Home** has one card, "Not set up", under Waiting for you, Workbench and Day, above Learn. Two places side by side, then "N more", which opens the rest in place. **Show less**, or leaving Home, folds it.
- **The menu** shows the tab of a module that was never used, also while its switch is off. The tab explains the module and has Try and Remove. One closed list, "Hidden · N", stands under the sections.
- **Settings → Features** lists removed modules with **Bring Back**, only while there are any.

## Decisions

The owner's, ask #1710. D121 changes screen 4 of the approved mockup:

| # | Decision |
|---|---|
| D120 | A module that was never used keeps its tab in the menu while it is off, with Try and Remove inside. One that was used and then turned off disappears, as today |
| D121 | With no source connected, the first place on Home is a Connect row, the second a module. Watchman takes one of the two places only once there is a workbench (the chosen answer's text says so) |
| D122 | What "Getting ready" already names is not repeated in the module rows, and the Connect row waits while it asks for a source |
| D123 | One "Hidden" list at the bottom of the menu for every tab that was removed or hidden by hand. The separate HIDDEN lists in FOCUS and INSIGHTS go |

Earlier decisions that apply: ask #1644 (closed by the organization), ask #1646 (the shared switch of Tracks), and the owner's decision on #785 (no "Try this" cards; Recent work is separate).

Ours, for the owner to check here:

| # | Decision | Why |
|---|---|---|
| C120 | One card with two places side by side, not a card per module | Two cards and a line under them do not fit 15% |
| C121 | A module is also left out of the rows while its next step is something Home already asks for: a source "Getting ready" asks for, or the background AI card's Allow | The same request twice on one screen. The row comes back when the other one goes |
| C122 | The Connect row has no Remove. It goes with the first source, and is not there when the organization forbids every source or no module left on the list needs one | It is a step, not a module. The menu's small "+ Connect…" line stays as it is, with its × |
| C123 | Watchman's own block is on Home when Watchman was used, or has something to show. Otherwise its row stands in the card. Used once and then turned off, it keeps the block with **Turn On** | One place for Watchman at a time. The first workbench's text promises "turn Watchman on from Home" |
| C124 | A click on a removed module in Hidden brings it back and opens its tab. Right click, **Bring Back**, only brings it back. An item hidden by hand opens on a click and has **Show**, as today | A removed tab cannot be opened otherwise, and the click says what the owner wants |
| C125 | Modules without a tab (Watchman, Tracks, Morning brief, Idea finder, Track my threads) are only in Settings, not in Hidden | They were never in the menu |
| C126 | A removed module's tab cannot be opened: every link, notification and shortcut that leads there opens Home. Workbench is the exception while Watchman's Try explains the first workbench, once there is a workbench, or while its tab lists a terminal that Undo brought back | The rule the app has for hidden tabs. Without the exception Watchman's Try would do nothing |
| C127 | Workbench is not removed while its tab holds a terminal: "Delete the terminals in this tab first. They have no other place." | The terminal would run with no way to reach it |
| C128 | A removed Digests keeps its tab while it holds any decision, found by Idea finder or written by hand, whether Idea finder is on or off. Digests is gone from Home. It is not in Hidden, because its tab is in the menu; over the decisions the tab says "You removed Digests." with **Bring Back** (screen 9). With no decisions the tab goes | It is the only list of decisions. Its other leftover, a meeting recording, is also in Meetings |
| C129 | With the menu folded to icons, Hidden is not shown | As the HIDDEN lists today |
| C130 | Turning a removed module's switch on, in Settings, in Automations, in the offer after connecting a source or by running onboarding again, brings the module back at once, before its first result. Tracks and Track my threads share a switch: while one of them is still there the switch may be on, so it says nothing about the removed one. When both were removed, both come back. People, Tracks and Track my threads need Slack Digests, so their Try may turn it on; a removed Digests then comes back too, and the row says so before the press: "Try also brings back Digests." | `FEAT-02`: turning a feature on gives its screen back. A Digests that works out of sight would spend AI on something the owner cannot see. Changes Task 11, where only the first result did it |
| C131 | A tab that is not empty although its module is not set up keeps what it holds, and the module's row, with Try and Remove, stands above it (screen 9). Examples: Memory's first pages about people and channels, People's cards with too few messages, meeting recordings and decisions in Digests | These are not results (spec §2.2), so the tab would otherwise show a list and no Try. Covering them would hide the owner's data. After Remove the first pages of Memory and the short cards of People are out of sight with their tab and come back with it; nothing is deleted, and they were made by the app, not by the owner |

What an update changes for an existing install: tabs of modules that are off and never gave anything appear in the menu, and the big Watchman block becomes a row for someone who never used it. Remove puts either away.

## Which rows Home shows

1. Take `ModuleStateStore.notSetUp`, in the table's order. Modules closed by the organization are not in it. While the state is unknown it is empty, and there is no card.
2. Leave out what "Getting ready" names while it is shown, and what C121 says.
3. While there is no workbench, also when Workbench was removed or the last one was deleted, Watchman never takes a place; it is counted in "N more". If it is the only one left, there is no card.
4. The Connect row comes first if Slack, mail, calendar, Jira and Linear are all not connected, "Getting ready" asks for no source, and C122 allows it. Slack Live alone is not a source. Its sentence names only what the organization allows. **Connect** opens Connections.
5. The first two are shown; "N more" counts the others. With nothing to show there is no card and no gap.

"Getting ready" names a module when one of its cards or Connect rows is about it: Digests (Slack or stream digests), Tracks and Track my threads (tracks), People, Morning brief (brief or day plan), Idea finder, Memory, Meetings (calendar), Statistics (Slack sync).

| State | Card |
|---|---|
| Nothing set up, no goals | Connect, Workbench, "11 more" |
| Goals chosen, sources skipped | "Getting ready" asks for the source; the card has what it does not name |
| A workbench, no source | Connect, Watchman, "N more" |
| No workbench, Workbench removed | Connect or a module, never Watchman |
| Sources connected, some modules unused | two modules, "N more" |
| Everything used or removed | no card |

## When a tab is in the menu

One function decides, for the full menu, the icons, links from chats and the welcome tour, and the way back to Home:

| The module | Its tab |
|---|---|
| not a module, set up, or not known yet | today's rule: its feature is on and its source connected |
| not set up, closed by the organization, or getting ready | shown |
| removed | not shown, except C126 and C128 |

The removal marks are read when the database opens, before the main screen, so a removed tab does not flash at launch. Home's row of links keeps today's rule and also drops removed modules: it leads to content, not to an explanation.

The whole-tab explanation is drawn where the tab is empty, as Task 11 made it; C131 covers the rest.

A section with no visible tab has no header. "Hidden · N" is closed at first; its state is kept as the other sections' is. It counts each tab once, also one both hidden by hand and removed: bringing that one back leaves it hidden by hand.

## Failures and races

| Case | Result | Test |
|---|---|---|
| A read of the module state failed | no card; the menu follows today's rule; Watchman's block only if it has something to show. The next read tries again | `testUnknownStateDrawsNoCard` |
| The removal marks could not be read at launch | today's rule until a read succeeds | `testUnreadMarksKeepTodaysMenu` |
| Remove fails or the switch stays on | the module stays, the reason is under it (Task 11) | Task 11's tests |
| Bring Back fails | the module stays removed; the reason is under its row in Settings and under Hidden; a click opens nothing | `testFailedBringBackSaysWhy` |
| Two windows, or Settings and Home, press Remove and Bring Back at once | both read one store; the last write wins everywhere | `testBringBackShowsItEverywhere` |
| A removed module gives its first result, or the first folder is chosen | it returns by itself to every place; the Workbench tab does not jump to Home in between | `testFirstFolderKeepsTheRemovedWorkbenchOpen` |
| The open tab's module is removed | Home opens (Task 11) | `testOpenTabOfARemovedModuleGoesHome` |
| The switch goes on while Remove runs | Remove marks the module only when a fresh read says its switches are off (Task 11). One turned on after that brings it back with the next read of the features list | `testSwitchOnAfterRemoveBringsItBack` |
| Clearing the mark of C130 fails | the module stays removed; the next readiness tick tries again | `testFailedReturnIsTriedAgain` |
| A terminal is opened while Remove is asking | checked again before the mark is written | `testWorkbenchWithATerminalIsNotRemoved` |
| The app quits | removed marks are in the database, hidden-by-hand and folds in the app's settings; the unfolded card is not kept | `testRemovedAfterRelaunch` |

## Promises and their tests

| Promise | Test |
|---|---|
| Two places, then "N more"; leaving Home folds it | `testHomeShowsTwoRowsThenMore` |
| All six states of the table above | `testHomeRowsByState` |
| Nothing is asked for twice | `testRowsLeaveOutWhatGettingReadyNames`, `testRowsLeaveOutWhatTheConsentCardAsks` |
| Connect goes with the first source and respects the organization | `testConnectRow` |
| The card takes at most 15% of Home at the default window size, also with the longest sentences | `testHomeSuggestionsTakeAtMost15Percent`: the card's measured height against the visible height of Home |
| No gap without Watchman, with and without Learn and Numbers | `testGridClosesTheGapWithoutWatchman` |
| After the first workbench Home offers Watchman | `testWatchmanIsOfferedAfterTheFirstWorkbench` |
| Removed is gone everywhere, brought back is everywhere | `testRemovedModuleIsGoneEverywhere`, `testBringBackShowsItEverywhere`: Home, menu, icons, links, tour, Settings |
| Never used and off: the tab is there. Used and off: it is not | `testOffTabIsShownOnlyWhileNeverUsed` |
| A removed module turned on by hand is back at once; of the shared switch only when both were removed | `testTurningOnBringsBack`, `testSharedSwitchBringsBackOnlyBoth` |
| Try of People, Tracks or Track my threads says that Digests comes back, and it does | `testTryThatNeedsDigestsBringsItBack` |
| A tab with leftovers still offers Try and Remove, and keeps them | `testTabWithLeftoversShowsTheRow`: Memory, People, Digests with a recording, Digests with a decision |
| The icons follow the same rule and show no Hidden | `testIconsFollowTheMenuWithoutHidden` |
| Every way into a removed tab leads Home | `testLinksToARemovedTabGoHome`, over the module tabs |
| Each hidden thing once | `testHiddenListHasEachItemOnce`, `testBringBackFromHiddenListKeepsTheUserHiding` |
| Watchman never takes a place without a workbench | `testWatchmanWaitsForAWorkbench`: none yet, Workbench removed, the last one deleted, nothing else left |
| Decisions stay reachable, with Idea finder on and off and for one written by hand; Digests is in the menu once and can be brought back there; the tab goes with the last decision | `testRemovedDigestsKeepsTheTabForDecisions` |
| Closed by the organization: not on Home, and the tab says why | `testClosedModuleIsNotOnHomeAndItsTabSaysWhy` |

Task 18's ways from Home into the Inbox and `testHomeReplyOpensTheThreadFold` are not touched; neither is `testHomeIsNotEmptyWithNoGoals`.

## Contracts

- `MODULE-01`, new, in `docs/inventory/features.md`: a module that has produced something is never shown as not set up and cannot be removed; a removed one that produces something comes back.
- `FEAT-02`, one sentence added, with D120 as its approval: "A module that has never produced anything keeps its tab while it is off; the tab explains it, offers Try and Remove, and still shows anything it holds." Its promise that turning a feature on gives its UI back holds for removed modules too (C130). The one exception has no screen of its own to give back: while only one of Tracks and Track my threads is removed, their shared switch does not bring it back. What it says about data and its guards do not change.

`docs/design/desktop-style-guide.md` describes Home's layout (asks #1073 and #1074). The same commit adds the "Not set up" card between rows 2 and 3 and says that Watchman's block may be absent.

## Approaches

- **One card and one visibility function** (chosen). The menu, the links and the tour cannot disagree. The card departs from the approved screen 4.
- **Separate cards in the grid**, as on screen 4. Closer to the mockup, but "N more" and the Connect row push it over 15%.
- **Only Home and Settings, the menu as today.** Least work, but Bring Back would not return a tab (rejected in ask #1710).

## Not in this work

- #1493: "Getting ready" may still ask for Slack for Ideas. It changes what the banners and onboarding read, so it is done after the quiet start.
- Recent work (#785) and the Inbox line "Not set up" (Task 19). That line takes the same `notSetUp` list for its three modules; they have no tabs, so the menu's rule does not concern it.
- The iPhone has no module rows.
