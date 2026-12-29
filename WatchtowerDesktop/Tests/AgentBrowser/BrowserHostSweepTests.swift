import GRDB
import WatchtowerTestSupport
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
        host?.stop()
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
        let run = try await space.connectClient(7, on: host)
        let connect = try space.grant(.connect(7), instance: try await run.ensure(), granted: ["allowed.example.com"])
        host.stop()
        host = space.host()
        try await start()
        XCTAssertNotNil(try space.endedAt(grant.id))
        XCTAssertNotNil(try space.endedAt(connect.id))
    }

    /// The app was killed with a connect run open: nobody ended its row. The row of a run
    /// that is live now stays.
    func testSweepEndsAConnectRunsRow() async throws {
        let dead = try space.grant(.connect(6), instance: "dead", granted: ["allowed.example.com"])
        try await start()
        XCTAssertEqual(try space.endedAt(dead.id), "2027-01-15T08:00:00.000000000Z")
        let instance = try await space.connectClient(7, on: host).ensure()
        let live = try space.grant(.connect(7), instance: instance, granted: ["allowed.example.com"])
        await host.recheck()
        XCTAssertNil(try space.endedAt(live.id))
        // A retired run's browser is still there, and so is its grant.
        host.retireConnectRun(7)
        await host.recheck()
        XCTAssertNil(try space.endedAt(live.id))
        XCTAssertTrue(host.connectRunHasBrowser(7))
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

    // MARK: - The question of a sign-in

    /// The ask of a sign-in as Go's `fileSigninAsk` writes it.
    private func signinAsk(
        _ status: String = "open", session: Int64? = nil, at stamp: String = "2026-12-18T10:00:02.000000000Z"
    ) throws -> Int64 {
        try space.pool.write { db in
            let id = try TestDatabase.insertOwnerAsk(
                db, projectID: self.space.workbench, sessionID: session ?? self.space.session, status: status,
                answer: status == "answered" ? "done" : ""
            )
            try db.execute(sql: "INSERT INTO browser_sign_ins (ask_id, created_at) VALUES (?, ?)", arguments: [id, stamp])
            return id
        }
    }

    /// A question of the same session that is no sign-in's.
    private func plainAsk() throws -> Int64 {
        try space.pool.write {
            try TestDatabase.insertOwnerAsk($0, projectID: self.space.workbench, sessionID: self.space.session)
        }
    }

    private func signinCard(_ chat: Int64, _ status: String = "pending", at stamp: String = "2026-12-18T10:00:02Z") throws -> Int64 {
        try space.pool.write {
            try TestDatabase.insertAgentAction($0, tool: "browser_signin", conversationID: chat, status: status, createdAt: stamp)
        }
    }

    private func ask(_ id: Int64) throws -> String? {
        try space.string("SELECT status || '|' || withdrawn_reason FROM owner_asks WHERE id = \(id)")
    }

    private func card(_ id: Int64) throws -> String? {
        try space.string("SELECT status || '|' || error FROM agent_actions WHERE id = \(id)")
    }

    private static let gone = "failed|" + BrowserGrantStore.withdrawnCard

    /// Stop, the switch and the deleted session all end the browser, and with it the
    /// question whose sign-in page nobody can open any more.
    func testEndOfABrowserWithdrawsTheQuestionOfItsSignin() async throws {
        enum End: CaseIterable { case stop, switchOff, sessionDeleted }
        for end in End.allCases {
            space = try BrowserWorkspace()
            host.stop()
            host = space.host()
            try await start()
            let key = BrowserKey.session(space.session)
            let instance = try await space.client().ensure()
            let grant = try space.grant(key, instance: instance, granted: ["allowed.example.com"])
            let open = try signinAsk(), answered = try signinAsk("answered")
            let plain = try plainAsk()
            switch end {
            case .stop: await host.stopBrowser(key)
            case .switchOff: try space.execute("UPDATE projects SET agent_browser = 0")
            case .sessionDeleted: try space.execute("DELETE FROM terminal_sessions WHERE id = \(space.session)")
            }
            await host.recheck()
            try await eventually("the grant ended") { try self.space.endedAt(grant.id) != nil }
            XCTAssertEqual(try ask(open), "withdrawn|agent", "\(end)")
            XCTAssertEqual(try ask(answered), "answered|", "\(end): an answer stays")
            XCTAssertEqual(try ask(plain), "open|", "\(end): no question of a sign-in")
        }
    }

    func testEndOfAChatsBrowserWithdrawsTheCardOfItsSignin() async throws {
        for isSwitch in [false, true] {
            space = try BrowserWorkspace()
            host.stop()
            host = space.host()
            try await start()
            let chat = try space.chat(), other = try space.chat()
            let instance = try await space.client(.chat(chat), cwd: space.ownFolder(chat: chat)).ensure()
            let grant = try space.grant(.chat(chat), instance: instance, granted: ["allowed.example.com"])
            let pending = try signinCard(chat), executing = try signinCard(chat, "executing"), applied = try signinCard(chat, "applied")
            let others = try signinCard(other)
            if isSwitch {
                try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
            } else {
                await host.stopBrowser(.chat(chat))
            }
            await host.recheck()
            try await eventually("the grant ended") { try self.space.endedAt(grant.id) != nil }
            XCTAssertEqual(try card(pending), Self.gone)
            XCTAssertEqual(try card(executing), "executing|", "he is answering it")
            XCTAssertEqual(try card(applied), "applied|")
            XCTAssertEqual(try card(others), "pending|", "of another chat's browser")
        }
    }

    /// The question of a newer browser of the same session is not the old one's, and one
    /// asked under the old grant goes although a newer one is there.
    func testEndLeavesTheQuestionOfANewerBrowser() async throws {
        let key = BrowserKey.session(space.session)
        let old = try space.grant(key, instance: "old", granted: ["allowed.example.com"])
        let new = try space.grant(key, instance: "new", granted: ["allowed.example.com"])
        try space.execute("UPDATE browser_grants SET granted_at = '2026-12-18T11:00:00.000000000Z' WHERE id = \(new.id)")
        let before = try signinAsk(), after = try signinAsk(at: "2026-12-18T11:00:00.000000001Z")
        try await space.store.endGrant(id: old.id, at: space.now)
        XCTAssertEqual(try ask(before), "withdrawn|agent")
        XCTAssertEqual(try ask(after), "open|")
        try await space.store.endGrant(id: new.id, at: space.now)
        XCTAssertEqual(try ask(after), "withdrawn|agent")
    }

    /// Left by a run that crashed: the next start ends the grant and the question.
    func testStartWithdrawsTheQuestionOfTheLastRun() async throws {
        let chat = try space.chat()
        _ = try space.grant(.session(space.session), instance: "dead", granted: ["allowed.example.com"])
        _ = try space.grant(.chat(chat), instance: "dead", granted: ["allowed.example.com"])
        let open = try signinAsk(), pending = try signinCard(chat)
        try await start()
        XCTAssertEqual(try ask(open), "withdrawn|agent")
        XCTAssertEqual(try card(pending), Self.gone)
    }

    /// Half way: the question could not be withdrawn, so the grant is not ended either,
    /// and the next check does both. An answer that came in between stays.
    func testEndAndTheQuestionOfTheSigninAreOneTransaction() async throws {
        for isAnswered in [false, true] {
            let grant = try space.grant(.session(space.session), instance: "x", granted: ["allowed.example.com"])
            let open = try signinAsk()
            try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'no'); END")
            do {
                try await space.store.endGrant(id: grant.id, at: space.now)
                XCTFail("it was ended")
            } catch {}
            XCTAssertNil(try space.endedAt(grant.id))
            XCTAssertEqual(try ask(open), "open|")
            try space.execute("DROP TRIGGER refuse")
            // Go's AnswerOwnerAsk, guarded on open as well: the first one wins.
            if isAnswered { try space.execute("UPDATE owner_asks SET status = 'answered', answer = 'done' WHERE id = \(open) AND status = 'open'") }
            try await space.store.endGrant(id: grant.id, at: space.now)
            XCTAssertNotNil(try space.endedAt(grant.id))
            try space.execute("UPDATE owner_asks SET status = 'answered', answer = 'late' WHERE id = \(open) AND status = 'open'")
            XCTAssertEqual(try ask(open), isAnswered ? "answered|" : "withdrawn|agent")
        }
    }

    /// The column of the hosts once allowed for a sign-in stays, and nothing writes it.
    func testNothingWritesSigninDomains() async throws {
        let page = try await BoundaryFixture()
        defer { page.end() }
        let column = "SELECT signin_domains FROM browser_grants WHERE ended_at IS NULL"
        let before = try page.space.string(column)
        try await page.signinSentToForeign()
        page.instance.wheel.takeOver()
        page.instance.endSignin(.done)
        try await page.assertClosed()
        XCTAssertEqual(try page.space.string(column), before)
        XCTAssertEqual(try page.space.string("SELECT COUNT(*) FROM browser_audit WHERE tool = 'owner_allow'"), "0")
    }

    /// Go's `browserTimeLayout`: nine digits, UTC.
    func testStampLayout() {
        XCTAssertEqual(BrowserGrantStore.stamp(Date(timeIntervalSince1970: 1_800_000_000.5)), "2027-01-15T08:00:00.500000000Z")
    }

    private func refuseEnds() throws {
        try space.execute("CREATE TRIGGER refuse BEFORE UPDATE ON browser_grants BEGIN SELECT RAISE(ABORT, 'no'); END")
    }
}
