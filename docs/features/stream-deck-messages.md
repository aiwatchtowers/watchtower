# Stream Deck: from a press to the app

How a press on the Stream Deck ([stream-deck.md](stream-deck.md)) becomes an answer, an approval, a permission decision or a run: the signed message, the key and the socket it comes from, and what the app checks. Contract: AGENT-07 ([docs/inventory/agent-actions.md](../inventory/agent-actions.md)).

## The message

A press is a distributed notification `com.watchtower.desktop.deck-answer`, posted with immediate delivery (a background app gets no other kind). Its object is JSON of at most 4 KiB. The four versions share the name, the key, the key id and the switch.

### Version 1: an answer

`{v: 1, key, ask, project, option, nonce, at, mac}`

- `key` is the key id. `option` is the zero-based index in the **stored** order, not the drawn one (the deck draws the recommended option first). `at` is Unix seconds; `nonce` is new per press.
- `mac` is lowercase hex HMAC-SHA256 under the 32 decoded key bytes, over `watchtower-deck-answer`, `v`, `key`, `ask`, `project`, the question's id, `option`, the option's label, `nonce`, `at`, each as `<UTF-8 byte length>:<bytes>`.
- The question id and the label are signed, not sent: no ask text goes on the bus, and an answer cannot land on another option than the one shown. Both sides trim the label the same way (`automations.js` `trim`, the set Swift trims).
- `streamdeck/testdata/answer-mac.json` holds the two time limits and signed examples of all four versions; the Swift and Node tests both read it.

### Version 2: an approval

`{v: 2, key, ask, project, verdict: "approved", nonce, at, mac}`

- `mac` is over `watchtower-deck-review`, `v`, `key`, `ask`, `project`, the document type, the title, `verdict`, `nonce`, `at`, encoded the same way. The document type and the title are the stored values, untrimmed, signed and never sent, so a press counts only for the review the deck showed. The first field differs from an answer's, so a MAC of one kind never verifies for the other. Each round of a review is a new ask, so a press for one round cannot approve the next.

### Version 3: a permission decision

`{v: 3, key, request, session, behavior: "allow"|"deny", nonce, at, mac}`

- `request` is the id in `permission_requests`, `session` the id in `terminal_sessions`. There is no `project` field.
- `mac` is over `watchtower-deck-permission`, `v`, `key`, `request`, `session`, the tool name, the summary, `behavior`, `nonce`, `at`, encoded the same way. The tool name and the summary are the stored values, untrimmed, signed and never sent, so a press counts only for the text the deck read. A request row is never changed after it is stored, except for its decision, and its id is never used again.

### Version 4: a start of an automation

`{v: 4, key, automation, confirmed, nonce, at, mac}`

- `automation` is the id in `automations`. `confirmed` is 1 after the second press of a recipe that asks first, else 0; any other number makes the message `unreadable`.
- `mac` is over `watchtower-deck-automation`, `v`, `key`, `automation`, the key's label, the recipe's `confirmed_hash`, `confirmed`, `nonce`, `at`, encoded the same way. The label and the hash are signed, never sent, so a press counts only for the label the key showed and the recipe behind it. `streamdeck/testdata/automation-keys.json` holds the label and start rules both sides test.

An app that does not know a version refuses it as `unreadable`, and the deck shows **Not sent**.

All four are separate from `NotificationForwarding`, which stays navigation-only.

## The key's life

- **Made in memory:** 32 random bytes, made when the listener starts: at launch while the switch is on (the surviving app instance only), and when the switch is turned on. The key is never written to a file, the Keychain, `UserDefaults` or a log, so a restart of the app makes a new one.
- **The key id** stays in `UserDefaults` `streamDeck.keyID`: a new UUID each time the switch is turned on. It means "the switch is on" for the plugin, and messages carry it. A message is signed with the id from the socket's line.
- **Off:** the key id is removed first, so every message is refused from then on; then the key is dropped, the listener closed and its socket file removed.
- **The old Keychain item** (service `com.watchtower.deck`, account = the key id), that an early version left: deleted at each launch with the switch on, and when the switch is turned off. The delete allows no dialog. A failed delete is only logged: nothing reads the item.
- **The plugin** asks for the key on each press that needs it, signs, posts and keeps no key, so a restart of the app or of the plugin needs no handling.

## The key socket

`~/Library/Application Support/Watchtower/deck.sock`, mode 0600. The listener makes the folder (0700) when it is missing, removes a stale file before `bind`, and on stop removes the file only if it is the one it made. It accepts on its own queue, never the main actor, at most 4 connections at a time; another one waits in the listen queue and is not closed. Nothing is read from a peer. An accepted peer gets one line, `{"id":"<key id>","key":"<base64url>"}` and a newline, and the connection is closed; the write has a 1 s limit.

For each connection the app reads the peer's audit token (`LOCAL_PEERTOKEN`) and gives the key only when all three hold:

1. **The peer is a signed Node:** `identifier node`, signed by the Node.js Foundation (team `HX7739G8FX`) or by Elgato (team `Y93VXCB8Q5`). Else `notNode`.
2. **Its parent is the Stream Deck software:** `identifier "com.elgato.StreamDeck"`, team `Y93VXCB8Q5`. Else `notStreamDeck`.
3. **It runs our plugin:** its first argument that does not start with `-` is `<home>/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin/bin/plugin.js`. Else `notPlugin`.

- The parent and the arguments are read by pid, so after them check 1 runs once more by audit token. A peer that is gone by then, whose pid another process may have, is `unreadable`. So is a process that cannot be read.
- A refusal closes the connection with no byte, logs `Stream Deck: key not given: <reason>` (no path, pid or key) and keeps the reason and the time in memory for Settings.
- Two cases are closed with no byte but are not logged or kept as a refusal: the listener stopped during the check (the switch went off, or the listener was replaced), and a peer that hung up during a check that ended as `unreadable` (the plugin gave up).
- When an accepted peer did not take the whole line, the app logs `Stream Deck: the key was not delivered`.

**What check 3 is worth.** Every Stream Deck plugin the owner installed passes checks 1 and 2. Check 3 reads the arguments from the peer's own memory, which a process can rewrite, so it stops a plugin that does not try, not one written to take the key. Such a plugin already runs as the owner and can rewrite our plugin's files. No kernel-held fact tells two plugins of the same Node apart.

## When the key does not come

| What happens | Result |
|---|---|
| Watchtower does not run | No connection: **Not sent**, and the app is not started |
| The switch is off | **Turn on in Settings** |
| The app closes in the middle of the line, or the line is not a 32-byte key, or no answer comes within 1 s | **Not sent**, nothing is posted |
| The app closes between the answer and the press's check | The new launch has a new key; the message is refused as `badMAC`: **Not sent**; the next press works |
| The connection is closed with no byte (the app refused) | **See Mac** for 2 s, the app comes forward if it runs, one fixed log line in the plugin |
| The plugin stops in the middle of a read | The read ends; nothing was posted |
| The peer sends nothing and keeps the connection | Nothing is read from it: it is answered or refused and closed |
| A stale socket file after a crash | Removed before `bind` |
| The listener cannot start | The switch shows as on, every press is **Not sent**, the log and Settings say so |
| Elgato ships another Node or another plugin path | Check 1 or 3 fails: **See Mac**, the refusal line in Settings, the reason in the log; fixed in an app update |
| The old Keychain item is there | Deleted; the switch stays on |
| The old item cannot be deleted | Logged, ignored; the switch stays on and presses work |

**A plugin older than 0.6.0.0** (`StreamDeckSection.minimumPlugin`) looks for the key in the Keychain: a key shows **Allow on Mac** for a moment and nothing is sent. A new plugin with an older app finds no socket and shows **Not sent**.

**Settings** (Settings → General → Stream Deck) has the caption "Works while Watchtower is running and the Mac is unlocked." and, under it, every one of these lines that holds:

- the listener did not start: "Could not start. Turn this off and on.";
- the installed plugin's `manifest.json` has a `Version` below `0.6.0.0` (read when the section is refreshed): "The Stream Deck plugin is old. Build and install it again.";
- a request for the key was refused: "Watchtower did not give the key to a program at <time>: it is not the Stream Deck plugin Watchtower knows. If the deck does not work, update Watchtower and the plugin." `<time>` is the date and time of the latest refusal. The line stays until the app restarts; a later key that is given does not remove it. It is the sign that some program asked for the key.

**Writers.** The key and the key id are written only by `StreamDeckKeyStore` on the main actor. The listener reads a copy handed to it at each start. The last refusal is also written only by the store: the listener's queue hands each one to the main actor in order, and the later one wins. The socket file is written only by the listener. With two running copies of the app, the second one's `bind` replaces the file, so the plugin talks to the newer one and the older one's presses are refused as `badMAC`.

## The receiver's order of checks

- A refusal writes no answer, no decision and no run.
- It logs one line with a reason and the number of the ask, request or automation (`StreamDeckAnswer: press on ask #<id> refused: <reason>`), or `press refused: <reason>` when no id can be read. It never logs a text, a tool name, a key or a MAC.
- The app's CLI log follows the same rule for a start from the deck: a failure or warning of `automations run` is logged as `automation #<id>, from the Stream Deck` in place of the CLI's words, which can hold the automation's name. Starts from the Mac keep the words.
- The plugin's own log lines hold a fixed reason and at most an exit code, a signal or an error code.

All kinds, in this order:

1. The switch is on (`off`); the message is at most 4 KiB and reads as version 1, as version 2 with the verdict `approved`, as version 3 with the behavior `allow` or `deny`, or as version 4 (`unreadable`); it names the current key id (`otherKey`).
2. `at` is at most 4 s old and 1 s ahead (`old`); the nonce was not used in the last 30 s (`repeated`). The app forgets the nonces when it quits, so for its first 30 s it also refuses a start of an automation whose `at` is before the second it started in (`old`): a copy of an earlier press could start a second run after the first one ended. The other kinds need no such rule: their ask or request is closed by then.
3. The screen is unlocked (`locked`) and the workspace is open: the workbenches, or the quick run for an automation (`notOpenYet`).
4. An answer or an approval: the ask, read from the database, is open in that project (`askClosed`).

Then an answer:

5. The ask has a one-tap row with options (`notQuick`; a review is one) and the index is in range (`badOption`).
6. This launch has a key (`keyUnreadable`) and the MAC matches the values just read (`badMAC`). The nonce is checked again and remembered, so only a valid press uses one up.
7. The age and the lock are checked again, because the read may have waited. Then `answerQuick`, the card button's own call.

Or an approval:

5. The ask is a review with a readable payload and no questions (`notApprovable`; a question, a check or another kind lands here).
6. The key and the MAC (`keyUnreadable`, `badMAC`), then the nonce, as above.
7. `approveFromDeck`: `ComposedText.commit()` (text being composed becomes ordinary text), a `SpecReviewModel` on the app's shared thread center loads the review (`readFailed`; `notOpenYet` without the bundled CLI), and it must be ready (`notApprovable`).
8. No comment may be unfinished (`commentOpen`), one whose write was still pending before the load included; the open Fix texts are saved (`commentNotSaved`).
9. The switch and key id, the age and the lock are checked again (`off`, `old`, `locked`), then unfinished text once more, composing included (`commentOpen`), and a Fix draft that still holds words after the saves (`commentNotSaved`). Then `answerQuick` with `model.answer(verdict: .approved)`: the margin comments, the note and the loop's comments go along, as on the Mac.

After a valid MAC, a refusal in steps 7 and 8, or for unfinished text in step 9, also puts one sentence above the review drawer's buttons. The next answer to the ask clears it. A refusal before the MAC check, or for the switch, the age or the lock, shows nothing. The sentence starts with `The Stream Deck did not approve this:` and says which text is in the way:

- a comment that is not finished; for the full document's composer it also says how to find it, because its field may not be visible;
- a Fix comment that could not be saved;
- an unsent message in a discussion, with its title, when that is the only unfinished text;
- or it asks to open the review on the Mac.

Or a permission decision (after step 3):

4. The workspace has its `SessionControl` (`notOpenYet`).
5. The session's newest pending request, read from the database, has the message's id (`requestClosed`).
6. The key and the MAC over the stored tool name and summary (`keyUnreadable`, `badMAC`), then the nonce, as above.
7. The switch and key id, the age and the lock are checked again, because the reads take time.
8. `SessionControl.answerPermission` with `decidedBy` `Mac`, the Mac card's own function. It checks again that the request is pending, that an allow may be given (also with symlinks resolved) and that the session runs, then does one update guarded by `status = 'pending'`. `notFound`/`notPending` = `requestClosed`, `terminalOnly` (a terminal dialog; only an older plugin offers keys for one) keeps its name, `allowBlocked`, `notRunning`, an error = `writeFailed`.

After step 8, whatever its result, an open Workchat card of that session reads the request again (`refreshPermission`), because it would otherwise wait for the next hook write; none is made for it. A denied agent reads "Denied by the owner at the Mac.". The hook allows or denies that one call and never makes a rule.

Or a start of an automation (after step 3):

4. The automation, read from the database, is there and is the owner's own (`readFailed`, `automationGone`), may start from the deck: runnable and not one that runs only at the next sync (`notRunnable`), and has no active run (`alreadyRunning`).
5. The key and the MAC over the stored label and `confirmed_hash` (`keyUnreadable`, `badMAC`), then the nonce, as above.
6. The switch and key id, the age and the lock are checked again.
7. A recipe that asks first needs `confirmed` 1 (`needsConfirm`), except one with a start form: it takes one press, and the form is the confirmation. While an earlier press of the same automation has not finished starting, another one is `alreadyRunning`, unless a start form is open.
8. `QuickRunCenter.startFromDeck`: the quick run, origin `deck`, with the same finish notice. A recipe with a start form opens the form (the app replies `opened`); a form already open comes forward and nothing starts. A start that fails is `startFailed`. The label and the confirmed recipe are checked when the press is accepted. A recipe edited and confirmed again while its form is open runs as it is at **Run**, as with the app's own Run button.

A failed read is `readFailed`. An answer, an approval and a decision have no reply message: the plugin reads the result from the database. An automation press gets `refused` for every refusal (when the message reads as version 4 and its nonce is a lowercase UUID) and `opened` for a start form; a start without a form gets none, and the plugin sees the run.

## Unfinished comments

Sending closes the drawer. So a press is refused while the review has text that the owner typed and did not save or send, though the Mac's own **Approve** is not.

- The margin composers and the comment fields of the dispute card, the Fix row and the marks report their text to `OwnerAsksViewModel` by ask id while they hold more than spaces (`reportsUnsavedComment`).
- The classic view's margin composer (`OwnerAskReviewBody`) keeps its text by ask, so it counts for its own ask while the drawer shows another one.
- A saved comment counts until it is stored. One whose write failed counts until the owner saves it again or cancels it.
- A Fix comment in work counts too, also with the field hidden.
- So does a discussion's unsent text, hidden or not: in its field, returned to its chat, or waiting behind its reply (not a message that only waits for a free slot). Words about an item the result no longer has do not count, because no field shows them.
- The note, saved margin comments and Fix drafts go with the approval.

## Limits

- Age, lock and unfinished text are checked up to the hand-over to the app's own answer path, not again inside it, the same as for a click on the Mac.
- Any local process can post the notification, so it can fill the log; it cannot write an answer, an approval or a decision, or start an automation, without the key.
- It does not protect against a malicious program that runs as the owner (AGENT-07's stated limit): one that changes the plugin's files, reads its memory, restarts the Stream Deck software with a changed environment (`NODE_OPTIONS`), or is another plugin that rewrites its arguments to pass check 3. Such a program leaves no line in Settings.
- The parent is read by pid, so a parent that ends and whose pid is used again between the two reads is not covered.
- The refusal line is in Settings only, and the app comes forward only when the refused program is the plugin itself.
- A press accepted in time whose database write itself takes more than 4 s can be saved after the deck says `Not sent`; once `Not sent` is over, the deck does not show that result, and the ask just leaves it. A second press cannot overwrite it.
- **The signed message names no workspace.** The app keeps the workspace it opened at launch; the plugin reads the current `active_workspace`. If that changes outside the running app, a press counts only when the app's workspace has a row that matches all signed values: the same ask id, project, question id and label (or document type and title); the same newest pending request with its session, tool and summary; the same automation id, label and confirmed recipe. The run is then in the app's workspace. This lasts until Watchtower restarts.
