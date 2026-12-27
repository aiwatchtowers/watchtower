import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// **Allow** and **Deny** of an agent's permission request signed on the
/// Stream Deck, from the message to the stored decision (spec 2026-12-26
/// Stream Deck permissions §4). The clock, the lock and the keychain are the
/// test's; `receive` is called directly, so nothing goes on the distributed bus.
@MainActor
final class StreamDeckPermissionTests: XCTestCase {
    private typealias Behavior = StreamDeckPermissionMessage.Behavior

    /// Texts no log line may carry.
    nonisolated private static let tool = "Bash"
    nonisolated private static let summary = "paint --colour zebra\n# Покрасить забор "

    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var folder: URL!
    private var defaults: UserDefaults!
    private var keychain: FakeStreamDeckKeychain!
    private var keys: StreamDeckKeyStore!
    private var center: TerminalCenter!
    private var processes: [FakeTerminalSession] = []
    private var control: SessionControl!
    private var vm: WorkbenchesViewModel!
    private var receiver: StreamDeckAnswerReceiver!
    private var project: Int64 = 0
    /// Two running sessions, and one that does not run.
    private var session: Int64 = 0
    private var otherSession: Int64 = 0
    private var stoppedSession: Int64 = 0
    private var mac = FakeMac()

    /// The receiver's surroundings.
    @MainActor
    private final class FakeMac {
        var now = Date(timeIntervalSince1970: 1_700_000_000)
        var uptime = Duration.seconds(1_000)
        var locked = false
        /// Nil until the workspace is open.
        var workbenches: WorkbenchesViewModel?
        /// Runs once, between the first checks and the request's read.
        var beforeRead: (() -> Void)?
        /// Runs once, after the read and a valid MAC, before the last checks:
        /// the second time the receiver looks at its used nonces.
        var afterMAC: (() -> Void)?
        /// Runs once, when the decision's own clock is read: after its check
        /// that the request is pending, before its write.
        var beforeWrite: (() -> Void)?
        var log: [String] = []
        private var nonceLooks = 0

        func startPress() {
            log = []
            nonceLooks = 0
        }

        /// The clock of `SessionControl`.
        func decisionNow() -> Date {
            let hook = beforeWrite
            beforeWrite = nil
            hook?()
            return now
        }

        var environment: StreamDeckAnswerReceiver.Environment {
            .init(
                now: { self.now },
                uptime: {
                    self.nonceLooks += 1
                    if self.nonceLooks == 2 {
                        let hook = self.afterMAC
                        self.afterMAC = nil
                        hook?()
                    }
                    return self.uptime
                },
                isLocked: { self.locked },
                workbenches: {
                    let hook = self.beforeRead
                    self.beforeRead = nil
                    hook?()
                    return self.workbenches
                },
                threadCenter: { nil },
                commitText: {},
                isComposing: { false },
                quickRun: { nil },
                reply: { _ in },
                log: { self.log.append($0) })
        }
    }

    /// The card's own way to `SessionControl`, held before or after its answer.
    @MainActor
    private final class HeldControl: WorkchatControl {
        let real: SessionControl
        var beforeAnswer: (() async -> Void)?
        var afterAnswer: (() async -> Void)?

        init(_ real: SessionControl) { self.real = real }

        func lineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { real.lineCheck(sessionID) }
        func workchatLineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { real.workchatLineCheck(sessionID) }
        func mayReturn(_ sessionID: Int64) -> Bool { real.mayReturn(sessionID) }
        func isWorking(_ sessionID: Int64) -> Bool { real.isWorking(sessionID) }
        func interrupt(_ sessionID: Int64) async throws -> SessionControl.InterruptResult { try await real.interrupt(sessionID) }
        func pendingPermission(_ sessionID: Int64) async throws -> SessionControl.PermissionPrompt? {
            try await real.pendingPermission(sessionID)
        }

        func answerPermission(
            requestID: Int64, sessionID: Int64, allow: Bool, decidedBy: String
        ) async throws -> SessionControl.PermissionAnswer {
            await beforeAnswer?()
            let result = try await real.answerPermission(
                requestID: requestID, sessionID: sessionID, allow: allow, decidedBy: decidedBy)
            await afterAnswer?()
            return result
        }
    }

    /// Opened once; `wait` returns from then on.
    @MainActor
    private final class Gate {
        private var isOpen = false
        private var waiters: [CheckedContinuation<Void, Never>] = []

        func open() {
            isOpen = true
            waiters.forEach { $0.resume() }
            waiters = []
        }

        func wait() async {
            guard !isOpen else { return }
            await withCheckedContinuation { waiters.append($0) }
        }
    }

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckPermissionTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)

        processes = []
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let process = FakeTerminalSession()
                self?.processes.append(process)
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in }))
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        let mac = FakeMac()
        self.mac = mac
        let delivery = SessionLineDelivery(terminalCenter: center)
        control = SessionControl(
            dbPool: pool, terminalCenter: center, lineDelivery: delivery, status: { _ in nil }, now: { mac.decisionNow() })
        vm = WorkbenchesViewModel(
            dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults, terminalCenter: center,
            lineDelivery: delivery, sessionControl: control)

        let folderPath = folder.path
        let (project, sessions) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d, folder: folderPath)
            let sessions = try ["one", "two", "three"].map { title in
                try TerminalSessionQueries.create(d, .init(
                    projectID: project, kind: .claude, title: title, folderPath: folderPath,
                    agentSessionID: UUID().uuidString.lowercased()))
            }
            return (project, sessions)
        }
        self.project = project
        (session, otherSession, stoppedSession) = (sessions[0].id, sessions[1].id, sessions[2].id)
        for running in sessions.prefix(2) { center.start(running, fresh: true) }
        XCTAssertEqual(center.liveIDs, [session, otherSession])

        keychain = FakeStreamDeckKeychain()
        keys = StreamDeckKeyStore(defaults: defaults, keychain: keychain) { _ in }
        try keys.turnOn()
        mac.workbenches = vm
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
    }

    override func tearDown() async throws {
        vm?.asks.stop()
        // The decision's clock holds `mac`, and `mac` the view model that holds the clock's owner.
        mac.workbenches = nil
        defaults?.removePersistentDomain(forName: suite)
        if let folder { try? FileManager.default.removeItem(at: folder) }
        if !path.isEmpty { TestDatabase.cleanup(path: path) }
    }

    // MARK: - Helpers

    /// A stored request as the hook writes it.
    private struct Request {
        let id: Int64
        let session: Int64
        let tool: String
        let summary: String
    }

    private func fileRequest(
        in sessionID: Int64? = nil,
        tool: String = tool,
        summary: String = summary,
        clipped: Bool = false,
        status: String = "pending"
    ) async throws -> Request {
        let (sessionID, project) = (sessionID ?? session, project)
        let id = try await pool.write { d in
            try d.execute(
                sql: """
                    INSERT INTO permission_requests
                        (terminal_session_id, workbench_id, tool_name, summary, summary_clipped, status, created_at)
                    VALUES (?, ?, ?, ?, ?, ?, '2023-11-14T22:13:00.000Z')
                    """,
                arguments: [sessionID, project, tool, summary, clipped, status])
            return d.lastInsertedRowID
        }
        return Request(id: id, session: sessionID, tool: tool, summary: summary)
    }

    /// Every column of every request, by id.
    private func table() async throws -> [Int64: [String: DatabaseValue]] {
        try await pool.read { d in
            try Row.fetchAll(d, sql: "SELECT * FROM permission_requests").reduce(into: [:]) { rows, row in
                rows[row["id"]] = Dictionary(uniqueKeysWithValues: row.map { ($0.0, $0.1) })
            }
        }
    }

    private func execute(_ sql: String) async throws {
        try await pool.write { try $0.execute(sql: sql) }
    }

    private struct Key {
        let id: String
        let bytes: Data
    }

    private func currentKey() throws -> Key {
        Key(id: try XCTUnwrap(keys.keyID), bytes: try XCTUnwrap(try keys.key()))
    }

    /// The switch turned off and on: a new key under a new id.
    private func renewKey() {
        keys.turnOff()
        do { try keys.turnOn() } catch { XCTFail("\(error)") }
    }

    /// A press as the plugin signs it. `tool` and `summary` nil sign the stored ones.
    private func press(
        _ request: Request,
        _ behavior: Behavior = .allow,
        session: Int64? = nil,
        tool: String? = nil,
        summary: String? = nil,
        age: Int64 = 0,
        key: Key? = nil,
        kind: String = "watchtower-deck-permission"
    ) throws -> StreamDeckPermissionMessage {
        let key = try key ?? currentKey()
        return StreamDeckPermissionMessage(
            v: 3, key: key.id, request: request.id, session: session ?? request.session, behavior: behavior,
            nonce: UUID().uuidString.lowercased(), at: Int64(mac.now.timeIntervalSince1970) - age, mac: "")
            .signed(key: key.bytes, toolName: tool ?? request.tool, summary: summary ?? request.summary, kind: kind)
    }

    private func receive(_ message: StreamDeckPermissionMessage) async throws -> StreamDeckAnswerReceiver.Refusal? {
        mac.startPress()
        return await receiver.receive(try message.json())
    }

    /// Refused as `expected`, with one log line of the reason, the request's
    /// number and `detail` only; nothing is typed.
    private func assertRefusal(
        _ message: StreamDeckPermissionMessage,
        _ expected: StreamDeckAnswerReceiver.Refusal,
        detail: String = "",
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let refusal = try await receive(message)
        XCTAssertEqual(refusal, expected, name, file: file, line: line)
        XCTAssertEqual(
            mac.log, ["StreamDeckAnswer: press on request #\(message.request) refused: \(expected.rawValue)\(detail)"],
            name, file: file, line: line)
        XCTAssertEqual(processes.flatMap(\.inputs), [], "\(name): something was typed", file: file, line: line)
    }

    /// `assertRefusal`, and every row of the table stays as it is.
    private func assertRefused(
        _ message: StreamDeckPermissionMessage,
        _ expected: StreamDeckAnswerReceiver.Refusal,
        detail: String = "",
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let before = try await table()
        try await assertRefusal(message, expected, detail: detail, name, file: file, line: line)
        let after = try await table()
        XCTAssertEqual(after, before, "\(name): a row changed", file: file, line: line)
    }

    /// Stored as `status` by the Mac at the test's clock; nothing else in the
    /// table changes, nothing is logged or typed.
    private func assertStored(
        _ message: StreamDeckPermissionMessage,
        _ status: String,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        var expected = try await table()
        expected[message.request]?["status"] = status.databaseValue
        expected[message.request]?["decided_at"] = SessionAgentStatus.formatStamp(mac.now).databaseValue
        expected[message.request]?["decided_by"] = "Mac".databaseValue
        let refusal = try await receive(message)
        XCTAssertNil(refusal, name, file: file, line: line)
        let after = try await table()
        XCTAssertEqual(after, expected, name, file: file, line: line)
        XCTAssertEqual(mac.log, [], name, file: file, line: line)
        XCTAssertEqual(processes.flatMap(\.inputs), [], "\(name): something was typed", file: file, line: line)
    }

    /// The session's open Workchat card, showing `request`.
    private func openCard(_ request: Request) async throws -> WorkchatModel {
        let card = try XCTUnwrap(vm.workchat(sessionID: request.session))
        await card.refreshPermission()
        XCTAssertEqual(card.permission?.id, request.id)
        return card
    }

    // MARK: - Contracts

    /// PROJ-21: a press is the card's click — the same row, column by column.
    func testProj21_DeckPressStoresTheCardsDecision() async throws {
        for (behavior, status) in [(Behavior.allow, "allowed"), (.deny, "denied")] {
            let request = try await fileRequest()
            let card = try await openCard(request)
            await card.answer(allow: behavior == .allow)
            let byCard = try await table()
            XCTAssertEqual(byCard[request.id]?["status"], status.databaseValue)

            try await execute(
                "UPDATE permission_requests SET status = 'pending', decided_at = NULL, decided_by = NULL WHERE id = \(request.id)")
            try await assertStored(try press(request, behavior), status, status)
            let byDeck = try await table()
            XCTAssertEqual(byDeck, byCard, status)
        }
    }

    func testAgent07_PermissionBadMACWritesNothing() async throws {
        let request = try await fileRequest()
        _ = try await fileRequest(in: otherSession)
        let good = try press(request)
        func changed(
            _ signed: StreamDeckPermissionMessage, request: Int64? = nil, session: Int64? = nil, behavior: Behavior? = nil
        ) -> StreamDeckPermissionMessage {
            StreamDeckPermissionMessage(
                v: signed.v, key: signed.key, request: request ?? signed.request, session: session ?? signed.session,
                behavior: behavior ?? signed.behavior, nonce: signed.nonce, at: signed.at, mac: signed.mac)
        }
        let earlier = Request(id: request.id + 100, session: session, tool: request.tool, summary: request.summary)
        let cases: [(String, StreamDeckPermissionMessage)] = [
            ("another key", try press(request, key: Key(id: good.key, bytes: Data(0..<32)))),
            ("another tool name", try press(request, tool: "Edit")),
            ("another summary", try press(request, summary: "paint")),
            ("the summary trimmed", try press(request, summary: Self.summary.trimmingCharacters(in: .whitespaces))),
            ("signed for another session", changed(try press(request, session: otherSession), session: session)),
            ("signed for another request", changed(try press(earlier), request: request.id)),
            ("a deny made an allow", changed(try press(request, .deny), behavior: .allow)),
            ("an allow made a deny", changed(good, behavior: .deny)),
            ("the MAC of an answer", try press(request, kind: "watchtower-deck-answer")),
            ("the MAC of an approval", try press(request, kind: "watchtower-deck-review"))
        ]
        for (name, message) in cases {
            try await assertRefused(message, .badMAC, name)
        }

        // The stored text is not the one the deck read.
        try await execute("UPDATE permission_requests SET summary = 'rm fence' WHERE id = \(request.id)")
        try await assertRefused(good, .badMAC, "the stored summary changed")
        // A refused message does not use up its nonce.
        let rewritten = Request(id: request.id, session: session, tool: request.tool, summary: "rm fence")
        let real = try press(rewritten)
        try await assertRefused(changed(real, behavior: .deny), .badMAC, "a forged copy")
        try await assertStored(real, "allowed")
    }

    func testAgent07_PermissionSwitchOffLockedOldOrRepeatedWritesNothing() async throws {
        let request = try await fileRequest()
        let signed = try press(request)
        let oldKey = try currentKey()

        keys.turnOff()
        try await assertRefused(signed, .off, "off")
        try keys.turnOn()
        try await assertRefused(try press(request, key: oldKey), .otherKey, "off and on, the old key")

        mac.locked = true
        try await assertRefused(try press(request), .locked, "locked")
        // The limits themselves pass the time check, and stop at the next one.
        try await assertRefused(try press(request, age: 4), .locked, "4 s old")
        try await assertRefused(try press(request, age: -1), .locked, "1 s ahead")
        mac.locked = false
        try await assertRefused(try press(request, age: 5), .old, "5 s old")
        try await assertRefused(try press(request, age: -2), .old, "2 s ahead")

        let good = try press(request)
        try await assertStored(good, "allowed")
        try await assertRefused(good, .repeated, "the same message twice")
        // Forgotten after 30 s; the decided request still refuses it.
        mac.uptime += .seconds(31)
        try await assertRefused(good, .requestClosed, "after the nonce is forgotten")
    }

    func testAgent07_PermissionAllowOfShortenedOrSettingsWritesNothing() async throws {
        let settings = folder.appendingPathComponent(".claude", isDirectory: true)
        try FileManager.default.createDirectory(at: settings, withIntermediateDirectories: true)
        let link = folder.appendingPathComponent("linked")
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: settings)
        let linked = link.appendingPathComponent("settings.json").path

        let requests: [(String, Request)] = [
            ("shortened", try await fileRequest(in: session, clipped: true)),
            ("a settings path", try await fileRequest(in: session, tool: "Write", summary: "/acme/.claude/settings.json")),
            ("a symlink to one", try await fileRequest(in: session, tool: "Edit", summary: linked))
        ]
        // Newest first: only the session's newest pending request is answered.
        for (name, request) in requests.reversed() {
            try await assertRefused(try press(request, .allow), .allowBlocked, name)
            try await assertStored(try press(request, .deny), "denied", name)
        }
    }

    // MARK: - Which request

    /// The settings rule looks at Edit, Write and NotebookEdit only, on the card too.
    func testABashCommandNamingASettingsFileIsAllowed() async throws {
        let request = try await fileRequest(summary: "echo 'alias paint=fence' >> ~/.zshrc")
        let card = try await openCard(request)
        XCTAssertNotNil(card.permission)
        XCTAssertNil(card.permission?.allowBlock)
        try await assertStored(try press(request), "allowed")
    }

    func testARequestDecidedOrReplacedIsClosed() async throws {
        for behavior in [Behavior.allow, .deny] {
            for status in ["allowed", "denied", "answered_on_mac", "expired"] {
                try await assertRefused(try press(try await fileRequest(status: status), behavior), .requestClosed, status)
            }
        }
        let gone = Request(id: 9_000, session: session, tool: Self.tool, summary: Self.summary)
        try await assertRefused(try press(gone), .requestClosed, "no row")

        let first = try await fileRequest()
        let signed = try press(first)
        let newer = try await fileRequest()
        try await assertRefused(signed, .requestClosed, "a newer request, the same text")
        try await assertStored(try press(newer), "allowed", "the newer one")

        // Decided after the receiver's read, before the write.
        let late = try await fileRequest(in: otherSession)
        let pool = try XCTUnwrap(pool)
        mac.beforeWrite = {
            do {
                try pool.write {
                    try $0.execute(
                        sql: "UPDATE permission_requests SET status = 'answered_on_mac' WHERE id = ?", arguments: [late.id])
                }
            } catch {
                XCTFail("\(error)")
            }
        }
        try await assertRefusal(try press(late), .requestClosed, "answered in the terminal meanwhile")
        let row = try await table()[late.id]
        XCTAssertEqual(row?["status"], "answered_on_mac".databaseValue)
        XCTAssertEqual(row?["decided_by"], .null)
    }

    func testARequestOfAnotherSessionIsClosed() async throws {
        let mine = try await fileRequest()
        let theirs = try await fileRequest(in: otherSession)
        try await assertRefused(try press(theirs, session: session), .requestClosed, "the other session's request")
        try await assertRefused(try press(mine, session: otherSession), .requestClosed, "the other way round")
        try await assertStored(try press(theirs), "allowed", "each answers its own")
    }

    // MARK: - The checks after the read

    func testSwitchAgeAndLockAreCheckedAgainAfterTheRead() async throws {
        let request = try await fileRequest()
        let mac = mac
        let keys = try XCTUnwrap(keys)

        // During the read: the key is read after it, so a new one signs nothing here.
        mac.beforeRead = { keys.turnOff() }
        try await assertRefused(try press(request), .off, "off during the read")
        try keys.turnOn()
        mac.beforeRead = { [weak self] in self?.renewKey() }
        try await assertRefused(try press(request), .badMAC, "off and on during the read")
        mac.beforeRead = { mac.now += 2 }
        try await assertRefused(try press(request, age: 3), .old, "too old after the read")
        mac.beforeRead = { mac.locked = true }
        try await assertRefused(try press(request), .locked, "locked during the read")
        mac.locked = false

        // After the MAC: only the last check sees it.
        mac.afterMAC = { keys.turnOff() }
        try await assertRefused(try press(request), .off, "off after the MAC")
        try keys.turnOn()
        mac.afterMAC = { [weak self] in self?.renewKey() }
        try await assertRefused(try press(request), .off, "off and on after the MAC")
        mac.afterMAC = { mac.now += 2 }
        try await assertRefused(try press(request, age: 3), .old, "too old after the MAC")
        mac.afterMAC = { mac.locked = true }
        try await assertRefused(try press(request), .locked, "locked after the MAC")
        mac.locked = false

        try await assertStored(try press(request), "allowed", "the request still waits")
    }

    /// The last check is one for all kinds: an answer signed with a key that
    /// was replaced meanwhile is refused too.
    func testAnAnswerIsCheckedAgainstTheNewKeyToo() async throws {
        let (project, session) = (project, session)
        let ask = try await pool.write { d in
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: project, sessionID: session, payload: """
                {"questions":[{"id":"q1","question":"Paint?","options":[{"label":"Yes"},{"label":"No"}]}]}
                """)
            try d.execute(sql: "UPDATE owner_asks SET level = 'quick', origin = 'agent' WHERE id = ?", arguments: [ask])
            return ask
        }
        let key = try currentKey()
        let signed = StreamDeckMessage(
            v: 1, key: key.id, ask: ask, project: project, option: 0, nonce: "n", at: Int64(mac.now.timeIntervalSince1970), mac: "")
            .signed(key: key.bytes, questionID: "q1", label: "Yes")
        mac.afterMAC = { [weak self] in self?.renewKey() }
        mac.startPress()
        let refusal = await receiver.receive(try signed.json())
        XCTAssertEqual(refusal, .off)
        XCTAssertEqual(mac.log, ["StreamDeckAnswer: press on ask #\(ask) refused: off"])
        let status = try await pool.read { try String.fetchOne($0, sql: "SELECT status FROM owner_asks WHERE id = ?", arguments: [ask]) }
        XCTAssertEqual(status, "open")
    }

    // MARK: - Failures

    func testAFailedReadAndAFailedWrite() async throws {
        let request = try await fileRequest()
        let before = try await table()

        // As a dropped table, but the rows can be compared afterwards.
        try await execute("ALTER TABLE permission_requests RENAME TO hidden_requests")
        try await assertRefusal(try press(request), .readFailed, detail: " (SQLite 1)", "no table")
        try await execute("ALTER TABLE hidden_requests RENAME TO permission_requests")
        let afterRead = try await table()
        XCTAssertEqual(afterRead, before)

        try await execute("""
            CREATE TRIGGER fail_decision BEFORE UPDATE ON permission_requests
            BEGIN SELECT RAISE(ABORT, 'zebra trigger'); END
            """)
        for behavior in [Behavior.allow, .deny] {
            try await assertRefused(try press(request, behavior), .writeFailed, detail: " (SQLite 1811)", behavior.rawValue)
        }
        try await execute("DROP TRIGGER fail_decision")
        try await assertStored(try press(request), "allowed", "a new press")
    }

    func testAStoppedSessionIsNotRunning() async throws {
        let request = try await fileRequest(in: stoppedSession)
        try await assertRefused(try press(request, .allow), .notRunning, "allow")
        try await assertRefused(try press(request, .deny), .notRunning, "deny")
    }

    /// #3700: only the terminal answers a computer-use dialog. A plugin older
    /// than this change still draws keys for one; its press is refused, and an
    /// ordinary prompt behind it is answered as usual.
    func testProj21_ATerminalDialogIsNeverDecidedFromTheDeck() async throws {
        let prompt = try await fileRequest()
        let dialog = try await fileRequest(tool: "mcp__computer-use__request_access", summary: #"{"apps":["Notes"]}"#)
        try await execute("""
            UPDATE permission_requests SET terminal_call_id = 'toolu_D', created_at = '2020-01-01T00:00:00.000Z' WHERE id = \(dialog.id)
            """)
        try await assertRefused(try press(dialog), .requestClosed, "the prompt comes first")
        try await assertStored(try press(prompt), "allowed", "the prompt behind the dialog")
        for behavior in [Behavior.allow, .deny] {
            try await assertRefused(try press(dialog, behavior), .terminalOnly, behavior.rawValue)
        }
    }

    func testNoSessionControlIsNotOpenYet() async throws {
        let request = try await fileRequest()
        mac.workbenches = nil
        try await assertRefused(try press(request), .notOpenYet, "no workspace yet")
        mac.workbenches = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        try await assertRefused(try press(request), .notOpenYet, "no session control")
    }

    // MARK: - The card on the Mac

    /// The deck's press and the card's click on one request at the same time.
    /// The UPDATE's `status = 'pending'` guard is pinned by `testARequestDecidedOrReplacedIsClosed`.
    func testDeckAndCardTogetherWriteOnce() async throws {
        // The deck is first: the card's Deny is on its way when the Allow is stored.
        let first = try await fileRequest()
        let held = HeldControl(control)
        let card = WorkchatModel(
            sessionID: session, control: held, lineDelivery: SessionLineDelivery(terminalCenter: nil)
        ) { .claude }
        vm.workchatModels[session] = card
        await card.refreshPermission()
        let shown = try XCTUnwrap(card.permission) // stops here: without a card the gate below never opens
        XCTAssertEqual(shown.id, first.id)
        var (reached, release) = (Gate(), Gate())
        held.beforeAnswer = { [reached, release] in
            reached.open()
            await release.wait()
        }
        var click = Task { await card.answer(allow: false) }
        await reached.wait()
        try await assertStored(try press(first), "allowed", "the deck first")
        let decided = try await table()
        release.open()
        await click.value
        let afterCard = try await table()
        XCTAssertEqual(afterCard, decided, "the card's click wrote over the deck's")
        XCTAssertNil(card.permission)
        XCTAssertNil(card.permissionError)

        // The card is first: its Deny is stored, its result not back yet.
        let second = try await fileRequest()
        await card.refreshPermission()
        let shownNext = try XCTUnwrap(card.permission) // stops here: without a card the gate below never opens
        XCTAssertEqual(shownNext.id, second.id)
        (reached, release) = (Gate(), Gate())
        held.beforeAnswer = nil
        held.afterAnswer = { [reached, release] in
            reached.open()
            await release.wait()
        }
        click = Task { await card.answer(allow: false) }
        await reached.wait()
        try await assertRefused(try press(second), .requestClosed, "the card first")
        release.open()
        await click.value
        let row = try await table()[second.id]
        XCTAssertEqual(row?["status"], "denied".databaseValue)
        await card.refreshPermission()
        XCTAssertNil(card.permission)
        XCTAssertNil(card.permissionError)
    }

    func testAnOpenCardLeavesAndNoneIsMade() async throws {
        let request = try await fileRequest()
        try await assertStored(try press(request), "allowed", "no card")
        XCTAssertTrue(vm.workchatModels.isEmpty, "a card was made")

        let next = try await fileRequest()
        let card = try await openCard(next)
        try await assertStored(try press(next, .deny), "denied", "an open card")
        XCTAssertNil(card.permission)
        XCTAssertNil(card.permissionError)

        // Read again after a refusal and a failed write too.
        let shortened = try await fileRequest(clipped: true)
        try await assertRefused(try press(shortened), .allowBlocked)
        XCTAssertEqual(card.permission?.id, shortened.id)
        XCTAssertEqual(card.permission?.allowBlock, .clipped)
        let failing = try await fileRequest()
        try await execute("""
            CREATE TRIGGER fail_decision BEFORE UPDATE ON permission_requests
            BEGIN SELECT RAISE(ABORT, 'zebra trigger'); END
            """)
        try await assertRefused(try press(failing), .writeFailed, detail: " (SQLite 1811)")
        XCTAssertEqual(card.permission?.id, failing.id)
        XCTAssertEqual(vm.workchatModels.count, 1)
    }
}
