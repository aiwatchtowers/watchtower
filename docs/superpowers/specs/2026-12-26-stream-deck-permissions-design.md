# Allowing or denying an agent's request from the Stream Deck

**Status:** approved (ask #3126)
**Targets:** #3583 (Stream Deck), #3588 (this spec)
**Mockup:** `docs/design/mockups/stream-deck-permissions/` (`boards.png` approved in ask #3108; `boards-2.png` adds the new-line mark)
**Builds on:** `2026-12-25-stream-deck-answers-design.md` ("the answers spec") and `2026-12-25-stream-deck-reviews-design.md` ("the reviews spec"), both in main

## 1. What and why

An agent that waits for a permission blinks on the deck's first row, but the deck can only open it on the Mac. The owner wants to answer it with a key (ask #3107).

**Goal:** press the waiting agent, read the whole request on the deck, press **Allow** or **Deny**. The result is the same as a press on the Mac's Workchat card.

**Not in this step:** rules ("always allow"), a reason for a denial, requests of sessions that store none (Codex), dialogs that are not permission requests, Inbox cards (#3589).

### When the deck offers Allow

**Deny** is offered for every stored pending request. **Allow** is offered only when none of these rows applies. The first row that applies gives the text:

| # | The request | Text on the deck |
|---|---|---|
| 1 | Watchtower stored only a part of it (`summary_clipped`) | `Too long to read here.` |
| 2 | It is an Edit, Write or NotebookEdit of an agent or shell settings file (`PermissionAllowBlock`, the rule the Mac and the phone use) | `It changes agent or shell settings.` |
| 3 | It has a character without a measured width in the plugin's `widths.json`: a tab, an emoji, an invisible or a direction character, a letter outside ASCII and Cyrillic. Decided during implementation: also a space the owner could not see on the keys (for example at the end of a line), and a tool name that is empty or has a character without a measured width | `Read it on your Mac.` |
| 4 | It does not fit on 15 keys in small letters. Decided during implementation: also when the tool's name, stepped down to smaller letters, is still not shown whole on key 0 | `Too long to read here.` |

Rows 1 and 2 are in the order of the shared rule. The Mac's own card can allow a request of rows 3 and 4; the deck cannot, because the owner could not read it there.

Row 2 looks only at those three tools. A Bash command that writes to such a file, for example `echo … >> ~/.zshrc`, gets **Allow**, as on the Mac and the phone. The owner reads the whole command before the press.

The deck shows what Watchtower stores: the whole command and its description for Bash, the path for Edit and Write (not the change itself), the address for WebFetch, the input as JSON for other tools. The Mac's card shows the same.

## 2. Approaches

| | What | Trade-off |
|---|---|---|
| **A. A third signed message, and the card's own function (chosen)** | The receiver checks the message as it checks an answer, then calls `SessionControl.answerPermission` | One new message, one new branch in the receiver. No change in Go or in the database |
| B. The plugin runs a CLI command that answers the request | No receiver work | Any program could run the same command; the switch, the lock check and the signature would be skipped |
| C. The deck types the answer in the terminal | Works for Codex too | The prompt can change under the typed key, and PROJ-21 says that nothing is typed |

## 3. The message

The notification name, the key, the key id, the switch and the 4096-byte limit are unchanged. A permission message is version 3:

| Field | Value |
|---|---|
| `v` | `3` |
| `key`, `nonce`, `at` | as in version 1 |
| `request` | the id in `permission_requests` |
| `session` | the id in `terminal_sessions` |
| `behavior` | `allow` or `deny` |
| `mac` | lowercase hex HMAC-SHA256 |

The MAC covers these fields, each as `<UTF-8 byte length>:<bytes>`, in this order: `watchtower-deck-permission`, `v`, `key`, `request`, `session`, tool name, summary, `behavior`, `nonce`, `at`.

The tool name and the summary are signed but not sent. The Mac takes them from its database, so a press counts only for the text that the deck read. A request row is never changed after it is stored, except for its decision, and its id is never used again.

There is no `project` field: the request and its session identify the row, and `answerPermission` needs no more.

**Different versions.** Versions 1 and 2 do not change. An app that does not know version 3 refuses it as `unreadable`; the deck shows **Not sent**. An older plugin never sends version 3.

## 4. The receiver

The checks for a permission message, in order:

1. The switch is on (a key id is stored).
2. The message is readable, and `behavior` is one of the two values.
3. The key id is the stored one.
4. The message is at most 4 s old and at most 1 s ahead.
5. The nonce is new.
6. The screen is unlocked.
7. The workspace is open and has its `SessionControl`, else `notOpenYet`.
8. The session's newest pending request has the message's id, else `requestClosed`. A failed read is `readFailed`.
9. The MAC is valid.
10. The nonce is still new after the reads; it is now used.
11. The switch, the age and the lock are checked again, because the reads take time.
12. `SessionControl.answerPermission(requestID:sessionID:allow:decidedBy: "Mac")` decides.

Step 12 is the Mac card's own function. It checks again that the request is pending, that an allow may be given (also with symlinks resolved, which only the Mac can do) and that the session runs. Then it does one update guarded by `status = 'pending'`. Its results become: `applied` = done; `notFound` and `notPending` = `requestClosed`; `allowBlocked` = `allowBlocked`; `notRunning` = `notRunning`; an error = `writeFailed`.

`decidedBy` is `Mac`, so a denied agent reads "Denied by the owner at the Mac.", as after the card's **Deny**. The hook then allows this one call or denies it. It never makes a rule.

**The open card on the Mac.** `WorkchatModel` reads the request again only on the next hook write, so its card would stay after a press on the deck. After every step 12 the receiver asks `WorkbenchesViewModel` to call `refreshPermission()` on that session's `WorkchatModel`, if one exists. It does not make one.

A refusal writes nothing. The log holds the reason and the request's id, never the tool name or the text.

## 5. The deck

### Reading the request

The plugin reads the stored request in its own query, and only while a session waits for a permission or a request is on the screen or unsettled. For a waiting session it takes the newest request by id:

| Newest request | First row |
|---|---|
| `pending` | The agent waits; its screen has **Allow** and **Deny** |
| `allowed` or `denied`, with `created_at` at or after `agent_state_at` | The agent is not on the first row: it is already answered |
| None, older than `agent_state_at`, `answered_on_mac` or `expired` | The agent waits; its screen shows only **Open on Mac**, as today |
| The query failed | As the row above. The rest of the deck works as usual |

The second row is needed because the session's state stays "approval" until the allowed tool ends. Without it, the deck would ask again for a request that is answered. The session's own key in the sessions row stays orange, as on the Mac.

**Limit:** if a second prompt without a stored request appears while the allowed tool still runs (a dialog of an MCP server, or an older prompt of a parallel subagent), it is not on the first row. The orange session key still shows it and opens the session.

### The screen

A press on the waiting agent opens its session on the Mac, as today, and shows:

| Keys | What |
|---|---|
| 0 | The tool's name; in smaller letters when it needs them (decided during implementation, §1) |
| 1–7 | The session's title |
| 8–22 | The request |
| 23 / 31 | **Back** / **On Mac** |
| 24 | Amber **Allow**, or **Open on Mac** (§1) |
| 25 | Empty |
| 26 | Red **Deny** |
| 27–30 | The text of §1 when there is no **Allow** |

With the switch off, key 24 shows **Turn on in Settings** as today and key 26 is empty. The request can still be read.

**The text of the request:**

- Large letters (34, 3 lines a key) when the whole request fits, else small ones (27, 4 lines).
- Every character of the request is drawn. Spaces are kept: one space is left out only where a line wraps.
- An amber mark on the right: the word was cut here and goes on. There is no hyphen.
- A blue mark on the left: a new line of the request starts here. A line without it continues the line above. This matters because in a shell a new line starts a new command.
- When the request does not fit, the last line shows `…`.

### After a press

| State | When | What next |
|---|---|---|
| **Allow on Mac** | The plugin has no key yet; the Keychain dialog is open | Nothing is sent. The owner allows it and presses once more |
| **Sending** | The message is posted. The other key is dark and does nothing | Up to 8 s |
| **Allowed** (green) / **Denied** (grey) | The stored status is `allowed` / `denied`, whoever decided it | 2 s, then the main screen |
| **Already closed** | Any other status, or the row is gone | 2 s, then the main screen |
| **Not sent** | The app is not running, or nothing changed in 8 s | 2 s, then both keys are live again |

The result always shows what is stored. If a late **Allow** is written after the owner pressed **Deny**, the deck shows **Allowed**.

The screen belongs to one request id. When that request is closed elsewhere, or a newer one comes, both keys are dark and key 24 shows **Already closed**, then the main screen returns (decided during implementation: after a press, the pressed key shows it instead, key 24 or key 26). The new request then waits on the first row. While the query fails, an open screen stays as it is.

The states of permissions and asks are kept apart, so request 5 and ask 5 never mix. The plugin still writes nothing to the database.

## 6. The switch

One switch covers all three. Its label becomes **Answer asks, approve reviews and allow agents' requests from the Stream Deck**. It stays off by default. The stored setting and the key do not change.

No release tag contains the receiver's merge (`819e4f9c78`); checked on 2026-12-26, the latest is v0.35.2. So no released user has turned the switch on under an older label. Task 4 checks this again before the merge. If a tag contains it, the PR is not merged as it is: the owner is asked how they want to turn permissions on.

## 7. Who writes, and who wins

All writers of `permission_requests`:

| Writer | What it writes |
|---|---|
| The deck and the Mac card (`SessionControl.answerPermission`) | `allowed`, `denied` |
| The phone and Watchman (`internal/askanswer`) | `allowed`, `denied` |
| The hook (`workbench permission-wait`) | The new row; `answered_on_mac` for older rows, or when the agent went on; `expired` when it is stopped |
| The hub's expiry | `expired` for a request that is a day old or whose session is not live |

Each decision is one update guarded by `status = 'pending'`: the first one wins and the others write nothing. The deck shows the winner's result.

If the owner answers in the terminal, the row stays `pending` until the hook's next check, about 1 s. A press on the deck in that second can store `allowed` or `denied`, but the terminal's answer has already counted. The Mac card and the phone have the same gap.

## 8. Failures

| Failure | Result |
|---|---|
| The app is not running | Nothing is posted; **Not sent** at once |
| The app quits before the write | The request stays pending and the agent waits; **Not sent** after 8 s |
| The app quits after the write | The hook reads the decision from the database; **Allowed** or **Denied** |
| The hook is dead, but its row is still `pending` | The decision is stored and nobody reads it. The deck shows the result and the agent leaves the first row; its session key stays orange and the terminal still asks. The Mac card has the same gap |
| The session is stopped | Refused (`notRunning`); **Not sent** |
| The settings path is behind a symlink | The deck offers **Allow**, the app refuses it; **Not sent** |
| The database is busy or the write fails | Refused; the request stays pending; **Not sent**. A write that lands late still shows its result |
| The Mac is locked | Refused; the deck is blank, as today |
| The plugin or the deck software restarts | The key is gone from memory; the next press shows **Allow on Mac**. A decision already written stays |
| The app restarts and forgets the used nonces | A repeated message is refused by its age, or finds the request closed |

## 9. Security and contracts

The protection and its limits are those of the answers spec §10. The new risk is larger: an allowed command runs on the Mac. A program that runs as the owner and has the key could allow an agent's request. The switch is off by default for that reason. An Edit, Write or NotebookEdit of a settings file cannot be allowed from the deck; a Bash command that changes one can (§1).

The rule that the request is readable (§1, rows 3 and 4) is the plugin's. The app cannot know what the deck drew. It enforces rows 1 and 2 itself.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec. The last part of "The Stream Deck (off by default)" now reads "It never requests changes, and never approves an action, a permission request, a check or a review with open points." It becomes:

> It allows or denies one pending permission request of a running session, as the owner's click on the Mac's Workchat card: for that request only, never as a rule. **Allow** is not offered for a request that is shortened, that edits an agent or shell settings file with Edit, Write or NotebookEdit, or that cannot be shown whole on the deck, and the app refuses the first two itself. A Bash command is not checked for such files, as on the Mac. It never requests changes, and never approves an action, a check or a review with open points.

New guard tests: `testAgent07_PermissionBadMACWritesNothing`, `testAgent07_PermissionSwitchOffLockedOldOrRepeatedWritesNothing`, `testAgent07_PermissionAllowOfShortenedOrSettingsWritesNothing`.

**Proposed sentence for PROJ-21** (`docs/inventory/workbench.md`), after the paragraph on the Mac's Workchat card:

> **Allow** and **Deny** pressed on the Stream Deck go through the same `SessionControl.answerPermission` with `decidedBy` `"Mac"`, after the receiver's checks (AGENT-07).

New guard test: `testProj21_DeckPressStoresTheCardsDecision`.

## 10. Existing tests

No guard test is relaxed or renamed.

| Test | Fails? |
|---|---|
| `StreamDeckAnswerReceiverTests`, `StreamDeckApprovalTests` (all `testAgent07_*` and `testProj12_*`) | No. Versions 1 and 2 do not change |
| The tests there that read `WatchtowerApp.swift` and the receiver as text | Not expected: the registration line stays. If one fails, stop and ask the owner |
| `StreamDeckMessageTests`, `StreamDeckReviewMessageTests`, `sign.test.js` | No. Version 3 examples go in their own list of the shared fixture |
| `StreamDeckSectionTests` | Yes: it holds the old label. The new label replaces it |
| `SessionControlTests`, `WorkchatModelTests` | No. Their functions are called, not changed |
| Kit `PermissionAllowRuleTests`, Go `TestAllowBlockSharedCases` | No. `allow_block_cases.json` gets one more reader and no change |
| Go tests of the hook, `internal/askanswer`, `internal/db`, the hub and Watchman | No. No Go file changes |
| `data.test.js` | Yes, where it checks the waiting agent's shape. The new fields are added |
| `screen.test.js` "an ask the deck cannot answer: Open on Mac" | No. Its agent has no stored request; one with a request gets its own test |
| `answer.test.js`, `plugin.test.js`, the other snapshots | No. Asks and reviews behave as before |

## 11. Tasks and tests

| # | Task | Depends on | Tests |
|---|---|---|---|
| 1 | Message version 3 in Swift and Node, with shared signed examples (§3) | none | Each example verifies on both sides, with a text of several lines and with Cyrillic; any changed field fails, the tool name and the summary included; a MAC of one kind fails for the others; a wrong `behavior`, a missing field and an oversized message are refused; versions 1 and 2 still parse |
| 2 | The receiver (§4, §7, §8) | 1 | One test per refusal, each checking that the row is unchanged; allow and deny store the same row as the card; a shortened request, a settings path and a symlink to one: allow refused, deny stored; a Bash command that names a settings file: allow stored, as from the card; a newer request, a request of another session, one decided meanwhile; the switch, age and lock changed during the reads; a failed read and a failed write; the session stopped; the app has no `SessionControl`; an open Workchat card leaves after the press, and none is made; the log has no text of the request |
| 3 | The plugin (§1, §5) | 1 | Each row of the four tables in §1 and §5; `allow_block_cases.json`; the drawn lines joined back give the request exactly, for new lines, runs of spaces, spaces at the start, cut words and blank lines; both marks; the largest request that fits and one character more; each kind of character of row 3; the query fails for a new and for an open screen; the query does not run when nobody waits; a new request while the old one is on the screen; request 5 beside ask 5; a late write, and a late allow after a press on **Deny**; app not running; plugin restart; switch off; the log has no text; snapshots against the mockup |
| 4 | The label and the documents (§6, §9) | 2, 3 | `StreamDeckSectionTests` for the label, and that a stored key id keeps the switch on; `go test ./docs/guide`; leak check; the release check of §6. Documents: AGENT-07, PROJ-21, `docs/features/stream-deck.md` and its summary, the guide pages `features/stream-deck.md` and `reference/settings.md`, and the guide's contents |

Tasks 2 and 3 can run in parallel.

A press on a real deck needs an installed build with the receiver. The owner chose to wait for the release (ask #3080), so that check happens after the release and is recorded in the feature note.

## Decisions

- Agents' permissions are the next step on the deck; the spec comes before the code — ask #3107.
- The screens, the texts, **Allow** for one request only, **Deny** beside **Open on Mac** when the deck cannot show the request, one switch with the new label — ask #3108.
- The key stays in the Keychain — ask #3043.
- A press on the deck counts as the owner's click on the Mac — conversation.
- Change Watchtower as little as possible — ask #3042.
- No build from main and no release for this; wait for the release — ask #3080.
- My calls, open to correction:
  - The blue new-line mark and the kept spaces. The boards approved in ask #3108 did not have them; `boards-2.png` shows them.
  - An answered agent leaves the first row while its command still runs. A second prompt without a stored request in that time shows only on the orange session key (§5).
  - For Edit and Write the deck offers **Allow** while it shows only the file's path, not the change, as the Mac's card does (§1).
  - The settings rule stays as it is on the Mac and the phone: it does not check Bash commands (§1).
  - A tab, an emoji or a letter outside ASCII and Cyrillic means no **Allow** on the deck.
  - The result on the key is what is stored, also when somebody else decided it.
  - The amendments to AGENT-07 and PROJ-21 (§9).
