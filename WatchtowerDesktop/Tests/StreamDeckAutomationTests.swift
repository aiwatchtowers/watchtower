import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// An automation started from the owner's Stream Deck, from the message to the
/// quick run (spec 2026-12-27 Stream Deck workbench screens §5). The clock, the
/// lock, the keychain, the CLI and the start form are the test's; `receive` is
/// called directly, so nothing goes on the distributed bus.
@MainActor
final class StreamDeckAutomationTests: XCTestCase {
    private typealias Refusal = StreamDeckAnswerReceiver.Refusal

    /// The shown label, which no log line may carry.
    nonisolated private static let name = "Nightly check"
    nonisolated private static let inputs =
        #"[{"key":"days","label":"Days back","type":"number","default":7,"min":1,"max":90}]"#
    nonisolated private static let asksFirst = #"{"button":{"label":"Check now","confirm":true}}"#

    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var defaults: UserDefaults!
    private var keychain: FakeStreamDeckKeychain!
    private var keys: StreamDeckKeyStore!
    private var runner: FakeCLIRunner!
    private var form: FakeStartForm!
    private var center: QuickRunCenter!
    private var receiver: StreamDeckAnswerReceiver!
    private var mac = FakeMac()

    /// The receiver's surroundings.
    @MainActor
    private final class FakeMac {
        var now = Date(timeIntervalSince1970: 1_700_000_000)
        var uptime = Duration.seconds(1_000)
        var locked = false
        /// Nil until the workspace is open.
        var quickRun: QuickRunCenter?
        /// Runs between the first checks and the automation's read.
        var beforeRead: (() -> Void)?
        var replies: [String] = []
        var onReply: ((String) -> Void)?
        var log: [String] = []

        /// An automation needs no workbenches: there are none here.
        var environment: StreamDeckAnswerReceiver.Environment {
            .init(
                now: { self.now },
                uptime: { self.uptime },
                isLocked: { self.locked },
                workbenches: { nil },
                threadCenter: { nil },
                commitText: {},
                isComposing: { false },
                quickRun: {
                    self.beforeRead?()
                    return self.quickRun
                },
                reply: {
                    self.replies.append($0)
                    self.onReply?($0)
                },
                log: { self.log.append($0) })
        }
    }

    /// The start form without a window: it is up while `onPresent` runs, and
    /// returning from it closes the form (Cancel when nothing was submitted).
    @MainActor
    private final class FakeStartForm: StartFormPresenting {
        typealias Submit = @MainActor ([String: StartFormValue]) async -> String?

        private(set) var presented: [Int64] = []
        private(set) var broughtForward = 0
        var onPresent: (StartFormModel, @escaping Submit) async -> Void = { _, _ in }

        func present(_ model: StartFormModel, submit: @escaping Submit) async {
            presented.append(model.subject.id)
            await onPresent(model, submit)
        }

        func bringForward() { broughtForward += 1 }
        func dismiss() {}
    }

    /// What a real runner logs.
    private final class RunnerLog: @unchecked Sendable {
        private let lock = NSLock()
        private var lines: [String] = []
        func add(_ line: String) { lock.withLock { lines.append(line) } }
        func take() -> [String] {
            lock.withLock {
                defer { lines = [] }
                return lines
            }
        }
    }

    private final class SilentNotifier: AutomationRunNotifying {
        func runFinished(
            name: String, status: AutomationRunStatus, summary: String, error: String, automationID: Int64, runID: Int64
        ) {}
        func automationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?) {}
        func automationsFailed(count: Int) {}
        func automationsDisabled(count: Int) {}
    }

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckAutomationTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        runner = FakeCLIRunner(stdout: Data(#"{"run_id":1,"coalesced":false,"daemon_running":true}"#.utf8))
        form = FakeStartForm()
        keychain = FakeStreamDeckKeychain()
        keys = StreamDeckKeyStore(defaults: defaults, keychain: keychain) { _ in }
        try keys.turnOn()
        mac = FakeMac()
        useQuickRun(over: runner)
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
        // The app has run for a while; the relaunch has tests of its own.
        mac.uptime += .seconds(60)
    }

    private func useQuickRun(over runner: any CLIRunnerProtocol) {
        let cli = AutomationsCLI(runner: runner)
        let automations = AutomationsViewModel(dbPool: pool, cli: cli) { _ in }
        automations.launcher = AutomationRunLauncher(cli: cli, presenter: form)
        center = QuickRunCenter(dbPool: pool, viewModel: automations, notifier: SilentNotifier())
        mac.quickRun = center
    }

    override func tearDown() async throws {
        defaults?.removePersistentDomain(forName: suite)
        if !path.isEmpty { TestDatabase.cleanup(path: path) }
    }

    // MARK: - Helpers

    private struct Key {
        let id: String
        let bytes: Data
    }

    private func currentKey() throws -> Key {
        Key(id: try XCTUnwrap(keys.keyID), bytes: try XCTUnwrap(try keys.key()))
    }

    /// A confirmed, enabled automation of the owner, unless said otherwise.
    private func insert(
        slug: String = "nightly-check",
        triggerKind: String = "manual",
        triggerSpec: String = #"{"manual":true}"#,
        approvalHash: String = "h1",
        confirmedHash: String = "h1",
        parseError: String = "",
        enabled: Bool = true,
        removedAt: String? = nil,
        inputs: String = "[]"
    ) async throws -> Int64 {
        try await pool.write { d in
            let id = try TestDatabase.insertAutomation(
                d, slug: slug, name: Self.name, triggerKind: triggerKind, triggerSpec: triggerSpec,
                approvalHash: approvalHash, confirmedHash: confirmedHash, parseError: parseError, enabled: enabled,
                removedAt: removedAt)
            try d.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?", arguments: [inputs, id])
            return id
        }
    }

    private func execute(_ sql: String, _ arguments: StatementArguments = []) async throws {
        try await pool.write { try $0.execute(sql: sql, arguments: arguments) }
    }

    /// A press as the plugin signs it.
    private func press(
        _ automation: Int64,
        confirmed: Int = 0,
        label: String = name,
        hash: String = "h1",
        age: Int64 = 0,
        nonce: String = UUID().uuidString.lowercased(),
        key: Key? = nil,
        kind: String = "watchtower-deck-automation"
    ) throws -> StreamDeckAutomationMessage {
        let key = try key ?? currentKey()
        return StreamDeckAutomationMessage(
            v: 4, key: key.id, automation: automation, confirmed: confirmed, nonce: nonce,
            at: Int64(mac.now.timeIntervalSince1970) - age, mac: "")
            .signed(key: key.bytes, label: label, confirmedHash: hash, kind: kind)
    }

    private func runCount() async throws -> Int {
        try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM automation_runs") ?? -1 }
    }

    /// `message` is refused as `expected`: nothing starts, the plugin gets one
    /// answer, and the whole log is one line with the reason, the automation's
    /// id and at most `detail`. `cliCalls` is not 0 only when the CLI refused.
    private func assertRefused(
        _ message: StreamDeckAutomationMessage,
        _ expected: Refusal,
        detail: String? = nil,
        cliCalls: Int = 0,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let runsBefore = try await runCount()
        let callsBefore = runner.invocations.count
        let watchedBefore = center.watched
        mac.log = []
        mac.replies = []
        let refusal = await receiver.receive(try message.json())
        XCTAssertEqual(refusal, expected, name, file: file, line: line)
        XCTAssertEqual(runner.invocations.count - callsBefore, cliCalls, "\(name): CLI calls", file: file, line: line)
        XCTAssertEqual(center.watched, watchedBefore, "\(name): a run is watched", file: file, line: line)
        let runsAfter = try await runCount()
        XCTAssertEqual(runsAfter, runsBefore, "\(name): the app wrote a run", file: file, line: line)
        XCTAssertEqual(mac.replies, ["\(message.nonce):refused"], name, file: file, line: line)
        let suffix = detail.map { " (\($0))" } ?? ""
        XCTAssertEqual(
            mac.log,
            ["StreamDeckAnswer: press on automation #\(message.automation) refused: \(expected.rawValue)\(suffix)"],
            name, file: file, line: line)
    }

    /// `message` starts its automation without a form: one CLI call, no answer
    /// (the plugin sees the run) and no log line.
    private func assertStarted(
        _ message: StreamDeckAutomationMessage,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let before = runner.invocations
        mac.log = []
        mac.replies = []
        let refusal = await receiver.receive(try message.json())
        XCTAssertNil(refusal, name, file: file, line: line)
        XCTAssertEqual(
            runner.invocations, before + [["automations", "run", String(message.automation), "--json"]],
            name, file: file, line: line)
        XCTAssertEqual(mac.replies, [], name, file: file, line: line)
        XCTAssertEqual(mac.log, [], name, file: file, line: line)
    }

    // MARK: - AUTO-09, AGENT-07

    func testAuto09_DeckPressOnlyQueues() async throws {
        let id = try await insert()
        try await assertStarted(try press(id))
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        let runs = try await runCount()
        XCTAssertEqual(runs, 0, "only the CLI writes a run")
        XCTAssertEqual(center.watched, [1: .init(automationID: id, name: Self.name, origin: .deck)])
    }

    func testAgent07_AutomationBadMACStartsNothing() async throws {
        let id = try await insert()
        let other = try await insert(slug: "other-check")
        let good = try press(id)
        func changed(automation: Int64? = nil, confirmed: Int? = nil) -> StreamDeckAutomationMessage {
            StreamDeckAutomationMessage(
                v: good.v, key: good.key, automation: automation ?? good.automation,
                confirmed: confirmed ?? good.confirmed, nonce: good.nonce, at: good.at, mac: good.mac)
        }
        let cases: [(String, StreamDeckAutomationMessage)] = [
            ("another key", try press(id, key: Key(id: good.key, bytes: Data(0..<32)))),
            ("another label", try press(id, label: "Weekly check")),
            ("another recipe", try press(id, hash: "h2")),
            ("the automation changed", changed(automation: other)),
            ("confirmed changed", changed(confirmed: 1)),
            ("a MAC of an answer", try press(id, kind: "watchtower-deck-answer")),
            ("a MAC of a permission", try press(id, kind: "watchtower-deck-permission"))
        ]
        for (name, message) in cases {
            try await assertRefused(message, .badMAC, name)
        }
        // A forged message does not use up the nonce of the real one.
        try await assertStarted(good)
    }

    func testAgent07_AutomationSwitchOffLockedOldOrRepeatedStartsNothing() async throws {
        let id = try await insert()
        try await assertRefused(try press(id, age: 5), .old, "5 s old")
        try await assertRefused(try press(id, age: -2), .old, "2 s ahead")
        mac.locked = true
        try await assertRefused(try press(id, age: 4), .locked, "locked, and 4 s is not too old")
        mac.locked = false

        let good = try press(id)
        try await assertStarted(good)
        try await assertRefused(good, .repeated, "the same message twice")
        try await assertStarted(try press(id), "a new press")

        let oldKey = try currentKey()
        keys.turnOff()
        try await assertRefused(try press(id, key: oldKey), .off, "off")
        try keys.turnOn()
        try await assertRefused(try press(id, key: oldKey), .otherKey, "off and on, the old key")
    }

    func testAgent07_AutomationUnconfirmedOrDisabledStartsNothing() async throws {
        let cases: [(name: String, id: Int64, hash: String)] = [
            ("not confirmed", try await insert(slug: "a", confirmedHash: ""), ""),
            ("the approved text changed", try await insert(slug: "b", approvalHash: "h2"), "h1"),
            ("disabled", try await insert(slug: "c", enabled: false), "h1"),
            ("removed", try await insert(slug: "d", removedAt: "2026-10-01T09:00:00Z"), "h1"),
            ("does not parse", try await insert(slug: "e", parseError: "line 1: bad"), "h1")
        ]
        for item in cases {
            try await assertRefused(try press(item.id, confirmed: 1, hash: item.hash), .notRunnable, item.name)
        }
    }

    func testAgent07_AutomationAskFirstNeedsTheSecondPress() async throws {
        let id = try await insert(triggerKind: "button", triggerSpec: Self.asksFirst)
        try await assertRefused(try press(id, confirmed: 0, label: "Check now"), .needsConfirm)
        XCTAssertNil(center.pendingConfirm, "the deck asks, not the Mac")
        try await assertStarted(try press(id, confirmed: 1, label: "Check now"))
    }

    // MARK: - Refusals

    func testARecipeEditedDisabledOrDeletedAfterThePress() async throws {
        let id = try await insert()
        let signed = try press(id)
        try await execute("UPDATE automations SET approval_hash = 'h2', confirmed_hash = 'h2'")
        try await assertRefused(signed, .badMAC, "edited and confirmed again")
        try await execute("UPDATE automations SET approval_hash = 'h1', confirmed_hash = 'h1', name = 'Weekly check'")
        try await assertRefused(signed, .badMAC, "renamed")
        try await execute("UPDATE automations SET name = ?, enabled = 0", [Self.name])
        try await assertRefused(signed, .notRunnable, "disabled")
        try await execute("DELETE FROM automations")
        try await assertRefused(signed, .automationGone, "deleted")
    }

    func testABuiltInAndASyncOneAreRefused() async throws {
        let builtIn = try await insert(slug: "built-in")
        try await execute("UPDATE automations SET origin = 'builtin', builtin_id = slug, path = 'builtin:built-in'")
        try await assertRefused(try press(builtIn), .automationGone, "built-in")
        try await execute("UPDATE automations SET enabled = 0")
        try await assertRefused(try press(builtIn), .automationGone, "built-in and disabled")

        let sync = try await insert(slug: "sync", triggerKind: "sync", triggerSpec: #"{"sync":"nightly_check"}"#)
        try await assertRefused(try press(sync), .notRunnable, "sync")
    }

    func testAnActiveRunStartsNoSecondOne() async throws {
        let id = try await insert()
        let runs = [
            (trigger: "manual", status: "queued"), ("schedule", "running"), ("manual", "waiting"), ("dry_run", "running")
        ]
        for (trigger, status) in runs {
            try await execute("DELETE FROM automation_runs")
            try await pool.write { d in
                try TestDatabase.insertAutomationRun(
                    d, automationID: id, trigger: trigger, status: status,
                    waitingReason: status == "waiting" ? "approval" : "")
                // A newer one that ended does not hide it.
                try TestDatabase.insertAutomationRun(d, automationID: id, status: "failed")
            }
            try await assertRefused(try press(id), .alreadyRunning, "\(trigger), \(status)")
        }
        try await execute("DELETE FROM automation_runs WHERE status != 'failed'")
        try await assertStarted(try press(id), "only an ended run")
    }

    /// The first checks passed; the Mac changes while the automation is read.
    func testSwitchAgeAndLockAreCheckedAgainAfterTheRead() async throws {
        let id = try await insert()
        mac.beforeRead = { [mac] in mac.now += 2 }
        try await assertRefused(try press(id, age: 3), .old, "too old after the read")
        mac.beforeRead = { [mac] in mac.locked = true }
        try await assertRefused(try press(id), .locked, "locked during the read")
        mac.locked = false
        mac.beforeRead = { [keys] in keys?.turnOff() }
        try await assertRefused(try press(id), .off, "off during the read")
        try keys.turnOn()
        mac.beforeRead = { [keys] in
            keys?.turnOff()
            do { try keys?.turnOn() } catch { XCTFail("\(error)") }
        }
        try await assertRefused(try press(id), .badMAC, "a new key during the read")
    }

    /// The owner pressed Always Allow, or the keychain is locked: each is a
    /// refusal like any other.
    func testAnOpenedOrUnreadableKeyStartsNothing() async throws {
        let id = try await insert()
        let signed = try press(id)
        keychain.listError = .keychain(status: -25_308)
        try await assertRefused(signed, .keyUnreadable, detail: "keychain(status: -25308)", "a locked keychain")
        keychain.listError = nil
        keychain.openToOthers(account: signed.key)
        try await assertRefused(signed, .keyUnreadable, detail: "replaced", "an opened key")
        try await assertRefused(signed, .otherKey, "the same message again")
        try await assertStarted(try press(id), "under the new key")
    }

    /// A copy arrives while the first one is being read: one start, one refusal.
    func testACopyDuringTheReadStartsNothingMore() async throws {
        let id = try await insert()
        let raw = try press(id).json()
        var copy: Task<Refusal?, Never>?
        mac.beforeRead = { [mac, receiver] in
            mac.beforeRead = nil
            copy = Task { await receiver?.receive(raw) }
        }
        let first = await receiver.receive(raw)
        let second = await copy?.value
        XCTAssertEqual([first, second].compactMap { $0 }, [.repeated])
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        XCTAssertEqual(mac.replies.count, 1)
    }

    /// The first press's CLI call has not returned, so no run is stored yet: a
    /// new press starts no second one. After it ends, either way, one may.
    func testASecondPressDuringTheCLICallIsRefused() async throws {
        let id = try await insert()
        let other = try await insert(slug: "other-check")
        let failure = CLIRunnerError.nonZeroExit(code: 1, stderr: "busy")
        for (error, expected) in [(nil, nil), (failure, Refusal.startFailed)] as [(CLIRunnerError?, Refusal?)] {
            let before = runner.invocations.count
            let (gate, open) = AsyncStream<Void>.makeStream()
            // The first call of this automation is held, whenever the other's
            // comes. A wrong second one must not hang.
            let mine = ["automations", "run", String(id), "--json"]
            let earlier = runner.invocations.count { $0 == mine }
            runner.onRun = { [runner] args in
                guard args == mine, runner?.invocations.count(where: { $0 == mine }) == earlier + 1 else { return }
                for await _ in gate {}
            }
            let raw = try press(id).json()
            let first = Task { await receiver.receive(raw) }
            await runner.untilInvocations(before + 1)

            try await assertRefused(try press(id), .alreadyRunning, "the first is on its way")
            try await assertRefused(try press(id), .alreadyRunning, "a refusal does not end the first")
            try await assertStarted(try press(other), "another automation")

            runner.shouldThrow = error
            open.finish()
            let refusal = await first.value
            XCTAssertEqual(refusal, expected)
            runner.shouldThrow = nil
            runner.onRun = nil
            try await assertStarted(try press(id), "after it ended")
        }
    }

    /// Used nonces are lost with the app, as for the other kinds: the age
    /// refuses the message then.
    func testAfterARelaunchTheSameMessageIsTooOld() async throws {
        let id = try await insert()
        let signed = try press(id)
        try await assertStarted(signed)
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
        mac.now += 5
        try await assertRefused(signed, .old)
    }

    /// Sooner than that, a press older than the second the app started in is
    /// refused: another copy of it may have started a run that ended since.
    func testRightAfterARelaunchAPressFromBeforeItIsTooOld() async throws {
        let id = try await insert()
        let signed = try press(id)
        try await assertStarted(signed)
        mac.now += 1.5
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
        try await assertRefused(signed, .old, "the same message, no run on record")
        let runs = try await runCount()
        XCTAssertEqual(runs, 0)
        try await assertStarted(try press(id), "the second the app started in")

        // Once the message is too old anyway, a clock set back does not block the deck.
        mac.uptime += StreamDeckAnswerReceiver.nonceMemory + .seconds(1)
        mac.now -= 3600
        try await assertStarted(try press(id), "the clock was set back")
    }

    // MARK: - The app's log

    /// The CLI's words can hold the automation's name. For a start from the
    /// deck the runner logs the id instead; the Mac's own ways keep them.
    func testTheRunnersLogOfADeckPressHasNoWordsOfTheCLI() async throws {
        let id = try await insert()
        let withForm = try await insert(slug: "with-form", inputs: Self.inputs)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("deck-log-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        addTeardownBlock { try FileManager.default.removeItem(at: folder) }
        let queued = #"{"run_id":1,"coalesced":false,"daemon_running":true}"#
        let lines = RunnerLog()
        func use(exit code: Int, saying words: String = "\(Self.name): busy") throws {
            let cli = folder.appendingPathComponent("cli-\(UUID().uuidString)")
            try "#!/bin/sh\nprintf '%s' '\(words)' >&2\necho '\(queued)'\nexit \(code)\n"
                .write(to: cli, atomically: true, encoding: .utf8)
            try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: cli.path)
            useQuickRun(over: ProcessCLIRunner(
                binaryPath: cli.path,
                logWarning: { lines.add("\(CLILog.label($0)): \($1)") },
                logFailure: { lines.add("\(CLILog.label($0)) \($1): \($2)") }))
        }
        form.onPresent = { model, submit in _ = await submit(model.payload()) }

        try use(exit: 1)
        let refusal = await receiver.receive(try press(id).json())
        XCTAssertEqual(refusal, .startFailed)
        XCTAssertEqual(lines.take(), ["automations run --json 1: automation #\(id), from the Stream Deck"])
        _ = await receiver.receive(try press(withForm).json())
        XCTAssertEqual(
            lines.take(), ["automations run --json --input 1: automation #\(withForm), from the Stream Deck"])
        center.reload()
        let row = try XCTUnwrap(center.rows.first { $0.id == id })
        _ = await center.activate(row, origin: .palette)
        XCTAssertEqual(lines.take(), ["automations run --json 1: \(Self.name): busy"])

        // A run the CLI took, with a warning.
        try use(exit: 0)
        let started = await receiver.receive(try press(id).json())
        XCTAssertNil(started)
        XCTAssertEqual(lines.take(), ["automations run --json: automation #\(id), from the Stream Deck"])

        // A run the CLI took without a word is no warning.
        try use(exit: 0, saying: "")
        let quiet = await receiver.receive(try press(try await insert(slug: "quiet")).json())
        XCTAssertNil(quiet)
        XCTAssertEqual(lines.take().filter { !$0.hasSuffix(": ") }, [])

        // No CLI to start: macOS's words hold its path.
        useQuickRun(over: ProcessCLIRunner(binaryPath: folder.path + "/gone") { lines.add("\($1): \($2)") })
        _ = await receiver.receive(try press(id).json())
        XCTAssertEqual(lines.take(), ["-1: automation #\(id), from the Stream Deck"])
    }

    func testNoWorkspaceAndAFailedRead() async throws {
        let id = try await insert()
        mac.quickRun = nil
        try await assertRefused(try press(id), .notOpenYet)
        mac.quickRun = center
        try await execute("ALTER TABLE automations RENAME TO automations_gone")
        try await assertRefused(try press(id), .readFailed, detail: "SQLite 1")
    }

    func testAnUnreadableFormAndACLIFailureAreRefused() async throws {
        let unreadable = try await insert(
            slug: "unreadable", triggerKind: "button", triggerSpec: Self.asksFirst, inputs: #"[{"key":"x"}]"#)
        try await assertRefused(
            try press(unreadable, label: "Check now"), .startFailed, detail: "FormUnreadable",
            "a form this build cannot read")
        XCTAssertEqual(form.presented, [])

        // Its stderr quotes the name, which the log must not.
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "cannot run: \(Self.name) is not confirmed")
        let plain = try await insert()
        try await assertRefused(
            try press(plain), .startFailed, detail: "CLIRunnerError exit 1", cliCalls: 1, "the CLI refuses")
        runner.shouldThrow = CLIRunnerError.binaryNotFound
        try await assertRefused(
            try press(plain), .startFailed, detail: "CLIRunnerError binaryNotFound", cliCalls: 1, "no CLI")
        runner.shouldThrow = CLIRunnerError.launchFailed(underlying: CocoaError(.fileNoSuchFile))
        try await assertRefused(
            try press(plain), .startFailed, detail: "CLIRunnerError launchFailed", cliCalls: 1, "no launch")
        runner.shouldThrow = DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: Self.name))
        try await assertRefused(
            try press(plain), .startFailed, detail: "DecodingError", cliCalls: 1, "an answer that does not decode")
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: Self.name)

        // Inside a form the form shows the error, and the answer stays.
        let withForm = try await insert(slug: "with-form", inputs: Self.inputs)
        var shown: String?
        form.onPresent = { model, submit in shown = await submit(model.payload()) }
        mac.replies = []
        mac.log = []
        let signed = try press(withForm)
        let refusal = await receiver.receive(try signed.json())
        XCTAssertNil(refusal)
        XCTAssertNotNil(shown)
        XCTAssertEqual(mac.replies, ["\(signed.nonce):opened"])
        XCTAssertEqual(mac.log, [])
    }

    /// Only a nonce of the plugin's own form is stored; anything else could be
    /// read as another press's answer, or be as long as a message.
    func testAMessageWithoutANonceGetsNoReply() async throws {
        let id = try await insert()
        let whole = try press(id).json()
        let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(whole.utf8)) as? [String: Any])
        let cut = try JSONSerialization.data(withJSONObject: fields.filter { $0.key != "nonce" })
        for raw in ["", "garbage", try XCTUnwrap(String(bytes: cut, encoding: .utf8))] {
            mac.log = []
            let refusal = await receiver.receive(raw)
            XCTAssertEqual(refusal, .unreadable, raw)
            XCTAssertEqual(mac.log, ["StreamDeckAnswer: press refused: unreadable"], raw)
        }

        mac.locked = true
        let uuid = UUID().uuidString.lowercased()
        let others = ["", "n", "\(uuid):opened", "\(uuid)\u{0}x", uuid.uppercased(), String(repeating: "a", count: 3000)]
        for nonce in others {
            let refusal = await receiver.receive(try press(id, nonce: nonce).json())
            XCTAssertEqual(refusal, .locked, nonce)
        }
        // The other kinds are never answered.
        let answer = #"{"v":1,"key":"k","ask":7,"project":3,"option":0,"nonce":"\#(uuid)","at":1700000000,"mac":"00"}"#
        let refusal = await receiver.receive(answer)
        XCTAssertEqual(refusal, .otherKey)
        XCTAssertEqual(mac.replies, [])
        XCTAssertEqual(runner.invocations, [])
    }

    // MARK: - The start form

    /// The form is the confirmation, so a recipe that asks first needs no
    /// second press.
    func testAFormIsAnsweredOpenedBeforeItShows() async throws {
        let id = try await insert(triggerKind: "button", triggerSpec: Self.asksFirst, inputs: Self.inputs)
        var events: [String] = []
        mac.onReply = { events.append($0) }
        form.onPresent = { _, _ in events.append("form") }
        let cancelled = try press(id, label: "Check now")
        var refusal = await receiver.receive(try cancelled.json())
        XCTAssertNil(refusal)
        XCTAssertEqual(events, ["\(cancelled.nonce):opened", "form"], "the cancel adds no answer")
        XCTAssertEqual(runner.invocations, [])
        XCTAssertEqual(center.watched, [:])
        XCTAssertEqual(mac.log, [])

        form.onPresent = { model, submit in _ = await submit(model.payload()) }
        let submitted = try press(id, label: "Check now")
        refusal = await receiver.receive(try submitted.json())
        XCTAssertNil(refusal)
        XCTAssertEqual(mac.replies, ["\(cancelled.nonce):opened", "\(submitted.nonce):opened"])
        XCTAssertEqual(
            runner.invocations, [["automations", "run", String(id), "--json", "--input", #"{"days":7}"#]])
        XCTAssertEqual(center.watched[1]?.origin, .deck)
    }

    func testAnotherOpenFormComesForward() async throws {
        let withForm = try await insert(slug: "with-form", inputs: Self.inputs)
        let plain = try await insert()
        let first = try press(withForm)
        let second = try press(plain)
        let third = try press(withForm)
        var refusals: [Refusal?] = []
        form.onPresent = { [receiver] _, _ in
            for message in [second, third] {
                refusals.append(await receiver?.receive((try? message.json()) ?? ""))
            }
        }
        let refusal = await receiver.receive(try first.json())
        XCTAssertNil(refusal)
        XCTAssertEqual(refusals, [nil, nil])
        XCTAssertEqual(mac.replies, [first, second, third].map { "\($0.nonce):opened" })
        XCTAssertEqual(form.presented, [withForm], "no second form")
        XCTAssertEqual(form.broughtForward, 2)
        XCTAssertEqual(runner.invocations, [])
        XCTAssertEqual(mac.log, [])

        // The closed form leaves the automation free.
        form.onPresent = { _, _ in }
        _ = await receiver.receive(try press(withForm).json())
        XCTAssertEqual(form.presented, [withForm, withForm])
        XCTAssertEqual(mac.log, [])
    }

    // MARK: - What the owner sees on the Mac

    /// The palette's "Run?" sheet and its error are not the deck's to change.
    func testTheMacsRunSheetStays() async throws {
        let asking = try await insert(slug: "asking", triggerKind: "button", triggerSpec: Self.asksFirst)
        let plain = try await insert()
        let withForm = try await insert(slug: "with-form", inputs: Self.inputs)
        center.reload()
        let row = try XCTUnwrap(center.rows.first { $0.id == asking })
        _ = await center.activate(row, origin: .tray)
        XCTAssertEqual(center.pendingConfirm?.id, asking)
        center.lastError = "an earlier error"
        func assertStays(_ error: String?, _ name: String, line: UInt = #line) {
            XCTAssertEqual(center.pendingConfirm?.id, asking, name, line: line)
            XCTAssertEqual(center.pendingOrigin, .tray, name, line: line)
            XCTAssertEqual(center.lastError, error, name, line: line)
        }

        try await assertStarted(try press(plain))
        assertStays("an earlier error", "a start")
        try await assertRefused(try press(asking, label: "Check now"), .needsConfirm)
        assertStays("an earlier error", "a refusal")
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "busy")
        try await assertRefused(try press(plain), .startFailed, detail: "CLIRunnerError exit 1", cliCalls: 1)
        assertStays("an earlier error", "a failure")

        // The palette changes the error while the deck's form is up: the CLI
        // refuses once, then takes the run.
        form.onPresent = { [center, runner] model, submit in
            _ = await submit(model.payload())
            center?.lastError = "set by the palette"
            runner?.shouldThrow = nil
            _ = await submit(model.payload())
        }
        _ = await receiver.receive(try press(withForm).json())
        assertStays("set by the palette", "set while the form is up")
        form.onPresent = { [center] _, _ in center?.lastError = nil }
        _ = await receiver.receive(try press(withForm).json())
        assertStays(nil, "cleared while the form is up")
    }

    // MARK: - The app's wiring

    /// The other tests replace the surroundings, so only the text can show
    /// that the running app passes its own quick run and answers where the
    /// plugin reads.
    func testTheRunningAppPassesItsQuickRunAndStoresTheAnswer() throws {
        let source = try String(
            contentsOf: URL(fileURLWithPath: #filePath)
                .deletingLastPathComponent()
                .deletingLastPathComponent()
                .appendingPathComponent("Sources/Services/StreamDeckAnswerReceiver.swift"),
            encoding: .utf8)
        // Whole lines: a commented-out one does not count.
        let lines = source.components(separatedBy: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
        for wiring in [
            "quickRun: { NotificationDelegate.sharedAppState?.quickRunCenter },",
            "reply: { UserDefaults.standard.set($0, forKey: StreamDeckWorkbenchPublisher.automationReplyKey) },"
        ] {
            XCTAssertTrue(lines.contains(wiring), wiring)
        }
        XCTAssertEqual(StreamDeckWorkbenchPublisher.automationReplyKey, "streamDeck.automationReply")
    }
}
