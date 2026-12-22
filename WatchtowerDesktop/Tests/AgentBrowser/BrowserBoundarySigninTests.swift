import XCTest
@testable import WatchtowerDesktop

/// Sign-in hosts (spec §7.2): the owner's Allow, for this grant, while a sign-in
/// is open, and never for the agent.
@MainActor
final class BrowserBoundarySigninTests: XCTestCase {
    private var page: BoundaryFixture!
    private var gate: BrowserGate?
    private var compileError: Error?
    private var offers: [String] = []

    private let login = "http://login.example.net"

    override func setUp() async throws { try await open() }

    override func tearDown() async throws {
        gate?.open()
        page?.end()
        page = nil
    }

    private func open(chat: Bool = false) async throws {
        page?.end()
        offers = []
        page = try await BoundaryFixture(chat: chat) { [weak self] id, _ in
            guard id.contains("-signin") else { return }
            await self?.gate?.pass()
            if let error = self?.compileError { throw error }
        }
        try page.boundary.onOwnerOffGrant = { [weak self] in self?.offers.append("\($0)>\($1)") }
    }

    private func row(_ column: String) throws -> String? {
        try page.space.string("SELECT \(column) FROM browser_grants ORDER BY id DESC LIMIT 1")
    }

    // MARK: - The offer

    /// An address the owner typed or clicked, redirected outside.
    func testOwnerRedirectOffersAllow() async throws {
        page.proxy.serve("allowed.example.com/r", .redirect(login + "/sso?token=1"))
        try page.boundary.load(BoundaryFixture.url("http://Allowed.example.com/r"), for: .owner)
        try await page.assertBlocked("login.example.net")
        XCTAssertEqual(offers, ["allowed.example.com>login.example.net"])

        try await page.show("/start", "<a id=a href='/r'>x</a>")
        try page.boundary.ownerGestureAt = page.space.now
        try await page.run("a.click()")
        try await page.assertBlocked("login.example.net")
        XCTAssertEqual(offers.count, 2)
        page.assertNotContacted("login.example.net")
    }

    func testOwnerPopupOffersAllow() async throws {
        try await page.show("/start", "<a id=a target=_blank href='\(login)/'>x</a>")
        try page.boundary.ownerGestureAt = page.space.now
        try await page.run("a.click()")
        await eventually("it is offered") { offers == ["allowed.example.com>login.example.net"] }
        XCTAssertEqual(page.view.url?.path(), "/start")
    }

    func testAgentRedirectNeverOffers() async throws {
        page.proxy.serve("allowed.example.com/r", .redirect(login + "/"))
        for url in ["http://allowed.example.com/r", login + "/"] {
            // Not even when the owner just clicked elsewhere in the page.
            try page.boundary.ownerGestureAt = page.space.now
            try page.boundary.load(BoundaryFixture.url(url), for: .agent)
            try await page.assertBlocked("login.example.net")
            try await page.show("/start")
        }
        XCTAssertEqual(offers, [])
    }

    /// The owner has the wheel and touched nothing within the second.
    func testScriptNavigationUnderOwnerWheelNeverOffers() async throws {
        try await page.boundary.setSigninOpen(true)
        page.proxy.serve("allowed.example.com/r", .redirect(login + "/"))
        for gesture in [nil, page.space.now - 1.01, page.space.now + 5] {
            for script in ["location.href='\(login)/'", "location.href='/r'"] {
                try await page.show("/start")
                try page.boundary.ownerGestureAt = gesture
                try await page.run(script)
                try await page.assertBlocked("login.example.net")
            }
            try await page.show("/start")
            try page.boundary.ownerGestureAt = gesture
            try await page.popup(login + "/")
            try await page.settle()
        }
        XCTAssertEqual(offers, [])
        page.assertNotContacted("login.example.net")
    }

    /// Blocked, but nothing the owner could allow.
    func testHostsThatCannotBeAllowedAreNotOffered() async throws {
        for url in ["http://192.0.2.1/", "http://github.io/", "http://localhost/", login + ":8443/", "mailto:a@example.com"] {
            try page.boundary.load(BoundaryFixture.url(url), for: .owner)
            await eventually("\(url) is blocked") { (try? page.boundary.blockedURL) != nil && !page.view.isLoading }
            try await page.show("/start")
        }
        XCTAssertEqual(offers, [])
    }

    // MARK: - Allow

    /// Kept on the grant's row with an audit line that holds the host alone.
    func testAllowIsKeptAndAudited() async throws {
        try await page.boundary.allowSignin(host: "Login.Example.net.")
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.allowSignin(host: "id.example.net")
        XCTAssertEqual(try page.boundary.signinHosts, ["login.example.net", "id.example.net"])
        XCTAssertEqual(try row("signin_domains"), #"["login.example.net","id.example.net"]"#)
        XCTAssertEqual(try row("granted_domains"), #"["allowed.example.com"]"#, "the agent's grant does not grow")
        let audit = try page.space.string("""
            SELECT session_id || '|' || ifnull(conversation_id, '-') || '|' || ifnull(ask_id, '-') || '|' || tool || '|' || host
                || '|' || bytes_out || '|' || ok || '|' || created_at FROM browser_audit WHERE host LIKE 'login%'
            """)
        XCTAssertEqual(audit, "\(page.space.session)|-|-|owner_allow|login.example.net|0|1|\(BrowserGrantStore.stamp(page.space.now))")
    }

    func testAllowInAChatNamesTheChat() async throws {
        try await open(chat: true)
        try await page.boundary.allowSignin(host: "login.example.net")
        guard case let .chat(id) = page.key else { return XCTFail("a chat") }
        XCTAssertEqual(try page.space.string("SELECT session_id || '|' || conversation_id FROM browser_audit"), "0|\(id)")
    }

    func testAllowRefusesIPLiteral() async throws {
        for host in ["192.0.2.1", "[2001:db8::1]", "0xc0000201", "co.uk", "localhost", ""] {
            await assertRefused(.badArgs, host)
        }
        XCTAssertEqual(try row("signin_domains"), "")
        XCTAssertEqual(try page.space.string("SELECT count(*) FROM browser_audit"), "0")
    }

    private func assertRefused(_ code: BrowserWire.Code, _ host: String, line: UInt = #line) async {
        do {
            try await page.boundary.allowSignin(host: host)
            XCTFail("\(host) was allowed", line: line)
        } catch {
            XCTAssertEqual((error as? BrowserWire.Failure)?.code, code, host, line: line)
        }
    }

    /// Half-way: without its audit line the host is not kept.
    func testFailedAuditKeepsNothing() async throws {
        try page.space.execute("CREATE TRIGGER no_audit BEFORE INSERT ON browser_audit BEGIN SELECT RAISE(ABORT, 'no'); END")
        do {
            try await page.boundary.allowSignin(host: "login.example.net")
            XCTFail("it was allowed")
        } catch {}
        XCTAssertEqual(try row("signin_domains"), "")
        XCTAssertEqual(try page.boundary.signinHosts, [])
    }

    /// The other writer of the row, Go or the sweep, ended the grant first: it wins.
    func testAllowAfterTheGrantEndedKeepsNothing() async throws {
        try page.space.execute("UPDATE browser_grants SET ended_at = '2026-12-18T10:00:00Z'")
        do {
            try await page.boundary.allowSignin(host: "login.example.net")
            XCTFail("it was allowed")
        } catch {}
        XCTAssertEqual(try row("signin_domains"), "")
        XCTAssertEqual(try page.boundary.signinHosts, [])
    }

    // MARK: - Open and closed

    func testSigninHostLoadsForTheOwnerWhileOpen() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try page.boundary.load(BoundaryFixture.url(login + "/"), for: .owner)
        try await page.assertBlocked("login.example.net")

        try await page.boundary.setSigninOpen(true)
        page.proxy.serve("login.example.net/", .html("<img src='/in'><img src='http://other.example.net/out'>"))
        try page.boundary.load(BoundaryFixture.url(login + "/"), for: .owner)
        await page.shown(login + "/")
        await eventually("its image loads") { page.proxy.contacted("login.example.net/in") }
        try await page.settle()
        page.assertNotContacted()
        // Allowed while open: it loads without a word.
        try await page.boundary.allowSignin(host: "id.example.net")
        try page.boundary.load(BoundaryFixture.url("http://id.example.net/"), for: .owner)
        await page.shown("http://id.example.net/")
    }

    func testSigninHostClosedWhenWheelReturns() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        page.proxy.serve("login.example.net/", .html("login"))
        try page.boundary.load(BoundaryFixture.url(login + "/"), for: .owner)
        await page.shown(login + "/")

        try await page.boundary.setSigninOpen(false)
        XCTAssertEqual(try page.boundary.blockedURL?.host(), "login.example.net")
        try await page.assertBlocked("login.example.net")
        let before = page.proxy.log.count
        try page.boundary.load(BoundaryFixture.url(login + "/again"), for: .owner)
        try await page.assertBlocked("login.example.net")
        try await page.show("/start", "<img src='\(login)/img'>")
        try await page.settle()
        XCTAssertFalse(page.proxy.log.dropFirst(before).contains { $0.contains("login.example.net") }, "\(page.proxy.log)")
        XCTAssertEqual(try page.boundary.signinHosts, ["login.example.net"], "still allowed for the next time")
    }

    /// The answer of a sign-in host is on its way when the wheel goes back.
    func testClosingStopsWhatIsOnItsWay() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        try await page.show("/start")
        page.proxy.serve("login.example.net/slow", .init(body: "late", held: true))
        try page.boundary.load(BoundaryFixture.url(login + "/slow"), for: .owner)
        await eventually("it is asked for") { page.proxy.requests.contains("GET login.example.net/slow") }
        try await page.boundary.setSigninOpen(false)
        page.proxy.release()
        try await page.assertBlocked("login.example.net")
    }

    func testAgentOpenOfSigninHostRefused() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        page.proxy.serve("allowed.example.com/r", .redirect(login + "/"))
        for url in [login + "/", "http://allowed.example.com/r"] {
            try page.boundary.load(BoundaryFixture.url(url), for: .agent)
            try await page.assertBlocked("login.example.net")
            try await page.show("/start")
        }
        page.assertNotContacted("login.example.net")
        XCTAssertEqual(offers, [])
    }

    // MARK: - Failures and races

    func testFailedOpeningLeavesItClosed() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        compileError = CocoaError(.featureUnsupported)
        do {
            try await page.boundary.setSigninOpen(true)
            XCTFail("it opened")
        } catch {}
        XCTAssertFalse(try page.boundary.signinOpen)
        try page.boundary.load(BoundaryFixture.url(login + "/"), for: .owner)
        try await page.assertBlocked("login.example.net")
        page.assertNotContacted("login.example.net")
        try await page.show("/start")
    }

    /// The wheel goes back while the rules are still compiled: closed wins.
    func testClosingOvertakesOpening() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        self.gate = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        try await boundary.setSigninOpen(false)
        gate.open()
        let result = await opening.result
        XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .closed) }
        XCTAssertFalse(boundary.signinOpen)
        boundary.load(try BoundaryFixture.url(login + "/"), for: .owner)
        try await page.assertBlocked("login.example.net")
        page.assertNotContacted("login.example.net")
    }

    /// The replacement is in force before the opening is compiled: it wins, and
    /// starts without sign-in hosts.
    func testReplacementOvertakesOpening() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        self.gate = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        try await page.install(["allowed.example.com"])
        gate.open()
        let result = await opening.result
        XCTAssertThrowsError(try result.get())
        XCTAssertFalse(boundary.signinOpen)
        XCTAssertEqual(boundary.signinHosts, [])
        XCTAssertEqual(try row("signin_domains"), "")
    }

    /// Stop, or Watchtower quitting, while a sign-in opens.
    func testCloseOvertakesOpening() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        self.gate = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        page.host.stop()
        gate.open()
        let result = await opening.result
        XCTAssertThrowsError(try result.get())
        XCTAssertFalse(boundary.signinOpen)
        await assertRefused(.noGrant, "id.example.net")
    }

    /// Watchtower closes and starts again: the grant ended, and its hosts with it.
    func testRestartKeepsNoSigninHost() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        page.host.stop()
        let next = page.space.host()
        defer { next.stop() }
        try next.start()
        await next.started()
        XCTAssertNotNil(try row("ended_at"))
        let client = try await page.space.client()
        _ = try await client.ensure()
        let boundary = try XCTUnwrap(next.instance(for: page.key)?.boundary as? BrowserBoundary)
        XCTAssertEqual(boundary.signinHosts, [])
        do {
            try await boundary.setSigninOpen(true)
            XCTFail("it opened without a grant")
        } catch {}
    }

    /// Only the grant in force opens hosts; other domains change nothing.
    func testApplyTakesOnlyTheDomainsInForce() async throws {
        for (domains, signin) in [(["other.example.net"], []), (["allowed.example.com"], ["192.0.2.1"])] {
            do {
                try await page.boundary.apply(domains: domains, signin: signin, signinOpen: true)
                XCTFail("it was applied")
            } catch {}
        }
        XCTAssertFalse(try page.boundary.signinOpen)
    }
}
