# Answering an ask from the Stream Deck

**Status:** approved (ask #3046)
**Targets:** #3583 (Stream Deck), #3585 (this spec)
**Mockups:** `docs/design/mockups/stream-deck-answers/` — `boards.png` (the two screens), `states.png` (every state of an option key), `settings.png` (the switch, light and dark)

## 1. What and why

A concept Stream Deck XL plugin already shows what waits for the owner and the state of every session. It reads through the installed CLI and the session host, and it can open a screen in the Mac app. It cannot answer an ask. The owner wants that, and wants Watchtower changed as little as possible (ask #3042).

**Goal:** press an ask, read its question and options, press an option, and the answer is sent as if the owner had clicked that option on the Mac.

**Which asks:** Quick asks with options. That is one question with one answer and 2 or 3 options, labels up to 40 characters and descriptions up to 100 (`asks.LevelNote`). A single question with 4 options or longer texts is stored as a Full ask, so the deck does not answer it: its texts can be longer than the deck has room for.

**Not in this spec:** a typed reply, every Full ask, other decks than the XL, and shipping the plugin with a release. These asks still open on the Mac, as today. The other parts of #3583 are later steps, each with its own spec (failure, race and test for each path):

- #3588 — Allow or Deny an agent's permission request
- #3589 — Inbox cards
- #3590 — reviews of specs, plans and code

**Unchanged:** the database schema, all Go code, the hub, the phone, every existing screen, and where the deck reads its data (through the installed CLI; only while an answer is being sent does it read every 500 ms instead of 2 s).

## 2. Approaches

| Approach | Trade-off |
|---|---|
| **A. A small receiver in the Desktop (chosen, asks #3042 and #3043)** | One new message, one switch. Reuses `answerQuick` whole. Needs a shared key. |
| B. The deck as a hub client, like the phone | Strong pairing, but a large client and hub changes for a deck on the same Mac. |
| C. The deck only opens the ask (today) | No change, no answer from the deck. |

Where the key lives:

| Place | Trade-off |
|---|---|
| **Login Keychain (chosen, ask #3043)** | macOS asks before another program reads it. Costs one macOS dialog after each start of the Stream Deck software. |
| 0600 file | No dialog, but every program of the same user reads it silently. |
| Data protection Keychain, as the database key uses | Only programs signed by our team can read it. The plugin runs on Elgato's Node, so it cannot. |

## 3. The key

- **Create.** Turning the switch on makes 32 random bytes and stores them, as base64url text, in one generic-password item of the login keychain: service `com.watchtower.deck`, account = a new UUID (the *key id*). The item is written with `SecItemAdd` and no wider access, so only Watchtower is trusted to read it. After the write succeeds, the key id goes to `UserDefaults` as `streamDeck.keyID`. The key id is not secret. No key id means the switch is off.
- **Never rewritten.** A login keychain item can be read by a newer build of the app but not changed or deleted by it (`errSecInvalidOwnerEdit`, measured in `docs/features/go-hub.md`, "Keychain check"). So a key is never updated: a new key is a new item under a new key id.
- **Turn off.** `streamDeck.keyID` is removed first, and from then on every message is refused. Then the item is deleted. A delete that fails is logged and ignored: a leftover item opens nothing.
- **The app's own read** is set to fail instead of asking (`kSecUseAuthenticationUIFail`).
- **The plugin's read.** It takes the key id with `defaults read com.watchtower.desktop streamDeck.keyID`, then runs `/usr/bin/security find-generic-password -s com.watchtower.deck -a <key id> -w`. macOS shows its own dialog. The key stays in the plugin's memory only: never in a file, a log or a command's arguments.
- **When it asks.** Only on the first option press after the plugin starts, never by itself. That press is not sent. The key reads `Allow on Mac`, and after Allow the owner presses the option again. This way no press is applied late.

**Allow, not Always Allow.** "Always Allow" trusts Apple's `security` tool, and any program can run that tool. After it the key is as open as a 0600 file, and no later dialog tells the owner so. The remedy is to turn the switch off and on: that makes a new key in a new item, and the old key is refused. The guide page and the switch's caption say both things.

**Gate G1, before any product code:** a throwaway signed app writes such an item, and `security` reads it on the owner's Mac. Expected: a dialog on each read, Allow gives the key, Deny gives a non-zero exit. The dialog is expected to ask for the Mac password. If there is no dialog, or Allow does not work, stop and return to the owner; do not fall back to a file silently.

## 4. The message

A distributed notification `com.watchtower.desktop.deck-answer` whose object is JSON:

`{v: 1, key: <key id>, ask, project, option, nonce, at, mac}`

- `option` is the zero-based index in the stored order of the ask's one question.
- `nonce` is a UUID made per press; `at` is Unix seconds.
- `mac` is HMAC-SHA256, hex, over these fields in this order, each written as `<UTF-8 byte length>:<bytes>`: `watchtower-deck-answer`, `v`, `key`, `ask`, `project`, the question's id, `option`, the option's label, `nonce`, `at`.

The label and the question id are signed but not sent. No ask text goes on the bus, and an answer cannot land on another option than the one shown.

It is separate from `NotificationForwarding`, which stays navigation-only.

## 5. The receiver

`StreamDeckAnswerReceiver` in the Desktop. Only the surviving app instance listens, next to `NotificationForwarding.observe`. For each message, in order:

1. Refuse if the switch is off, `v` is not 1, `key` is not the current key id, or the message does not parse or is over 4 KiB.
2. Refuse if `at` is more than 4 s old or more than 1 s ahead, or the nonce was seen in the last 30 s.
3. Refuse if the screen is locked: a passer-by must not answer.
4. Refuse if the workspace is not open yet.
5. Read the ask from the database. Refuse if it is not open, or `OwnerAskQuickRow(ask:)` is nil or has no choices, or `option` is out of range.
6. Check `mac` in constant time against the values just read. Remember the nonce.
7. Check the 4 s limit and the screen lock again, because step 5 may have waited; a Mac locked meanwhile refuses as `locked`. Then call `WorkbenchesViewModel.answerQuick(ask, with: row.answer(picking: label))`. This is the function an option button on the card calls.

A refusal writes nothing, shows nothing and logs one line with the reason and the ask id, never any text. There is no reply message: the plugin reads the result from the database, which it polls anyway: every 2 s, and every 500 ms for the at most 8 s of `Sending`.

## 6. The deck

The look the owner agreed on stays as it is in the spike, and the move into the repository must keep it: no icons and no scenery; full titles in large text; what waits for the owner on the first row, sessions below it in Watchtower's state colours. `boards.png` is the reference.

- **Options.** A Quick ask with options shows the question on the first row, and one option per row below it: an amber key, and its description on the six keys beside it. The order is the card's: the recommended option first, and its description starts with `Best pick.` (alone when it has no description; the word "Recommended" does not fit a key at a readable size). `Back` and `On Mac` are in the last column. A question too long for its row ends with `…`; `On Mac` shows it whole. The message still carries the option's index in the stored order.
- **Any other ask**, a chat question without options included, shows one key, `Open on Mac`, in place of the options.
- **The switch is off:** one key, `Turn on in Settings`, in place of the options. It opens the ask on the Mac.
- **After a press** the pressed key shows the state and the other options are dimmed and do nothing (`states.png`):

| State | When | Then |
|---|---|---|
| `Allow on Mac` | The key is not read yet; nothing is sent | Options live again when the dialog closes, allowed or denied |
| `Sending` | The message is posted | Up to 8 s |
| `Sent` | The ask is answered with this label | 2 s, then the main screen |
| `Already closed` | The ask is answered with another label, withdrawn or superseded | 2 s, then the main screen |
| `Not sent` | Still open after 8 s | 2 s, then the options are live again |

**One dialog at a time.** The plugin runs one Keychain read, whatever ask is on the screen. `Back` and `On Mac` work while the dialog waits. In the ask where the dialog was opened, the dimmed options do nothing. An option pressed meanwhile in another ask shows `Allow on Mac` too; it starts no second read and is not sent. When the dialog closes, options are live in every ask. If the plugin stops while the dialog is open, it ends the `security` process it started.

**A late answer.** The app accepts a press for 4 s and the deck waits 8 s, so a message that was held up is refused before the deck says `Not sent`. One case remains: the app accepted the press in time, and the database write itself took more than 4 s. Then the first option may be saved after `Not sent`. A second press cannot overwrite it: the write is guarded, and the deck shows `Already closed`.

## 7. The switch

Settings → General, below the automation leader key:

`settings.png` shows it. The caption: "macOS asks once after each start of the Stream Deck software. Press Allow, not Always Allow. If you pressed Always Allow, turn this off and on again."

It is a `Section("Stream Deck")` with one `Toggle` and a `.caption` text in the existing grouped form, like its neighbours. The style guide's `SettingsSection` is for new windows, and mixing it into this form would look foreign. The task compares a `make desktop-shots` image, light and dark, with the mockup.

The section shows only when the plugin is installed (`~/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin` exists) or the switch is on; without the plugin it would do nothing. The guide page starts with installing the plugin and says where the switch then appears. If the Keychain write fails, the switch stays off and the error shows below it.

## 8. Who writes an answer, and who wins

The writers are the Mac card or drawer, the deck (through the same function), the phone through the hub, and Watchman. The agent can also withdraw or supersede the ask. Each write is one update guarded by `status = 'open'`, so the first one wins and the others write nothing. The deck then shows `Already closed`. Two quick presses on the deck: the plugin blocks the second, and `answerQuick` returns `busy` or `notOpen` for one that gets through.

`streamDeck.keyID` has one writer, the switch. The nonce list lives in the app's memory; a restart loses it, which is safe because a repeated answer finds the ask closed.

## 9. Failures

| Failure | Result |
|---|---|
| The app is not running when the option is pressed | Nothing is posted; `Not sent` at once |
| The app quits before the write | Nothing written; `Not sent` after 8 s |
| The app quits after the write, before the line is typed | The answer is saved; the session gets it as it does today for the same quit after a card click. The deck adds no new state. |
| The session is stopped, or the line is held (PROJ-12) | As a click on the card: saved, and the notice is on the Mac. The deck shows `Sent`. |
| Keychain dialog denied or closed | Nothing sent; `Allow on Mac` again on the next press |
| The Keychain dialog is left open | No second dialog and nothing sent; a press in another ask shows `Allow on Mac`, a dimmed option of the same ask does nothing (§6) |
| The switch turned off and on while the plugin runs | The old key is refused; the plugin sees the new key id and asks for the new key on the next press |
| The plugin or the deck software restarts | The key is gone from memory; the next option press asks again |
| The app's own Keychain read fails | Refused and logged; the switch's section says to turn it off and on |
| The write fails (busy, disk) | The ask stays open; the Mac shows its error; the deck shows `Not sent` |

## 10. Security and AGENT-07

**Protects against:** a program that does not have the key (a forged, changed or repeated message), and someone at the deck while the Mac is locked.

**Does not protect against:** a malicious program running as the owner. It can change the plugin's files, read the plugin's memory, or trick the owner into pressing Allow. After "Always Allow" it can read the key without a dialog. This is the limit AGENT-07 already states; the deck adds one more path inside it. The switch is off by default.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec:

> **The Stream Deck (off by default).** An option pressed on the owner's Stream Deck counts as the owner's click on that option of a Quick ask. The Desktop applies it only while Settings → General → Stream Deck is on, the screen is unlocked, and the message carries a valid HMAC under the key in the login keychain, is at most 4 s old and is not repeated. It answers Quick asks only: it never approves an action, a permission request, a review or a check. The forwarded-notification bus stays navigation-only.

Its **Test guards** list gains `StreamDeckAnswerReceiverTests` (Swift) with these tests: `testAgent07_SwitchOffWritesNothing`, `testAgent07_BadMACWritesNothing`, `testAgent07_LockedScreenWritesNothing`, `testAgent07_OldOrRepeatedPressWritesNothing`, `testAgent07_FullAskWritesNothing`.

**Proposed sentence for PROJ-12** (`docs/inventory/workbench.md`):

> An option pressed on the Stream Deck (AGENT-07) calls the same `answerQuick` as the card's button: the same guarded update first, then the same delivery under the same gates.

Its **Test guards** list gains `testProj12_DeckPressStoresTheCardsAnswerAndDelivery`.

## 11. Existing guard tests

No existing guard test is expected to fail or change:

- `NotificationRouteTests`, `NotificationForwardingTests`: pin the forwarded routes and keys, which are untouched.
- `AppBodyObservationTests`, `RunAutomationShortcutTests`, `RecordingIndicatorViewTests`: read `WatchtowerApp.swift` as text for named strings; the one new line in `init` contains none of them.
- `AppSpawnsCarryNoAgentMarkersTests`: the app starts no new process.
- `OwnerAsksViewModelTests`, `WorkbenchesViewModelTests`, `OwnerAskQueriesTests`: the answer path is called, not changed.
- `AppStateTests` reads `SettingsView.swift`, which is not touched; the section goes in `GeneralSettings.swift`.

If one does fail, stop and ask the owner; never relax it.

## 12. Tasks and tests

| # | Task | Tests |
|---|---|---|
| 0 | Gate G1 (§3), with the owner at the Mac | The result is written into the feature note |
| 1 | Key store: create, read, turn off (§3) | Fake Keychain: key id saved only after the add; off refuses even when the delete fails; a new key gets a new id; read failure is reported |
| 2 | Message and receiver (§4, §5) | One test per refusal, each asserting nothing written; wrong label, option or question id fails the MAC; nonce repeated; old and future `at`, and `at` that expires during the read (test clock); ask with no options refused; screen locked; full ask refused; valid press stores the same answer JSON as the card; ask closed first by another writer; two presses give one write; logs hold no text |
| 3 | The switch (§7) | Hidden without the plugin; shown when on; failed write leaves it off; off and on gives a new key id and refuses the old key; shots against `settings.png` |
| 4 | Move the plugin from the spike into `streamdeck/`, add answering (§6) | `node --test`: every state of §6 and plugin row of §9; the deck's 8 s is at least twice the app's 4 s (both read from the shared fixture); recommended option first and marked, with the stored index sent; option pressed in a second ask during a pending Keychain read starts no second read and sends nothing; the `security` process is ended on stop; main screen and ask screen drawn as in `boards.png` (fixed SVG output); the key never appears in arguments or logs; the first press is not sent. A CI step runs them. |
| 5 | Docs: AGENT-07 and PROJ-12 amendments, feature note, guide page `stream-deck.md` | `go test ./docs/guide`, leak check |

Tasks 2 and 4 share one fixture, `streamdeck/testdata/answer-mac.json` (the two time limits, and signed examples with non-ASCII and `:` in a label), read by both the Swift and the Node tests, so the two sides cannot drift.

`make deck-plugin` builds the installable file. The owner installs it by opening it.

## Decisions

- Change Watchtower as little as possible; keep everything that works — ask #3042.
- The key is in the Keychain — ask #3043 ("давай ключ в кичейн?"). The same answer is read as agreement to the receiver and the switch; this review confirms it.
- A press on the deck counts as the owner's click, with no second confirmation per press — conversation.
- No Touch ID — conversation. The Keychain dialog of §3 is macOS's own, once per start of the deck software.
- Large text, what waits for the owner first, then sessions in Watchtower's colours; full titles; no icons, no scenery — conversation.
- My calls, open to correction:
  - Each option has its own row with its description beside it, and the recommended one is first.
  - Quick asks with options only; approvals, Inbox and reviews are later steps (#3588–#3590).
  - Refused while the screen is locked.
  - The press that opens the dialog is not sent, so no answer lands minutes after the press.
  - The section is hidden without the plugin.
  - The plugin moves into the repository with Node tests and a CI step, because it now writes the owner's answers. It is still installed by hand and is not part of a release.
