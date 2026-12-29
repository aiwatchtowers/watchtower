import AppKit
import WebKit
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Who holds the browser (spec §8), on a clock of the test's.
@MainActor
final class BrowserWheelTests: XCTestCase {
    private let clock = TowerTestClock()
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []

    private static let button = """
        <button onclick="document.body.dataset.hits = Number(document.body.dataset.hits || 0) + 1">Order</button>
        """

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
    }

    private func fixture(
        connect: Int64? = nil, html: String = button, _ change: (BoundaryFixture) async throws -> Void = { _ in }
    ) async throws -> BoundaryFixture {
        try WindowServerTestGate.skipIfAbsent()
        let fixture = try await BoundaryFixture(connect: connect, wheelClock: clock)
        made.append(fixture)
        windows.append(fixture.window())
        try await change(fixture)
        try await fixture.open(html: html)
        _ = try await fixture.read()
        return fixture
    }

    /// The owner went to a page of another site.
    private func onForeignPage(_ browser: BoundaryFixture) async throws {
        try await browser.visitForeign()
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

    /// A sign-in window covers the page: the page's own script cannot give it the
    /// keyboard, inner views included, and what the owner types never reaches it. Once
    /// the window closes the page may have the keyboard again.
    func testCoveredPageCannotTakeTheKeyboardByScript() async throws {
        let browser = try await fixture(html: "<input id=i aria-label=Name>")
        let window = windows[0]
        let content = try XCTUnwrap(window.contentView)
        window.contentView = NSView(frame: content.frame)
        window.contentView?.addSubview(browser.view)
        let page = try XCTUnwrap(browser.view as? BrowserWebView)
        browser.instance.wheel.takeOver()

        let popup = browser.instance.openPopup(WKWebViewConfiguration(), boundary: try browser.boundary)
        popup.view.frame = browser.view.frame
        window.contentView?.addSubview(popup.view)
        try await browser.run("document.getElementById('i').focus()")
        try await browser.settle()
        XCTAssertFalse(page.hasKeyboard, "\(String(describing: window.firstResponder))")
        window.sendEvent(try key("x", in: window))
        try await browser.settle()
        let covered = try await browser.text("document.getElementById('i').value")
        XCTAssertEqual(covered, "", "a key reached the covered page")

        popup.close()
        try await browser.run("document.getElementById('i').blur(); document.getElementById('i').focus()")
        await eventually("the page took the keyboard") { page.hasKeyboard }
        window.sendEvent(try key("y", in: window))
        try await browser.settle()
        let uncovered = try await browser.text("document.getElementById('i').value")
        XCTAssertEqual(uncovered, "y", "the same key reaches the page once it is uncovered")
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

    /// The MCP server of a connect run ends a call before a minute is up.
    func testConnectRunWaitsTenSecondsForTheWheel() async throws {
        for (connect, wait) in [(Int64(7), Duration.seconds(10)), (nil, .seconds(60))] {
            let browser = try await fixture(connect: connect), what = browser.instance.key.wire
            browser.instance.wheel.takeOver()
            let start = clock.now.offset
            let act = await waitingAct(browser)
            await eventually("the act and the wheel's return wait for the time") { clock.sleeperCount == 2 }
            guard clock.hasSleeper(at: start + wait) else { return XCTFail("\(what) does not wait \(wait)") }
            clock.advance(by: wait)
            let answer = try await act.value
            XCTAssertEqual(answer.error?.code, .ownerWheel, what)
            XCTAssertEqual(answer.error?.message, "the owner is using the browser, try again later", what)
            XCTAssertEqual(browser.instance.wheel.holder, .owner, what)
            let none = try await hits(browser)
            XCTAssertEqual(none, "0", what)
            browser.instance.wheel.giveBack()
            await eventually("no time runs") { clock.sleeperCount == 0 }
        }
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
        // The wheel's clock stands still: only the stop can end the wait.
        browser.host.stop()
        // An answer that still got out says so; else the connection went first.
        if let line = await second.line() { XCTAssertTrue(line.contains(#""error""#), line) }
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

    /// The owner goes to a page of another site while a command runs: the action is done,
    /// and nothing of his page comes with the answer.
    func testOwnerNavigationDuringARunningActEndsItAsNow() async throws {
        let browser = try await fixture(html: "<button>Order</button>")
        _ = try await browser.read()
        browser.proxy.serve(BoundaryFixture.foreign + "/in", .html("<title>SECRET</title>"))
        let boundary = try browser.boundary, foreign = try BoundaryFixture.url(BoundaryFixture.foreignPage)
        let wheel = browser.instance.wheel
        browser.host.commands.beforeInput = {
            wheel.takeOver()
            boundary.load(foreign)
        }
        let acted = try await browser.act("o1")
        browser.host.commands.beforeInput = {}
        XCTAssertEqual(acted.error?.code, .outsideGrant, acted.line)
        XCTAssertTrue(acted.error?.message.hasPrefix("the action is done") ?? false, acted.line)
        XCTAssertFalse(acted.line.contains("SECRET"), acted.line)
        XCTAssertEqual(browser.view.url?.absoluteString, BoundaryFixture.foreignPage)

        browser.instance.wheel.giveBack()
        try await browser.open(html: "<title>Page</title>")
        let script = await browser.waitingScript()
        try await browser.visitForeign("<title>SECRET</title>")
        let ended = try await script.value
        XCTAssertEqual(ended.error?.code, .ownerWheel, ended.line)
        XCTAssertEqual(ended.text("json"), "", ended.line)
        XCTAssertFalse(ended.line.contains("SECRET"), ended.line)
        XCTAssertEqual(browser.instance.crashes, 0)
    }

    /// What the owner opened is not stopped by an `open` of the agent's that gives up.
    func testLateOpenDoesNotStopTheOwnersLoad() async throws {
        let browser = try await fixture()
        let boundary = try browser.boundary
        let id = try boundary.load(BoundaryFixture.url("http://allowed.example.com/page"))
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

    func testNoAutoReturnOnAForeignPage() async throws {
        let browser = try await fixture()
        try await onForeignPage(browser)
        clock.advance(by: .seconds(121))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        XCTAssertEqual(browser.view.url?.absoluteString, BoundaryFixture.foreignPage)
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

        browser.instance.endSignin(.done)
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        XCTAssertTrue(browser.instance.wheel.isFree)
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner, "a later input takes it again")
    }

    func testTimerRestartsBackOnGrantedHost() async throws {
        let browser = try await fixture()
        try await onForeignPage(browser)
        clock.advance(by: .seconds(600))
        try browser.go("http://allowed.example.com/page")
        await browser.shown("http://allowed.example.com/page")
        await eventually("the time runs") { clock.hasSleeper(at: .seconds(720)) }
        clock.advance(by: .seconds(120))
        await eventually("the wheel is back") { browser.instance.wheel.holder == .agent }
    }

    // MARK: - Giving back

    func testGiveBackClosesTheForeignPage() async throws {
        let browser = try await fixture()
        try await onForeignPage(browser)
        let looked = try await browser.command("screenshot")
        XCTAssertEqual(looked.error?.code, .ownerWheel)
        browser.instance.wheel.giveBack()
        XCTAssertFalse(try browser.boundary.isOnForeignPage)
        try await browser.assertClosed()
    }

    // MARK: - A connect run that is over

    private func retired() async throws -> BoundaryFixture {
        let browser = try await BoundaryFixture(connect: 7, wheelClock: clock)
        made.append(browser)
        try await browser.open(html: Self.button)
        browser.host.retireConnectRun(7)
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        return browser
    }

    /// The last page is the owner's for as long as he likes.
    func testTimerIsOffForARetiredConnectRun() async throws {
        let browser = try await retired()
        browser.instance.wheel.ownerInput(at: browser.space.now)
        XCTAssertEqual(clock.sleeperCount, 0)
        clock.advance(by: .seconds(5000))
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        XCTAssertTrue(browser.host.connectRunHasBrowser(7))
        XCTAssertEqual(browser.view.url?.absoluteString, "http://allowed.example.com/page")
        let refused = try await browser.command("read")
        XCTAssertEqual(refused.error?.code, .unknownKey)
        browser.host.retireConnectRun(7)
        XCTAssertTrue(browser.host.connectRunHasBrowser(7), "a second time is nothing")
    }

    /// D15: nobody is left to give it back to, so he is done with it.
    func testGiveBackClosesARetiredConnectRunsBrowser() async throws {
        let browser = try await retired()
        var ended: [Int64] = []
        browser.host.onConnectRunEnded = { ended.append($0) }
        let grant = try XCTUnwrap(browser.instance.grant?.id)
        browser.instance.wheel.giveBack()
        XCTAssertEqual(ended, [7])
        XCTAssertFalse(browser.host.connectRunHasBrowser(7))
        XCTAssertEqual(browser.instance.closed?.code, .closed)
        try await eventually("the grant ends") { try browser.space.endedAt(grant) != nil }
        browser.instance.wheel.giveBack()
        XCTAssertEqual(ended, [7], "once")
    }

    /// The CLI's clear of a result does not close what the owner is using.
    func testForgottenSigninLeavesTheOwnersPage() async throws {
        let browser = try await fixture()
        try await onForeignPage(browser)
        browser.instance.signin = BrowserSignin(host: BoundaryFixture.allowed, ref: "ask:1")
        browser.instance.forgetSignin()
        XCTAssertNil(try browser.boundary.closedURL)
        XCTAssertEqual(browser.view.url?.absoluteString, BoundaryFixture.foreignPage)
    }

    func testNewGrantGivesWheelToAgent() async throws {
        let browser = try await fixture()
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        try await browser.install([BoundaryFixture.other])
        XCTAssertEqual(browser.instance.wheel.holder, .agent)
        XCTAssertNil(try browser.boundary.ownerGestureAt)
    }

    // MARK: - A page a script of the agent ran in

    /// What the owner typed there, and the page itself, survive the take.
    func testTakeAfterAScriptKeepsThePage() async throws {
        let browser = try await fixture(html: "<input id=i><script>var old = 1</script>")
        let ran = try await browser.command("eval", ["js": "document.title = 'touched'; return 1"])
        XCTAssertNil(ran.error, ran.line)
        try await browser.run("i.value = 'typed'")
        let loads = try browser.boundary.loads.begun
        try browser.click(in: windows[0])
        XCTAssertEqual(browser.instance.wheel.holder, .owner)
        try await browser.settle()
        let left = try await browser.text("typeof old + i.value + document.title")
        XCTAssertEqual(left, "numbertypedtouched")
        XCTAssertEqual(try browser.boundary.loads.begun, loads)
        XCTAssertTrue(try browser.boundary.scriptRan)
    }

    /// A sign-in is another matter: the page's timer, say, would run while the owner types
    /// his password.
    func testLoginOpenEndsThePageOfAScriptFirst() async throws {
        let browser = try await fixture()
        let ran = try await browser.command("eval", ["js": "document.title = 'touched'; return 1"])
        XCTAssertNil(ran.error, ran.line)
        let opened = try await browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertNil(opened.error, opened.line)
        XCTAssertFalse(try browser.boundary.scriptRan)
        await eventually("the page is new") { !browser.view.isLoading && browser.view.title != "touched" }
        XCTAssertEqual(browser.instance.crashes, 0)
    }
}

private extension BoundaryFixture {
    /// Sends a command over a connection of its own.
    func behindFree(_ cmd: String, _ args: [String: Any]) async throws -> CommandAnswer {
        let client = try await space.client()
        _ = try await client.ensure()
        return CommandAnswer(response: try await client.call(cmd, args: Self.json(args)))
    }
}
