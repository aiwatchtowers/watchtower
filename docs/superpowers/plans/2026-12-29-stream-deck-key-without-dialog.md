# Stream Deck Key Without a macOS Dialog — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Stream Deck plugin gets the signing key from the app over a unix socket, with no macOS dialog and no Keychain item, so a press is sent the first time.

**Architecture:** The app keeps the key in memory and listens on `deck.sock`. For each connection it checks the peer (signed Node, parent is the Stream Deck software, script is our `plugin.js`) and answers one line with the key, or closes with no byte. The plugin asks for the key on every press and keeps none.

**Tech Stack:** Swift (WatchtowerCore, Security.framework, Darwin sockets), SwiftUI Settings, Node 24 (`node:net`, `node:test`), no new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-29-stream-deck-key-without-dialog-design.md` (approved, ask #3375). Each task names the spec sections it delivers.

## Global Constraints

- The key is never written to a file, the Keychain, `UserDefaults`, a log or a command's arguments.
- The four signed messages, the notification names, the receiver's order of checks, the switch and the lock check do not change.
- Inventory guards keep their names and assertions: `testProj12_…` (two), `testProj21_…` (two), and the AGENT-07 and AUTO-09 guards in `StreamDeckAnswerReceiverTests`, `StreamDeckApprovalTests`, `StreamDeckPermissionTests`, `StreamDeckAutomationTests`. A change that needs an assertion relaxed stops the task and goes back to the controller.
- Socket path: `~/Library/Application Support/Watchtower/deck.sock`, mode 0600. Answer: one line `{"id":"<key id>","key":"<base64url>"}` and a newline. Refusal: close with no byte.
- Log line of a refusal, with no path, pid or key: `Stream Deck: key not given: <reason>`, reason one of `notNode`, `notStreamDeck`, `notPlugin`, `unreadable`.
- Teams: Node.js Foundation `HX7739G8FX`, Elgato `Y93VXCB8Q5`. Plugin script: `<home>/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin/bin/plugin.js`.
- Settings texts, exact: caption "Works while Watchtower is running and the Mac is unlocked."; "Could not start. Turn this off and on."; "Watchtower did not give the key to a program at <time>: it is not the Stream Deck plugin Watchtower knows. If the deck does not work, update Watchtower and the plugin." `<time>` is the date and the time (decision 2 below); "The Stream Deck plugin is old. Build and install it again." (decision 3 below).
- Tests never wait on real time (fake clocks, `node:test` mock timers) and use no live-install data: the home folder in tests is a temp path, team ids above are public.
- Inner loop only: Swift tasks run `make test-swift FILTER='<classes>'` and `make lint-swift`; the plugin task runs `make deck-test`; the docs task runs `go test ./docs/guide`. The full gate is the controller's.
- Repo files are in English.

## Decisions beyond the spec

Mine, named in the plan review ask #3379 and recorded on the board (decision #857):

1. A message is signed with the key id from the socket's line, not the id read from `defaults`.
2. The refusal line shows the date and the time, where the spec's text says `<time>`: the app runs for days.
3. A third new Settings text, where the spec promised two, and a new read of the installed plugin's `manifest.json`. The plugin is installed by hand and is not part of a release, so an updated app can meet an old plugin that still asks the Keychain. Settings then says "The Stream Deck plugin is old. Build and install it again." The plugin's `Version` becomes `0.6.0.0`; the app reads it from the installed `manifest.json`.
4. A fifth connection at a time waits in the listen queue; it is not closed. A close with no byte means a refusal to the plugin, and a full listener is not one.
5. The mockup's **Allow on Mac** key is deleted, not renamed: the sheet already has a **See Mac** key.

## Review Focus

1. **A press whose key arrives late.** The key read is now asynchronous. If the ask closes, the screen changes or a newer press comes while the read is under way, nothing is posted for the old press. Test in Task 3.
2. **The key id changes between the plugin's read of `defaults` and the press** (the owner turned the switch off and on). The message is signed with the id from the socket's line, so the press works. Test in Task 3.
3. **Two listeners in one app.** The receiver and Settings each build their own `StreamDeckKeyStore` today; with a key in memory they must share one, or the receiver checks a key the plugin never got. Test in Task 2.
4. **A refusal that happened yesterday.** The app runs for days, so the refusal line shows the date and the time. Test in Task 2.
5. **A peer that connects and never reads.** The app's write has a 1 s limit and the connection is closed; a fifth connection at a time waits for a free place and is never closed with no byte. Test in Task 1.

## File Structure

| File | Role |
|---|---|
| `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckPeerCheck.swift` (new) | The three checks over a process reader; the live reader over an audit token |
| `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeySocket.swift` (new) | The listener |
| `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeyStore.swift` | The key in memory, the key id, the last refusal; the Keychain code shrinks to `delete` |
| `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift`, `Sources/Views/Settings/StreamDeckSection.swift`, `Sources/App/WatchtowerApp.swift` | One shared store; new texts; start at launch |
| `streamdeck/com.watchtower.deck.sdPlugin/bin/key.js`, `answer.js`, `launch.js`, `screen.js`, `draw.js`, `plugin.js` | The key from the socket on each press; **Allow on Mac** removed; **See Mac** on a refusal |
| Documents of spec §11 | Task 4 |

---

### Task 1: Peer check and key socket (Core)

**Depends on:** none
**Weight:** hard
**Spec:** §5, §8 (idle peer, stale file, each check alone refuses)

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckPeerCheck.swift`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeySocket.swift`
- Test: `WatchtowerDesktop/Tests/Core/StreamDeckPeerCheckTests.swift`, `WatchtowerDesktop/Tests/Core/StreamDeckKeySocketTests.swift`
- Read first: `WatchtowerCore/Services/OwnerConfirm/OwnerConfirmIO.swift` (the listener pattern to follow), `WatchtowerCore/Services/UnixSocket.swift`

**Interfaces — produces:**

```swift
package enum StreamDeckPeerRefusal: String, Sendable, Equatable { case notNode, notStreamDeck, notPlugin, unreadable }

/// One connected peer. Each call returns nil when the process cannot be read.
package protocol StreamDeckPeerReading {
    func peerSatisfies(_ requirement: String) -> Bool?
    func parentSatisfies(_ requirement: String) -> Bool?
    /// The peer's arguments without the program name.
    func arguments() -> [String]?
}

package enum StreamDeckPeerCheck {
    package static let nodeRequirement: String
    package static let streamDeckRequirement: String
    package static func pluginScript(home: String) -> String
    /// nil gives the key.
    package static func refusal(of peer: any StreamDeckPeerReading, home: String) -> StreamDeckPeerRefusal?
    /// The live check of a connected socket: the peer's audit token (`LOCAL_PEERTOKEN`).
    package static func live(_ fd: Int32) -> StreamDeckPeerRefusal?
}

/// The live reader. `init?(socket:)` is what `live` uses; `init(pid:)` is what the parent's read uses, and the
/// gate's check of the running plugin.
struct LiveStreamDeckPeer: StreamDeckPeerReading {
    init?(socket fd: Int32) // nil when the socket has no audit token
    init(pid: pid_t)
    var pid: pid_t { get }
    func parentPID() -> pid_t?
}

package protocol StreamDeckKeyListening: AnyObject, Sendable {
    /// `answer` is the whole line with its newline. `onRefusal` is called on the listener's queue.
    func start(answer: Data, onRefusal: @escaping @Sendable (StreamDeckPeerRefusal) -> Void) throws
    func stop() // closes the listener and removes the socket file; safe to call twice
}

package final class StreamDeckKeySocket: StreamDeckKeyListening, @unchecked Sendable {
    package static let defaultPath: String // <Application Support>/Watchtower/deck.sock
    package init(path: String, check: @escaping @Sendable (Int32) -> StreamDeckPeerRefusal?, log: @escaping @Sendable (String) -> Void)
}
```

**Values:**
- `nodeRequirement`: `identifier node and anchor apple generic and (certificate leaf[subject.OU] = HX7739G8FX or certificate leaf[subject.OU] = Y93VXCB8Q5)`.
- `streamDeckRequirement`: `identifier "com.elgato.StreamDeck" and anchor apple generic and certificate leaf[subject.OU] = Y93VXCB8Q5`.
- Order in `refusal(of:home:)`: check 1, then 2, then 3. A nil from the read a check needs is `.unreadable` and ends the check. Check 3: the first argument that does not start with `-` must equal `pluginScript(home:)`; no such argument is `.notPlugin`.
- The live reader: `SecCodeCopyGuestWithAttributes` with `kSecGuestAttributeAudit` for the peer, `SecRequirementCreateWithString`, `SecCodeCheckValidity`; the parent by `proc_pidinfo(PROC_PIDTBSDINFO)` on the token's pid, then `kSecGuestAttributePid`; arguments by `sysctl` `KERN_PROCARGS2`. A parent pid of 1 or less is `false` for check 2.
- The socket: remove a stale file, `bind`, `chmod 0600`, `listen`, accept on its own queue, never the main actor. At most 4 connections at a time: while 4 are open the listener accepts no more, so a fifth waits in the listen queue and is answered when a place is free (the plugin gives up after its 1 s and shows **Not sent**). It is never closed with no byte. For each connection: run `check`; nil → write `answer` with a 1 s send limit (`SO_SNDTIMEO`), close; a refusal → close with no byte, log the fixed line, call `onRefusal`. The app reads nothing from the peer. `start` on a started listener stops it first. `stop` removes the socket file only when it is still this listener's own (the device and inode it saw after `bind`): a second copy of the app that took the path keeps its file. `start` throws when the socket cannot be made.

- [ ] **Step 1: Write `StreamDeckPeerCheckTests` with a fake `StreamDeckPeerReading`** (three stored answers and the argument list; the home is `/tmp/home`):
  - `testAllThreeChecksPassGivesTheKey` → nil
  - `testAPeerThatIsNotNodeIsRefused` → `.notNode`, and the parent and arguments are not read
  - `testAParentThatIsNotStreamDeckIsRefused` → `.notStreamDeck`
  - `testAnotherScriptIsRefused` → `.notPlugin`
  - `testAnArgumentBeforeTheScriptThatIsNotAnOptionIsRefused` (`["other.js", "<plugin.js>"]`) → `.notPlugin`
  - `testOptionsBeforeTheScriptAreSkipped` (`["--no-global-search-paths", "--enable-source-maps", "<plugin.js>", "-port", "1"]`) → nil
  - `testAProcessThatCannotBeReadIsUnreadable` (each of the three reads nil in turn) → `.unreadable`
  - `testTheRequirementsNameTheTeams`: both strings compile with `SecRequirementCreateWithString` and contain the team ids
  - `testTheLiveCheckRefusesThisTestProcess`: a socket pair inside the test process, `live(fd)` → `.notNode` (the test runner is not Node)
  - The live reader's success branches, over the same socket pair (`LiveStreamDeckPeer(socket:)`), each of which fails if its read is broken:
    - `testTheLiveReaderNamesThisProcess`: `pid == getpid()`
    - `testTheLiveReaderPassesThisProcesssOwnRequirement`: the requirement text is this process's own designated requirement (`SecCodeCopySelf`, `SecCodeCopyDesignatedRequirement`, `SecRequirementCopyString`) → `true`; `identifier "no.such.program"` → `false`; text that does not compile → nil
    - `testTheLiveReaderReadsThisProcesssArguments`: equals `Array(CommandLine.arguments.dropFirst())`
    - `testTheLiveReaderFindsTheParent`: `parentPID() == getppid()`; `parentSatisfies` of the parent's own designated requirement (read through `LiveStreamDeckPeer(pid: getppid())`'s code) → `true`, of `identifier "no.such.program"` → `false`
    - `testTheReaderByPidAgreesWithTheReaderBySocket`: `LiveStreamDeckPeer(pid: getpid())` gives the same three answers
  - `testTheRunningPluginPassesTheChecks`: skipped unless the environment has `WT_DECK_PLUGIN_PID`; `StreamDeckPeerCheck.refusal(of: LiveStreamDeckPeer(pid:), home: NSHomeDirectory())` is nil. The controller runs it once at the gate against the plugin process on the dev Mac (see Gate).
- [ ] **Step 2: Run** `make test-swift FILTER=StreamDeckPeerCheckTests` — fails to compile (no type).
- [ ] **Step 3: Implement `StreamDeckPeerCheck.swift`.**
- [ ] **Step 4: Run the same filter** — passes.
- [ ] **Step 5: Write `StreamDeckKeySocketTests`** over a real socket in a short temp folder (`/tmp/wt-<uuid>`, removed in teardown; a `sockaddr_un` path is at most 103 bytes), with a `check` closure the test sets:
  - `testAnAcceptedPeerGetsTheLineAndTheEnd`: reads exactly `answer`, then end of file
  - `testARefusedPeerGetsNoByte`: end of file with 0 bytes; `onRefusal` got `.notPlugin`; the log has `Stream Deck: key not given: notPlugin` and nothing else from the peer
  - `testAnIdlePeerIsClosed`: a peer that connects and writes nothing still gets the line and the end
  - `testAStaleFileDoesNotStopTheListener`: a plain file at the path before `start`
  - `testTheSocketFileIsOwnerOnly`: mode `0600`
  - `testStopRemovesTheFileAndRefusesConnections`
  - `testAFifthConnectionAtATimeWaitsAndIsAnswered`: `check` blocks on a semaphore the test holds for 4 connections; a non-blocking read on the fifth has no byte and no end; the test releases one, and the fifth reads the line
  - `testASecondListenerTakesThePathFromALiveOne`: listener A runs with line A; listener B starts at the same path with line B; a new peer reads line B
  - `testStopOfTheOlderListenerKeepsTheNewersFile`: then A stops; the file is still there and a new peer reads line B
  - `testAPathThatCannotBeBoundThrows`: the folder does not exist
  - `testASecondStartAnswersWithTheNewLine`
- [ ] **Step 6: Run** `make test-swift FILTER=StreamDeckKeySocketTests` — fails to compile.
- [ ] **Step 7: Implement `StreamDeckKeySocket.swift`.**
- [ ] **Step 8: Run** `make test-swift FILTER='StreamDeckPeerCheckTests|StreamDeckKeySocketTests'` and `make lint-swift` — both pass.
- [ ] **Step 9: Commit** `feat(stream-deck): peer check and key socket (#3908)`.

---

### Task 2: The key in memory, one shared store, Settings texts

**Depends on:** Task 1
**Weight:** hard
**Spec:** §4, §7, §8 (app closes between the answer and the check; listener cannot start; refusal line; old item), §10

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/StreamDeckKeyStore.swift`
- Modify: `WatchtowerDesktop/Sources/Services/StreamDeckAnswerReceiver.swift` (`live()`, `signingKey()`)
- Modify: `WatchtowerDesktop/Sources/Views/Settings/StreamDeckSection.swift` (`StreamDeckSwitch`, `StreamDeckContent.caption`)
- Modify: `WatchtowerDesktop/Sources/App/WatchtowerApp.swift` (near line 401)
- Test: `WatchtowerDesktop/Tests/Core/StreamDeckKeyStoreTests.swift`, `Tests/Support/FakeStreamDeckKeychain.swift`, `Tests/StreamDeckSectionTests.swift`, and every test file that builds a `StreamDeckKeyStore` (`grep -rl 'StreamDeckKeyStore(' WatchtowerDesktop/Tests`)

**Interfaces — consumes:** Task 1's `StreamDeckKeyListening`, `StreamDeckKeySocket`, `StreamDeckPeerCheck.live`, `StreamDeckPeerRefusal`.

**Interfaces — produces:**

```swift
package enum StreamDeckKeyError: Error, Equatable {
    case keychain(status: OSStatus) // the old item's delete
    case missing                    // the switch is on, but this launch has no key yet
}

package protocol StreamDeckKeychain: Sendable { func delete(account: String) throws }

package struct StreamDeckKeyRefusal: Equatable, Sendable { package let reason: StreamDeckPeerRefusal; package let at: Date }

@MainActor @Observable
package final class StreamDeckKeyStore {
    package static let defaultsKey = "streamDeck.keyID"
    /// The app's one store: the receiver and Settings both use it.
    package static let live: StreamDeckKeyStore
    package init(defaults: UserDefaults, keychain: any StreamDeckKeychain, listener: any StreamDeckKeyListening,
                 log: @escaping (String) -> Void, now: @escaping () -> Date = Date.init,
                 makeKey: @escaping () -> Data = StreamDeckKeyStore.randomKey)
    package var keyID: String? { get }
    package private(set) var listenerFailed: Bool
    package private(set) var lastRefusal: StreamDeckKeyRefusal?
    package func start()    // at launch; does nothing when off
    package func turnOn()   // does nothing when on
    package func turnOff()
    package func key() throws(StreamDeckKeyError) -> Data? // nil when off; `.missing` when on with no key
    package func noteRefusal(_ reason: StreamDeckPeerRefusal) // stamps `now()`
}
```

**Behaviour:**
- `start()` with the switch on: delete the old Keychain item under the stored id (a throw is logged once and ignored), make the key, start the listener with the line built from the id and the key. A listener that throws sets `listenerFailed`, logs the error, and keeps the id and the key.
- `turnOn()`: a new lowercase UUID in `defaults`, a new key, the listener started (a throw as above). `turnOff()`: remove the id, zero and drop the key, stop the listener, clear `listenerFailed`, delete the old item under the removed id (a throw logged, ignored). `lastRefusal` stays through both.
- The listener's `onRefusal` hops to the main actor and calls `noteRefusal`; refusals keep the order they were handed over, the later one replaces the earlier.
- `live`: `defaults: .standard`, `LoginKeychain()`, `StreamDeckKeySocket(path: StreamDeckKeySocket.defaultPath, check: StreamDeckPeerCheck.live, log: NSLog)`.
- Removed: `add`, `read`, `isOpenToOthers`, `KeychainAccessEntry`, `replaced`, `malformed`, `replace(_:)`, and from `LoginKeychain` everything `delete` does not use.
- `StreamDeckAnswerReceiver.live()` and `StreamDeckSwitch.live` take `StreamDeckKeyStore.live`. `signingKey()` keeps its two outcomes: a throw is `keyUnreadable`, nil is `off`.
- `WatchtowerApp`: `StreamDeckKeyStore.live.start()` on the line before `StreamDeckAnswerReceiver.observe(.live())`.
- `StreamDeckSwitch`: `set(true)` calls `turnOn()`, `set(false)` calls `turnOff()`; `refresh()` only re-reads `isInstalled` and `isOn`; `writeError`/`readError` go. `error` is computed from the store, so SwiftUI follows it. It is every line that holds, in this order, joined by a newline in the one existing error text, or nil when none holds: "Could not start. Turn this off and on." when `listenerFailed`; "The Stream Deck plugin is old. Build and install it again." when `pluginIsOld`; the refusal text when `lastRefusal` is set. No line hides another: the refusal line is the sign that a program asked for the key, and it stays until the app restarts. `pluginIsOld` is stored and set in `init` and `refresh()`: the installed `manifest.json`'s `Version` (read through an injected `readFile: (String) -> Data?`) is below `StreamDeckSwitch.minimumPlugin` (`0.6.0.0`, compared number by number); no file or no `Version` is not old. `minimumPlugin` is a constant of its own with a comment: raise it only when an older plugin stops working with the app, not at each plugin version. `<time>` is `at.formatted(date: .abbreviated, time: .shortened)`.
- `FakeStreamDeckKeychain` keeps `delete`, `onDelete` and the list of deleted accounts. Tests that need the key pass `makeKey: { fixedKey }` and a fake listener (add `Tests/Support/FakeStreamDeckKeyListener.swift`: records each `answer`, `stop` count, an optional error to throw, and `refuse(_:)` that calls the stored `onRefusal`).

- [ ] **Step 1: Rewrite `StreamDeckKeyStoreTests`.** The 11 tests about the Keychain item, its access list and the replacement go with their code. Keep the 5 about the key id and the switch, on a key in memory. Add:
  - `testANewStoreHasAnotherKey`: two stores with the default `makeKey` over the same defaults give different 32-byte keys
  - `testTheKeyIsNeverInDefaults`: after `turnOn`, no value of the defaults suite holds the key's base64url text
  - `testTheListenerGetsTheLineOfTheIdAndTheKey`: `{"id":"<id>","key":"<base64url>"}\n`, exact
  - `testTurnOffStopsTheListenerAndDropsTheKey`: `key()` is nil, `keyID` nil, one `stop`
  - `testTheOldItemIsDeletedAtLaunchAndTheIdIsKept`
  - `testAFailedDeleteKeepsTheSwitchOnAndGivesAKey`: one log line, `key()` returns 32 bytes
  - `testStartDoesNothingWhenOff`: no delete, no listener start
  - `testOnWithNoStartThrowsMissing`
  - `testAListenerThatCannotStartIsReported`: `listenerFailed` true, `keyID` kept; `turnOff` clears it
  - `testARefusalIsKeptWithItsTime`, `testALaterRefusalReplacesIt`, `testAKeyGivenAfterwardsDoesNotRemoveIt` (a second listener start and `key()` leave `lastRefusal`)
  - `testARefusalFromTheListenersQueueReachesTheStore`: the fake listener's `refuse(.notNode)` off the main actor, then `await` one main-actor turn
- [ ] **Step 2: Update `StreamDeckSectionTests`:** the caption is the new text; `testAListenerThatCannotStartShowsCouldNotStart`; `testARefusalShowsTheLineWithItsDateAndTime` (a fixed `now`, the text built with the same formatter); `testCouldNotStartAndARefusalBothShow`; `testAnOldPluginShowsBuildAndInstallItAgain` (`0.5.0.0` → the line; `0.6.0.0`, `0.10.0.0`, no manifest → no line); `testAnOldPluginAndARefusalBothShow` (two lines, the refusal second, with its date and time); `testThePluginInTheRepoIsNotOld` (the `Version` of `streamdeck/com.watchtower.deck.sdPlugin/manifest.json`, read from the working folder, is at or above `minimumPlugin`; it may be higher); `testTheOneStoreServesTheReceiverAndTheSwitch`: a key the store's listener was given signs a message the receiver built on the same store accepts.
- [ ] **Step 3: Update the other test files' store construction** (fake listener, `makeKey` with the fixture key, `start()` or `turnOn()` as the test needs). Remove the cases that name **Always Allow** / `replaced` in `StreamDeckAnswerReceiverTests` and `StreamDeckAutomationTests`; add one `testOnWithNoKeyInMemoryIsKeyUnreadable` in `StreamDeckAnswerReceiverTests`. No guard assertion changes.
- [ ] **Step 4: Run** `make test-swift FILTER='StreamDeck'` — fails to compile.
- [ ] **Step 5: Implement** the store, the receiver, the switch and the app wiring.
- [ ] **Step 6: Run** `make test-swift FILTER='StreamDeck|SessionControlTests|WorkchatModelTests'` (the second and third hold `testProj12_`/`testProj21_` guards) and `make lint-swift` — pass. `grep -rn 'isOpenToOthers\|find-generic-password\|Always Allow' WatchtowerDesktop/Sources` — no line.
- [ ] **Step 7: Commit** `feat(stream-deck): key in memory behind the socket, no Keychain item (#3908)`.

---

### Task 3: The plugin asks for the key on each press

**Depends on:** none (the line's format is in Global Constraints)
**Weight:** hard
**Spec:** §6, §7 (the deck), §8 (no socket, cut line, stop, closed with no byte, See Mac brings the app forward), §10

**Files:**
- Modify: `streamdeck/com.watchtower.deck.sdPlugin/manifest.json`, `streamdeck/com.watchtower.deck.sdPlugin/bin/key.js`, `answer.js`, `launch.js`, `screen.js`, `draw.js`, `plugin.js`
- Test: `streamdeck/test/key.test.js`, `answer.test.js`, `launch.test.js`, `screen.test.js`, `plugin.test.js`, `draw.test.js`, `support.js`

**Interfaces — produces:**

```js
// key.js
class KeyReader {
  constructor({ connect = net.connect, path = DECK_SOCKET, log = () => {} } = {})
  // { id, key: Buffer(32) } | 'refused' | null. Never rejects. No key is kept after it resolves.
  read()
  stop() // ends every read under way; each resolves null
}
module.exports = { KeyReader, DECK_SOCKET }; // os.homedir() + '/Library/Application Support/Watchtower/deck.sock'
```

`Answerer` and `Launcher` take one more constructor option, `onRefused: () => void`.

**Behaviour:**
- `read()`: connect; collect bytes until a newline, the end, an error or 1 s (`setTimeout`). A whole line that parses to an `id` string and a `key` of 43 base64url letters → `{ id, key }`. The connection opened and ended with 0 bytes → `'refused'`, and the log gets `key refused`. Everything else (no socket, connect error, time over, a cut line, a line that is not a key) → null, and the log gets one fixed reason with no data from the line. The socket is destroyed on every path.
- `Answerer.start` and `Launcher.send`: set the key's state to `sending` first, then `read()`. On `{ id, key }`: if the state is still this press's own, sign with `keyID: id` and post as today; otherwise post nothing. On null: **Not sent** (`failed` / `notSent`), nothing posted, nothing opened. On `'refused'`: the state `seeMac` for `SHOW_MS` (2 s), and `onRefused()`.
- `Launcher.press`: the order stays: a running run, a result on the key, switch off, app not up (**Not sent** with no connection made), the **Run? Press again** question, then `send`. No key is read before `send`.
- The `allow` state, `allowed()`, `keys.busy`, `keys.current` and every `s.name === 'allow'` test are removed from `answer.js`, `launch.js` and `screen.js`; `draw.js` loses `allow: ['Allow on Mac', 'blue']` and the `allow` word; the ask screens draw `seeMac` with the existing `seeMac: ['See Mac', 'blue']`.
- `manifest.json`: `"Version": "0.6.0.0"`.
- `plugin.js`: `onRefused` brings the app forward with the payload a press with the switch off shows today, through `show`, and never launches the app; `keys.stop()` on exit stays.

- [ ] **Step 1: Rewrite `key.test.js`** (11 cases, a fake `connect` that returns an `EventEmitter` socket; `t.mock.timers` for the 1 s):
  1. a whole line gives the id and the 32 bytes
  2. a line split over two chunks gives the key
  3. no socket is no key (`error` with `ENOENT`)
  4. a connection refused is no key (`ECONNREFUSED`)
  5. a cut line is no key (bytes, then the end, no newline)
  6. a connection closed with no byte is `'refused'`
  7. a line that is not a 32-byte key is no key (42 letters; not JSON; no `id`)
  8. no answer within 1 s is no key and the socket is destroyed
  9. stop ends the read (resolves null, socket destroyed)
  10. two reads at once each get their own connection and answer
  11. the log never has the line or the key (collect the log over cases 1, 5, 7 and search it)
- [ ] **Step 2: Run** `make deck-test` — `key.test.js` fails.
- [ ] **Step 3: Implement `key.js`.** `key.test.js` passes; the other files fail until Step 5.
- [ ] **Step 4: Update `support.js` and the other tests.** The rig gets a fake socket in place of `spawn`: `give()` answers the pending read with the fixture line, `refuse()` ends it with no byte, `cut()` ends it after half a line. Remove the **Allow on Mac** cases. Add:
  - `answer.test.js`: a press is posted on the first press; a cut line is **Not sent** and nothing is opened (`onRefused` not called, nothing posted); a connection closed with no byte is **See Mac** for 2 s and calls `onRefused` once; an answer whose key came after its ask closed is not posted; the message carries the id from the line, not the id from `defaults`
  - `launch.test.js`: the same five for an automation; the app not up makes no connection; **Run? Press again** makes no connection until the second press
  - `screen.test.js`: a key in `seeMac` draws **See Mac**; no key ever draws **Allow on Mac** (`grep` of the drawn words)
  - `plugin.test.js`: **See Mac** brings the app forward (one `show`, no `launch`); **Not sent** from a cut line starts nothing
- [ ] **Step 5: Implement** `answer.js`, `launch.js`, `screen.js`, `draw.js`, `plugin.js`.
- [ ] **Step 6: Run** `make deck-test` — all pass. `grep -rn "find-generic-password\|Allow on Mac\|'allow'" streamdeck/com.watchtower.deck.sdPlugin/bin` — only the permission keys' `'allow'`/`'deny'` behaviour remains. `make deck-plugin` builds.
- [ ] **Step 7: Commit** `feat(stream-deck): the plugin takes the key from the app's socket (#3908)`.

---

### Task 4: Documents

**Depends on:** Task 2, Task 3
**Weight:** mechanical
**Spec:** §9 (the AGENT-07 text), §11

**Files:**
- Modify: `docs/features/stream-deck.md` ("The key's life", the press tables, "Not checked", the measurements of spec §5), `docs/features/README.md` (the Stream Deck summary), `docs/guide/features/stream-deck.md`, `docs/inventory/agent-actions.md`, `docs/design/mockups/stream-deck-bench-screens/index.html`

- [ ] **Step 1: `docs/inventory/agent-actions.md`:** in "The Stream Deck (off by default)" replace "a valid HMAC under the key in the login keychain" with "a valid HMAC under a key the app keeps in memory and gives only to the installed plugin run by the Stream Deck software". Add a history line dated 2026-12-29, in the form of the lines above it: this spec's path §9, **owner approved in ask #3375**, what changed, "No guard is relaxed or renamed."
- [ ] **Step 2: `docs/features/stream-deck.md` and the README summary:** the key in memory and the socket with its three checks and the limit of check 3; the failure table of spec §8; **Allow on Mac** and "Allow, not Always Allow" removed; **See Mac** on a refusal; the writers paragraph.
- [ ] **Step 3: `docs/guide/features/stream-deck.md`** per `docs/guide/WRITING.md`: remove "Why Allow and not Always Allow" and the two table lines; add **See Mac** and the Settings refusal line; the caption text. Add to "Install the plugin": after an update of Watchtower that changes the deck, build and install the plugin again; and to the troubleshooting list, two lines: a key shows **Allow on Mac** and no window appears → the plugin is older than Watchtower (Settings → General shows "The Stream Deck plugin is old…"): build and install the plugin again; **Not sent** on every key after the plugin was installed again → Watchtower is older than the plugin: update Watchtower. This one line is the only place the guide still names **Allow on Mac**.
- [ ] **Step 4: The mockup:** delete the **Allow on Mac** key from the states sheet; the sheet already has **See Mac**.
- [ ] **Step 5: Run** `go test ./docs/guide` — passes (8 KB cap). `grep -rn "Always Allow\|Allow on Mac" docs/features docs/guide docs/design/mockups/stream-deck-bench-screens` — only the guide's troubleshooting line for an old plugin, and in `docs/features/stream-deck.md` one sentence that says what an old plugin shows.
- [ ] **Step 6: Commit** `docs(stream-deck): key without a dialog (#3908)`.

---

## Gate (controller, once, before the PR)

`make test`, `make test-swift`, `make lint-all`, `make deck-test`, `make deck-plugin`, `go test ./docs/guide`, `scripts/leak-check.sh`, and every other job of `.github/workflows/*.yml` by its own command. Then, on the dev Mac, once: `WT_DECK_PLUGIN_PID=$(pgrep -n -f com.watchtower.deck.sdPlugin/bin/plugin.js) make test-swift FILTER=StreamDeckPeerCheckTests` (`-n` gives one pid, the newest) — `testTheRunningPluginPassesTheChecks` runs and passes against the plugin the Stream Deck software started (it reads the process, changes nothing); the test fails, not skips, when the variable is set but is not a pid. If `pgrep` finds none, start the Stream Deck software (`open -b com.elgato.StreamDeck`), and run the command again when the plugin process is there. The merge waits for this check to pass. The PR text says: after this update the plugin must be built and installed again (`make deck-plugin`, open the file).

## Spec coverage

| Spec | Task |
|---|---|
| §4 the key, the old item | 2 |
| §5 the socket, the checks, the log line | 1 |
| §6 the plugin | 3 |
| §7 Settings texts | 2; the deck | 3 |
| §8 each row | the task its test file belongs to: `key.test.js`, `plugin.test.js` → 3; `StreamDeckKeySocketTests`, `StreamDeckPeerCheckTests` → 1; `StreamDeckKeyStoreTests`, `StreamDeckSectionTests` → 2 |
| §8 writers | 2 (`testARefusalFromTheListenersQueueReachesTheStore`, `testALaterRefusalReplacesIt`), 1 (`testAStaleFileDoesNotStopTheListener`) |
| §9 AGENT-07 text | 4 |
| §10 existing tests | 2, 3 |
| §11 documents | 4 |
