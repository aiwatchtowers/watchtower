import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// A press signed on the Stream Deck, from the message to the stored answer
/// (spec 2026-12-25 Stream Deck answers §5). The clock, the lock and the
/// keychain are the test's; `receive` is called directly, so nothing goes on
/// the distributed bus.
@MainActor
final class StreamDeckAnswerReceiverTests: XCTestCase {
    /// Texts no log line may carry.
    nonisolated private static let question = "Paint the fence?"
    nonisolated private static let labels = ["Zebra", "Quokka"]
    nonisolated private static let payload = """
        {"questions":[{"id":"q1","question":"\(question)","options":[{"label":"\(labels[0])"},{"label":"\(labels[1])"}]}]}
        """

    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var folder: URL!
    private var defaults: UserDefaults!
    private var listener: FakeStreamDeckKeyListener!
    private var keys: StreamDeckKeyStore!
    private var center: TerminalCenter!
    private var process: FakeTerminalSession!
    private var vm: WorkbenchesViewModel!
    private var receiver: StreamDeckAnswerReceiver!
    private var project: Int64 = 0
    private var session: TerminalSession!

    private var mac = FakeMac()

    /// The receiver's surroundings.
    @MainActor
    private final class FakeMac {
        var now = Date(timeIntervalSince1970: 1_700_000_000)
        var uptime = Duration.seconds(1_000)
        var locked = false
        /// Nil until the workspace is open.
        var workbenches: WorkbenchesViewModel?
        /// Runs between the first checks and the ask's read.
        var beforeAskRead: (() -> Void)?
        var onLockCheck: (() -> Void)?
        var log: [String] = []

        var environment: StreamDeckAnswerReceiver.Environment {
            .init(
                now: { self.now },
                uptime: { self.uptime },
                isLocked: {
                    self.onLockCheck?()
                    return self.locked
                },
                workbenches: {
                    self.beforeAskRead?()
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

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckAnswerReceiverTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)

        let process = FakeTerminalSession()
        self.process = process
        center = TerminalCenter(makeProcess: { process }, signaller: ProcessGroupSignaller(
            signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in }))
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults, terminalCenter: center)
        vm.asks.hasHookState = { _ in true }
        vm.asks.refreshStates = { true }
        vm.asks.holdSleep = { _ in try? await parkUntilTaskCancelled() }

        let folderPath = folder.path
        (project, session) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d, folder: folderPath)
            return (project, try TerminalSessionQueries.create(
                d, .init(projectID: project, kind: .shell, title: "zsh", folderPath: folderPath)))
        }
        center.start(session, fresh: true)

        listener = FakeStreamDeckKeyListener()
        keys = StreamDeckKeyStore(defaults: defaults, keychain: FakeStreamDeckKeychain(), listener: listener) { _ in }
        keys.turnOn()
        mac = FakeMac()
        mac.workbenches = vm
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
    }

    override func tearDown() async throws {
        vm.asks.stop()
        defaults.removePersistentDomain(forName: suite)
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    /// An open ask of the running session; Quick unless said otherwise.
    private func fileAsk(
        kind: String = "question",
        payload: String = payload,
        level: String = "quick",
        origin: String = "agent",
        docPath: String = ""
    ) async throws -> Int64 {
        let (project, sessionID) = (project, session.id)
        return try await pool.write { d in
            let id = try TestDatabase.insertOwnerAsk(
                d, projectID: project, sessionID: sessionID, kind: kind, payload: payload, docPath: docPath)
            try d.execute(sql: "UPDATE owner_asks SET level = ?, origin = ? WHERE id = ?", arguments: [level, origin, id])
            return id
        }
    }

    /// Every column of the ask's row.
    private func row(_ ask: Int64) async throws -> [String: DatabaseValue] {
        try await pool.read { d in
            let row = try XCTUnwrap(Row.fetchOne(d, sql: "SELECT * FROM owner_asks WHERE id = ?", arguments: [ask]))
            return Dictionary(uniqueKeysWithValues: row.map { ($0.0, $0.1) })
        }
    }

    private func storedLabels(_ ask: Int64) async throws -> [String]? {
        let stored = try await row(ask)
        guard stored["status"] == "answered".databaseValue else { return nil }
        return try OwnerAskAnswer.decode(XCTUnwrap(stored["answer"].flatMap(String.fromDatabaseValue))).answers.first?.labels
    }

    private struct Key {
        let id: String
        let bytes: Data
    }

    private func currentKey() throws -> Key {
        Key(id: try XCTUnwrap(keys.keyID), bytes: try XCTUnwrap(try keys.key()))
    }

    /// A press as the plugin signs it. `label` nil signs the stored label of `option`.
    private func press(
        _ ask: Int64,
        option: Int = 0,
        label: String? = nil,
        questionID: String = "q1",
        v: Int = 1,
        age: Int64 = 0,
        at: Int64? = nil,
        nonce: String = UUID().uuidString.lowercased(),
        key: Key? = nil
    ) throws -> StreamDeckMessage {
        let key = try key ?? currentKey()
        let at = at ?? Int64(mac.now.timeIntervalSince1970) - age
        let label = label ?? (Self.labels.indices.contains(option) ? Self.labels[option] : "")
        return StreamDeckMessage(v: v, key: key.id, ask: ask, project: project, option: option, nonce: nonce, at: at, mac: "")
            .signed(key: key.bytes, questionID: questionID, label: label)
    }

    /// `raw` is refused as `expected`: `ask`'s row stays as it is, nothing is
    /// typed, and one log line names the reason and the ask pressed (`logged`;
    /// nil = the message did not parse), with no text of the ask, no key ever
    /// made (a deleted one included) and no MAC.
    private func assertRefused(
        _ raw: String,
        _ expected: StreamDeckAnswerReceiver.Refusal,
        ask: Int64,
        logged: Int64?,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let before = try await row(ask)
        let typedBefore = process.inputs
        mac.log = []
        let refusal = await receiver.receive(raw)
        XCTAssertEqual(refusal, expected, name, file: file, line: line)
        let after = try await row(ask)
        XCTAssertEqual(after, before, "\(name): the ask changed", file: file, line: line)
        XCTAssertEqual(process.inputs, typedBefore, "\(name): something was typed", file: file, line: line)
        XCTAssertEqual(mac.log.count, 1, "\(name): \(mac.log)", file: file, line: line)
        let logLine = mac.log.first ?? ""
        XCTAssertTrue(logLine.contains(expected.rawValue), "\(name): \(logLine)", file: file, line: line)
        XCTAssertEqual(logLine.contains("#"), logged != nil, "\(name): \(logLine)", file: file, line: line)
        if let logged { XCTAssertTrue(logLine.contains("ask #\(logged) "), "\(name): \(logLine)", file: file, line: line) }
        let keyTexts = try listener.lines().map(\.key)
        XCTAssertFalse(keyTexts.isEmpty, "\(name): no key to look for", file: file, line: line)
        let mac = StreamDeckMessage.parse(raw).map { [$0.mac] } ?? []
        for text in [Self.question] + Self.labels + keyTexts + mac {
            XCTAssertFalse(logLine.contains(text), "\(name): \(logLine)", file: file, line: line)
        }
    }

    private func assertRefused(
        _ message: StreamDeckMessage,
        _ expected: StreamDeckAnswerReceiver.Refusal,
        row: Int64? = nil,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        try await assertRefused(
            try message.json(), expected, ask: row ?? message.ask, logged: message.ask, name, file: file, line: line)
    }

    private func assertAccepted(
        _ message: StreamDeckMessage,
        stores label: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        mac.log = []
        let refusal = await receiver.receive(try message.json())
        XCTAssertNil(refusal, file: file, line: line)
        let stored = try await storedLabels(message.ask)
        XCTAssertEqual(stored, [label], file: file, line: line)
        XCTAssertEqual(mac.log, [], file: file, line: line)
    }

    // MARK: - AGENT-07

    func testAgent07_SwitchOffWritesNothing() async throws {
        let ask = try await fileAsk()
        let signed = try press(ask)
        let oldKey = try currentKey()

        // Turned off while the press waits for the ask's read.
        mac.beforeAskRead = { [keys] in keys?.turnOff() }
        try await assertRefused(signed, .off, "off during the read")
        mac.beforeAskRead = nil
        try await assertRefused(signed, .off, "off after signing")
        try await assertRefused("garbage", .off, ask: ask, logged: nil, "off, unreadable")

        keys.turnOn()
        try await assertRefused(try press(ask, key: oldKey), .otherKey, "off and on, the old key")

        let never = "\(suite)-never"
        let empty = try XCTUnwrap(UserDefaults(suiteName: never))
        defer { empty.removePersistentDomain(forName: never) }
        receiver = StreamDeckAnswerReceiver(
            keys: StreamDeckKeyStore(defaults: empty, keychain: FakeStreamDeckKeychain(), listener: listener) { _ in },
            environment: mac.environment)
        try await assertRefused(signed, .off, "never on")
    }

    func testAgent07_BadMACWritesNothing() async throws {
        let ask = try await fileAsk()
        let other = try await fileAsk()
        let keyID = try currentKey().id
        let good = try press(ask)
        func changed(ask: Int64? = nil, project: Int64? = nil, option: Int? = nil) -> StreamDeckMessage {
            StreamDeckMessage(
                v: good.v, key: good.key, ask: ask ?? good.ask, project: project ?? good.project, option: option ?? good.option,
                nonce: good.nonce, at: good.at, mac: good.mac)
        }
        let cases: [(String, StreamDeckMessage)] = [
            ("another key", try press(ask, key: Key(id: keyID, bytes: Data(0..<32)))),
            ("the option changed", changed(option: 1)),
            ("the ask changed", changed(ask: other)),
            ("another label", try press(ask, label: Self.labels[1])),
            ("another question id", try press(ask, questionID: "q2"))
        ]
        for (name, message) in cases {
            try await assertRefused(message, .badMAC, name)
        }
        // The ask is not in the project the message names: nothing to verify against.
        try await assertRefused(changed(project: project + 1), .askClosed, "the project changed")

        // A forged message does not use up the nonce of the real one.
        try await assertAccepted(good, stores: Self.labels[0])
    }

    /// The app started again: the id is the same and the key is new, so what
    /// the earlier key signed is not accepted.
    func testAgent07_AMessageSignedWithAnEarlierLaunchsKeyIsRefused() async throws {
        let ask = try await fileAsk()
        let earlier = try currentKey()
        let signed = try press(ask)

        keys = StreamDeckKeyStore(defaults: defaults, keychain: FakeStreamDeckKeychain(), listener: listener) { _ in }
        keys.start()
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
        XCTAssertEqual(keys.keyID, earlier.id)
        // Both launches' keys are looked for in the log.
        XCTAssertEqual(try listener.lines().map(\.key).count, 2)

        try await assertRefused(signed, .badMAC, "signed before the restart")
        try await assertRefused(try press(ask, key: earlier), .badMAC, "a new message under the earlier key")

        try await assertAccepted(try press(ask), stores: Self.labels[0])
    }

    func testAgent07_LockedScreenWritesNothing() async throws {
        let ask = try await fileAsk()
        mac.locked = true
        try await assertRefused(try press(ask), .locked, "locked before the press")

        mac.locked = false
        mac.beforeAskRead = { [mac] in mac.locked = true }
        try await assertRefused(try press(ask), .locked, "locked during the read")
    }

    func testAgent07_OldOrRepeatedPressWritesNothing() async throws {
        let ask = try await fileAsk()
        try await assertRefused(try press(ask, age: 5), .old, "5 s old")
        try await assertRefused(try press(ask, age: -2), .old, "2 s ahead")
        try await assertRefused(try press(ask, at: .min), .old, "the smallest time")
        try await assertRefused(try press(ask, at: .max), .old, "the largest time")
        // The limits themselves pass the time check, and stop at the next one.
        mac.locked = true
        try await assertRefused(try press(ask, age: 4), .locked, "4 s old")
        try await assertRefused(try press(ask, age: -1), .locked, "1 s ahead")
        mac.locked = false

        mac.beforeAskRead = { [mac] in mac.now += 2 }
        try await assertRefused(try press(ask, age: 3), .old, "too old after the read")
        mac.beforeAskRead = nil

        let good = try press(ask)
        mac.now += 3
        try await assertAccepted(good, stores: Self.labels[0])
        try await assertRefused(good, .repeated, "the same message twice")
        // The wall clock moved back: the press is young again, its nonce still known.
        mac.now -= 2
        mac.uptime += .seconds(29)
        try await assertRefused(good, .repeated, "after the clock moved back")
        // Forgotten after 30 s; the closed ask still refuses it.
        mac.uptime += .seconds(2)
        try await assertRefused(good, .askClosed, "after the nonce is forgotten")
    }

    /// Both copies pass the first nonce check before either has read the ask;
    /// the check after the read stops the second one. Nothing here depends on
    /// scheduling: the reads wait for both copies, and the first copy's write
    /// waits until the other is refused, so both read the ask while it is open.
    func testTwoCopiesTogetherAreOnePress() async throws {
        let ask = try await fileAsk()
        let raw = try press(ask).json()
        let receiver = try XCTUnwrap(receiver) // before the pool is held: nothing may leave from then on
        let (reads, writes) = (DispatchSemaphore(value: 0), DispatchSemaphore(value: 0))
        // A barrier holds every read of the pool; the writer's next block holds its writes.
        await withCheckedContinuation { held in
            pool.asyncBarrierWriteWithoutTransaction { _ in
                held.resume()
                reads.wait()
            }
        }
        pool.asyncWriteWithoutTransaction { _ in writes.wait() }
        var passed = 0
        mac.beforeAskRead = {
            passed += 1
            if passed == 2 { reads.signal() }
        }
        // With both reads under way, the lock is asked again only by a copy on
        // its way to write. A second one would queue behind the first's held
        // write and neither would return, so it lets the writes go: the test
        // then fails instead of hanging.
        var writing = 0
        mac.onLockCheck = {
            guard passed == 2 else { return }
            writing += 1
            if writing == 2 { writes.signal() }
        }
        @MainActor @Sendable func copy() async -> StreamDeckAnswerReceiver.Refusal? {
            let refusal = await receiver.receive(raw)
            // A copy that stopped too early never leaves the other one waiting.
            reads.signal()
            writes.signal()
            return refusal
        }
        async let first = copy()
        async let second = copy()
        let results = await [first, second]
        XCTAssertEqual(passed, 2, "both copies passed the first nonce check")
        XCTAssertEqual(results.filter { $0 == nil }.count, 1, "\(results)")
        XCTAssertEqual(results.compactMap { $0 }, [.repeated])
        XCTAssertEqual(process.inputs.count, 2, "one paste and its Return")
        let stored = try await storedLabels(ask)
        XCTAssertEqual(stored, [Self.labels[0]])
    }

    func testAgent07_FullAskWritesNothing() async throws {
        let cases: [(String, Int64)] = [
            ("a Full question", try await fileAsk(level: "full")),
            ("a multi question", try await fileAsk(
                payload: Self.payload.replacingOccurrences(of: #""id":"q1","#, with: #""id":"q1","multi":true,"#))),
            ("a review", try await fileAsk(kind: "review", docPath: "docs/spec.md")),
            ("a check", try await fileAsk(kind: "check", payload: #"{"checklist":[{"id":"1","text":"Launch"}]}"#)),
            ("a folder ask", try await fileAsk(
                kind: "folder", payload: #"{"path":"/tmp/acme","repo_root":"","touches":1,"why":"tests"}"#)),
            ("no options", try await fileAsk(
                payload: #"{"questions":[{"id":"q1","question":"Paint the fence?","options":[]}]}"#, origin: "chat"))
        ]
        for (name, ask) in cases {
            try await assertRefused(try press(ask), .notQuick, name)
        }

        // A permission request is no ask: its number names none, and it still waits.
        let permission: Int64 = 9_000
        let (sessionID, project) = (session.id, project)
        try await pool.write { d in
            try d.execute(
                sql: """
                    INSERT INTO permission_requests (id, terminal_session_id, workbench_id, status, created_at)
                    VALUES (?, ?, ?, 'pending', '2026-01-01T00:00:00Z')
                    """,
                arguments: [permission, sessionID, project])
        }
        try await assertRefused(try press(permission), .askClosed, row: cases[0].1, "a permission request")
        let status = try await pool.read {
            try String.fetchOne($0, sql: "SELECT status FROM permission_requests WHERE id = ?", arguments: [permission])
        }
        XCTAssertEqual(status, "pending")
    }

    // MARK: - Other refusals

    func testUnreadableMessagesWriteNothing() async throws {
        let ask = try await fileAsk()
        try await assertRefused(try press(ask, v: 2), .unreadable, "v 2")
        try await assertRefused("garbage", .unreadable, ask: ask, logged: nil, "garbage")
        let good = try press(ask).json()
        let long = good + String(repeating: " ", count: 4097 - good.utf8.count)
        try await assertRefused(long, .unreadable, ask: ask, logged: nil, "4097 bytes")
        for option in [-1, Self.labels.count, .min, .max] {
            try await assertRefused(try press(ask, option: option), .badOption, "option \(option)")
        }
    }

    func testNoWorkspaceYetWritesNothing() async throws {
        let ask = try await fileAsk()
        mac.workbenches = nil
        try await assertRefused(try press(ask), .notOpenYet)
    }

    /// The id is saved, but this launch has made no key.
    func testOnWithNoKeyInMemoryIsKeyUnreadable() async throws {
        let ask = try await fileAsk()
        let signed = try press(ask)
        receiver = StreamDeckAnswerReceiver(
            keys: StreamDeckKeyStore(defaults: defaults, keychain: FakeStreamDeckKeychain(), listener: listener) { _ in },
            environment: mac.environment)
        try await assertRefused(signed, .keyUnreadable)
        XCTAssertTrue(mac.log.first?.contains("missing") == true, "\(mac.log)")
    }

    /// The switch in Settings turns on the store the receiver asks: a press
    /// signed with the key the plugin was given then is accepted.
    func testTheOneStoreServesTheReceiverAndTheSwitch() async throws {
        let ask = try await fileAsk()
        let model = StreamDeckSwitch(keys: keys, fileExists: { _ in true }, readFile: { _ in nil })
        model.set(false)
        model.set(true)
        let given = try XCTUnwrap(try listener.lines().last)
        let key = Key(id: given.id, bytes: try XCTUnwrap(CompanyBundle.decodeBase64URL(given.key)))
        try await assertAccepted(try press(ask, key: key), stores: Self.labels[0])
    }

    /// A failed read is its own refusal, never "closed"; the broken row's text
    /// stays out of the log.
    func testAFailedAskReadWritesNothing() async throws {
        let ask = try await fileAsk(payload: #"{"questions":[{"question":"Paint the fence?","options":[{"label":"Zebra"}]}]}"#)
        try await assertRefused(try press(ask), .readFailed)
    }

    func testAnAskClosedFirstKeepsItsAnswer() async throws {
        let ask = try await fileAsk()
        await vm.asks.load(projectID: project)
        let signed = try press(ask)
        let answer = #"{"answers":[{"id":"q1","labels":["Quokka"]}]}"#
        try await pool.write { d in
            try d.execute(
                sql: "UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = '2026-01-01T00:00:00Z' WHERE id = ?",
                arguments: [answer, ask])
        }
        XCTAssertEqual(vm.asks.openAsks[project]?.map(\.id), [ask], "the list on screen still shows it open")
        try await assertRefused(signed, .askClosed)
        let stored = try await storedLabels(ask)
        XCTAssertEqual(stored, ["Quokka"])
    }

    // MARK: - Answers

    /// The card draws the recommended option first; the press counts in the
    /// stored order.
    func testTheOptionIndexIsTheStoredOrder() async throws {
        let payload = #"{"questions":[{"id":"q1","question":"Go?","options":[{"label":"No"},{"label":"Yes","recommended":true}]}]}"#
        let ask = try await fileAsk(payload: payload)
        let shown = try await vm.asks.storedAsk(askID: ask, projectID: project)
        XCTAssertEqual(OwnerAskQuickRow(ask: try XCTUnwrap(shown))?.choices.map(\.label), ["Yes", "No"])
        try await assertAccepted(try press(ask, option: 1, label: "Yes"), stores: "Yes")
    }

    /// PROJ-12: a press is the card's tap — the same stored answer, the same
    /// delivery, the same bytes typed.
    func testProj12_DeckPressStoresTheCardsAnswerAndDelivery() async throws {
        let (tapped, pressed) = (try await fileAsk(), try await fileAsk())
        let card = try await vm.asks.storedAsk(askID: tapped, projectID: project)
        let ask = try XCTUnwrap(card)
        let result = await vm.answerQuick(ask, with: try XCTUnwrap(OwnerAskQuickRow(ask: ask)).answer(picking: Self.labels[1]))
        XCTAssertEqual(result, .delivered(.submitted))
        let tappedBytes = process.inputs
        XCTAssertEqual(tappedBytes.count, 2, "one paste and its Return")

        // Stored before the line is typed.
        var statusWhenTyped: String?
        process.host.onRequest = { [pool] in
            statusWhenTyped = try? pool?.read {
                try String.fetchOne($0, sql: "SELECT status FROM owner_asks WHERE id = ?", arguments: [pressed])
            }
        }
        try await assertAccepted(try press(pressed, option: 1), stores: Self.labels[1])
        XCTAssertEqual(statusWhenTyped, "answered")

        let (tappedRow, pressedRow) = (try await row(tapped), try await row(pressed))
        XCTAssertEqual(pressedRow["answer"], tappedRow["answer"])
        XCTAssertEqual(pressedRow["status"], tappedRow["status"])
        XCTAssertEqual(vm.asks.answerNotices[pressed]?.text, vm.asks.answerNotices[tapped]?.text)
        let expected = try XCTUnwrap(String(bytes: tappedBytes[0], encoding: .utf8))
            .replacingOccurrences(of: "#\(tapped) ", with: "#\(pressed) ")
            .replacingOccurrences(of: "get_ask \(tapped) ", with: "get_ask \(pressed) ")
        XCTAssertEqual(process.inputs.dropFirst(2).map { String(bytes: $0, encoding: .utf8) }, [expected, "\r"])
    }

    func testTwoPressesWriteOnce() async throws {
        let ask = try await fileAsk()
        let messages = [try press(ask, option: 0).json(), try press(ask, option: 1).json()]
        async let first = receiver.receive(messages[0])
        async let second = receiver.receive(messages[1])
        let results = await [first, second]
        XCTAssertTrue(results.contains(nil), "\(results)")
        XCTAssertTrue(results.allSatisfy { $0 == nil || $0 == .askClosed }, "\(results)")
        XCTAssertEqual(process.inputs.count, 2, "one paste and its Return")
        let stored = try await storedLabels(ask)
        // Both may reach `answerQuick`, which lets one through.
        let handedOn = zip(Self.labels, results).filter { $0.1 == nil }.map { [$0.0] }
        XCTAssertTrue(handedOn.contains(try XCTUnwrap(stored)), "\(results)")
    }

    // MARK: - Shared with the plugin, and the app's wiring

    func testLimitsAndNameMatchTheSharedFixture() throws {
        struct Fixture: Decodable {
            struct Limits: Decodable {
                let maxAge: TimeInterval
                let maxAhead: TimeInterval

                private enum CodingKeys: String, CodingKey {
                    case maxAge = "app_max_age_s"
                    case maxAhead = "app_max_ahead_s"
                }
            }

            let notification: String
            let limits: Limits
        }
        let url = Self.desktop.deletingLastPathComponent().appendingPathComponent("streamdeck/testdata/answer-mac.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        XCTAssertEqual(StreamDeckAnswerReceiver.notificationName.rawValue, fixture.notification)
        XCTAssertEqual(StreamDeckAnswerReceiver.maxAge, fixture.limits.maxAge)
        XCTAssertEqual(StreamDeckAnswerReceiver.maxAhead, fixture.limits.maxAhead)
    }

    /// A duplicate instance returns before the statement, so two running
    /// copies never both answer.
    func testOnlyTheSurvivingInstanceObserves() throws {
        let app = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/App/WatchtowerApp.swift"), encoding: .utf8)
        let statement = "StreamDeckAnswerReceiver.observe("
        XCTAssertEqual(app.components(separatedBy: statement).count, 2, "observed once")
        let observed = try XCTUnwrap(app.range(of: statement))
        let exit = try XCTUnwrap(app.range(of: "deadline: .now() + Self.duplicateGraceWindow) { exit(0) }"))
        let duplicateReturn = try XCTUnwrap(app.range(of: "return\n", range: exit.upperBound..<app.endIndex))
        XCTAssertGreaterThan(observed.lowerBound, duplicateReturn.upperBound)
    }

    /// The running app asks the real clock, lock, workspace and key: the
    /// other tests replace all of them, so only the text can show it.
    func testTheRunningAppUsesTheRealSurroundings() throws {
        let app = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/App/WatchtowerApp.swift"), encoding: .utf8)
        XCTAssertTrue(app.contains(
            "        StreamDeckKeyStore.live.start()\n        StreamDeckAnswerReceiver.observe(.live())\n"))
        let source = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/Services/StreamDeckAnswerReceiver.swift"), encoding: .utf8)
        let start = try XCTUnwrap(source.range(of: "static func live() -> StreamDeckAnswerReceiver {"))
        let end = try XCTUnwrap(source.range(of: "\n    }\n", range: start.upperBound..<source.endIndex))
        let live = source[start.upperBound..<end.lowerBound]
        for wiring in [
            "keys: StreamDeckKeyStore.live",
            "now: { Date() },",
            "uptime: { ContinuousClock.now - start },",
            "isLocked: OwnerPresenceCenter.sessionScreenIsLocked,",
            "workbenches: { NotificationDelegate.sharedAppState?.workbenchesViewModel },"
        ] {
            XCTAssertTrue(live.contains(wiring), wiring)
        }
    }

    /// The key goes only through the real check, from the one store the receiver, the launch and Settings share.
    func testTheRunningAppGivesTheKeyThroughTheRealCheck() throws {
        let source = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/WatchtowerCore/Services/StreamDeckKeyStore.swift"),
            encoding: .utf8)
        let start = try XCTUnwrap(source.range(of: "package static let live: StreamDeckKeyStore = {"))
        let end = try XCTUnwrap(source.range(of: "\n    }()\n", range: start.upperBound..<source.endIndex))
        let live = source[start.upperBound..<end.lowerBound]
        for wiring in [
            "listener: StreamDeckKeySocket(",
            "path: StreamDeckKeySocket.defaultPath, check: { StreamDeckPeerCheck.live($0) }, log: log)"
        ] {
            XCTAssertTrue(live.contains(wiring), wiring)
        }
        let section = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/Views/Settings/StreamDeckSection.swift"),
            encoding: .utf8)
        XCTAssertTrue(section.contains("    static let live = StreamDeckSwitch(keys: StreamDeckKeyStore.live)\n"))
    }

    private static let desktop = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent()
}
