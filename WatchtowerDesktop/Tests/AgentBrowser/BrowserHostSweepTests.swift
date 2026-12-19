import GRDB
import XCTest
@testable import WatchtowerDesktop

/// BROWSER-01, the app's half: a grant lives only as long as its browser.
@MainActor
final class BrowserHostSweepTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var host: BrowserHost!

    override func setUp() async throws {
        space = try BrowserWorkspace()
        host = space.host()
    }

    override func tearDown() async throws {
        host.stop()
        host = nil
        space = nil
    }

    private func start() async throws {
        try host.start()
        await host.started()
    }

    /// F2, F10.
    func testSweepEndsRowsOfDeadInstances() async throws {
        let key = BrowserKey.session(space.session)
        let granted = try space.grant(key, instance: "dead-1", granted: ["allowed.example.com"])
        let pending = try space.grant(key, instance: "dead-2")
        let chat = try space.chat()
        let card = try space.grant(.chat(chat), instance: "dead-3")
        try await start()
        let stamp = "2027-01-15T08:00:00.000000000Z"
        for grant in [granted, pending, card] { XCTAssertEqual(try space.endedAt(grant.id), stamp) }
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(XCTUnwrap(granted.ask))"), "answered")
        XCTAssertEqual(
            try space.string("SELECT status || '|' || withdrawn_reason FROM owner_asks WHERE id = \(XCTUnwrap(pending.ask))"),
            "withdrawn|agent"
        )
        XCTAssertEqual(
            try space.string("SELECT status || '|' || error || '|' || dismissed_at FROM agent_actions WHERE id = \(XCTUnwrap(card.action))"),
            "failed|withdrawn: the browser grant ended before it was answered|2027-01-15T08:00:00Z"
        )

        // A live browser's grant outlives later checks; a dead one's does not.
        let instance = try await space.client().ensure()
        let live = try space.grant(key, instance: instance, granted: ["allowed.example.com"])
        let late = try space.grant(key, instance: "dead-1")
        await host.recheck()
        XCTAssertNil(try space.endedAt(live.id))
        XCTAssertNotNil(try space.endedAt(late.id))
    }

    func testStoreSweepKeepsLiveInstances() async throws {
        let key = BrowserKey.session(space.session)
        let live = try space.grant(key, instance: "live")
        let dead = try space.grant(key, instance: "dead")
        let swept = try await space.store.sweep(liveInstanceIDs: ["live"], at: space.now)
        XCTAssertEqual(swept, [dead.id])
        XCTAssertNil(try space.endedAt(live.id))
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(XCTUnwrap(live.ask))"), "open")
    }

    /// The database refused the sweep: the app still serves, and the next check ends the rows.
    func testFailedSweepIsMadeUpFor() async throws {
        let dead = try space.grant(.session(space.session), instance: "dead")
        try refuseEnds()
        try await start()
        _ = try await space.client()
        XCTAssertNil(try space.endedAt(dead.id))
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(XCTUnwrap(dead.ask))"), "open")
        try space.execute("DROP TRIGGER refuse")
        await host.recheck()
        XCTAssertNotNil(try space.endedAt(dead.id))
    }

    /// A Stop whose end the database refused: the browser is closed at once, the
    /// row and the folder follow.
    func testFailedEndIsTriedAgain() async throws {
        try await start()
        let key = BrowserKey.session(space.session)
        let instance = try await space.client().ensure()
        let grant = try space.grant(key, instance: instance)
        try space.folders.create(grant.id)
        try refuseEnds()
        await host.stopBrowser(key)
        XCTAssertNil(host.instance(for: key))
        XCTAssertNil(try space.endedAt(grant.id))
        XCTAssertTrue(FileManager.default.fileExists(atPath: space.folders.path(grant.id)))
        try space.execute("DROP TRIGGER refuse")
        await host.recheck()
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertFalse(FileManager.default.fileExists(atPath: space.folders.path(grant.id)))
    }

    /// Withdrawing the ask failed: the grant is not ended either.
    func testEndAndWithdrawalAreOneTransaction() async throws {
        let grant = try space.grant(.session(space.session), instance: "x")
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'no'); END")
        do {
            try await space.store.endGrant(id: grant.id, at: space.now)
            XCTFail("it was ended")
        } catch {}
        XCTAssertNil(try space.endedAt(grant.id))
    }

    /// The quit leaves the rows to the next start.
    func testRestartEndsTheGrantsOfTheLastRun() async throws {
        try await start()
        let grant = try space.grant(
            .session(space.session), instance: try await space.client().ensure(), granted: ["allowed.example.com"]
        )
        host.stop()
        host = space.host()
        try await start()
        XCTAssertNotNil(try space.endedAt(grant.id))
    }

    // MARK: - Who wins

    /// The CLI's answer and the app's end meet on one row: the end wins in both orders.
    func testEndWinsOverTheAnswer() async throws {
        let grant = try space.grant(.session(space.session), instance: "x")
        try await space.store.endGrant(id: grant.id, at: space.now)
        // The CLI's write (Go's SetBrowserGrantDecision).
        try space.execute("""
            UPDATE browser_grants SET granted_domains = '["allowed.example.com"]', granted_at = 'now'
            WHERE id = \(grant.id) AND ended_at IS NULL AND granted_at = ''
            """)
        XCTAssertNil(try space.store.liveDomains(grantID: grant.id, instanceID: "x"))
        let answered = try space.grant(.session(space.session), instance: "x", granted: ["allowed.example.com"])
        XCTAssertEqual(try space.store.liveDomains(grantID: answered.id, instanceID: "x"), ["allowed.example.com"])
        try await space.store.endGrant(id: answered.id, at: space.now)
        XCTAssertNil(try space.store.liveDomains(grantID: answered.id, instanceID: "x"))
    }

    /// The first end stays, and an ask the owner answered is not withdrawn.
    func testSecondEndChangesNothing() async throws {
        let grant = try space.grant(.session(space.session), instance: "x", granted: ["allowed.example.com"])
        try await space.store.endGrant(id: grant.id, at: space.now)
        let first = try space.endedAt(grant.id)
        try await space.store.endGrant(id: grant.id, at: space.now.addingTimeInterval(60))
        XCTAssertEqual(try space.endedAt(grant.id), first)
        XCTAssertEqual(try space.string("SELECT status FROM owner_asks WHERE id = \(XCTUnwrap(grant.ask))"), "answered")
    }

    /// A card the owner is already applying keeps its own outcome.
    func testEndLeavesAnExecutingCard() async throws {
        let chat = try space.chat()
        let grant = try space.grant(.chat(chat), instance: "x")
        try space.execute("UPDATE agent_actions SET status = 'executing'")
        try await space.store.endGrant(id: grant.id, at: space.now)
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertEqual(try space.string("SELECT status FROM agent_actions WHERE id = \(XCTUnwrap(grant.action))"), "executing")
    }

    func testSigninDomainsOnlyOnAGrantedLiveRow() async throws {
        let key = BrowserKey.session(space.session)
        let granted = try space.grant(key, instance: "x", granted: ["allowed.example.com"])
        let pending = try space.grant(key, instance: "x")
        try await space.store.allowSignin("login.example.net", grantID: granted.id, key: key, at: space.now)
        let column = "SELECT signin_domains FROM browser_grants WHERE id = "
        XCTAssertEqual(try space.string(column + "\(granted.id)"), #"["login.example.net"]"#)
        try await space.store.endGrant(id: granted.id, at: space.now)
        for id in [granted.id, pending.id, 999] {
            do {
                try await space.store.allowSignin("other.example.net", grantID: id, key: key, at: space.now)
                XCTFail("\(id) took a host")
            } catch {
                XCTAssertEqual(error as? BrowserGrantStore.StoreError, .notLive)
            }
        }
        XCTAssertEqual(try space.string(column + "\(granted.id)"), #"["login.example.net"]"#)
        XCTAssertEqual(try space.string(column + "\(pending.id)"), "")
    }

    /// Go's `browserTimeLayout`: nine digits, UTC.
    func testStampLayout() {
        XCTAssertEqual(BrowserGrantStore.stamp(Date(timeIntervalSince1970: 1_800_000_000.5)), "2027-01-15T08:00:00.500000000Z")
    }

    private func refuseEnds() throws {
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END")
    }
}
