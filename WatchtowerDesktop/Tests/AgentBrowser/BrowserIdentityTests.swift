import XCTest
@testable import WatchtowerDesktop

/// BROWSER-04, a connect run: only a run that the app registered has a browser, and only
/// for the client that says its token.
@MainActor
final class BrowserIdentityTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var identity: BrowserIdentity!
    private var runs: BrowserConnectRuns { identity.connectRuns }

    override func setUp() async throws {
        space = try BrowserWorkspace()
        identity = BrowserIdentity(pool: space.pool, dbPath: space.dbPath, agentConfigDir: "")
    }

    override func tearDown() async throws {
        identity = nil
        space = nil
    }

    private func refusal(_ run: Int64, _ token: String?, cwd: String? = nil) -> BrowserWire.Failure? {
        identity.refusal(of: .connect(run), cwd: cwd ?? space.folder, token: token)
    }

    func testUnregisteredConnectRunIsRefused() throws {
        for token in [nil, "", "tok-7"] { XCTAssertEqual(refusal(7, token)?.code, .unknownKey, token ?? "none") }
        let standing = try space.pool.read { try identity.standing(of: .connect(7), $0) }
        XCTAssertEqual(standing, .gone)
        XCTAssertTrue(runs.isEmpty, "asking makes no run")
    }

    func testConnectHelloNeedsTheRunsToken() {
        runs.register(7, token: "tok-7")
        runs.register(8, token: "tok-8")
        for wrong in [nil, "", "tok-", "tok-8", "tok-77", "tok-7 ", "TOK-7", "xok-7"] {
            let refusal = refusal(7, wrong)
            XCTAssertEqual(refusal?.code, .unknownKey, wrong ?? "none")
            XCTAssertFalse(refusal?.message.contains("tok") ?? true, "the refusal says nothing of the token")
        }
        XCTAssertNil(refusal(7, "tok-7"))
        XCTAssertNil(refusal(8, "tok-8"))
        // A run without a token would let everybody in.
        runs.register(9, token: "")
        for token in [nil, ""] { XCTAssertEqual(refusal(9, token)?.code, .unknownKey) }
    }

    func testConnectRunSkipsTheFolderCheck() {
        runs.register(7, token: "tok-7")
        XCTAssertNil(refusal(7, "tok-7", cwd: "/nowhere/at/all"))
        XCTAssertNil(refusal(7, "tok-7", cwd: ""))
        XCTAssertNotNil(identity.refusal(of: .session(space.session), cwd: "/nowhere/at/all", token: "tok-7"))
    }

    func testRetiredConnectRunIsRefused() throws {
        runs.register(7, token: "tok-7")
        runs.retire(7)
        XCTAssertEqual(refusal(7, "tok-7")?.code, .unknownKey)
        let standing = try space.pool.read { try identity.standing(of: .connect(7), $0) }
        XCTAssertEqual(standing, .gone)
    }

    func testFirstTokenOfALiveRunStays() {
        XCTAssertTrue(runs.register(1, token: "a"))
        XCTAssertFalse(runs.register(1, token: "b"))
        XCTAssertFalse(runs.register(1, token: ""))
        XCTAssertTrue(runs.register(1, token: "a"), "the same again is nothing")
        XCTAssertTrue(runs.standing(of: 1, token: "a"))
        XCTAssertFalse(runs.standing(of: 1, token: "b"))
    }

    /// Whoever comes last, a run that is over stays over.
    func testNothingRevivesARun() {
        for (run, over) in [(Int64(1), runs.retire), (2, runs.end)] {
            runs.register(run, token: "a")
            over(run)
            runs.register(run, token: "a")
            XCTAssertFalse(runs.standing(of: run, token: "a"))
            XCTAssertFalse(runs.isLive(run))
        }
        // Ended before it was registered: a late start gets nothing.
        runs.end(3)
        runs.register(3, token: "a")
        XCTAssertFalse(runs.isLive(3))
    }

    /// The hello checks of the connections run off the main actor while the app writes.
    func testRegistryIsSafeFromManyThreads() {
        let runs = runs
        DispatchQueue.concurrentPerform(iterations: 200) { index in
            let run = Int64(index % 10)
            runs.register(run, token: "tok-\(run)")
            _ = runs.standing(of: run, token: "tok-\(run)")
            if index.isMultiple(of: 2) { runs.end(run) }
        }
        for run in Int64(0)..<10 { XCTAssertEqual(runs.isLive(run), !run.isMultiple(of: 2)) }
    }
}
