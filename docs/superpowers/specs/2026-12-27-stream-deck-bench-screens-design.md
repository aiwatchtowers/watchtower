# Stream Deck: one workbench at a time, a picker, a screensaver

**Status:** draft
**Target:** #3730
**Mockup:** [`docs/design/mockups/stream-deck-bench-screens/`](../../design/mockups/stream-deck-bench-screens/README.md) (approved in ask #3200). Where its README and this spec differ, this spec wins
**Builds on:** `2026-12-25-stream-deck-answers-design.md` ("the answers spec"), `2026-12-25-stream-deck-reviews-design.md` and `2026-12-26-stream-deck-permissions-design.md`, all in main

## 1. What and why

Today the deck (Stream Deck XL, 8 × 4 keys) mixes the asks and sessions of all workbenches. The owner works in one workbench at a time and wants the deck to show that workbench, start its automations, and stay useful for the others through one key.

**Goals**

- Inside a workbench: what waits for the owner, its sessions, its automations, and a bottom row.
- A picker of all workbenches.
- A bottom row that is the same on both screens: Watchtower, **Benches**, **Others**, the weekly limits of Claude and Codex.
- The deck and the Mac show the same workbench.
- An animated Watchtower logo while the Mac is locked.
- The current animations stay.

**Not in this step:** Watchtower's built-in automations (they run only at the next sync), an analytics key, settings on the deck, other Stream Deck models, answering anything new.

**It would be a failure if** a thing that waits for the owner became invisible, if a stray press ran an automation that asks first, or if another program could start an automation through the deck's message.

## 2. Approaches

### Which workbench the deck shows

| | What | Trade-off |
|---|---|---|
| **A. The deck and the Mac move together (chosen by the owner, ask #3198)** | Opening a workbench on either one switches both | The deck needs to know what is open on the Mac |
| B. The deck keeps its own choice | Nothing new in the app | The owner has to switch twice |

### How the plugin learns what is open on the Mac

| | What | Trade-off |
|---|---|---|
| **A. The app stores the workbench's id in its preferences (chosen)** | The plugin already reads the key id there with `defaults read` | One more short process per poll; at most 2 s late |
| B. The plugin guesses from the last active session | No app change | Wrong when an agent in another workbench is active |
| C. A new socket or message from the app to the plugin | Immediate | A new channel to keep alive, for a gain of 2 s |

### How a key starts an automation

| | What | Trade-off |
|---|---|---|
| **A. A fourth signed message, then the app's quick run (chosen)** | The switch, the lock check, the signature, the start form and "ask first" all apply | One more message kind |
| B. The plugin runs `automations run <id>` | No receiver work | The command skips "ask first" and the lock, and any program can already run it, so the deck would add no protection of its own |
| C. The navigation message starts it | No signature needed | That bus is open to every program and must only navigate |

## 3. The open workbench

### The app publishes it

`WorkbenchesViewModel.selectedWorkbenchID` gets one more observer action: when the value changes to a workbench id, the app stores `<id>:<Unix time in ms>` as a string in its preferences under `streamDeck.workbenchID`. The time marks each opening, so opening the same workbench again after a restart of the app counts as new. Setting the value it already has stores nothing. Nil stores nothing, so the last workbench stays. The view model calls a closure that only the running app sets; a test's view model writes no preferences.

It is stored whether the Stream Deck switch is on or off: the deck shows its screens in both cases, as today.

Ids belong to one database. When the app opens a database it also stores that database's path under `streamDeck.workbenchDatabase`. If the path differs from the stored one, it removes `streamDeck.workbenchID` first.

### The deck follows it

The plugin keeps one value, its workbench. Two things set it, and the later one wins:

1. The owner chooses on the deck.
2. The published string **changes** between two polls, its time included. An unchanged string has no effect, so an old reading cannot undo a choice made on the deck. A string that does not parse counts as no value.

| Situation | The deck |
|---|---|
| The plugin starts | Shows the published workbench |
| Nothing is published, or the workbench is not in the database | Shows the picker |
| The workbench on screen is deleted | Shows the picker |
| The Mac opens another workbench | Switches, from the picker and the all-sessions screen too |
| The same, while an ask or a request is on the deck | That screen stays. **Back** goes to the new workbench |
| The Mac shows another tab, or a terminal without a workbench | Keeps its workbench |
| `defaults` fails for a reason other than "no such key" | Keeps its workbench |

A workbench chosen on the deck is opened on the Mac with the existing navigation message, `{type: project, projectId, pane: board}`. If the app is not running, the deck switches alone and the key shows Elgato's alert mark. When the app starts later and opens a workbench, the deck follows it, also when it is the one that was open before.

There is one main window, so "open on the Mac" is one value. The app is not changed to report which window or tab is in front.

## 4. The screens

Keys are numbered 0–31 from the top left. The drawings are those of the mockup.

### Inside a workbench

| Keys | What | When it does not fit |
|---|---|---|
| 0–7 | What waits for the owner in this workbench: asks, reviews, agents that wait for a permission. As today, for one workbench | 7 items and **More**, as today |
| 8–15 | Its sessions: live ones and those active in the last 12 hours, in today's order | 7 sessions and a key with the count of all |
| 16–23 | Its automations that can be run now (§5) | 7 automations and **More**, which turns the page of this row |
| 24–31 | The bottom row | |

A press on a waiting item or a session does what it does today. A row without items is empty; there is no text in it.

**All sessions.** The count key opens keys 0–22 with this workbench's sessions and **Back** on 23. With more than 23 sessions, key 22 is **More**. The bottom row stays. The Mac does not change. **Back**, a switch of workbench, or fewer than nine sessions left returns to the workbench.

Today's limits on the session query (the newest 60 rows, then 16 sessions) go: a session that is live, was active in the last 12 hours, waits for a permission or has an open ask is always read.

### The picker

| Keys | What | When it does not fit |
|---|---|---|
| 0–15 | Every workbench, in the app's order (by name): its name, the number of live sessions, and in amber the number of things that wait for the owner there. A press chooses it | 15 and **More** |
| 16–23 | Automations that can be run now, of all workbenches and personal ones, each with its workbench's name or **Personal** | 7 and **More** |
| 24–31 | The bottom row | |

### The bottom row

| Key | What | Press |
|---|---|---|
| 24 | The Watchtower logo | Brings the app to the front with the existing message `{}`. If it is not running, `open -b com.watchtower.desktop` starts it |
| 25 | **Benches**, lit on the picker | Opens the picker. On the picker: back to the workbench, if there is one. The Mac does not change |
| 26 | **Others** and a count | See below |
| 27–29 | Empty | Nothing |
| 30 | **Claude**, its weekly limit | Opens the usage page on the Mac, as today |
| 31 | **Codex**, its weekly limit | The same |

The bottom row is not drawn while an ask or a request is open on the deck, or while the Mac is locked.

**Others** counts what waits for the owner outside the workbench on screen; on the picker, everywhere. It counts exactly what the first row of those workbenches would show, so an agent that waits for a permission counts too. It is amber when the count is not zero and dark at zero, when a press does nothing. It blinks for 30 seconds after a new item arrives there; the first read after a start makes nothing blink.

A press takes the newest of these items and does what its own key would do in its workbench: the deck switches to that workbench and opens the item, and the Mac opens its session (or the workbench's board, for an ask without a session). **Newest** is the latest of an ask's `created_at` and an agent's `agent_state_at`; the higher id wins a tie. **Back** then leads to that workbench.

**Limits.** One call, `usage plans --json --provider all`, every 60 seconds.

| Provider | Which limit |
|---|---|
| Claude | `weekly_all`, as today |
| Codex | The limit whose `window_duration_minutes` is 10080; with several, the one with the highest percent |

A provider with no such limit, with a stale reading or missing from the answer shows its name and no number. One provider never hides the other. If the call fails, both numbers go and the failure is logged, as today.

### Drawing

A frame is still drawn every 250 ms, and only keys whose picture changed are sent. The ripple for a new item on the first row and the wave after a finished one stay. Switching the workbench or the screen is not "new": it starts no wave.

## 5. Automations

### Which ones are shown

An automation is shown when `Automation.isRunnable` holds in the app: no parse error, enabled, not removed, confirmed, and the confirmed text is the approved one. Its origin is `owner`, and its trigger is not `sync` (such a recipe runs only at the next sync, like the built-in ones).

In a workbench: those of that workbench. Those that are started by hand or with a button come first, then those with a schedule or an event, each group by name. The picker uses the full order of the app's quick run: by workbench name with **Personal** last, then the same two groups. The key shows the button's label, else the automation's name, else its slug ("the shown label" below).

### A press

The first row that applies decides:

| # | When | The press |
|---|---|---|
| 1 | It has an active run | Opens that run on the Mac. This only navigates, so the switch and the key do not matter |
| 2 | The switch is off | **Turn on in Settings** for 2 seconds, and the app comes to the front |
| 3 | The plugin has no key yet | **Allow on Mac** while the Keychain dialog is open. Nothing is sent. The owner allows it and presses again, as for an answer |
| 4 | The app is not running | **Not sent** at once |
| 5 | It has a start form | Sends the message; **See Mac** for 2 seconds. The form opens on the Mac and is the confirmation, as in the app |
| 6 | It asks first (`confirm: true`) | **Run? Press again** for 5 seconds; nothing is sent. A second press on it sends the message. Any other press, a new screen, a changed recipe or label, or the end of the 5 seconds cancels it |
| 7 | Otherwise | Sends the message |

### After a press

The deck shows what the database says about runs, not what it hopes:

| State | When | Next |
|---|---|---|
| **Sending** | The message is posted. More presses on this key do nothing | Up to 8 s |
| Running | A run of it is `queued` or `running`, whoever started it | Until it ends |
| **Waits**, amber | A run of it is `waiting` | Until it goes on or ends |
| **Done** / **Failed** | A run that this deck saw running, or that is newer than the newest one before the press, ended: `succeeded` is **Done**, any other end is **Failed**. The end of a dry run shows nothing | 2 s |
| **Not sent** | The app is not running (at once), or there is no new and no active run after 8 s | 2 s, then the key is live again |

Once a message for an automation with a form is posted, there is no **Not sent**: the owner may close the form, and the deck cannot tell that from a refusal. The log has the refusal.

An active run is what the app calls one: `queued`, `running` or `waiting`, dry runs included.

A run that waits for the owner is amber on its own key, but it is not in the first row, **Others** or the picker's counts, unless it also has an open ask in a workbench. Approvals of automations live in the Inbox, which the deck does not show yet (#3589).

### The message

The notification name, the key, the switch and the 4096-byte limit are unchanged. An automation message is version 4:

| Field | Value |
|---|---|
| `v` | `4` |
| `key`, `nonce`, `at` | as in version 1 |
| `automation` | the id in `automations` |
| `confirmed` | `1` after the second press, else `0` |
| `mac` | lowercase hex HMAC-SHA256 |

The MAC covers, each as `<UTF-8 byte length>:<bytes>`, in this order: `watchtower-deck-automation`, `v`, `key`, `automation`, the shown label, `confirmed_hash`, `confirmed`, `nonce`, `at`.

The label and the hash are signed but not sent. The app takes them from its database, so a press counts only for the label on the key and the confirmed recipe behind it. The hash leaves out what does not change the work (the description, the pause timeout), as in the app. An app that does not know version 4 refuses it as `unreadable`, and the deck shows **Not sent**.

### The receiver

1. The switch is on; the message is readable; the key id is the stored one; it is at most 4 s old and 1 s ahead; the nonce is new; the screen is unlocked. The same checks as for the other messages.
2. The workspace is open and has its quick-run center, else `notOpenYet`.
3. The automation is read again. Gone, or not `owner`: `automationGone`. Not runnable, or a `sync` one: `notRunnable`. It has an active run: `alreadyRunning`, and the deck shows that run. A failed read: `readFailed`.
4. The MAC is valid, else `badMAC`.
5. The nonce is still new and is now used. The switch, the age and the lock are checked again.
6. It asks first and `confirmed` is `0`: `needsConfirm`.
7. `QuickRunCenter` starts it, through a new entry for the deck.

The new entry takes the row read in step 3. It uses the same private `start` as the palette, the tray and the keys, with a new origin `deck`, so the start form, `automations run <id> --json` and the finish notice are the same. It does not touch `pendingConfirm`, so a "Run?" sheet that is open on the Mac stays as it is. If another start form is open, that form comes forward and nothing starts, as in the app.

A refusal starts nothing and shows nothing on the Mac: a modal alert there could wait unseen. The log has the reason and the automation's id, never its name.

## 6. The screensaver

While the Mac is locked and awake, all 32 keys show the animation of the mockup: small logos light up across the deck, go out from the edges, one big logo appears over three columns with a searchlight crossing it, and it starts again. One loop is 88 frames, 22 seconds.

- It starts at the first poll that finds the Mac locked, at most 2 s after the lock. It starts from its first frame each time.
- A press does nothing. This is today's rule for a locked Mac and stays true between the lock and the next frame, and between the unlock and the next poll.
- It holds only the logo. No name, count or limit is drawn while the Mac is locked, also when the plugin starts on a locked Mac.
- After the unlock the deck returns to its workbench, or the picker. An open ask is closed, as today.
- The plugin reads nothing but the lock while the Mac is locked. Today the limits are still read then; that stops, and they are read at once after the unlock. Until the answer the old numbers stay.
- Each of the 88 × 32 pictures is made once per plugin start.

**When the Mac is fully asleep** the plugin does not run. Elgato documents only a message after waking (`systemDidWakeUp`), so what the keys show then is unknown. On that message the plugin polls at once. What the device does in full sleep, and whether Elgato's own sleep timer turns the keys off over our animation, is checked on the owner's deck after the release and written in the feature note. If the keys freeze or go dark, setting our logo in Elgato's own screensaver is a separate step.

## 7. The switch

One switch still covers everything. Its label becomes **Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck**. It stays off by default.

No release tag contains the receiver's merge (`819e4f9c78`); checked on 2026-12-27, the latest is v0.35.2. So nobody has turned it on in a release under an older label. Task 6 checks again before the merge. If a tag contains it, the owner is asked how to turn automations on before the PR is merged.

## 8. Who writes, and who wins

| Data | Writers | Who wins |
|---|---|---|
| `streamDeck.workbenchID` | The app only: the observer, and the removal for another database. A second copy of the app with the same bundle id also writes it | The last write. It only chooses what is shown |
| The deck's workbench (memory) | A press on the deck; a change of the published value | The later one. After a press the Mac opens the same workbench, so both agree. If the owner clicks another workbench on the Mac at the same moment, both end on the one the Mac opened last |
| `automation_runs`, new rows | `automations run` (the Mac's buttons, the palette, the tray, the keys, now the deck), the scheduler, the event bus, the hub (phone), Inbox replies | `EnqueueAutomationRun` decides, as today: a second manual run joins one that is queued; a run with a form is never joined. If a run starts elsewhere between the receiver's check and the CLI, a second one can be queued, as from the app's own button |
| `automations` (enable, confirm, edit) | The app, the CLI, the file scan. The deck never writes it | The state at step 3 of the receiver; a recipe changed after the deck read it fails the MAC |

The plugin writes nothing to the database.

## 9. Failures

| Failure | Result |
|---|---|
| The app is not running, a workbench is chosen | The deck switches alone; the key shows the alert mark |
| The app is not running, an automation is pressed | Nothing is posted; **Not sent** at once |
| The app is not running, the logo is pressed | The app starts. If `open` fails, the alert mark and a log line |
| The app quits after a choice, before it opens the workbench | The deck keeps the choice until the app opens a workbench again |
| The app quits before it runs the CLI | No run; **Not sent** after 8 s |
| The app quits after the CLI queued the run | The run is in the database: the deck shows it, the daemon runs it |
| The daemon is not running | The run stays `queued`: the key shows it as running and opens it on the Mac, where the run says it is queued |
| The CLI refuses or the database is busy | `refused` in the log; **Not sent**, or **See Mac** for one with a form |
| The automation is disabled, edited or deleted between the poll and the press | Refused; **Not sent** (**See Mac** for one with a form); the next poll removes or redraws the key |
| The plugin restarts | Published workbench, no open screen, no pending second press, no key. A run in progress is read from the database |
| The app restarts | It publishes when it opens a workbench; until then the old value stays. Used nonces are lost: a repeated message is refused by its age |
| A read of the database fails | **No data** in the middle, the logo and the limits stay and work, the other keys are empty. The chosen workbench is kept |
| Only the automations read fails | The automations row is empty and the failure is logged; the rest works |
| The Mac locks while **Run? Press again** or **Sending** is shown | The screensaver. The second press is forgotten. A message already posted is refused if the app sees the lock first |
| The Mac sleeps in the middle of a press | On waking the message is too old and is refused; **Not sent** |

## 10. Security and contracts

The protection and its limits are those of the answers spec §10. A program that runs as the owner can already run `automations run`, so the deck gives it nothing new. The two new preference values only choose what is shown.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec. In "The Stream Deck (off by default)", before "It never requests changes", this is added:

> It starts one automation that the owner has already confirmed and enabled, as the owner's click on **Run** in the app, and only while its label and its confirmed recipe are those the deck showed. A recipe with `confirm: true` needs a second press on the deck, and the app refuses a message without it; a recipe with a start form opens the form on the Mac. It never confirms, enables or edits an automation.

New guard tests: `testAgent07_AutomationBadMACStartsNothing`, `testAgent07_AutomationSwitchOffLockedOldOrRepeatedStartsNothing`, `testAgent07_AutomationUnconfirmedOrDisabledStartsNothing`, `testAgent07_AutomationAskFirstNeedsTheSecondPress`.

**Proposed sentence for AUTO-09** (`docs/inventory/automations.md`), after the Desktop buttons:

> An automation pressed on the Stream Deck goes through the same quick run: after the receiver's checks (AGENT-07) the app runs `automations run <id> --json` and writes no run itself.

New guard test: `testAuto09_DeckPressOnlyQueues`.

PROJ-12 and PROJ-21 do not change.

## 11. Existing tests

No guard test is relaxed or renamed.

| Test | Fails? |
|---|---|
| `StreamDeckAnswerReceiverTests`, `StreamDeckApprovalTests`, `StreamDeckPermissionTests` (all `testAgent07_*`, `testProj12_*`, `testProj21_*`) | No assertion fails. Their helper that builds the receiver's `Environment` gets the new quick-run closure |
| `StreamDeckMessageTests`, `StreamDeckReviewMessageTests`, `StreamDeckPermissionMessageTests`, `sign.test.js` | No. Version 4 examples are a new list in `answer-mac.json`. A test that uses 4 as "an unknown version" would fail; it then uses the next free number |
| `StreamDeckSectionTests` | Yes: it holds the old label. The new one replaces it |
| `testAuto09_HeaderButtonOnlyQueues`, `TestAuto09_RunCommandOnlyQueues` | No. Neither path changes |
| `QuickRunCenterTests`, `AutomationRunLauncherTests`, `KeyLauncherAppStateTests` | No. The new entry is added beside `activate` |
| `WorkbenchSwitcherTests`, `WorkbenchSessionSwitchTests`, `HomeLink*Tests` | No. The closure is nil in them |
| `harness_allow_swift.txt` (a Core fixture that names `WorkbenchesViewModel.swift`) | Not expected: no harness name is added. If its guard fails, stop and ask the owner |
| `screen.test.js`: the main screen, its pages, "a locked Mac draws 32 empty keys", "a locked first snapshot blanks the deck", "a failed read draws No data and nothing else", the limit's circle; `main.svg` | Yes. They describe the old screens and are rewritten for §4 and §6. "A press does nothing while locked" keeps its assertion |
| `plugin.test.js` "a press between the lock and the next frame does nothing" | No. It must stay as it is |
| `data.test.js` | Yes, where it checks the session limits and the single limit |
| `answer.test.js`, `request.test.js`, `key.test.js` | No |
| Go tests | No. No Go file changes |

## 12. Tasks and tests

| # | Task | Depends on | Tests |
|---|---|---|---|
| 1 | Message version 4 in Swift and Node, with shared signed examples (§5) | none | Each example verifies on both sides, with a Cyrillic name; any changed field fails, the label, the hash and `confirmed` included; a button label, a name and a slug as the label; a MAC of one kind fails for the others; a wrong `confirmed`, a missing field and an oversized message are refused; versions 1–3 still parse |
| 2 | The app publishes the open workbench (§3) | none | Choosing stores the id and the time; the same value again stores nothing; the same workbench in a new view model stores a new time; nil keeps it; deletion of the open one keeps the value (the deck finds it missing); another database removes it, the same one does not; a view model without the closure writes nothing; the plugin's command reads the stored form |
| 3 | The receiver and the quick-run entry (§5, §8, §9) | 1 | The guard tests of §10; one test per refusal, each with no CLI call; the exact CLI arguments; a recipe edited, disabled or deleted after the press was signed; a built-in id and a `sync` one; an active run, a dry run too; a start form opens and its cancel starts nothing; another form already open; a "Run?" sheet open on the Mac stays; the switch, age and lock changed during the read; the CLI fails; the workspace is not open; the log has no name |
| 4 | The plugin's data (§3, §4, §5) | none | Sessions beyond the old limits; each reason a session is read; every condition of a runnable automation, one test each; order and labels; personal, built-in and `sync` ones; the newest and the active run, dry runs; the published string: valid, broken; both limits, stale, missing, two weekly Codex limits, one provider only; `defaults`: a value, no key, an error; the automations read alone fails; a locked Mac reads only the lock |
| 5 | The plugin's screens (§3–§6, §9) | 1, 4 | Each table of §3, §4, §5 and §9 row by row: 8, 9, 23 and 24 sessions, 8 and 9 automations, 16 and 17 workbenches; a deck choice against an old and a changed published value; the workbench deleted; a switch while an ask is open; **Others** at zero, newest first, ties, without a session, blinking for 30 s and not on the first read; each row of the press table before the later ones; **Waits**; the end of a dry run; the second press in time, late, on another key, after a changed recipe, after a lock; **Sending**, **Done**, **Failed**, **Not sent**; a run that ends between two polls; the logo with and without the app; the locked deck from the first poll, its loop, no text in any of its pictures, presses ignored; no limits read while locked and one at the unlock; `systemDidWakeUp` polls; only changed keys are sent; switching starts no wave; plugin restart; snapshots against the mockup |
| 6 | The label and the documents (§7, §10) | 3, 5 | `StreamDeckSectionTests`; `go test ./docs/guide`; the leak check; the release check of §7. Documents: AGENT-07, AUTO-09, `docs/features/stream-deck.md` and its summary, the guide pages `features/stream-deck.md`, `reference/settings.md` and the guide's contents |

Tasks 1, 2 and 4 can run in parallel; then 3 and 5.

The check on a real deck, full sleep included, needs an installed build. It happens after the release, as decided in ask #3080, and is recorded in the feature note.

## Decisions

- Inside a workbench: what waits, one row of sessions, automations, the bottom row; the picker with automations; the bottom row is always the same; both limits; the animations stay; the logo screensaver — conversation.
- Asks from other workbenches: a glowing key with a counter; a press goes to that session — ask #3196.
- The mockup with its exceptions: an open ask keeps the full deck, "ask first" is a second press within five seconds, no built-in automations, no analytics key — ask #3200.
- The deck and the Mac move together — ask #3198.
- One switch, off by default; a press on the deck counts as the owner's click on the Mac — ask #3108 and conversation, for the earlier steps.
- Wait for the release to check on the device — ask #3080.
- My calls, open to correction:
  - **Others** and the amber counts on the picker include agents that wait for a permission, not only asks as the mockup's text says. Those agents are on the first row today; otherwise the deck would hide them (§4).
  - **Others** opens the newest item on the deck as well as its session on the Mac (§4).
  - It blinks for 30 seconds.
  - **Benches** pressed on the picker returns to the workbench.
  - The deck starts automations with a signed message under the same switch, not with the CLI (§2).
  - An automation that waits for the owner is amber on its own key only (§5).
  - A refused start is shown only on the deck, not as an alert on the Mac (§5).
  - Personal automations are only on the picker.
  - The amendments to AGENT-07 and AUTO-09 (§10).
