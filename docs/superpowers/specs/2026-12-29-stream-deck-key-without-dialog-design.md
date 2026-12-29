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
- **The old Keychain item.** At each launch with the switch on, and when the switch is turned off, the store
  deletes the login keychain item under the stored key id with the delete call it uses today
  (`StreamDeckKeychain.delete`, `SecItemDelete` with `kSecUseAuthenticationUIFail`, so macOS shows no dialog).
  No item is a success. A delete that fails is logged on each try (at launch and at turn-off) and ignored:
  nothing reads the item any more. The switch stays on, so the owner does nothing.
- **Removed:** from `StreamDeckKeychain` and `LoginKeychain` everything but `delete`: the add, the read, the
  access-list reading (`isOpenToOthers`), the `replaced` error and the replacement of an open key.

## 5. The socket

Path: `~/Library/Application Support/Watchtower/deck.sock`, mode 0600, a stale file is removed before `bind`.
The listener follows `OwnerConfirmIO`: accept on its own queue, never the main actor, at most 4 connections at
a time. Nothing is read from a peer. The write has a 1 s limit; the check has no time limit.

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
`Stream Deck: key not given: notNode | notStreamDeck | notPlugin | unreadable`. The store also keeps the last
refusal (reason and time, in memory) for Settings, §7.

**What check 3 is worth.** Every Stream Deck plugin the owner installed passes checks 1 and 2. Check 3 reads
the arguments from the peer's own memory, and a process can rewrite them: measured on 2026-12-29, a script run
by the same Node changed its first argument with `process.title`, and native code can change the rest. So
check 3 stops a plugin that does not try, not one written to take the key. Such a plugin already runs as the
owner and can today rewrite our plugin's files, so this is the limit §9 names, not a new one. No kernel-held
fact tells two plugins of the same Node apart.

**Measured on the owner's Mac, 2026-12-29** (a throwaway Swift tool, not product code): the running plugin
passes all three (Node 24.22.1 from `com.elgato.StreamDeck/NodeJS/`, hardened runtime, team `HX7739G8FX`;
parent `com.elgato.StreamDeck`, team `Y93VXCB8Q5`; 12 arguments, the script found). A shell fails check 1 with
`errSecCSReqFailed`.

## 6. The plugin

- `key.js` no longer starts `security`. On each press that needs the key it connects to the socket, reads the
  one line within 1 s, signs the message and posts it. It keeps no key between presses, so a restart of the app
  or of the plugin needs no handling.
- No socket, no connection, a cut line or a line that is not a 32-byte key (the app does not run, or closed
  in the middle): nothing is posted and the key shows **Not sent**, as today. The app is not brought forward,
  because that would start it.
- The connection was accepted and closed with no byte at all, which is how the app refuses: nothing is posted,
  the key shows **See Mac** for 2 s, and the app comes forward, the way a press with the switch off does
  today. The log has one fixed reason.
- A connection the app retires while the switch is being turned off is closed with no byte too, so the plugin
  reads it as a refusal (**See Mac**). A peer that left during its check, so that it could not be read, is not
  recorded as a refusal in the app: no log line and no line in Settings.
- **Allow on Mac** is removed from the keys, the states and the guide.

## 7. What the owner sees

- A press works the first time, also right after the Stream Deck software or the Mac starts.
- Settings → General → Stream Deck: the caption loses "macOS asks once after each start… Press Allow, not
  Always Allow…". New caption: "Works while Watchtower is running and the Mac is unlocked."
- The section's existing error line, under the caption, gets two new texts and no new layout, so there is no
  new mockup:
  - the listener did not start: "Could not start. Turn this off and on.";
  - the last request for the key was refused: "Watchtower did not give the key to a program at <time>: it is
    not the Stream Deck plugin Watchtower knows. If the deck does not work, update Watchtower and the plugin."
    It shows the time of the latest refusal and stays until the app restarts; a later press that works does
    not remove it. This line is what replaces the macOS dialog as the sign that some program asked for the
    key, and it is what the owner reads when an Elgato update breaks a check.
  - added by the plan (review ask #3382): the installed plugin is older than this app, so it still asks the
    Keychain and no press works: "The Stream Deck plugin is old. Build and install it again." The lines that
    hold are all shown; none hides another.
- The deck: **Allow on Mac** is gone; a press the app refused shows **See Mac** and brings the app forward.
- After the update the switch stays on. No dialog appears, also not for the old key.

## 8. Failures

| What happens | Result | Test |
|---|---|---|
| Watchtower does not run, or the switch is off | Connect fails; **Not sent** (or **Turn on in Settings**, as today) | `key.test.js`: no socket is no key |
| The app closes between the answer and the press's check | The new launch has a new key; the message is refused as `badMAC`; **Not sent**; the next press works | `StreamDeckKeyStoreTests`: a new store has another key |
| The app closes in the middle of the answer line | A short line is not a key; **Not sent**, the app is not started | `key.test.js`: a cut line is **Not sent** and nothing is opened |
| The plugin stops in the middle of a read | The connection closes; nothing was posted | `key.test.js`: stop ends the read |
| The peer sends nothing and keeps the connection | Nothing is read from it: it gets the line or the end at once | `StreamDeckKeySocketTests`: an idle peer is closed |
| Four checks never return | All 4 places stay taken: no new connection is served and presses show **Not sent**, until the switch is turned off and on | None: the check has no time limit (§5) |
| A stale socket file after a crash | Removed before `bind` | `StreamDeckKeySocketTests`: a stale file does not stop the listener |
| The listener cannot start | The switch shows as on, every press is **Not sent**, the log says why; Settings shows "Could not start. Turn this off and on." | `StreamDeckSectionTests` |
| Elgato ships another Node or another plugin path | Check 1 or 3 fails; the key shows **See Mac**, the app comes forward, Settings shows the refusal line (§7), the log names the reason; fixed in an app update | `StreamDeckPeerCheckTests`: each check alone refuses; `StreamDeckSectionTests`: the refusal line; `StreamDeckKeyStoreTests`: a refusal is kept with its time, a later one replaces it, and a key given afterwards does not remove it; `key.test.js`: a connection closed with no byte is **See Mac**; `plugin.test.js`: **See Mac** brings the app forward |
| The old Keychain item is there at launch | Deleted; the switch stays on | `StreamDeckKeyStoreTests`: the old item is deleted at launch and the id is kept |
| The old item cannot be deleted | Logged on each try, ignored; the switch stays on and presses work | `StreamDeckKeyStoreTests`: a failed delete keeps the switch on and gives a key |

**Writers.** The key and the key id are written only by `StreamDeckKeyStore` on the main actor. The listener
reads a copy handed to it at start and at each change. The last refusal is also written only by the store: the
listener's queue hands each refusal to the main actor, and Settings reads it there; two refusals arrive in the
order they were handed over, and the later one wins. The socket file is written only by the listener; two
running copies of the app: the second one's `bind` replaces the file, so the plugin talks to the newer one and
the older one's presses are refused as `badMAC`.

## 9. Security and AGENT-07

**Protects against,** as before: a program that does not have the key, and someone at the deck while the Mac is
locked. New: no dialog exists, so no program can show it and wait for the owner's **Allow**, and
**Always Allow** cannot open the key.

**Does not protect against,** as before: a malicious program running as the owner that changes the plugin's
files or reads its memory. New in the same class: one that restarts the Stream Deck software with a changed
environment (`NODE_OPTIONS`), or any other Stream Deck plugin the owner installed that rewrites its own
arguments to pass check 3 (§5). The parent is
read by pid, so a parent that ends and whose pid is reused between the two reads is not covered. The peer's own
pid is: after the parent and the arguments are read by pid, the Node requirement is checked again by audit
token, so a reused pid is refused (`unreadable`).

**Lost and replaced:** the dialog was a visible signal when another program asked for the key. Its place is
taken by the refusal line in Settings (§7): a program that asks and fails the checks leaves a line the owner
can read, unless it hung up before it could be read (§6). It is a weaker sign than the dialog: it is in Settings only, and the app comes forward only when the
refused program is the plugin itself. A program that passes the checks by the steps above leaves none, as a program that today reads the
plugin's memory leaves none.

**Proposed amendment to AGENT-07** (`docs/inventory/agent-actions.md`), approved with this spec: in "The Stream
Deck (off by default)", "a valid HMAC under the key in the login keychain" becomes "a valid HMAC under a key the
app keeps in memory and gives only to the installed plugin run by the Stream Deck software". The guard
`testAgent07_AMessageSignedWithAnOpenedKeyIsRefused` is retired, because no Keychain item or access list exists
any more, and `testAgent07_AMessageSignedWithAnEarlierLaunchsKeyIsRefused` replaces it (ask #3397). No other
guard is relaxed or renamed.

## 10. Existing tests

Found by grep for `find-generic-password`, `isOpenToOthers`, `Always Allow`, `StreamDeckKeyStore`,
`LoginKeychain`, `key.js`, `Allow on Mac`.

| Test | What happens |
|---|---|
| Inventory guards `testProj12_…` (two), `testProj21_…` (two), the AGENT-07 and AUTO-09 guards in `StreamDeckAnswerReceiverTests`, `StreamDeckApprovalTests`, `StreamDeckPermissionTests`, `StreamDeckAutomationTests` | Do not fail: they use `FakeStreamDeckKeychain`, which becomes a fake key source with the same key. No assertion changes. One exception (ask #3397): `testAgent07_AMessageSignedWithAnOpenedKeyIsRefused` is retired with the access list it tested, and `testAgent07_AMessageSignedWithAnEarlierLaunchsKeyIsRefused` replaces it. |
| `StreamDeckKeyStoreTests` (16) | The 11 about the Keychain item, its access list and the replacement go with the removed code. The 5 about the key id and the switch stay, rewritten for a key in memory, and two are added for the old item (§8). They are not inventory guards. |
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
part and two table lines go; **See Mac** is added), `docs/inventory/agent-actions.md` (the amendment and a
history line), `docs/design/mockups/stream-deck-bench-screens/index.html` (the **Allow on Mac** key becomes
**See Mac**).

## Decisions

- Fix the loop by giving the plugin the key without a macOS dialog — ask #3357.
- The key is given only to a process identified as the installed plugin, not written to a file (§3 A over B) —
  my call, to keep AGENT-07's level; approved with this spec.
- The key lives in the app's memory, with no Keychain item (§4) — my call.
- The messages and the MAC stay; the press is not moved to the socket (§3 D) — my call.
- AGENT-07's text changes as §9 says — my proposal; approved with this spec, named in the review ask.
- A refused request for the key shows **See Mac** on the deck and a line in Settings, which also stands in for
  the macOS dialog as the sign that a program asked for the key (§7) — my call.
- "Could not start. Turn this off and on." in the section's error line (§7) — my call.
- A Settings line for an installed plugin older than the app, and the refusal line with the date and the time
  — my call, in the plan (ask #3382).
- Another Stream Deck plugin the owner installed is not kept from the key (§5) — my call: nothing the app can
  read tells it apart, and it can already change our plugin's files.
- ask #3397: the guard `testAgent07_AMessageSignedWithAnOpenedKeyIsRefused` is retired and replaced by
  `testAgent07_AMessageSignedWithAnEarlierLaunchsKeyIsRefused` (§9, §10).
