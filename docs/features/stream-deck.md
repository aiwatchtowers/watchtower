# Stream Deck

A plugin for an Elgato Stream Deck XL shows what waits for the owner and the state of up to 16 workbench sessions (live, or active in the last 12 h; shell sessions left out), and answers Quick asks: press an ask, then one of its options, and the answer is stored and delivered as a click on the card. Spec: `docs/superpowers/specs/2026-12-25-stream-deck-answers-design.md` (ask #3046). Contracts: AGENT-07 (`docs/inventory/agent-actions.md`), PROJ-12 (`docs/inventory/workbench.md`). No schema, Go, hub or phone change.

## Parts

| Part | Where |
|---|---|
| Plugin (Node, no dependencies) | `streamdeck/com.watchtower.deck.sdPlugin/bin/`: `plugin.js` wiring, `data.js` reads and posts, `screen.js`/`draw.js` keys, `answer.js` states of a press, `key.js` Keychain read, `sign.js` message, `post.jxa` notification |
| Key store | `WatchtowerCore/Services/StreamDeckKeyStore.swift` |
| Message and MAC | `WatchtowerCore/Services/StreamDeckMessage.swift` |
| Receiver | `Sources/Services/StreamDeckAnswerReceiver.swift`, observed by the surviving app instance only |
| Switch | `Sources/Views/Settings/StreamDeckSection.swift` (Settings → General) |

The plugin is **installed by hand** and is not part of a release: `make deck-plugin` writes `build/Watchtower.streamDeckPlugin`, and opening that file installs it (Stream Deck software 7.1+). `make app` swaps `build/` out, so build the file again after an app build.

The plugin reads through the installed CLI (`db shell`, `usage plans`), the session host's list, `ioreg` (screen lock) and `defaults` (key id), every 2 s (every 500 ms while an answer is being sent; the plan limit every 60 s). It writes nothing: it posts a notification, and only while `/Applications/Watchtower.app` is running.

## The message

A distributed notification `com.watchtower.desktop.deck-answer`, posted with immediate delivery (a background app gets no other kind). Its object is JSON: `{v: 1, key, ask, project, option, nonce, at, mac}`.

- `key` is the key id. `option` is the zero-based index in the **stored** order, not the drawn one (the deck draws the recommended option first). `at` is Unix seconds; `nonce` is new per press.
- `mac` is lowercase hex HMAC-SHA256 under the 32 decoded key bytes, over `watchtower-deck-answer`, `v`, `key`, `ask`, `project`, the question's id, `option`, the option's label, `nonce`, `at`, each as `<UTF-8 byte length>:<bytes>`.
- The question id and the label are signed, not sent: no ask text goes on the bus, and an answer cannot land on another option than the one shown. Both sides trim the label the same way (`data.js` `trim`, the set Swift trims).
- `streamdeck/testdata/answer-mac.json` holds the two time limits and signed examples; the Swift and Node tests both read it.

It is separate from `NotificationForwarding`, which stays navigation-only.

## The key's life

- **On:** 32 random bytes go to one login keychain item (service `com.watchtower.deck`, account = a new UUID, value = unpadded base64url text), and only then is the key id saved to `UserDefaults` `streamDeck.keyID`. A failed write leaves the switch off.
- **Never rewritten:** a newer build of the app may not change the item, so a new key is a new item under a new id.
- **Off:** the key id is removed first, so every message is refused from then on; then the item is deleted. A failed delete is logged and ignored.
- **App:** reads the item without ever showing a dialog. **Plugin:** runs `/usr/bin/security find-generic-password … -w` on the first option press, and macOS asks. That press is not sent. The key stays in memory only, never in a file, a log or a command's arguments; it is dropped when the key id changes or the plugin stops. Either one also ends a `security` still waiting.
- **Allow, not Always Allow:** Always Allow trusts the `security` tool, which any program can run. The remedy is to turn the switch off and on.
- One Keychain read at a time, whatever ask is on the screen.

## The receiver's order of checks

Each refusal writes and shows nothing, and logs one line with a reason and the ask id, never ask text (`StreamDeckAnswer: press on ask #<id> refused: <reason>`).

1. The switch is on (`off`), the message parses, is at most 4 KiB and has `v` 1 (`unreadable`), and names the current key id (`otherKey`).
2. `at` is at most 4 s old and 1 s ahead (`old`); the nonce was not used in the last 30 s (`repeated`).
3. The screen is unlocked (`locked`).
4. The workspace is open (`notOpenYet`).
5. The ask, read from the database, is open in that project (`askClosed`), has a one-tap row with options (`notQuick`) and the index is in range (`badOption`).
6. The key is readable (`keyUnreadable`) and the MAC matches the values just read (`badMAC`). The nonce is checked again and then remembered, so only a valid press uses one up.
7. The age and the screen lock are checked again, because the read may have waited (`old`, `locked`).

Then `WorkbenchesViewModel.answerQuick`, the card button's own call. A failed read is `readFailed`. There is no reply message: the plugin reads the result from the database.

## The deck

- **Main screen:** what waits for the owner on the first row, sessions below in Watchtower's state colours. Pressing a waiting item shows it on the deck and opens it on the Mac.
- **An ask:** the question on the first row, an option a row with its description beside it, the recommended one first (its description starts with `Best pick.`), `Back` and `On Mac` in the last column.
- **`Open on Mac`** replaces the options for every item the deck does not answer: a Full ask (four options included), a review, a check, a question without options, an approval card. **`Turn on in Settings`** replaces them for a Quick ask while the switch is off. Both open the item on the Mac.
- A locked Mac blanks every key at the next poll, not at once (about 2 s, longer while a read is slow); an option pressed in between is refused by the app. While the plugin sees the lock, no ask or session is read (the plan limit read goes on) and presses are ignored.

After a press the pressed key shows the state, and the other options are dimmed and do nothing:

| State | When | Then |
|---|---|---|
| `Allow on Mac` | The key is not read yet; nothing is sent | Options live again when the dialog closes, allowed or denied |
| `Sending` | The message is posted | Up to 8 s |
| `Sent` | The ask is answered with this label | 2 s, then the main screen |
| `Already closed` | Answered with another label, a typed reply or Dismiss; withdrawn or superseded | 2 s, then the main screen |
| `Not sent` | Still open after 8 s, or the post failed (Watchtower not running) | 2 s, then the options are live again |

While the dialog is open, an option pressed in **another** ask shows `Allow on Mac` too and is not sent.

## Tests

- `make deck-test` (Node 24+; CI job "Deck Plugin"). `UPDATE_SNAPSHOTS=1 make deck-test` rewrites the SVG screens in `streamdeck/testdata/`.
- `make test-swift FILTER='StreamDeck'`: message, key store, receiver, switch, delivery.
- `StreamDeckDeliveryTests` is the one test that puts a press on the real notification bus, from `post.jxa` to the stored answer. It is **skipped when `CI` is set**, so it must pass on a Mac with a login session: `make test-swift FILTER=StreamDeckDeliveryTests`, and check that it reports as passed, not skipped. It uses its own notification name, so a running Watchtower never hears it.

Not checked by hand yet: a real press by the owner on a deck against the installed app.

## v1 limits

- Stream Deck XL only; the plugin is not shipped with a release.
- Quick asks with 2 or 3 options only. Asks with four options, approval cards, permission requests, reviews, checks, Inbox cards and typed replies are not answered from the deck (next steps: #3588–#3590).
- macOS asks for the key once after each start of the Stream Deck software.
- Any local process can post the notification, so it can fill the log and cause Keychain reads; it cannot write an answer without the key.
- It does not protect against a malicious program running as the owner: it can change the plugin's files, read its memory or trick the owner into pressing Allow (AGENT-07's stated limit).
- A press accepted in time whose database write itself takes more than 4 s can be saved after the deck says `Not sent`. A second press cannot overwrite it: it shows `Sent` for the same option and `Already closed` for another.
- The signed message names no workspace. The app keeps the workspace it opened at launch, and the plugin reads the current `active_workspace`. If that is changed outside the running app, a press is refused unless an open Quick ask in the app's workspace has the same ask id, project, question id and label at that index; this lasts until Watchtower restarts.
- Wide characters without a measured width (Chinese, Japanese, arrows) can run off a key; emoji are handled.

## Keychain check

Checked by hand on 2026-12-25, macOS 27.0.1 (26A434), before any product code (Gate G1 of `docs/superpowers/plans/2026-12-25-stream-deck-answers.md`). A small command-line app signed with the app's Developer ID identity added a login keychain item the way the app does; `/usr/bin/security find-generic-password -w` read it, as the plugin does.

| Read by | The owner pressed | Result |
|---|---|---|
| `security` | Allow, five reads in a row | the key each time, exit 0, after 10–18 s |
| `security` | Deny | no key, exit 128 |
| the app that added the item, no dialog allowed | — | the key |
| a second version of that app, same signature (an app update) | — | the key |
| a program with another signature, no dialog allowed | — | refused, `-25293` |

- Allow is good for one read: `security` was still not in the item's access list after three reads, so macOS asks again each time. Always Allow was not tested; it would let every process that runs `security` read the key.
- The first four Allow reads were meant to include a Deny; the owner reported pressing Allow in them. The dialogs were seen by the owner, not recorded by the check.
