import AppKit
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Who holds the browser (spec §8), on a clock of the test's.
@MainActor
final class BrowserWheelTests: XCTestCase {
    private let clock = TowerTestClock()
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []

    private static let signin = "login.example.net"
    private static let button = """
        <button onclick="document.body.dataset.hits = Number(document.body.dataset.hits || 0) + 1">Order</button>
        """

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
    }

    private func fixture(html: String = button, _ change: (BoundaryFixture) async throws -> Void = { _ in }) async throws -> BoundaryFixture {
        try WindowServerTestGate.skipIfAbsent()
        let fixture = try await BoundaryFixture(wheelClock: clock)
        made.append(fixture)
        windows.append(fixture.window())
        try await change(fixture)
        try await fixture.open(html: html)
        _ = try await fixture.read()
        return fixture
    }

    /// The page is on a sign-in host, where the owner went.
    private func onSigninHost(_ browser: BoundaryFixture) async throws {
        try await browser.boundary.allowSignin(host: Self.signin)
        browser.instance.wheel.takeOver()
        await eventually("the sign-in hosts are open") { (try? browser.boundary.signinOpen) == true }
        browser.proxy.serve("\(Self.signin)/in", .html("Sign in"))
        try browser.boundary.load(BoundaryFixture.url("http://\(Self.signin)/in"), for: .owner)
        await browser.shown("http://\(Self.signin)/in")
        await eventually("no time runs there") { clock.sleeperCount == 0 }
    }

    private func hits(_ browser: BoundaryFixture) async throws -> String { try await browser.text("document.body.dataset.hits || 0") }

    /// Sends an act and waits until it stands at the wheel.
    private func waitingAct(_ browser: BoundaryFixture, line: UInt = #line) async -> Task<CommandAnswer, Error> {
        let call = Task { try await browser.act("o1") }
        await eventually("the act waits", line: line) { browser.instance.wheel.waitingCount == 1 }
        return call
    }

    private func key(_ characters: String, in window: NSWindow, _ flags: NSEvent.ModifierFlags = []) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: flags, timestamp: ProcessInfo.processInfo.systemUptime,
            windowNumber: window.windowNumber, context: nil, characters: characters, charactersIgnoringModifiers: characters,
            isARepeat: false, keyCode: 0
        ))
    }

    // MARK: - Whose input it is

    func testOwnerClickTakesWheel() async throws {
        let browser = try await fixture()
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        XCTAssertEqual(try browser.boundary.ownerGestureAt, browser.space.now)
    }

    func testOwnerKeyTakesWheel() async throws {
        let browser = try await fixture()
        browser.view.keyDown(with: try key("a", in: windows[0]))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
    }

    /// A command key that the page has no say in is none of the page's input.
    func testOnlyCommandKeysForThePageTakeWheel() async throws {
        let browser = try await fixture()
        _ = browser.view.performKeyEquivalent(with: try key("v", in: windows[0], .command))
        XCTAssertEqual(browser.instance.wheel.holder, .agent, "the keyboard is elsewhere")
        (browser.view as? BrowserWebView)?.mayTakeKeyboard = true
        XCTAssertTrue(windows[0].makeFirstResponder(browser.view))
        _ = browser.view.performKeyEquivalent(with: try key("c", in: windows[0], .command))
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        _ = browser.view.performKeyEquivalent(with: try key("v", in: windows[0], .command))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
    }

    func testAgentInputDoesNotTakeWheel() async throws {
        let browser = try await fixture()
        let clicked = try await browser.act("o1")
        XCTAssertNil(clicked.error, clicked.line)
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        let pressed = try await browser.act("o1", "press", "Enter")
        XCTAssertNil(pressed.error, pressed.line)
        try await browser.settle()
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        XCTAssertNil(try browser.boundary.ownerGestureAt)
    }

    /// The owner writes next to the browser: neither the agent nor its page takes the keyboard.
    func testAgentsPageDoesNotTakeTheKeyboard() async throws {
        let browser = try await fixture(html: "<input id=i autofocus aria-label=Name>")
        let content = try XCTUnwrap(windows[0].contentView)
        windows[0].contentView = NSView(frame: content.frame)
        windows[0].contentView?.addSubview(browser.view)
        let field = NSTextView(frame: NSRect(x: 0, y: 0, width: 50, height: 20))
        windows[0].contentView?.addSubview(field)
        XCTAssertTrue(windows[0].makeFirstResponder(field))
        try await browser.run("document.getElementById('i').blur(); document.getElementById('i').focus()")
        let typed = try await browser.act("o1", "type", "Ann")
        XCTAssertNil(typed.error, typed.line)
        try await browser.settle()
        let value = try await browser.text("document.getElementById('i').value")
        XCTAssertEqual(value, "Ann")
        XCTAssertTrue(windows[0].firstResponder === field, "\(String(describing: windows[0].firstResponder))")
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
    }

    // MARK: - The agent waits

    func testAgentActWaitsThenOwnerWheel() async throws {
        let browser = try await fixture()
        browser.instance.wheel.takeOver()
        let act = await waitingAct(browser)
        let text = try await browser.behindFree("read", ["mode": "text"])
        XCTAssertNil(text.error, text.line)
        XCTAssertEqual(browser.instance.wheel.waitingCount, 1, "read answered while the act waits")
        await eventually("2 wait for the time") { clock.sleeperCount == 2 }
        clock.advance(by: .seconds(60))
        let answer = try await act.value
        XCTAssertEqual(answer.error?.code, .ownerWheel)
        XCTAssertEqual(answer.error?.message, "the owner is using the browser, try again later")
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        let none = try await hits(browser)
        XCTAssertEqual(none, "0")
    }

    func testWaitingActGoesOnWhenWheelReturns() async throws {
        let browser = try await fixture()
        browser.instance.wheel.takeOver()
        let act = await waitingAct(browser)
        browser.instance.wheel.giveBack()
        let answer = try await act.value
        XCTAssertNil(answer.error, answer.line)
        await eventually("the act landed") { browser.instance.waitingCalls == 0 }
        let one = try await hits(browser)
        XCTAssertEqual(one, "1")
    }

    func testWaitingActDroppedWhenClientLeaves() async throws {
        let browser = try await fixture()
        browser.instance.wheel.takeOver()
        let second = try await browser.space.client()
        _ = try await second.ensure()
        try second.send(#"{"args":{"action":"click","ref":"o1"},"cmd":"act","id":9}"#)
        await eventually("the act waits") { browser.instance.wheel.waitingCount == 1 }
        second.close()
        await eventually("nobody waits") { browser.instance.wheel.waitingCount == 0 }
        browser.instance.wheel.giveBack()
        try await browser.settle()
        let none = try await hits(browser)
        XCTAssertEqual(none, "0")
    }

    /// Stop, or Watchtower quits: the one who waits hears of it at once.
    func testWaitingActAnsweredWhenBrowserCloses() async throws {
        let browser = try await fixture()
        browser.instance.wheel.takeOver()
        let second = try await browser.space.client()
        _ = try await second.ensure()
        try second.send(#"{"args":{"action":"click","ref":"o1"},"cmd":"act","id":9}"#)
        await eventually("the act waits") { browser.instance.wheel.waitingCount == 1 }
        let stopped = ContinuousClock.now
        browser.host.stop()
        // An answer that still got out says so; else the connection went first.
        if let line = await second.line() { XCTAssertTrue(line.contains(#""error""#), line) }
        XCTAssertLessThan(stopped.duration(to: .now), .seconds(5), "not only the client's own time was up")
        XCTAssertEqual(browser.instance.wheel.waitingCount, 0)
        XCTAssertFalse(browser.instance.wheel.isFree)
        browser.instance.wheel.giveBack()
        var answers: [Bool] = []
        Task { answers.append(await browser.instance.wheel.waitForAgent(timeout: .seconds(60))) }
        await eventually("a closed wheel answers at once") { !answers.isEmpty }
        XCTAssertEqual(answers, [false])
    }

    /// The owner's click lands in the middle of an act: it ends as it would have,
    /// and the next one waits.
    func testRunningActionFinishesWhenOwnerClicks() async throws {
        let browser = try await fixture(html: """
            <button onclick="fetch('/pressed'); const end = Date.now() + 1500; while (Date.now() < end);
                document.body.dataset.hits = 1">Order</button>
            """)
        let act = Task { try await browser.act("o1") }
        await eventually("the act runs") { browser.proxy.contacted("/pressed") || browser.instance.injecting }
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        let answer = try await act.value
        XCTAssertNil(answer.error, answer.line)
        let one = try await hits(browser)
        XCTAssertEqual(one, "1")

        let next = await waitingAct(browser)
        browser.instance.wheel.giveBack()
        let after = try await next.value
        XCTAssertNil(after.error, after.line)
    }

    /// Sign-in hosts may take the page away, so they wait for the action that runs.
    func testHostsOpenAfterTheRunningAction() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        let script = await browser.waitingScript()
        browser.instance.wheel.takeOver()
        try await browser.settle()
        XCTAssertFalse(try browser.boundary.signinOpen)
        try await browser.endScript()
        let ended = try await script.value
        // It ran to its end, but the agent gets nothing from a page of the owner's turn.
        XCTAssertEqual(ended.error?.code, .ownerWheel, ended.line)
        XCTAssertEqual(ended.text("json"), "", ended.line)
        await eventually("the hosts are open") { (try? browser.boundary.signinOpen) == true }
    }

    /// What the owner opened is not stopped by an `open` of the agent's that gives up.
    func testLateOpenDoesNotStopTheOwnersLoad() async throws {
        let browser = try await fixture()
        let boundary = try browser.boundary
        let id = try boundary.load(BoundaryFixture.url("http://allowed.example.com/page"), for: .agent)
        await eventually("it is shown") { if case .shown = boundary.loads.asked.fate { true } else { false } }
        browser.instance.wheel.takeOver()
        browser.proxy.serve(BoundaryFixture.allowed + "/own", .html("own"))
        try await browser.run("location.href = '/own'")
        boundary.stopLoad(id)
        await browser.shown("http://allowed.example.com/own")
    }

    // MARK: - The time

    func testAutoReturnAfterTwoMinutes() async throws {
        let browser = try await fixture()
        try browser.click(in: windows[0])
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(120)) }
        clock.advance(by: .seconds(119))
        try browser.click(in: windows[0])
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(239)) }
        await eventually("the time before is gone") { clock.sleeperCount == 1 }
        clock.advance(by: .seconds(119))
        XCTAssertEqual(browser.instance.wheel.holder, .owner, "an input starts the time over")
        clock.advance(by: .seconds(1))
        await eventually("the wheel is back") { browser.instance.wheel.holder == .agent }
        XCTAssertNil(try browser.boundary.ownerGestureAt)
    }

    func testNoAutoReturnOnSigninHost() async throws {
        let browser = try await fixture()
        try await onSigninHost(browser)
        clock.advance(by: .seconds(600))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
    }

    func testNoAutoReturnWhileSigninOpen() async throws {
        let browser = try await fixture()
        let opened = try await browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertNil(opened.error, opened.line)
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        let act = await waitingAct(browser)
        await eventually("1 wait for the time") { clock.sleeperCount == 1 }
        clock.advance(by: .seconds(60))
        let refused = try await act.value
        XCTAssertEqual(refused.error?.code, .ownerWheel)
        XCTAssertTrue(refused.error?.message.contains("a sign-in is open") ?? false, refused.line)
        browser.instance.wheel.takeOver()
        await eventually("no time runs") { clock.sleeperCount == 0 }
        clock.advance(by: .seconds(600))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        // One that is open is told about, whoever has the wheel.
        let second = try await browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:2"])
        XCTAssertEqual(second.text("ref"), "ask:1", second.line)

        try await browser.instance.endSignin(.done)
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        XCTAssertTrue(browser.instance.wheel.isFree)
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner, "a later input takes it again")
    }

    func testTimerRestartsBackOnGrantedHost() async throws {
        let browser = try await fixture()
        try await onSigninHost(browser)
        clock.advance(by: .seconds(600))
        try browser.boundary.load(BoundaryFixture.url("http://allowed.example.com/page"), for: .owner)
        await browser.shown("http://allowed.example.com/page")
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(720)) }
        clock.advance(by: .seconds(120))
        await eventually("the wheel is back") { browser.instance.wheel.holder == .agent }
    }

    // MARK: - Giving back

    func testGiveBackClosesSigninHost() async throws {
        let browser = try await fixture()
        try await onSigninHost(browser)
        let looked = try await browser.command("screenshot")
        XCTAssertEqual(looked.error?.code, .ownerWheel)
        browser.instance.wheel.giveBack()
        XCTAssertFalse(try browser.boundary.signinOpen)
        try await browser.assertBlocked(Self.signin)
    }

    /// Given back before the hosts were open: they stay closed.
    func testGiveBackWhileSigninHostsOpen() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        browser.instance.wheel.takeOver()
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        browser.instance.wheel.giveBack()
        _ = try await browser.read()
        try await browser.settle()
        XCTAssertFalse(try browser.boundary.signinOpen)
        XCTAssertNil(browser.instance.signinFailure)
    }

    /// The CLI's clear of a result does not close what the owner is using.
    func testForgottenSigninLeavesTheOwnersHosts() async throws {
        let browser = try await fixture()
        try await onSigninHost(browser)
        browser.instance.signin = BrowserSignin(host: BoundaryFixture.allowed, ref: "ask:1")
        try await browser.instance.forgetSignin()
        XCTAssertTrue(try browser.boundary.signinOpen)
        XCTAssertEqual(browser.view.url?.host(), Self.signin)
    }

    func testNewGrantGivesWheelToAgent() async throws {
        let browser = try await fixture()
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        try await browser.install([BoundaryFixture.other])
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        XCTAssertNil(try browser.boundary.ownerGestureAt)
    }

    /// The page's own timer is ended before a sign-in host may load; when macOS
    /// cannot do that, the hosts stay closed and the owner keeps the wheel.
    func testTakeEndsThePageOfAScriptFirst() async throws {
        let browser = try await fixture()
        try await browser.boundary.allowSignin(host: Self.signin)
        let ran = try await browser.command("eval", ["js": "document.title = 'touched'; return 1"])
        XCTAssertNil(ran.error, ran.line)
        browser.instance.wheel.takeOver()
        await eventually("the hosts are open") { (try? browser.boundary.signinOpen) == true }
        await eventually("the page is new") { !browser.view.isLoading && browser.view.title != "touched" }
        XCTAssertNil(browser.instance.signinFailure)
    }

    func testHostsThatCannotOpenLeaveTheOwnerTheWheel() async throws {
        let compile: @MainActor (String, [String]) async throws -> Void = { id, _ in
            if id.contains("-signin") { throw BrowserWire.Failure(.failed, "no rules") }
        }
        let fixture = try await BoundaryFixture(wheelClock: clock, compile: compile)
        made.append(fixture)
        try await fixture.boundary.allowSignin(host: Self.signin)
        fixture.instance.wheel.takeOver()
        await eventually("the failure is told") { fixture.instance.signinFailure != nil }
        XCTAssertEqual(fixture.instance.wheel.holder, .owner)
        XCTAssertFalse(try fixture.boundary.signinOpen)
        fixture.instance.wheel.giveBack()
        XCTAssertNil(fixture.instance.signinFailure)
    }
}

private extension BoundaryFixture {
    /// Sends a command over a connection of its own.
    func behindFree(_ cmd: String, _ args: [String: Any]) async throws -> CommandAnswer {
        let client = try await space.client()
        _ = try await client.ensure()
        return CommandAnswer(response: try await client.call(cmd, args: Self.json(args), within: 10))
    }
}
