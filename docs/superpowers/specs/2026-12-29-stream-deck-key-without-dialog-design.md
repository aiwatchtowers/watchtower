# Stream Deck: the plugin gets the signing key without a macOS dialog

Target #3908. Follows `2026-12-25-stream-deck-answers-design.md` §3 (the key) and
`2026-12-27-stream-deck-bench-screens-design.md` §10 ("A key opened by Always Allow"), and replaces both.

## 1. The problem

The plugin reads the signing key with `/usr/bin/security`, and macOS shows a dialog.

- The first press after each start of the Stream Deck software is not sent (**Allow on Mac**).
- **Always Allow** puts `security` on the key's access list. The app then counts the key as open, refuses the
  press (**Not sent**), and makes a new key. The next press shows the dialog again. With **Always Allow** no
  press is ever applied, and nothing on the deck or the Mac says why.
- Seen on the owner's Mac on 2026-12-29: an automation started once out of many presses.

## 2. What changes

The app gives the key to the plugin over a unix socket, and only to a process it can identify as the installed
plugin run by the Stream Deck software. There is no macOS dialog, no Keychain item and no **Allow on Mac** state.
A press is sent on the first press.

The four signed messages, the notification names, the receiver's order of checks, the switch and the lock check
do not change.

## 3. Approaches

| Approach | Trade-off |
|---|---|
| **A. A socket in the app that checks who connects (chosen)** | No dialog. A program must change the plugin's files or the Stream Deck software's start to get the key, as today. One small listener. |
| B. A 0600 file | Simplest, but every program of the owner, also an agent session, reads it silently and can then allow its own permission request. |
| C. A helper binary signed by our team that reads a data protection Keychain item | Any program can run the helper, so it must check its caller too: approach A with one more binary to sign and ship. |
| D. Send the press itself over the socket, with no key and no MAC | The cleanest end state, but it rewrites four message kinds, their replies and the shared test data. Not needed to remove the dialog. |
| E. Keep the dialog and only explain **Always Allow** on the key | The first press stays lost after each start, and the loop stays. The owner chose the fix (ask #3357). |

## 4. The key

- **Made in memory.** 32 random bytes, made when the listener starts: at launch while the switch is on, and when
  the switch is turned on. The key is never written to a file, the Keychain, `UserDefaults` or a log. A restart
  of the app makes a new key.
- **The key id** stays in `UserDefaults` `streamDeck.keyID`: a new UUID each time the switch is turned on. It
  still means "the switch is on" for the plugin, and messages still carry it.
- **Turn off.** The key id is removed, the key is dropped, the listener is closed and its socket file removed.
- **The old Keychain item.** At the first launch of this build with the switch on, the item under the stored
  key id is deleted. A delete that fails is logged and ignored: nothing reads the item any more. The switch
  stays on, so the owner does nothing.
- **Removed:** `LoginKeychain`, the access-list reading (`isOpenToOthers`), the `replaced` error and the
  replacement of an open key.

## 5. The socket

Path: `~/Library/Application Support/Watchtower/deck.sock`, mode 0600, a stale file is removed before `bind`.
The listener follows `OwnerConfirmIO`: accept on its own queue, never the main actor, at most 4 connections at
a time, each closed after 1 s.

For each connection the app reads the peer's audit token (`LOCAL_PEERTOKEN`) and gives the key only when all
three hold:

1. **The peer is a signed Node.** Its running code passes `identifier node`, signed by the Node.js Foundation
   (team `HX7739G8FX`) or by Elgato (team `Y93VXCB8Q5`).
2. **Its parent is the Stream Deck software.** The parent process passes `identifier "com.elgato.StreamDeck"`,
   team `Y93VXCB8Q5`.
3. **It runs our plugin.** The first argument of the peer that does not start with `-` is
   `<home>/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin/bin/plugin.js`.

The answer is one line, `{"id":"<key id>","key":"<base64url>"}`, then the connection is closed. A refusal
closes the connection with no data and logs one line with a fixed reason and no path, pid or key:
`Stream Deck: key not given: notNode | notStreamDeck | notPlugin | unreadable`.

**Measured on the owner's Mac, 2026-12-29** (a throwaway Swift tool, not product code): the running plugin
passes all three (Node 24.22.1 from `com.elgato.StreamDeck/NodeJS/`, hardened runtime, team `HX7739G8FX`;
parent `com.elgato.StreamDeck`, team `Y93VXCB8Q5`; 12 arguments, the script found). A shell fails check 1 with
`errSecCSReqFailed`.

## 6. The plugin

- `key.js` no longer starts `security`. On each press that needs the key it connects to the socket, reads the
  one line within 1 s, signs the message and posts it. It keeps no key between presses, so a restart of the app
  or of the plugin needs no handling.
- No answer, a closed connection or a line that is not a 32-byte key: the key shows **Not sent**, nothing is
  posted, and the log has one fixed reason.
- **Allow on Mac** is removed from the keys, the states and the guide.

## 7. What the owner sees

- A press works the first time, also right after the Stream Deck software or the Mac starts.
- Settings → General → Stream Deck: the caption loses "macOS asks once after each start… Press Allow, not
  Always Allow…". New caption: "Works while Watchtower is running and the Mac is unlocked." No other change to
  the screen, so there is no mockup.
- After the update the switch stays on. No dialog appears, also not for the old key.

## 8. Failures

| What happens | Result | Test |
|---|---|---|
| Watchtower does not run, or the switch is off | Connect fails; **Not sent** (or **Turn on in Settings**, as today) | `key.test.js`: no socket is no key |
| The app closes between the answer and the press's check | The new launch has a new key; the message is refused as `badMAC`; **Not sent**; the next press works | `StreamDeckKeyStoreTests`: a new store has another key |
| The app closes in the middle of the answer line | A short line is not a key; **Not sent** | `key.test.js`: a cut line is refused |
| The plugin stops in the middle of a read | The connection closes; nothing was posted | `key.test.js`: stop ends the read |
| The peer sends nothing and keeps the connection | Closed after 1 s; the cap of 4 keeps the app's queue free | `StreamDeckKeySocketTests`: an idle peer is closed |
| A stale socket file after a crash | Removed before `bind` | `StreamDeckKeySocketTests`: a stale file does not stop the listener |
| The listener cannot start | The switch shows as on, every press is **Not sent**, the log says why; Settings shows "Could not start. Turn this off and on." | `StreamDeckSectionTests` |
| Elgato ships another Node or another plugin path | Check 1 or 3 fails; **Not sent**; the log names the reason; fixed in an app update | `StreamDeckPeerCheckTests`: each check alone refuses |

**Writers.** The key and the key id are written only by `StreamDeckKeyStore` on the main actor. The listener
reads a copy handed to it at start and at each change. The socket file is written only by the listener; two
running copies of the app: the second one's `bind` replaces the file, so the plugin talks to the newer one and
the older one's presses are refused as `badMAC`.

## 9. Security and AGENT-07

**Protects against,** as before: a program that does not have the key, and someone at the deck while the Mac is
locked. New: no dialog exists, so no program can show it and wait for the owner's **Allow**, and
**Always Allow** cannot open the key.

**Does not protect against,** as before: a malicious program running as the owner that changes the plugin's
files or reads its memory. New in the same class: one that restarts the Stream Deck software with a changed
environment (`NODE_OPTIONS`), or installs another plugin and starts it under our plugin's path. The parent is
read by pid, so a parent that ends and whose pid is reused between the two reads is not covered.

**Lost:** the dialog was a visible signal when another program asked for the key. An agent session that reads
the key now needs the steps above, not one command, and the owner sees no dialog either way.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec: in "The Stream
Deck (off by default)", "a valid HMAC under the key in the login keychain" becomes "a valid HMAC under a key the
app keeps in memory and gives only to the installed plugin run by the Stream Deck software". No guard is
relaxed or renamed.

## 10. Existing tests

Found by grep for `find-generic-password`, `isOpenToOthers`, `Always Allow`, `StreamDeckKeyStore`,
`LoginKeychain`, `key.js`, `Allow on Mac`.

| Test | What happens |
|---|---|
| Inventory guards `testProj12_…` (two), `testProj21_…` (two), the AGENT-07 and AUTO-09 guards in `StreamDeckAnswerReceiverTests`, `StreamDeckApprovalTests`, `StreamDeckPermissionTests`, `StreamDeckAutomationTests` | Do not fail: they use `FakeStreamDeckKeychain`, which becomes a fake key source with the same key. No assertion changes. |
| `StreamDeckKeyStoreTests` (16) | The 11 about the Keychain item, its access list and the replacement go with the removed code. The 5 about the key id and the switch stay, rewritten for a key in memory. They are not inventory guards. |
| `StreamDeckAnswerReceiverTests`, `StreamDeckAutomationTests`: the cases that name **Always Allow** (a replaced key is `keyUnreadable`) | Removed with `replaced`; `keyUnreadable` stays for "no key". |
| `StreamDeckSectionTests`: the caption | Updated to the new caption; adds the "Could not start" line. |
| `streamdeck/test/key.test.js` (11) | Rewritten for the socket: same count of cases, `security` replaced by a fake socket. |
| `answer.test.js`, `screen.test.js`, `plugin.test.js`, `support.js`: **Allow on Mac** | The state is removed, so its cases go; a press with no key asserts **Not sent**. |
| `docs/guide` test (8 KB cap) | `docs/guide/features/stream-deck.md` gets shorter. |

New: `StreamDeckPeerCheckTests` (the three checks over a fake process reader: each alone refuses, all three
pass, an argument before the script that does not start with `-` refuses), `StreamDeckKeySocketTests` (a real
socket in a temp folder with a fake checker: an accepted peer gets the line, a refused one gets nothing, idle
and stale cases).

## 11. Documents

`docs/features/stream-deck.md` ("The key's life", the press tables, "Not checked", the measurements),
`docs/features/README.md` summary, `docs/guide/features/stream-deck.md` (the "Why Allow and not Always Allow"
part and two table lines go), `docs/inventory/agent-actions.md` (the amendment and a history line).

## Decisions

- Fix the loop by giving the plugin the key without a macOS dialog — ask #3357.
- The key is given only to a process identified as the installed plugin, not written to a file (§3 A over B) —
  my call, to keep AGENT-07's level; approved with this spec.
- The key lives in the app's memory, with no Keychain item (§4) — my call.
- The messages and the MAC stay; the press is not moved to the socket (§3 D) — my call.
