import WebKit
import XCTest
@testable import WatchtowerDesktop

/// The owner's Allow (spec §7.2) against what runs at the same time, and what a
/// page can make of an offer.
@MainActor
final class BrowserBoundaryAllowTests: XCTestCase {
    private var page: BoundaryFixture!
    /// Holds the compiling of sign-in rules.
    private var compiling: BrowserGate?
    /// Holds an Allow after its host is written, by host.
    private var writing: [String: BrowserGate] = [:]
    private var offers: [String] = []

    private let login = "http://login.example.net"

    override func setUp() async throws { try await open() }

    override func tearDown() async throws {
        compiling?.open()
        writing.values.forEach { $0.open() }
        page?.end()
        page = nil
    }

    private func open(redirect: ((WKNavigationAction) -> BrowserBoundary.Redirect)? = nil) async throws {
        page?.end()
        page = try await BoundaryFixture(
            compile: { [weak self] id, _ in if id.contains("-signin") { await self?.compiling?.pass() } },
            kept: { [weak self] in await self?.writing[$0]?.pass() },
            redirect: redirect
        )
        try page.boundary.onOwnerOffGrant = { [weak self] in self?.offers.append("\($0)>\($1)") }
    }

    private func assertLoads(_ host: String, line: UInt = #line) async throws {
        try page.boundary.load(BoundaryFixture.url("http://\(host)/in"), for: .owner)
        await page.shown("http://\(host)/in", line: line)
    }

    private func assertOutsideIsRefused(line: UInt = #line) async throws {
        try await page.show("/rules", line: line)
        try await page.run("""
            new Image().src = 'http://other.example.net/image';
            fetch('http://other.example.net/fetch', {mode: 'no-cors'}).catch(() => 0);
            new WebSocket('ws://other.example.net/socket')
            """)
        try await page.settle(line: line)
        page.assertNotContacted(line: line)
    }

    // MARK: - The rules stay in force

    func testSecondAllowWhileOpenKeepsTheRules() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        try await assertOutsideIsRefused()
        try await page.boundary.allowSignin(host: "id.example.net")
        try await assertOutsideIsRefused()
        try await assertLoads("login.example.net")
        try await assertLoads("id.example.net")
    }

    func testRepeatedOpeningKeepsTheRules() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        try await page.boundary.setSigninOpen(true)
        try await assertOutsideIsRefused()
        try await page.boundary.setSigninOpen(false)
        try await assertOutsideIsRefused()
        try await page.boundary.setSigninOpen(true)
        try await assertOutsideIsRefused()
        try await assertLoads("login.example.net")
    }

    // MARK: - Races

    private func allow(_ host: String) throws -> Task<Void, Error> {
        let boundary = try page.boundary
        return Task { try await boundary.allowSignin(host: host) }
    }

    /// A newer grant is in force before the host is written: the Allow lost.
    func testAllowOvertakenByANewGrantThrows() async throws {
        let gate = BrowserGate()
        writing["login.example.net"] = gate
        let allowing = try allow("login.example.net")
        await eventually("it is written") { gate.arrived == 1 }
        try await page.install(["allowed.example.com"])
        gate.open()
        let result = await allowing.result
        XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .noGrant) }
        XCTAssertEqual(try page.boundary.signinHosts, [])
    }

    /// Stop, or Watchtower quitting, during the write.
    func testAllowOvertakenByACloseThrows() async throws {
        let gate = BrowserGate()
        writing["login.example.net"] = gate
        let boundary = try page.boundary
        let allowing = try allow("login.example.net")
        await eventually("it is written") { gate.arrived == 1 }
        page.host.stop()
        gate.open()
        let result = await allowing.result
        XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .closed) }
        XCTAssertEqual(boundary.signinHosts, [])
    }

    /// Two quick Allows: both hosts stay, whichever goes on last.
    func testTwoAllowsResumedInReverseOrderKeepBoth() async throws {
        for isOpen in [false, true] {
            try await open()
            try await page.boundary.setSigninOpen(isOpen)
            let first = BrowserGate(), second = BrowserGate()
            writing = ["login.example.net": first, "id.example.net": second]
            let one = try allow("login.example.net")
            await eventually("the first is written") { first.arrived == 1 }
            let two = try allow("id.example.net")
            await eventually("the second is written") { second.arrived == 1 }
            second.open()
            try await two.value
            first.open()
            try await one.value
            XCTAssertEqual(Set(try page.boundary.signinHosts), ["login.example.net", "id.example.net"])
            try await page.boundary.setSigninOpen(true)
            try await assertLoads("login.example.net")
            try await assertLoads("id.example.net")
        }
    }

    /// The first opening still compiles when the owner allows one more host.
    func testAllowDuringTheFirstOpeningIsNotLost() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        compiling = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        let allowing = try allow("id.example.net")
        await eventually("the host is kept") { boundary.signinHosts.contains("id.example.net") }
        gate.open()
        try await opening.value
        try await allowing.value
        XCTAssertEqual(boundary.signinHosts, ["login.example.net", "id.example.net"])
        try await assertLoads("login.example.net")
        try await assertLoads("id.example.net")
        try await assertOutsideIsRefused()
    }

    /// The wheel goes back while both are under way: closed wins, the host is kept.
    func testClosingOvertakesAnAllowDuringTheFirstOpening() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        compiling = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        let allowing = try allow("id.example.net")
        await eventually("the host is kept") { boundary.signinHosts.contains("id.example.net") }
        try await boundary.setSigninOpen(false)
        gate.open()
        _ = await (opening.result, allowing.result)
        XCTAssertFalse(boundary.signinOpen)
        XCTAssertEqual(boundary.signinHosts, ["login.example.net", "id.example.net"])
        boundary.load(try BoundaryFixture.url("http://id.example.net/"), for: .owner)
        try await page.assertBlocked("id.example.net")
        page.assertNotContacted("id.example.net")
    }

    /// The owner ends the sign-in before the Allow's write is answered, with the wheel
    /// or without: the host is kept and stays closed until the next sign-in.
    func testSigninEndedDuringAnAllowKeepsTheHostClosed() async throws {
        for (state, isOwners) in [(BrowserSignin.State.done, false), (.cancelled, false), (.done, true), (.cancelled, true)] {
            try await open()
            let gate = BrowserGate(), boundary = try page.boundary, instance = page.instance
            writing = ["login.example.net": gate]
            instance.signin = BrowserSignin(host: BoundaryFixture.allowed, ref: "ask:1")
            try await boundary.setSigninOpen(true)
            if isOwners { instance.wheel.takeOver() }
            let allowing = try allow("login.example.net")
            await eventually("it is being written") { gate.arrived == 1 }
            try await instance.endSignin(state)
            gate.open()
            try await allowing.value
            XCTAssertEqual(instance.signin?.state, state)
            XCTAssertEqual(instance.wheel.holder, .agent)
            XCTAssertFalse(boundary.signinOpen, "\(state), the owner's wheel: \(isOwners)")
            XCTAssertEqual(boundary.signinHosts, ["login.example.net"])
            XCTAssertEqual(
                try page.space.string("SELECT signin_domains FROM browser_grants WHERE ended_at IS NULL"), #"["login.example.net"]"#
            )
            boundary.load(try BoundaryFixture.url(login + "/"), for: .owner)
            try await page.assertBlocked("login.example.net")
            page.assertNotContacted("login.example.net")
            try await boundary.setSigninOpen(true)
            try await assertLoads("login.example.net")
        }
    }

    /// The wheel is back and the opening that lost still compiles: an Allow now
    /// keeps the host and opens nothing.
    func testAllowAfterTheWheelReturnedOpensNothing() async throws {
        try await page.boundary.allowSignin(host: "login.example.net")
        let gate = BrowserGate()
        compiling = gate
        let boundary = try page.boundary
        let opening = Task { try await boundary.setSigninOpen(true) }
        await eventually("it compiles") { gate.arrived == 1 }
        try await boundary.setSigninOpen(false)
        let allowing = try allow("id.example.net")
        await eventually("the host is kept") { boundary.signinHosts.contains("id.example.net") }
        gate.open()
        _ = await (opening.result, allowing.result)
        XCTAssertFalse(boundary.signinOpen)
        XCTAssertEqual(gate.arrived, 1, "nothing more is compiled")
        boundary.load(try BoundaryFixture.url("http://id.example.net/"), for: .owner)
        try await page.assertBlocked("id.example.net")
        page.assertNotContacted("id.example.net")
    }

    // MARK: - The offer

    /// Scripts and timers run in the second after a click too.
    func testOneGestureGivesOneOffer() async throws {
        try await page.show("/start")
        try page.boundary.ownerGestureAt = page.space.now
        try await page.popup(login + "/")
        try await page.popup("http://id.example.net/")
        try await page.settle()
        XCTAssertEqual(offers, ["allowed.example.com>login.example.net"])
        // The next gesture counts again.
        try page.boundary.ownerGestureAt = page.space.now
        try await page.popup("http://id.example.net/")
        await eventually("it is offered") { offers.count == 2 }
    }

    /// Nor through an address of the grant that was let through before the offer.
    func testRedirectUnderWayGivesNoSecondOffer() async throws {
        page.proxy.serve("allowed.example.com/r", .init(status: 302, headers: ["Location": "http://id.example.net/"], held: true))
        for isPopup in [false, true] {
            offers = []
            let asked = page.proxy.requests.count
            try await page.show("/start")
            try page.boundary.ownerGestureAt = page.space.now
            if isPopup { try await page.popup("/r") } else { try await page.run("location.href='/r'") }
            await eventually("it is asked for") { page.proxy.requests.dropFirst(asked).contains("GET allowed.example.com/r") }
            try page.boundary.ownerGestureAt = page.space.now
            try await page.popup(login + "/")
            await eventually("it is offered") { offers.count == 1 }
            page.proxy.release()
            try await page.assertBlocked("id.example.net")
            XCTAssertEqual(offers, ["allowed.example.com>login.example.net"])
        }
    }

    /// The popup is refused and its opener stays, so nothing is blocked in the
    /// page; the address waits for the Allow.
    func testOfferFromAPopupKeepsItsAddress() async throws {
        try await page.show("/start", "<a id=a target=_blank href='\(login)/sso?state=1'>x</a>")
        try page.boundary.ownerGestureAt = page.space.now
        try await page.run("a.click()")
        await eventually("it is offered") { !offers.isEmpty }
        XCTAssertNil(try page.boundary.blockedURL)
        XCTAssertEqual(page.view.url?.path(), "/start")
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        let url = try XCTUnwrap(page.boundary.offeredURL("login.example.net"))
        try page.boundary.load(url, for: .owner)
        await page.shown(login + "/sso?state=1")
        XCTAssertNil(try page.boundary.offeredURL("id.example.net"), "only the host that was offered")
        // A new grant starts without it.
        try await page.install(["allowed.example.com"])
        XCTAssertNil(try page.boundary.offeredURL("login.example.net"))
    }

    // MARK: - A WebKit that does not tell redirects

    func testUnknownRedirectOfTheAgentStaysTheAgents() async throws {
        try await open { _ in .unknown }
        try await page.boundary.allowSignin(host: "login.example.net")
        try await page.boundary.setSigninOpen(true)
        page.proxy.serve("allowed.example.com/r", .redirect(login + "/"))
        for gesture in [nil, page.space.now] {
            try await page.show("/start")
            try page.boundary.ownerGestureAt = gesture
            try page.go("http://allowed.example.com/r")
            try await page.assertBlocked("login.example.net")
        }
        page.proxy.serve("allowed.example.com/out", .redirect("http://other.example.net/"))
        try page.boundary.ownerGestureAt = page.space.now
        try page.go("http://allowed.example.com/out")
        try await page.assertBlocked()
        XCTAssertEqual(offers, [])
        page.assertNotContacted("login.example.net")
        // Once the agent's page is there, the page's own navigations are its own.
        try await page.show("/start")
        try await page.run("location.href='\(login)/'")
        await page.shown(login + "/")
    }
}
