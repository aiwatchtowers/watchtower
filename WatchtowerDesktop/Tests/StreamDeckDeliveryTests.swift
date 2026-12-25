import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The one test that puts a press on the real distributed notification bus:
/// from the plugin's own script to the stored answer (spec 2026-12-25 Stream
/// Deck answers §4, §5). It posts under a name of its own, so a running
/// Watchtower never hears it.
@MainActor
final class StreamDeckDeliveryTests: XCTestCase {
    private static let post = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appendingPathComponent("streamdeck/com.watchtower.deck.sdPlugin/bin/post.jxa")

    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var folder: URL!
    private var defaults: UserDefaults!
    private var vm: WorkbenchesViewModel!
    private var observer: (any NSObjectProtocol)?
    private var script: GroupProcess?

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckDeliveryTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let center = TerminalCenter(makeProcess: { FakeTerminalSession() }, signaller: ProcessGroupSignaller(
            signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in }))
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults, terminalCenter: center)
    }

    override func tearDown() async throws {
        script?.terminateGroup()
        let bus = DistributedNotificationCenter.default()
        if let observer { bus.removeObserver(observer) }
        bus.suspended = false
        // Each only if `setUp` got that far.
        vm?.asks.stop()
        defaults?.removePersistentDomain(forName: suite)
        if let folder { try? FileManager.default.removeItem(at: folder) }
        if !path.isEmpty { TestDatabase.cleanup(path: path) }
    }

    func testAPostFromThePluginsScriptWritesTheAnswer() async throws {
        try XCTSkipIf(
            ProcessInfo.processInfo.environment["CI"] != nil,
            "A hosted runner may have no login session that carries distributed notifications; the gate on a Mac runs this test")
        let label = "Да: в базе — 5:x 🚀"
        let (project, ask) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d)
            let ask = try TestDatabase.insertOwnerAsk(d, projectID: project, payload: """
                {"questions":[{"id":"q1","question":"Paint the fence?","options":[{"label":"No"},{"label":"\(label)"}]}]}
                """)
            try d.execute(sql: "UPDATE owner_asks SET level = 'quick', origin = 'agent' WHERE id = ?", arguments: [ask])
            return (project, ask)
        }

        // Fulfilled once, by the stored answer or by a refusal's log line. The
        // clock stands still, so a slow start of the script is never an old press.
        let ended = expectation(description: "the receiver answered or refused")
        vm.asks.onAnswered = { ended.fulfill() }
        var log: [String] = []
        let now = Date(timeIntervalSince1970: 1_700_000_000)
        let keys = StreamDeckKeyStore(defaults: defaults, keychain: FakeStreamDeckKeychain()) { _ in }
        try keys.turnOn()
        let receiver = StreamDeckAnswerReceiver(keys: keys, environment: .init(
            now: { now },
            uptime: { .zero },
            isLocked: { false },
            workbenches: { [vm] in vm },
            log: {
                log.append($0)
                ended.fulfill()
            }))
        let name = "com.watchtower.desktop.deck-answer.\(suite)"
        observer = StreamDeckAnswerReceiver.observe(receiver, name: Notification.Name(name))
        // As AppKit does while the app is in the background, where Watchtower
        // is when the owner presses the deck: only an immediate post arrives.
        DistributedNotificationCenter.default().suspended = true

        let message = StreamDeckMessage(
            v: 1, key: try XCTUnwrap(keys.keyID), ask: ask, project: project, option: 1,
            nonce: UUID().uuidString.lowercased(), at: Int64(now.timeIntervalSince1970), mac: "")
            .signed(key: try XCTUnwrap(try keys.key()), questionID: "q1", label: label)
        let errors = folder.appendingPathComponent("stderr")
        let script = try GroupProcess.spawn(
            URL(fileURLWithPath: "/usr/bin/osascript"),
            ["-l", "JavaScript", Self.post.path, try message.json(), name],
            cwd: folder,
            env: ProcessInfo.processInfo.environment,
            stdout: folder.appendingPathComponent("stdout"),
            stderr: errors)
        self.script = script

        await fulfillment(of: [ended], timeout: 10)
        XCTAssertTrue(script.waitOrTerminateGroup(timeout: 2), "the script is still running")
        let printed = try String(contentsOf: errors, encoding: .utf8)
        XCTAssertEqual(script.exitStatus, 0, printed)
        XCTAssertEqual(log, [])
        let (status, answer) = try await pool.read { d in
            let row = try XCTUnwrap(Row.fetchOne(d, sql: "SELECT status, answer FROM owner_asks WHERE id = ?", arguments: [ask]))
            return (row["status"] as String, row["answer"] as String)
        }
        // A refused write logs nothing in the receiver: the reason is the app's.
        XCTAssertEqual(status, "answered", "answer errors: \(vm.asks.answerErrors)")
        XCTAssertEqual(try OwnerAskAnswer.decode(answer).answers.first?.labels, [label])
    }
}
