import AppKit
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// What waits (an Allow, an opening of the sign-in hosts, a command of the agent's)
/// against what changes the browser meanwhile.
@MainActor
final class BrowserWheelRaceTests: XCTestCase {
    private var browser: BoundaryFixture!
    private var window: NSWindow?
    /// Holds the compiling of sign-in rules, and of those of a grant.
    private var signinRules: BrowserGate?
    private var grantRules: BrowserGate?
    private var signinRulesFail = false

    private static let login = "login.example.net"
    private static let id = "id.example.net"

    override func setUp() async throws {
        let compile: @MainActor (String, [String]) async throws -> Void = { [weak self] name, _ in
            guard let self else { return }
            let isSignin = name.contains("-signin")
            await (isSignin ? self.signinRules : self.grantRules)?.pass()
            if isSignin, self.signinRulesFail { throw BrowserWire.Failure(.failed, "no rules") }
        }
        browser = try await BoundaryFixture(compile: compile)
    }

    override func tearDown() async throws {
        signinRules?.open()
        grantRules?.open()
        browser?.end()
        (browser, window) = (nil, nil)
    }

    private var wheel: BrowserWheel { browser.instance.wheel }

    private func allow(_ host: String) throws -> Task<Void, Error> {
        let boundary = try browser.boundary
        return Task { try await boundary.allowSignin(host: host) }
    }

    /// Sends a command over a connection of its own, which stands at the wheel.
    private func atTheWheel(_ cmd: String, _ args: [String: Any]) async throws -> Task<CommandAnswer, Error> {
        let client = try await browser.space.client()
        _ = try await client.ensure()
        let json = try BoundaryFixture.json(args), before = wheel.waitingCount
        let call = Task { CommandAnswer(response: try await client.call(cmd, args: json, within: 40)) }
        await eventually("the \(cmd) waits") { wheel.waitingCount == before + 1 }
        return call
    }

    /// The owner has the wheel while an `eval` runs, until `endScript`.
    private func ownerDuringAScript() async throws -> Task<CommandAnswer, Error> {
        try await browser.open(html: "<title>Page</title>")
        let script = await browser.waitingScript()
        wheel.takeOver()
        return script
    }

    // MARK: - An Allow and the command that runs

    /// A script of the agent ran in the page, so the hosts open on a new one: not before
    /// the click has done its work, or it would be lost and called a success.
    func testAllowDuringARunningActWaitsForItsEnd() async throws {
        try WindowServerTestGate.skipIfAbsent()
        window = browser.window()
        try await browser.open(html: """
            <button onclick="fetch('/pressed'); setTimeout(() => fetch('/done'), 1000)">Order</button><script>
            const timer = setInterval(() => { document.documentElement.dataset.tick = Date.now() }, 50)
            </script>
            """)
        let touched = try await browser.command("eval", ["js": "return 1"])
        XCTAssertNil(touched.error, touched.line)
        _ = try await browser.read()
        let act = Task { try await browser.act("o1") }
        await eventually("the act runs") { browser.proxy.contacted("/pressed") }
        wheel.takeOver()
        let allowing = try allow(Self.login)
        await eventually("the host is kept") { (try? browser.boundary.signinHosts) == [Self.login] }
        await eventually("the click has done its work") { browser.proxy.contacted("/done") }
        XCTAssertFalse(try browser.boundary.signinOpen)
        XCTAssertEqual(try browser.boundary.signinOpenings, 0, "the page is the same")
        // The act goes on for as long as the page changes, 10 s at most.
        try await browser.run("clearInterval(timer)")
        let answer = try await act.value
        XCTAssertNil(answer.error, answer.line)
        try await allowing.value
        XCTAssertTrue(try browser.boundary.signinOpen)
        XCTAssertFalse(try browser.boundary.isAgentTouched, "the owner signs in on a new page")
    }

    /// Nothing an Allow may wait for waits for the Allow.
    func testAllowDuringALoginOpenFinishes() async throws {
        try await browser.open(html: "<button>Order</button>")
        _ = try await browser.read()
        try await browser.boundary.allowSignin(host: Self.login)
        let gate = BrowserGate()
        signinRules = gate
        let opening = Task { try await browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"]) }
        await eventually("it compiles") { gate.arrived == 1 }
        let allowing = try allow(Self.id)
        await eventually("the Allow opens too, without a turn") { gate.arrived == 2 }
        gate.open()
        try await ending("the Allow") { _ = await allowing.result }
        try await allowing.value
        let opened = try await opening.value
        XCTAssertNil(opened.error, opened.line)
        XCTAssertEqual(try browser.boundary.signinHosts, [Self.login, Self.id])

        // The sign-in is open and an act waits for its end.
        let act = try await atTheWheel("act", ["ref": "o1", "action": "click"])
        let more = try allow("more.example.net")
        try await ending("the Allow") { _ = await more.result }
        try await more.value
        XCTAssertEqual(wheel.waitingCount, 1, "the act still waits")
        XCTAssertTrue(try browser.boundary.signinOpen)
        XCTAssertEqual(try browser.boundary.signinHosts, [Self.login, Self.id, "more.example.net"])
        try await browser.instance.endSignin(.done)
        _ = try await act.value
    }

    /// The wheel goes back, or the sign-in ends, before its turn: kept and closed.
    func testAllowWhoseTurnComesTooLateOpensNothing() async throws {
        for isSignin in [false, true] {
            if isSignin {
                browser.end()
                try await setUp()
            }
            let script = try await ownerDuringAScript(), boundary = try browser.boundary
            if isSignin { browser.instance.signin = BrowserSignin(host: BoundaryFixture.allowed, ref: "ask:1") }
            let allowing = try allow(Self.login)
            await eventually("the Allow waits its turn") { browser.instance.waitingCalls == 1 }
            if isSignin { try await browser.instance.endSignin(.done) } else { wheel.giveBack() }
            try await browser.endScript()
            _ = try await script.value
            let result = await allowing.result
            XCTAssertThrowsError(try result.get()) { XCTAssertEqual($0 as? BrowserWire.Failure, BrowserBoundary.overtaken) }
            XCTAssertFalse(boundary.signinOpen)
            XCTAssertEqual(boundary.signinHosts, [Self.login])
            boundary.load(try BoundaryFixture.url("http://\(Self.login)/"), for: .owner)
            try await browser.assertBlocked(Self.login)
            browser.assertNotContacted(Self.login)
        }
    }

    /// Stop while it waits its turn.
    func testAllowThatWaitsItsTurnHearsOfTheClose() async throws {
        let script = try await ownerDuringAScript(), boundary = try browser.boundary
        let allowing = try allow(Self.login)
        await eventually("the Allow waits its turn") { browser.instance.waitingCalls == 1 }
        await browser.host.stopBrowser(browser.key)
        try await ending("the Allow") { _ = await allowing.result }
        let result = await allowing.result
        XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .closed) }
        XCTAssertFalse(boundary.signinOpen)
        let ended = try await script.value
        XCTAssertEqual(ended.error?.code, .closed, ended.line)
    }

    /// A newer grant is being installed while the Allow waits its turn: it starts
    /// without sign-in hosts.
    func testAllowThatWaitsForANewGrantThrows() async throws {
        let gate = BrowserGate()
        grantRules = gate
        wheel.takeOver()
        let installing = Task { try await browser.install([BoundaryFixture.allowed]) }
        await eventually("it compiles") { gate.arrived == 1 }
        let allowing = try allow(Self.login)
        await eventually("the Allow waits its turn") { browser.instance.waitingCalls == 1 }
        gate.open()
        let installed = try await installing.value
        XCTAssertNil(installed.error)
        let result = await allowing.result
        XCTAssertThrowsError(try result.get()) { XCTAssertEqual(($0 as? BrowserWire.Failure)?.code, .noGrant) }
        XCTAssertFalse(try browser.boundary.signinOpen)
        XCTAssertEqual(try browser.boundary.signinHosts, [])
    }

    // MARK: - What went wrong with an opening

    /// Taken, given back while the rules compile, and taken again: the first opening
    /// lost, which is no failure, and the second one goes on.
    func testOvertakenOpeningIsNoFailure() async throws {
        try await browser.boundary.allowSignin(host: Self.login)
        let first = BrowserGate(), second = BrowserGate()
        signinRules = first
        wheel.takeOver()
        await eventually("the first compiles") { first.arrived == 1 }
        wheel.giveBack()
        wheel.takeOver()
        signinRules = second
        first.open()
        await eventually("the second compiles") { second.arrived == 1 }
        XCTAssertNil(browser.instance.signinFailure)
        second.open()
        await eventually("the hosts are open") { (try? browser.boundary.signinOpen) == true }
        XCTAssertNil(browser.instance.signinFailure)
    }

    func testAllowThatOpensClearsTheFailure() async throws {
        try await browser.boundary.allowSignin(host: Self.login)
        signinRulesFail = true
        wheel.takeOver()
        await eventually("the failure is told") { browser.instance.signinFailure != nil }
        signinRulesFail = false
        try await browser.boundary.allowSignin(host: Self.id)
        XCTAssertTrue(try browser.boundary.signinOpen)
        XCTAssertNil(browser.instance.signinFailure)
    }

    // MARK: - A command and a newer grant

    private func assertOutdated(_ answer: CommandAnswer, _ cmd: String, line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .failed, "\(cmd): \(answer.line)", line: line)
        XCTAssertTrue(answer.error?.message.contains("new grant") ?? false, "\(cmd): \(answer.line)", line: line)
    }

    func testOpenThatWaitsForTheWheelDoesNotRunUnderANewGrant() async throws {
        try await browser.open(html: "<title>Page</title>")
        browser.proxy.serve("allowed.example.com/late", .html("<title>Late</title>"))
        wheel.takeOver()
        let late = ["url": "http://allowed.example.com/late"]
        let call = try await atTheWheel("open", late), asked = try browser.boundary.loads.asked.id
        let installed = try await browser.install([BoundaryFixture.allowed])
        XCTAssertNil(installed.error)
        assertOutdated(try await call.value, "open")
        browser.assertNotContacted("/late")
        XCTAssertEqual(try browser.boundary.loads.asked.id, asked, "the new view was asked for nothing")
        let again = try await browser.command("open", late)
        XCTAssertNil(again.error, again.line)
        XCTAssertEqual(again.text("title"), "Late")
    }

    /// Behind a script that runs: the new grant first, then every command there is, sent
    /// under the old one.
    func testCommandThatWaitsItsTurnDoesNotRunUnderANewGrant() async throws {
        try await browser.open(html: "<title>Page</title>")
        browser.proxy.serve("allowed.example.com/late", .html("<title>Late</title>"))
        let late = ["url": "http://allowed.example.com/late"]
        let commands: [(String, [String: Any])] = [
            ("open", late), ("read", ["mode": "text"]), ("act", ["ref": "o1", "action": "click"]), ("eval", ["js": "return 1"]),
            ("screenshot", [:]), ("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"]), ("login_state", [:]),
            ("cookies", ["host": BoundaryFixture.allowed])
        ]
        let script = await browser.waitingScript(), asked = try browser.boundary.loads.asked.id
        let grant = try browser.space.grant(browser.key, instance: browser.instance.id.uuidString, granted: [BoundaryFixture.allowed]).id
        let installing = try await browser.behind("install_grant", ["grant_id": grant, "cookies": [Any]()])
        var calls: [(String, Task<CommandAnswer, Error>)] = []
        for (cmd, args) in commands { calls.append((cmd, try await browser.behind(cmd, args))) }
        try await browser.endScript()
        let ran = try await script.value
        XCTAssertNil(ran.error, "it ended under its own grant: \(ran.line)")
        let installed = try await installing.value
        XCTAssertNil(installed.error, installed.line)
        for (cmd, call) in calls { assertOutdated(try await call.value, cmd) }
        XCTAssertEqual(browser.instance.grant?.id, grant)
        XCTAssertNil(browser.instance.signin)
        browser.assertNotContacted("/late")
        XCTAssertEqual(try browser.boundary.loads.asked.id, asked, "the new view was asked for nothing")
        XCTAssertFalse(try browser.boundary.isAgentTouched)

        let opened = try await browser.command("open", late)
        XCTAssertNil(opened.error, opened.line)
        for (cmd, args) in commands where ["read", "eval", "login_state", "cookies"].contains(cmd) {
            let again = try await browser.command(cmd, args)
            XCTAssertNil(again.error, "\(cmd): \(again.line)")
        }
    }
}
