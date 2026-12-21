import GRDB
import XCTest
@testable import WatchtowerDesktop

/// An end is written some time after it was decided. What may come in between —
/// a newer grant, Stop, the end of the session, the switch, the quit, a cancelled
/// caller — with the writer held, not by timing.
@MainActor
final class BrowserHostLateWriteTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var host: BrowserHost!
    /// Lets the held writer go; nil when it is free.
    private var held: DispatchSemaphore?

    override func setUp() async throws {
        space = try BrowserWorkspace()
        host = makeHost()
    }

    override func tearDown() async throws {
        releaseWrites()
        host?.stop()
        (host, space) = (nil, nil)
    }

    private var key: BrowserKey { .session(space.session) }

    private func makeHost() -> BrowserHost {
        space.host { $0.makeBoundary = { _ in FakeBoundary() } }
    }

    /// The app's writes wait from here on; reads go on. File every row before it:
    /// `space.execute` and `space.grant` would wait for ever.
    private func holdWrites() async {
        let gate = DispatchSemaphore(value: 0)
        held = gate
        let pool = space.pool
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            pool.asyncWriteWithoutTransaction { _ in
                continuation.resume()
                gate.wait()
            }
        }
    }

    private func releaseWrites() {
        held?.signal()
        held = nil
    }

    private func open() async throws -> (client: BrowserTestClient, instance: String) {
        try host.start()
        await host.started()
        let client = try await space.client()
        return (client, try await client.ensure())
    }

    private func answered(_ instance: String) throws -> Int64 {
        try space.grant(key, instance: instance, granted: ["allowed.example.com"]).id
    }

    private func install(_ id: Int64, _ client: BrowserTestClient) async throws -> BrowserWire.Code? {
        try await client.call("install_grant", args: #"{"grant_id":\#(id),"cookies":[]}"#).error?.code
    }

    private func hasFolder(_ id: Int64) -> Bool { FileManager.default.fileExists(atPath: space.folders.path(id)) }

    private func assertEnds(_ ids: [Int64], line: UInt = #line) async throws {
        for id in ids {
            try await eventually("grant \(id) ended", line: line) { try space.endedAt(id) != nil && !hasFolder(id) }
        }
    }

    /// The end of the first grant waits while a third one replaces the second.
    func testANewerGrantWhileAnEndWaits() async throws {
        let (client, instance) = try await open()
        let ids = try (0..<3).map { _ in try answered(instance) }
        await holdWrites()
        for id in ids {
            let refusal = try await install(id, client)
            XCTAssertNil(refusal)
        }
        XCTAssertEqual(host.instance(for: key)?.grant?.id, ids[2])
        for id in ids { XCTAssertNil(try space.endedAt(id)) }
        // Its row is still open, but it is over.
        let back = try await install(ids[1], client)
        XCTAssertEqual(back, .noGrant)
        releaseWrites()
        try await assertEnds([ids[0], ids[1]])
        XCTAssertNil(try space.endedAt(ids[2]))
        XCTAssertTrue(hasFolder(ids[2]))
        XCTAssertEqual(host.instance(for: key)?.grant?.id, ids[2])
    }

    /// Stop while the end of a replaced grant waits: both end, and the browser of
    /// the next request is not touched by the late writes.
    func testStopWhileAnEndWaits() async throws {
        let (client, instance) = try await open()
        let old = try answered(instance), new = try answered(instance)
        await holdWrites()
        for id in [old, new] {
            let refusal = try await install(id, client)
            XCTAssertNil(refusal)
        }
        let running = try XCTUnwrap(host), session = key
        let closed = try XCTUnwrap(running.instance(for: session))
        let stopping = Task { await running.stopBrowser(session) }
        await eventually("the browser is closed") { running.instance(for: session) == nil }
        XCTAssertNotNil(closed.closed)
        XCTAssertNil(try space.endedAt(new))
        // Its row is still open, but no browser works under it.
        let again = try await install(new, client)
        XCTAssertEqual(again, .noGrant)
        let next = try await client.ensure()
        let refusal = try await install(new, client)
        XCTAssertEqual(refusal, .noGrant, "a grant of the closed browser")

        releaseWrites()
        await stopping.value
        try await assertEnds([old, new])
        let live = try answered(next)
        let installed = try await install(live, client)
        XCTAssertNil(installed)
        await running.recheck()
        XCTAssertNil(try space.endedAt(live))
        XCTAssertEqual(running.instance(for: session)?.grant?.id, live)
    }

    /// The session is deleted, or the switch goes off, by another process.
    func testASessionOrSwitchGoneWhileItsEndWaits() async throws {
        for change in [
            "UPDATE terminal_sessions SET delete_requested_at = '2026-12-18T10:00:00Z'",
            "UPDATE projects SET agent_browser = 0"
        ] {
            let (client, instance) = try await open()
            let id = try answered(instance)
            let refusal = try await install(id, client)
            XCTAssertNil(refusal)
            await holdWrites()
            try await DatabaseQueue(path: space.dbPath).write { try $0.execute(sql: change) }
            let running = try XCTUnwrap(host), session = key
            let checking = Task { await running.recheck() }
            await eventually("the browser is closed") { running.instance(for: session) == nil }
            XCTAssertNil(try space.endedAt(id), change)
            releaseWrites()
            await checking.value
            try await assertEnds([id])
            try await tearDown()
            try await setUp()
        }
    }

    /// The quit while ends wait: the next start does not let anybody in before they
    /// are written.
    func testQuitAndRestartWhileAnEndWaits() async throws {
        let (client, instance) = try await open()
        let old = try answered(instance), new = try answered(instance)
        await holdWrites()
        for id in [old, new] {
            let refusal = try await install(id, client)
            XCTAssertNil(refusal)
        }
        host.stop()
        XCTAssertFalse(hasFolder(old))
        XCTAssertFalse(hasFolder(new))
        for id in [old, new] { XCTAssertNil(try space.endedAt(id)) }

        let next = makeHost()
        host = next
        try next.start()
        let workspace = try XCTUnwrap(space)
        let opening = Task { try await workspace.client().ensure() }
        for _ in 0..<20 { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertNil(next.instance(for: key), "a browser before the sweep ended")
        releaseWrites()
        let live = try await opening.value
        for id in [old, new] { XCTAssertNotNil(try space.endedAt(id)) }
        XCTAssertEqual(next.instance(for: key)?.id.uuidString, live)
    }

    /// A host that stops during its start sweeps nothing afterwards: the rows may
    /// be those of the host that follows.
    func testAStoppedStartEndsNothing() async throws {
        try host.start()
        host.stop()
        let id = try answered("of-the-next-host")
        try space.folders.create(id)
        await host.started()
        XCTAssertNil(try space.endedAt(id))
        XCTAssertTrue(hasFolder(id))
    }

    /// GRDB drops the write of a cancelled task; the end of a grant is not dropped.
    func testStopByACancelledCallerEndsTheGrant() async throws {
        let (client, instance) = try await open()
        let id = try answered(instance)
        let refusal = try await install(id, client)
        XCTAssertNil(refusal)
        let running = try XCTUnwrap(host), session = key
        let stopping = Task { await running.stopBrowser(session) }
        stopping.cancel()
        await stopping.value
        XCTAssertNil(running.instance(for: session))
        XCTAssertNotNil(try space.endedAt(id))
        XCTAssertFalse(hasFolder(id))
    }

    /// The same for the owner's Allow: what the page may load and what the row says
    /// stay one.
    func testAllowByACancelledCallerIsKept() async throws {
        let page = try await BoundaryFixture()
        defer { page.end() }
        let boundary = try page.boundary
        let allowing = Task { try await boundary.allowSignin(host: "login.example.net") }
        allowing.cancel()
        try await allowing.value
        XCTAssertEqual(boundary.signinHosts, ["login.example.net"])
        XCTAssertEqual(
            try page.space.string("SELECT signin_domains FROM browser_grants WHERE ended_at IS NULL"), #"["login.example.net"]"#
        )
    }
}
