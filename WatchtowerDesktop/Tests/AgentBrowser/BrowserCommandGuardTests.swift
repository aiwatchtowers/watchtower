import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// What keeps a command off the owner's work, off a sign-in, and off a page or an
/// element that is not the one it was given.
@MainActor
final class BrowserCommandGuardTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        for fixture in made {
            fixture.end()
            fixture.instance.placement?.helper?.orderOut(nil)
        }
        made = []
        InputRecorder.stop()
        try await super.tearDown()
    }

    /// The page is where the app has it while nobody looks, and not hidden to WebKit.
    /// Without a window server it has no window; a test that needs one (`window`) is
    /// skipped then.
    private func fixture(html: String? = nil, window: Bool = true) async throws -> BoundaryFixture {
        if window { try WindowServerTestGate.skipIfAbsent() }
        let fixture = try await BoundaryFixture(placement: BrowserPlacement())
        made.append(fixture)
        if let html { try await fixture.open(html: html) }
        return fixture
    }

    private func refs(_ text: String) -> [String] {
        // Playwright has other marks in such brackets, `[active]` for one.
        text.matches(of: #/\[(?:ref=((?:f\d+)?e\d+)|(o\d+))\]/#).compactMap { ($0.output.1 ?? $0.output.2).map(String.init) }
    }

    private func assertGone(_ answer: CommandAnswer, line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .badArgs, answer.line, line: line)
        XCTAssertTrue(answer.error?.message.contains("ref gone, read again") ?? false, answer.line, line: line)
    }

    /// Two buttons that write down their clicks.
    private static let clicks = """
        <button onclick="out.textContent += 'A'">A</button><button onclick="out.textContent += 'B'">B</button><p id=out>clicks:</p>
        """

    // MARK: - The owner's wheel

    func testActionThatLosesTheWheelInTheQueueWaitsBesideIt() async throws {
        let browser = try await fixture(html: Self.clicks)
        _ = try await browser.read()
        let wheel = FakeWheel()
        browser.host.commands.mayAct = wheel.mayAct
        let script = await browser.waitingScript()
        let first = try await browser.behind("act", ["ref": "o1", "action": "click"])
        let second = try await browser.behind("act", ["ref": "o2", "action": "click"])
        wheel.isFree = false
        try await browser.endScript()
        _ = try await script.value
        await eventually("both wait for the wheel") { wheel.waiting == 2 }
        // They hold nobody up, and have done nothing.
        let text = try await browser.read("text")
        XCTAssertTrue(text.hasSuffix("clicks:"), text)
        XCTAssertTrue(wheel.limits.allSatisfy { $0 > .zero && $0 <= .seconds(60) }, "\(wheel.limits)")
        // Whichever hears of it first, the first to come is the first to act.
        wheel.isFree = true
        for call in [first, second] {
            let answer = try await call.value
            XCTAssertNil(answer.error)
        }
        let after = try await browser.read("text")
        XCTAssertTrue(after.hasSuffix("clicks:AB"), after)
    }

    /// The wheel comes back while a script runs, so the first action queues again
    /// behind those that came after it.
    func testActionThatComesBackBehindLaterOnesStillRunsFirst() async throws {
        let browser = try await fixture(html: Self.clicks)
        _ = try await browser.read()
        let wheel = FakeWheel()
        browser.host.commands.mayAct = wheel.mayAct
        let script = await browser.waitingScript()
        let first = try await browser.behind("act", ["ref": "o1", "action": "click"])
        let long = try await browser.behind("eval", ["js": """
            document.title = 'long'; await new Promise(done => addEventListener('end', done, { once: true })); return 1
            """])
        let second = try await browser.behind("act", ["ref": "o2", "action": "click"])
        let third = try await browser.behind("act", ["ref": "o1", "action": "click"])
        wheel.isFree = false
        try await browser.endScript()
        _ = try await script.value
        await eventually("the long script runs") { browser.view.title == "long" }
        await eventually("the first gave up its turn") { wheel.waiting == 1 && browser.instance.waitingCalls == 2 }
        wheel.isFree = true
        await eventually("the first is behind the others") { browser.instance.waitingCalls == 3 }
        try await browser.run("dispatchEvent(new Event('end'))")
        for call in [long, first, second, third] {
            let answer = try await call.value
            XCTAssertNil(answer.error, answer.line)
        }
        let text = try await browser.read("text")
        XCTAssertTrue(text.hasSuffix("clicks:ABA"), text)
    }

    func testActionThatWaitsForAnotherHearsOfTheCloseAtOnce() async throws {
        let browser = try await fixture(html: Self.clicks)
        let gate = BrowserGate()
        var asked = 0
        // The first never hears of the close: the second does not wait for it.
        browser.host.commands.mayAct = { _, _ in
            asked += 1
            if asked == 1 { await gate.pass() }
            return true
        }
        defer { gate.open() }
        let act = try BoundaryFixture.json(["ref": "o1", "action": "click"])
        var calls: [Task<BrowserWire.Response, Error>] = []
        for count in 1...2 {
            let client = try await browser.space.client()
            _ = try await client.ensure()
            calls.append(Task { try await client.call("act", args: act) })
            await eventually("\(count) came") { asked == count }
        }
        // A command later it waits for the first: nothing else is left for it to do.
        _ = try await browser.read()
        XCTAssertEqual(browser.instance.waitingCalls, 0)
        await browser.host.stopBrowser(browser.key)
        let second = try await calls[1].value
        XCTAssertEqual(second.error?.code, .closed)
        gate.open()
        let first = try await calls[0].value
        XCTAssertEqual(first.error?.code, .closed)
    }

    func testActionThatNeverGetsTheWheelBackNeverRuns() async throws {
        let browser = try await fixture(html: Self.clicks)
        _ = try await browser.read()
        let calls: [(String, [String: Any])] = [
            ("act", ["ref": "o1", "action": "click"]), ("open", ["url": "http://allowed.example.com/next"]),
            ("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        ]
        for (cmd, args) in calls {
            let wheel = FakeWheel()
            browser.host.commands.mayAct = wheel.mayAct
            let script = await browser.waitingScript()
            let call = try await browser.behind(cmd, args)
            wheel.isFree = false
            try await browser.endScript()
            _ = try await script.value
            await eventually("the \(cmd) waits for the wheel") { wheel.waiting == 1 }
            wheel.giveUp()
            let answer = try await call.value
            XCTAssertEqual(answer.error?.code, .ownerWheel, cmd)
        }
        let text = try await browser.read("text")
        XCTAssertTrue(text.hasSuffix("clicks:"), text)
        XCTAssertFalse(browser.proxy.contacted("/next"))
        XCTAssertNil(browser.instance.signin)
    }

    // MARK: - A sign-in page

    private static let secretPage = "http://accounts.example.net/in?code=SECRET"

    private func serveSecret(_ browser: BoundaryFixture) {
        browser.proxy.serve("accounts.example.net/in?code=SECRET", .html("<title>SECRET title</title><script>alert('SECRET alert')</script>"))
    }

    private func assertNoSecret(_ answer: CommandAnswer, _ browser: BoundaryFixture, line: UInt = #line) async throws {
        XCTAssertEqual(browser.view.url?.host(), BoundaryFixture.foreign, line: line)
        XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line, line: line)
        XCTAssertFalse(answer.line.contains("SECRET"), answer.line, line: line)
        XCTAssertEqual(browser.instance.takeDialogs(), [], line: line)
    }

    func testActThatEndsOnASigninPageTellsNothingOfIt() async throws {
        let browser = try await fixture(html: Self.clicks)
        _ = try await browser.read()
        serveSecret(browser)
        let boundary = try browser.boundary, wheel = browser.instance.wheel
        let url = try BoundaryFixture.url(Self.secretPage)
        browser.host.commands.beforeInput = {
            wheel.takeOver()
            boundary.load(url)
        }
        let answer = try await browser.act("o1")
        try await assertNoSecret(answer, browser)
        XCTAssertTrue(answer.error?.message.hasPrefix("the action is done; the browser now shows a sign-in page") ?? false, answer.line)
    }

    func testOpenThatEndsOnASigninPageTellsNothingOfIt() async throws {
        let browser = try await fixture(window: false)
        serveSecret(browser)
        browser.proxy.serve("allowed.example.com/away", .init(body: """
            <script>onload = () => setTimeout(() => { location.href = '\(Self.secretPage)' }, 0)</script>
            """, held: true))
        let call = Task { try await browser.command("open", ["url": "http://allowed.example.com/away"]) }
        await eventually("the page is on its way") { browser.proxy.contacted("/away") }
        browser.instance.wheel.takeOver()
        browser.proxy.release()
        let answer = try await call.value
        try await assertNoSecret(answer, browser)
    }

    /// The race of the test before, made to happen each time: the page counts as quiet at
    /// once, and its redirect is set, already due, while a look whether it is at rest waits
    /// in the page (behind a timer of the page that waits for the network). The look must
    /// not answer before the redirect is known.
    func testOpenWhosePageRedirectsWhileALookWaitsTellsNothingOfIt() async throws {
        let browser = try await fixture(window: false)
        serveSecret(browser)
        browser.proxy.serve("allowed.example.com/hold", .init(body: "", held: true))
        browser.proxy.serve("allowed.example.com/away", .html("""
            <script>onload = () => setTimeout(() => {
              const wait = new XMLHttpRequest();
              wait.open('GET', '/hold', false);
              wait.send();
              setTimeout(() => { location.href = '\(Self.secretPage)' }, 0);
            }, 0)</script>
            """))
        // Only a look sent once the page waits for the network: it runs after the timer that
        // waits, so the redirect is due by then. One the page ran before that timer may answer
        // before the redirect is known, and rightly: the redirect was not due when it ran.
        // Such a look, still out when the page waits, is ended by its time limit, which the
        // test's clock passes at once; the next one counts.
        let proxy = browser.proxy, time = BrowserTestTime(), looks = Looks()
        browser.host.commands.use(time)
        browser.host.commands.quiet = .zero
        browser.host.commands.probing = { [proxy, looks] in if proxy.contacted("/hold") { looks.counted += 1 } }
        let call = Task { [looks] in
            defer { looks.isOver = true }
            return try await browser.command("open", ["url": "http://allowed.example.com/away"])
        }
        await eventually("a look goes to the page that waits") {
            if looks.counted == 0, !looks.isOver, !looks.isPassed, proxy.contacted("/hold") {
                looks.isPassed = true
                time.jump(by: .seconds(2))
            }
            return looks.counted > 0 || looks.isOver
        }
        guard looks.counted > 0 else {
            proxy.release()
            return XCTFail("open ended before a look went to the page that waits: \((try? await call.value)?.line ?? "")")
        }
        browser.instance.wheel.takeOver()
        browser.proxy.release()
        let answer = try await call.value
        try await assertNoSecret(answer, browser)
    }

    func testDialogOfAForeignFrameIsDropped() async throws {
        let browser = try await fixture(window: false)
        serveSecret(browser)
        let answer = try await browser.open(html: """
            <script>alert('own')</script><iframe src="\(Self.secretPage)"></iframe>
            """)
        XCTAssertTrue(browser.proxy.contacted(BoundaryFixture.foreign))
        XCTAssertEqual(answer.dialogs, ["alert: own"])
        XCTAssertFalse(answer.line.contains("SECRET"), answer.line)
    }

    /// WebKit may tell of a page's commit after a script already runs in it. A page so
    /// marked is loaded anew when a sign-in opens: nothing the script left runs on.
    func testCommitDuringAScriptLeavesThePageMarked() async throws {
        let browser = try await fixture(html: "<title>Own</title>", window: false)
        let script = await browser.waitingScript("""
            setInterval(() => { fetch('/planted').catch(() => {}) }, 20);
            """)
        try browser.boundary.webView(browser.view, didCommit: nil)
        XCTAssertTrue(try browser.boundary.scriptRan)
        try await browser.endScript()
        _ = try await script.value
        XCTAssertTrue(try browser.boundary.scriptRan)
        await eventually("the timer runs") { browser.proxy.contacted("/planted") }
        try await browser.assertSigninEnds("/planted")
    }

    func testLateCommandsLeaveThePageOfASigninAlone() async throws {
        let browser = try await fixture(html: """
            <button onclick="const end = Date.now() + 9000; while (Date.now() < end);">Hang</button>
            """)
        _ = try await browser.read()
        let opened = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(opened.error)
        browser.host.commands.budget = { _ in .seconds(3) }
        // Such a page is hung by an act from before the sign-in, or by itself.
        browser.host.commands.mayAct = { _, _ in true }
        let loads = try browser.boundary.loads
        _ = try await browser.act("o1")
        let late = try await browser.act("o1")
        XCTAssertEqual(late.error?.code, .timeout)
        XCTAssertFalse(late.error?.message.contains("loaded again") ?? true, late.line)
        XCTAssertEqual(try browser.boundary.loads.begun, loads.begun)
        XCTAssertEqual(try browser.boundary.loads.committed, loads.committed)
    }

    // MARK: - Where a sign-in starts

    /// A sign-in goes where the site sends it, with nothing asked of the owner.
    func testLoginMayBeSentToAForeignHost() async throws {
        let browser = try await fixture(window: false)
        try await browser.signinSentToForeign()
        XCTAssertNil(try browser.boundary.blockedURL)
    }

    /// What is no public site stays closed, wherever it comes from.
    func testLoginSentToAClosedAddressIsBlocked() async throws {
        for host in ["192.0.2.1", "nas.local", "elsewhere.example.org:8443"] {
            let browser = try await fixture(window: false)
            browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
            browser.proxy.serve("allowed.example.com/", .redirect("http://\(host)/"))
            let opened = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
            XCTAssertNil(opened.error, opened.line)
            try await browser.assertBlocked(host)
            browser.assertNotContacted(host)
        }
    }

    // MARK: - Time

    /// A page with a picture that never comes: it never ends loading.
    private func endless(_ browser: BoundaryFixture) {
        browser.proxy.serve("allowed.example.com/held.png", .init(type: "image/png", held: true))
        browser.proxy.serve("allowed.example.com/endless", .html("""
            <title>Endless</title><button onclick="fetch('/count'); document.body.append('clicked')">Go</button><img src="/held.png">
            """))
    }

    private func count(_ browser: BoundaryFixture) -> Int { browser.proxy.requests.filter { $0.hasSuffix("/count") }.count }

    func testActOnAPageThatNeverEndsLoadingAnswersInTime() async throws {
        let browser = try await fixture()
        endless(browser)
        try browser.go("http://allowed.example.com/endless")
        await eventually("the page is there") { browser.view.title == "Endless" }
        _ = try await browser.read()
        browser.host.commands.budget = { _ in .seconds(8) }
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(answer["changed"], .bool(true))
        XCTAssertTrue(browser.view.isLoading)
        XCTAssertEqual(count(browser), 1, "\(browser.proxy.log)")
    }

    func testOpenOfAPageThatNeverEndsLoadingAnswersInTime() async throws {
        let browser = try await fixture(window: false)
        endless(browser)
        browser.host.commands.budget = { _ in .seconds(4) }
        let answer = try await browser.command("open", ["url": "http://allowed.example.com/endless"])
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(answer.text("title"), "Endless")
    }

    /// The agent's click sends a form and the page then hangs. The page that answers
    /// nothing is ended, and the form on its way is not sent again, nor is another
    /// request sent to its address in its place.
    func testFormOnItsWayIsNotSentAgainAfterATimeout() async throws {
        let browser = try await fixture(html: """
            <form method=post action=/sent><button name=a value=1 onclick="setTimeout(() => { for (;;) {} }, 100)">Send</button></form>
            """)
        let form = "allowed.example.com/sent"
        browser.proxy.serve(form, .init(body: "<!doctype html>sent", held: true))
        _ = try await browser.read()
        browser.host.commands.budget = { _ in .seconds(3) }
        let sent = try await browser.act("o1")
        XCTAssertTrue(browser.proxy.requests.contains("POST " + form), sent.line)
        let late = try await browser.command("eval", ["js": "1"])
        XCTAssertEqual(late.error?.code, .timeout, late.line)
        XCTAssertEqual(late.error?.message, BrowserCommands.endedNotLoaded)
        await eventually("the page has ended") { !browser.view.isLoading && browser.view.url?.path() != "/sent" }
        browser.proxy.release()
        try await browser.show("/start")
        XCTAssertEqual(browser.proxy.requests.filter { $0.hasSuffix(form) }, ["POST " + form], "\(browser.proxy.log)")
    }

    func testActWhoseTimeIsUpDoesNotAct() async throws {
        let browser = try await fixture(html: Self.clicks)
        _ = try await browser.read()
        let time = BrowserTestTime()
        browser.host.commands.use(time)
        // The time passes just before the event.
        var passed = 0
        browser.host.commands.beforeInput = {
            passed += 1
            time.jump(by: .seconds(20))
        }
        let answer = try await browser.act("o1")
        browser.host.commands.beforeInput = {}
        time.reset()
        XCTAssertEqual(passed, 1)
        XCTAssertEqual(answer.error?.code, .timeout)
        XCTAssertEqual(answer.error?.notRun, true)
        let text = try await browser.read("text")
        XCTAssertTrue(text.hasSuffix("clicks:"), text)
    }

    // MARK: - Events

    /// WebKit gives a key no page took to the app, which asks its menu first. That
    /// needs no window on the screen.
    func testKeyThePageIgnoresReachesNothingElseOfTheApp() async throws {
        let browser = try await fixture(html: "<div role=button tabindex=0>Deaf</div>")
        let (app, menu) = (NSApplication.shared, KeyMenu())
        let own = app.mainMenu
        app.mainMenu = menu
        defer { app.mainMenu = own }
        // The same way as the agent's, without its mark.
        let key = try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
            windowNumber: XCTUnwrap(browser.view.window).windowNumber, context: nil, characters: "y", charactersIgnoringModifiers: "y",
            isARepeat: false, keyCode: 16
        ))
        browser.view.keyDown(with: key)
        await eventually("a key no page took comes back to the app") { menu.keys == ["y"] }
        XCTAssertEqual(browser.instance.wheel.holder, .owner, "the owner's key took the wheel")
        browser.instance.wheel.giveBack()
        _ = try await browser.read()
        for key in ["Enter", "x", "ArrowDown"] {
            let answer = try await browser.act("o1", "press", key)
            XCTAssertNil(answer.error, answer.line)
        }
        // They come back one after the other: with this one, all before it have.
        browser.view.keyDown(with: key)
        await eventually("the owner's still come back") { menu.keys.last == "y" && menu.keys.count > 1 }
        XCTAssertEqual(menu.keys, ["y", "y"], "a key of the agent's came again as the owner's")
    }

    func testEventsOfAnActArriveAsTheAgents() async throws {
        let browser = try await fixture(html: "<input aria-label=Item><button>Send</button>")
        _ = try await browser.read()
        try InputRecorder.start(browser.instance)
        for (ref, action, text) in [("o1", "type", "ab"), ("o2", "click", nil), ("o2", "press", "Enter")] as [(String, String, String?)] {
            InputRecorder.seen = []
            let answer = try await browser.act(ref, action, text)
            XCTAssertNil(answer.error, answer.line)
            let types = Set(InputRecorder.seen.map(\.type))
            if action != "press" { XCTAssertTrue(types.isSuperset(of: [.leftMouseDown, .leftMouseUp]), action) }
            if action != "click" { XCTAssertTrue(types.isSuperset(of: [.keyDown, .keyUp]), action) }
            XCTAssertTrue(InputRecorder.seen.allSatisfy(\.injecting), action)
        }
    }

    func testNoKeyNameTraps() async throws {
        XCTAssertNil(BrowserInput.key(named: ""))
        XCTAssertNil(BrowserInput.key(named: "Shift+"))
        XCTAssertNil(BrowserInput.key(named: "Shift+ß"))
        XCTAssertNil(BrowserInput.key(named: "Shift+ŉ"))
        XCTAssertEqual(BrowserInput.key(named: "Shift+a")?.characters, "A")
        for family in ["👨‍👩‍👧‍👦", "Shift+👨‍👩‍👧‍👦"] {
            XCTAssertEqual(BrowserInput.key(named: family)?.characters, "👨‍👩‍👧‍👦")
        }
        let browser = try await fixture(html: "<input>")
        for name in ["", "Shift+ß", "Shift+ŉ"] {
            let answer = try await browser.act("o1", "press", name)
            XCTAssertEqual(answer.error?.code, .badArgs, name)
        }
    }

    // MARK: - Refs

    func testRefOfAnEarlierPageHitsNothing() async throws {
        for mode in ["outline", "aria"] {
            let browser = try await fixture(html: Self.clicks)
            let first = refs(try await browser.read(mode))
            XCTAssertEqual(first.count >= 2 ? first.first?.last : nil, mode == "outline" ? "1" : first.first?.last, "\(first)")
            var given = Set(first)
            let ways: [(String, () async throws -> Void)] = [
                ("another page", { try await browser.open(html: Self.clicks, at: "/second") }),
                ("the page again", { try await browser.run("location.reload()") }),
                ("the page before", { try await browser.run("history.back()") })
            ]
            for (way, go) in ways {
                let loads = try browser.boundary.loads.committed
                try await go()
                await eventually("\(way) is there") { (try? browser.boundary.loads.committed) != loads && !browser.view.isLoading }
                let now = refs(try await browser.read(mode))
                XCTAssertEqual(now.count, first.count, way)
                XCTAssertTrue(given.isDisjoint(with: now), "\(mode), \(way): \(now) after \(given)")
                for ref in first { assertGone(try await browser.act(ref)) }
                let text = try await browser.read("text")
                XCTAssertTrue(text.hasSuffix("clicks:"), "\(mode), \(way): \(text)")
                given.formUnion(now)
                let button = try XCTUnwrap(now.last { $0 != now.first } ?? now.first)
                XCTAssertLessThanOrEqual(button.count, 6)
                let answer = try await browser.act(button)
                XCTAssertNil(answer.error, answer.line)
            }
        }
    }

    func testCommitBetweenPlaceAndEventSendsNothing() async throws {
        let browser = try await fixture(html: Self.clicks + "<input aria-label=Item oninput=\"document.title = value\">")
        _ = try await browser.read()
        let (boundary, view) = (try browser.boundary, browser.view)
        browser.host.commands.beforeInput = { boundary.webView(view, didCommit: nil) }
        assertGone(try await browser.act("o1"))
        browser.host.commands.beforeInput = {}
        let text = try await browser.read("text")
        XCTAssertTrue(text.hasSuffix("clicks:"), text)

        let read = try await browser.read()
        let field = try XCTUnwrap(refs(read).last)
        var events = 0
        browser.host.commands.beforeInput = {
            events += 1
            if events == 4 { boundary.webView(view, didCommit: nil) } // The click and two keys came before.
        }
        let typed = try await browser.act(field, "type", "abcde")
        assertGone(typed)
        XCTAssertTrue(typed.error?.message.contains("at least 2 of 5 characters") ?? false, typed.line)
        browser.host.commands.beforeInput = {}
        await eventually("the keys before it landed") { view.title == "ab" }
        let after = try await browser.command("eval", ["js": "document.querySelector('input').value"])
        XCTAssertEqual(after.text("json"), #""ab""#)
    }

    func testTypingStopsWhereAKeyMovesTheKeyboard() async throws {
        let html = """
            <input aria-label=One><input aria-label=Two id=two><input aria-label=Three onkeydown="if (event.key === 'Enter') two.focus()">
            <textarea aria-label=Four></textarea>
            """
        for (ref, typed) in [("o1", "ab\tcd"), ("o3", "ab\ncd")] {
            let browser = try await fixture(html: html)
            _ = try await browser.read()
            let answer = try await browser.act(ref, "type", typed)
            XCTAssertEqual(answer.error?.code, .failed, answer.line)
            XCTAssertTrue(answer.error?.message.contains("3 of 5") ?? false, answer.line)
            let two = try await browser.command("eval", ["js": "two.value"])
            XCTAssertEqual(two.text("json"), #""""#, typed)
        }
        let browser = try await fixture(html: html)
        _ = try await browser.read()
        for (ref, typed) in [("o1", "ab\t"), ("o4", "a\nb")] {
            let answer = try await browser.act(ref, "type", typed)
            XCTAssertNil(answer.error, answer.line)
        }
        let four = try await browser.command("eval", ["js": "document.querySelector('textarea').value"])
        XCTAssertEqual(four.text("json"), #""a\nb""#)
    }

    /// The fields of a one-time code: each character moves the keyboard on.
    func testShortTextThatDoesNotStayInTheElementIsNoSuccess() async throws {
        let code = (1...4).map { "<input aria-label=N\($0) maxlength=1 oninput=\"this.nextElementSibling?.focus()\">" }.joined()
        // The second field would give the keyboard back, but it never gets a key to do it with.
        let twice = "<input aria-label=One oninput=\"two.focus()\"><input id=two aria-label=Two oninput=\"this.previousElementSibling.focus()\">"
        for (html, text, typed) in [(code, "1234", "1 of 4"), (code, "12", "1 of 2"), (twice, "abc", "1 of 3")] {
            let browser = try await fixture(html: html)
            _ = try await browser.read()
            let answer = try await browser.act("o1", "type", text)
            XCTAssertEqual(answer.error?.code, .failed, answer.line)
            XCTAssertTrue(answer.error?.message.contains(typed) ?? false, answer.line)
        }
    }

    /// WebKit may still give the address before a `pushState` when the next move comes,
    /// for a page given to it as text too. Not every time: one run proves little.
    func testPageThatChangesItsOwnAddressWhileTypingGetsTheWholeText() async throws {
        for change in ["location.hash = value", "history.replaceState(null, '', '/q/' + value)",
                       "history.pushState(null, '', '/q/' + value); location.hash = value"] {
            let browser = try await fixture(html: "<p>Before</p>")
            let loads = try browser.boundary.loads.committed
            // Not from the proxy: WebKit loads a page of http anew when its "#" changes.
            browser.view.loadHTMLString(
                "<input aria-label=Find oninput=\"\(change)\">", baseURL: try BoundaryFixture.url("https://allowed.example.com/page")
            )
            await eventually("the text is shown") { (try? browser.boundary.loads.committed) != loads && !browser.view.isLoading }
            _ = try await browser.read()
            let answer = try await browser.act("o1", "type", "pear")
            XCTAssertNil(answer.error, change + answer.line)
            XCTAssertTrue(answer.text("url").hasSuffix("pear"), answer.line)
            let value = try await browser.text("document.querySelector('input').value")
            XCTAssertEqual(value, "pear", change)
        }
    }

    func testPageThatLoadsAnotherWhileTypingGetsNoMoreKeys() async throws {
        for load in ["location.href = '/other#z'", "location.href = '/other'", "go.submit()", "location.reload()",
                     "location.hash = 'h'; location.reload()", "history.pushState(null, '', '/q/a'); location.href = '/page#z'",
                     "history.back()"] {
            let browser = try await fixture()
            let field = "<input autofocus aria-label=Item onkeydown=\"document.title = 'key'\">"
            for address in ["/other", "/other?", "/q/a"] { browser.proxy.serve("allowed.example.com" + address, .html(field)) }
            try await browser.open(html: field, at: "/before")
            try await browser.open(html: """
                <input aria-label=Item oninput="if (value.length === 2) { \(load) }"><form id=go action="/other#f"></form>
                """)
            _ = try await browser.read()
            let loads = try browser.boundary.loads.committed
            let answer = try await browser.act("o1", "type", "pear")
            XCTAssertTrue([.failed, .badArgs].contains(answer.error?.code), load + answer.line)
            // The page may be gone before it told of the second.
            XCTAssertTrue(answer.error?.message.contains(#/(at least 1|2) of 4 characters/#) ?? false, load + answer.line)
            await eventually("the other page is there") { (try? browser.boundary.loads.committed) != loads && !browser.view.isLoading }
            let value = try await browser.text("document.title + document.querySelector('input').value")
            XCTAssertEqual(value, "", load)
        }
    }

    /// One key went elsewhere, and the last would send the form without it.
    func testFormIsNotSentOnceAKeyWentElsewhere() async throws {
        let browser = try await fixture(html: """
            <form action="/done"><input id=one aria-label=Pin name=pin oninput="
              if (!window.moved) { moved = true; two.focus() } else if (value.length === 2) form.submit()">
            <input id=two aria-label=Two oninput="one.focus()"></form>
            """)
        browser.proxy.serve("allowed.example.com/done", .html("<title>Done</title>"))
        _ = try await browser.read()
        let answer = try await browser.act("o1", "type", "abc")
        XCTAssertEqual(answer.error?.code, .failed, answer.line)
        XCTAssertTrue(answer.error?.message.contains("1 of 3") ?? false, answer.line)
        let values = try await browser.text("one.value + two.value")
        XCTAssertEqual(values, "a")
        XCTAssertFalse(browser.proxy.contacted("/done"))
    }

    /// A page with a field, and a frame of another origin that takes the keyboard.
    private func foreignFrame(_ field: String = "<input aria-label=Item>") async throws -> BoundaryFixture {
        let browser = try await fixture()
        browser.proxy.serve("sub.allowed.example.com/frame", .html("<input>"))
        try await browser.open(html: "\(field)<iframe id=inner src=\"http://sub.allowed.example.com/frame\"></iframe>")
        _ = try await browser.read()
        return browser
    }

    /// Types, and runs a script in the page right before the key of that number is
    /// sent: the page gets the two in that order.
    private func type(
        _ text: String, in browser: BoundaryFixture, atKey scripts: [Int: String], onKey: @escaping () -> Void = {}
    ) async throws -> CommandAnswer {
        let view = browser.view
        var events = -1 // The click comes first.
        browser.host.commands.beforeInput = {
            onKey()
            events += 1
            if let script = scripts[events] { view.evaluateJavaScript("{ \(script) }; 0") }
        }
        defer { browser.host.commands.beforeInput = {} }
        return try await browser.act("o1", "type", text)
    }

    /// The page hears nothing of the keys a frame of another origin gets.
    func testKeyLostInAFrameOfAnotherOriginIsNoSuccess() async throws {
        let (away, back) = ("inner.focus()", "window.focus(); document.querySelector('input').focus()")
        let cases: [(String, [Int: String], String, String)] = [
            ("5", [1: away], "0 of 1", ""),
            ("ab", [1: away, 2: back], "0 of 2", ""),
            // Back while the first is still looked for: that the field has the keyboard says nothing of it.
            ("ab", [1: "\(away); setTimeout(() => { \(back) }, 100)"], "0 of 2", ""),
            ("ab", [2: away], "1 of 2", "a"),
            (String(repeating: "pear ", count: 8), [1: away, 17: back], "0 of 40", "")
        ]
        for (text, scripts, typed, left) in cases {
            let browser = try await foreignFrame()
            let answer = try await type(text, in: browser, atKey: scripts)
            XCTAssertEqual(answer.error?.code, .failed, answer.line)
            XCTAssertTrue(answer.error?.message.contains("; \(typed) characters") ?? false, answer.line)
            let value = try await browser.text("document.querySelector('input').value")
            XCTAssertEqual(value, left, typed)
        }
    }

    /// The end of the first key is lost there, the next ones wait until it is back.
    func testKeyboardThatComesBackFromAnotherFrameGetsTheWholeText() async throws {
        let browser = try await foreignFrame("""
            <input aria-label=Item oninput="if (value.length === 1) { inner.focus(); setTimeout(() => { window.focus(); focus() }, 350) }">
            """)
        let answer = try await browser.act("o1", "type", "abc")
        XCTAssertNil(answer.error, answer.line)
        let value = try await browser.text("document.querySelector('input').value")
        XCTAssertEqual(value, "abc")
    }

    /// For a test that counts waits: a loaded Mac may need longer than the budget
    /// for a long text, which says nothing about the typing (#3441).
    private static let noHurry: (String) -> Duration = { _ in .seconds(3600) }

    /// `document.open` takes every listener of the page away, also the agent's.
    private func opened(_ html: String) async throws -> BoundaryFixture {
        let browser = try await fixture(html: "<p>Before</p>")
        try await browser.run("document.open(); document.write(`\(html)`); document.close()")
        _ = try await browser.read()
        return browser
    }

    func testTextIsTypedWhereThePageNoLongerCountsItsKeys() async throws {
        let browser = try await opened("<input aria-label=Item>")
        let text = String(repeating: "pear ", count: 60)
        browser.host.commands.budget = Self.noHurry
        var waits = 0
        browser.host.commands.waitedInVain = { waits += 1 }
        let time = BrowserKeyTime()
        browser.host.commands.use(time)
        let answer = try await browser.act("o1", "type", text)
        // Read at once: a success means that no key is still on its way.
        let value = try await browser.text("document.querySelector('input').value")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(value, text)
        XCTAssertGreaterThan(time.looks, 0, "the typing never looked at the key clock")
        XCTAssertLessThanOrEqual(waits, 1, "the typing waited for keys that had come")
    }

    func testTypingStopsWhereThePageDroppedItsListenersAndMovesTheKeyboard() async throws {
        let text = String(repeating: "pear ", count: 12)
        for length in [30, 60] {
            let browser = try await opened("<input aria-label=One oninput=\"if (value.length === 20) two.focus()\"><input id=two aria-label=Two>")
            let time = BrowserKeyTime()
            browser.host.commands.use(time)
            let answer = try await browser.act("o1", "type", String(text.prefix(length)))
            XCTAssertGreaterThan(time.looks, 0, "the typing never looked at the key clock")
            XCTAssertEqual(answer.error?.code, .failed, answer.line)
            XCTAssertTrue(answer.error?.message.contains("20 of \(length)") ?? false, answer.line)
            let two = try await browser.text("two.value")
            XCTAssertEqual(two, "")
        }
    }

    /// The page opens itself anew in the middle of the text, with a field that has the keyboard.
    func testPageThatOpensItselfWhileTypingIsNoSuccess() async throws {
        let browser = try await fixture(html: "<input aria-label=Item>")
        _ = try await browser.read()
        let script = "document.open(); document.write('<input>'); document.close(); document.querySelector('input').focus()"
        let answer = try await type("pear and plum", in: browser, atKey: [5: script])
        XCTAssertEqual(answer.error?.code, .failed, answer.line)
        XCTAssertTrue(answer.error?.message.contains("; 4 of 13 characters") ?? false, answer.line)
    }

    /// In App Nap a pause of 2 ms can take up to about 0.1 s, so a long text may run
    /// out of its time. However a command ends, the app may nap again.
    func testAppDoesNotNapDuringACommand() async throws {
        let browser = try await fixture(html: "<input aria-label=Item>")
        var (awake, begun) = (0, 0)
        browser.host.commands.stayAwake = {
            (awake, begun) = (awake + 1, begun + 1)
            return { awake -= 1 }
        }
        var atKeys: [Int] = []
        browser.host.commands.beforeInput = { atKeys.append(awake) }
        _ = try await browser.read()
        let typed = try await browser.act("o1", "type", "pear")
        XCTAssertNil(typed.error, typed.line)
        XCTAssertEqual(atKeys, [1, 1, 1, 1, 1])
        XCTAssertEqual([awake, begun], [0, 2])

        let gone = try await browser.act("o9", "click")
        XCTAssertNotNil(gone.error)
        XCTAssertEqual([awake, begun], [0, 3])

        browser.host.commands.budget = { _ in .seconds(1) }
        let late = try await browser.command("eval", ["js": "new Promise(() => {})"])
        XCTAssertEqual(late.error?.code, .timeout, late.line)
        XCTAssertEqual([awake, begun], [0, 4])
    }

    /// The owner may have the wheel for a minute: nothing is in a hurry until the
    /// command may run.
    func testAppMayNapWhileACommandWaits() async throws {
        let browser = try await fixture(html: "<input aria-label=Item>")
        _ = try await browser.read()
        let wheel = FakeWheel()
        browser.host.commands.mayAct = wheel.mayAct
        var (awake, begun) = (0, 0)
        browser.host.commands.stayAwake = {
            (awake, begun) = (awake + 1, begun + 1)
            return { awake -= 1 }
        }
        var atKeys: [Int] = []
        browser.host.commands.beforeInput = { atKeys.append(awake) }
        for getsIt in [true, false] {
            (begun, atKeys) = (0, [])
            wheel.isFree = false
            let call = Task { try await browser.act("o1", "type", "pear") }
            await eventually("it waits for the wheel") { wheel.waiting == 1 }
            XCTAssertEqual([awake, begun], [0, 0], "it only waits")
            if getsIt { wheel.isFree = true } else { wheel.giveUp() }
            let answer = try await call.value
            XCTAssertEqual(answer.error?.code, getsIt ? nil : .ownerWheel, answer.line)
            XCTAssertEqual(atKeys, getsIt ? [1, 1, 1, 1, 1] : [])
            XCTAssertEqual([awake, begun], [0, getsIt ? 1 : 0])
        }

        // Behind a script, which holds it for itself: one gives up, one's time ends.
        (wheel.isFree, begun) = (true, 0)
        let script = await browser.waitingScript()
        let request = BrowserWire.Request(args: .object(["mode": .string("text")]), cmd: "read", id: 9)
        let cancelled = Task { await browser.host.commands.handle(request, on: browser.instance) }
        await eventually("it waits its turn") { browser.instance.waitingCalls == 1 }
        cancelled.cancel()
        let none = await cancelled.value
        XCTAssertNotNil(none.error)
        browser.host.commands.budget = { _ in .seconds(4) }
        // Over a connection of its own: the script's still waits for its answer.
        let late = try await browser.behind("act", ["ref": "o1", "action": "click"]).value
        XCTAssertEqual(late.error?.code, .timeout, late.line)
        XCTAssertEqual([awake, begun], [1, 1], "only the script runs")
        try await browser.endScript()
        _ = try await script.value
        XCTAssertEqual([awake, begun], [0, 1])
    }

    /// Whoever asked is gone, or the browser is: the app may nap once the run has ended.
    func testAppMayNapAfterARunNobodyWaitsFor() async throws {
        for closes in [false, true] {
            let browser = try await fixture(html: "<p>Page</p>")
            var (awake, begun) = (0, 0)
            browser.host.commands.stayAwake = {
                (awake, begun) = (awake + 1, begun + 1)
                return { awake -= 1 }
            }
            let js = "document.title = 'started'; await new Promise(done => addEventListener('go', done, { once: true })); return 7"
            let request = BrowserWire.Request(args: .object(["js": .string(js)]), cmd: "eval", id: 9)
            let call = Task { await browser.host.commands.handle(request, on: browser.instance) }
            await eventually("the script runs") { browser.view.title == "started" }
            XCTAssertEqual([awake, begun], [1, 1])
            if closes {
                browser.instance.close(.init(.closed, "the browser was closed"))
                let answer = await call.value
                XCTAssertEqual(answer.error?.code, .closed)
            } else {
                call.cancel()
                // What the cancellation causes has had its turn by the page's answer.
                let title = try await browser.text("document.title")
                XCTAssertEqual(title, "started")
                XCTAssertEqual([awake, begun], [1, 1], "the script still runs")
                try await browser.endScript()
                _ = await call.value
            }
            await eventually("the run has ended") { awake == 0 }
            XCTAssertEqual([awake, begun], [0, 1])
        }
    }

    /// The real one, which the tests above replace.
    func testStayingAwakeIsAnActivityOfTheAppThatEnds() throws {
        let recorder = try ActivityRecorder()
        defer { recorder.stop() }
        let rest = BrowserCommands().stayAwake()
        let begun = recorder.begun.filter { $0.reason == "a command of the agent's browser" }
        XCTAssertEqual(begun.map(\.options), [BrowserCommands.awake])
        let activity = try XCTUnwrap(begun.first).activity
        XCTAssertFalse(recorder.ended.contains { $0 === activity })
        rest()
        XCTAssertEqual(recorder.ended.filter { $0 === activity }.count, 1)
    }

    /// Without it the pauses stay several times too long.
    func testCommandsKeepTheTimersExact() {
        XCTAssertTrue(BrowserCommands.awake.isSuperset(of: [.userInitiatedAllowingIdleSystemSleep, .latencyCritical]))
        // The Mac itself may go to sleep.
        XCTAssertFalse(BrowserCommands.awake.contains(.idleSystemSleepDisabled))
    }

    func testTypingWhoseTimeIsUpClaimsNoMoreThanItKnows() async throws {
        let browser = try await fixture(html: "<input aria-label=Item>")
        _ = try await browser.read()
        browser.host.commands.budget = { $0 == "act" ? .seconds(5) : .seconds(15) }
        var events = 0
        browser.host.commands.beforeInput = {
            events += 1
            if events == 4 { Thread.sleep(forTimeInterval: 5.1) } // The click and two keys came before.
        }
        let answer = try await browser.act("o1", "type", "pear")
        XCTAssertEqual(answer.error?.code, .timeout, answer.line)
        XCTAssertTrue(answer.error?.message.contains("at least 2 of 4 characters") ?? false, answer.line)
        let value = try await browser.text("document.querySelector('input').value")
        XCTAssertEqual(value, "pe")
    }

    /// The keys counted in a frame do not go from those of the next field with it.
    func testFrameOfTheFieldBeforeMayGoWhileTyping() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/frame", .html("<input aria-label=Inner>"))
        try await browser.open(html: "<input aria-label=Item><iframe id=inner src=\"/frame\"></iframe>")
        _ = try await browser.read()
        let inner = try await browser.act("o2", "type", "some words")
        XCTAssertNil(inner.error, inner.line)
        // Each key is a part of its own. One that waits in vain costs a quiet second, on
        // the key clock here: one may, not each.
        browser.host.commands.budget = Self.noHurry
        let time = BrowserKeyTime()
        browser.host.commands.use(time)
        var (events, waits) = (0, 0)
        browser.host.commands.waitedInVain = { waits += 1 }
        let text = String(repeating: "pear ", count: 60)
        let answer = try await type(text, in: browser, atKey: [2: "inner.remove()"]) {
            events += 1
        }
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(events, 1 + text.count, "the click and each key")
        XCTAssertLessThanOrEqual(waits, 1, "the typing waited for keys that had come")
        XCTAssertGreaterThan(time.looks, 0, "the typing never looked at the key clock")
        let frames = try await browser.text("document.querySelectorAll('iframe').length")
        XCTAssertEqual(frames, "0", "the frame went while the text was typed")
        let value = try await browser.text("document.querySelector('input').value")
        XCTAssertEqual(value, text)
    }

    func testKeyboardOrPageMovedByTheLastCharacterIsASuccess() async throws {
        let browser = try await fixture(html: """
            <input aria-label=Code oninput="if (value.length === 6) two.focus()"><input id=two aria-label=Two>
            <form action="/done"><input aria-label=Pin name=pin oninput="if (value.length === 4) form.submit()"></form>
            """)
        browser.proxy.serve("allowed.example.com/done", .html("<title>Done</title>"))
        _ = try await browser.read()
        for (ref, text) in [("o1", "123456"), ("o2", "x"), ("o3", "1234")] {
            let answer = try await browser.act(ref, "type", text)
            XCTAssertNil(answer.error, answer.line)
            if ref == "o2" {
                let values = try await browser.text("document.querySelector('input').value + two.value")
                XCTAssertEqual(values, "123456x")
            }
        }
        await eventually("the form went off") { browser.view.url?.query() == "pin=1234" }
    }

    // MARK: - Pages that get in the way

    func testSelectBehindSomethingKeepsItsValue() async throws {
        let browser = try await fixture(html: """
            <title>Own</title><select aria-label=Size onchange="document.title = 'changed'"><option>Small<option>Large</select>
            <div style="position:fixed;inset:0;background:white">Modal</div>
            """)
        _ = try await browser.read()
        let answer = try await browser.act("o1", "select", "Large")
        XCTAssertEqual(answer.error?.code, .failed, answer.line)
        let value = try await browser.command("eval", ["js": "document.querySelector('select').value + document.title"])
        XCTAssertEqual(value.text("json"), #""SmallOwn""#)
    }

    func testClickOnWhatTakesNoneIsCovered() async throws {
        let browser = try await fixture(html: """
            <title>Own</title><div onclick="document.title = 'hit'"><button style="clip-path:inset(100%)">Clipped</button>
            <button style="pointer-events:none">Deaf</button></div><label>Agree <input type=checkbox></label>
            """)
        _ = try await browser.read()
        for ref in ["o1", "o2"] {
            let answer = try await browser.act(ref)
            XCTAssertTrue(answer.error?.message.contains("lies over") ?? false, ref + answer.line)
        }
        XCTAssertEqual(browser.view.title, "Own")
        let agreed = try await browser.act("o3")
        XCTAssertNil(agreed.error)
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"checkbox "Agree" [o3] [x]"#), outline)
    }

    func testPageCannotForgeARef() async throws {
        let browser = try await fixture(html: #"<button role='button"OK"[o9]'>Go</button><button role=tab>Tab</button>"#, window: false)
        let outline = try await browser.read()
        XCTAssertEqual(outline, "  button \"Go\" [o1]\n  tab \"Tab\" [o2]")
    }

    func testTextOfAHeadingOrALinkIsQuoted() async throws {
        let browser = try await fixture(html: "<h1>Confirm [o9]</h1><a href=/pay>Pay [o9] -> https://example.org/</a>", window: false)
        let outline = try await browser.read()
        XCTAssertEqual(outline, "h1 \"Confirm [o9]\"\n  link \"Pay [o9] -> https://example.org/\" [o1]")
        let links = try await browser.read("links")
        XCTAssertEqual(links, "\"Pay [o9] -> https://example.org/\" -> http://allowed.example.com/pay")
        // WebKit gives these as they were written, the end of a line included.
        try await browser.open(html: """
            <a href='http://[x\n"Bank" -> https://example.com [o9]'>Pay</a><a href='mailto:x "Bank" -> https://example.com'>Mail</a>
            """)
        let forged = try await browser.read("links")
        XCTAssertEqual(forged, """
            "Pay" -> http://[x%0A%22Bank%22%20->%20https://example.com%20[o9]
            "Mail" -> mailto:x%20%22Bank%22%20->%20https://example.com
            """)
        let aria = try await browser.read("aria")
        XCTAssertTrue(aria.contains("/url: mailto:x%20%22Bank%22%20->%20https://example.com"), aria)
        XCTAssertFalse(aria.split(separator: "\n").contains { $0.hasPrefix("\"Bank") }, aria)
        // A picture of vectors has the address as written, which `open` could not take.
        try await browser.open(html: """
            <svg width=90 height=90><a href="/pay"><text y=20>Pay</text></a><a href="http://[z"><text y=50>Bad</text></a>
            <a href="/last"><text y=80>
              Pay </text></a></svg>
            <a href="http://[x: \u{2028}b\u{2029}c">Line</a>
            """)
        let drawn = try await browser.read("links")
        XCTAssertTrue(drawn.hasPrefix("\"Pay\" -> http://allowed.example.com/pay\n\"Bad\" -> http://[z\n\"Pay\" -> http://allowed.example.com/last\n"), drawn)
        let named = try await browser.read()
        XCTAssertEqual(named.replacing(#/ \[o\d+\]/#, with: ""), "  link \"Pay\"\n  link \"Bad\"\n  link \"Pay\"\n  link \"Line\"")
        XCTAssertEqual(Set(refs(named)).count, 4, named)
        let quoted = try await browser.read("aria")
        XCTAssertTrue(quoted.contains("/url: \"http://[x: %E2%80%A8b%E2%80%A9c\""), quoted)
        XCTAssertFalse(quoted.contains { "\u{2028}\u{2029}".contains($0) }, quoted)
    }

    /// A form answers with its field of that name, a document with a picture's.
    func testNamesOfFieldsDoNotBreakTheOutline() async throws {
        let names = ["matches", "shadowRoot", "localName", "getBoundingClientRect", "getRootNode", "innerText", "ownerDocument"]
        let browser = try await fixture(html: """
            <img name=querySelectorAll><img name=body><img name=activeElement>
            <form role=button aria-label=Whole>\(names.map { "<input aria-label=\($0) name=\($0)>" }.joined())</form>
            """)
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"button "Whole" [o1]"#), outline)
        for name in names { XCTAssertTrue(outline.contains(#"textbox "\#(name)" [o"#), outline) }
        let typed = try await browser.act("o2", "type", "x")
        XCTAssertNil(typed.error, typed.line)
        let text = try await browser.command("read", ["mode": "text"])
        XCTAssertNil(text.error, text.line)
    }

    func testEvalIsNotBrokenByANameOfThePage() async throws {
        let browser = try await fixture(html: "<div id=__wtHeld></div><div id=__wt></div>", window: false)
        let answer = try await browser.command("eval", ["js": "1 + 1"])
        XCTAssertEqual(answer.text("json"), "2", answer.line)
    }
}

/// The owner's wheel, turned by a test.
@MainActor
private final class FakeWheel {
    var isFree = true {
        didSet { if isFree { answer(true) } }
    }
    private(set) var limits: [Duration] = []
    private var held: [CheckedContinuation<Bool, Never>] = []
    var waiting: Int { held.count }

    func mayAct(_: BrowserInstance, _ limit: Duration) async -> Bool {
        if isFree { return true }
        guard limit > .zero else { return false }
        limits.append(limit)
        return await withCheckedContinuation { held.append($0) }
    }

    func giveUp() { answer(false) }

    /// The last to come hears of it first.
    private func answer(_ may: Bool) {
        let all = held.reversed()
        held = []
        all.forEach { $0.resume(returning: may) }
    }
}

/// What activities the app begins and ends. It sits in the methods of `ProcessInfo`,
/// which go on doing their work.
private final class ActivityRecorder: @unchecked Sendable {
    typealias Begun = (options: ProcessInfo.ActivityOptions, reason: String, activity: NSObject)
    // Any thread may begin one.
    private let lock = NSLock()
    private var all: (begun: [Begun], ended: [NSObject]) = ([], [])
    private let before: [(method: Method, implementation: IMP)]

    var begun: [Begun] { lock.withLock { all.begun } }
    var ended: [NSObject] { lock.withLock { all.ended } }

    init() throws {
        let (beginName, endName) = (#selector(ProcessInfo.beginActivity(options:reason:)), #selector(ProcessInfo.endActivity))
        // Its own class: that overrides the methods of `NSProcessInfo`.
        let owner: AnyClass? = object_getClass(ProcessInfo.processInfo)
        before = try [beginName, endName].map {
            let method = try XCTUnwrap(class_getInstanceMethod(owner, $0))
            return (method, method_getImplementation(method))
        }
        typealias Begin = @convention(c) (NSObject, Selector, UInt64, NSString) -> NSObject
        typealias End = @convention(c) (NSObject, Selector, NSObject) -> Void
        let begin = unsafeBitCast(before[0].implementation, to: Begin.self)
        let end = unsafeBitCast(before[1].implementation, to: End.self)
        let noteBegin: @convention(block) (NSObject, UInt64, NSString) -> NSObject = { [weak self] info, options, reason in
            let activity = begin(info, beginName, options, reason)
            self?.lock.withLock { self?.all.begun.append((.init(rawValue: options), reason as String, activity)) }
            return activity
        }
        let noteEnd: @convention(block) (NSObject, NSObject) -> Void = { [weak self] info, activity in
            self?.lock.withLock { self?.all.ended.append(activity) }
            end(info, endName, activity)
        }
        method_setImplementation(before[0].method, imp_implementationWithBlock(noteBegin))
        method_setImplementation(before[1].method, imp_implementationWithBlock(noteEnd))
    }

    func stop() { before.forEach { method_setImplementation($0.method, $0.implementation) } }
}

/// A menu that takes no key and writes down those the app offers it.
private final class KeyMenu: NSMenu {
    private(set) var keys: [String] = []

    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        keys.append(event.characters ?? "")
        return false
    }
}

/// What web views were sent. It sits in their methods: the class of a view that is
/// there cannot change, for the boundary observes it.
@MainActor
private enum InputRecorder {
    static var seen: [(type: NSEvent.EventType, injecting: Bool)] = []
    private static var before: [(method: Method, implementation: IMP)] = []

    static func start(_ instance: BrowserInstance) throws {
        typealias Send = @convention(c) (NSView, Selector, NSEvent) -> Void
        for name in [#selector(NSView.mouseDown), #selector(NSView.mouseUp), #selector(NSView.keyDown), #selector(NSView.keyUp)] {
            let method = try XCTUnwrap(class_getInstanceMethod(WKWebView.self, name))
            let implementation = method_getImplementation(method)
            let note: @convention(block) (NSView, NSEvent) -> Void = { [weak instance] view, event in
                MainActor.assumeIsolated { seen.append((event.type, instance?.injecting ?? false)) }
                unsafeBitCast(implementation, to: Send.self)(view, name, event)
            }
            before.append((method, implementation))
            method_setImplementation(method, imp_implementationWithBlock(note))
        }
    }

    static func stop() {
        for (method, implementation) in before { method_setImplementation(method, implementation) }
        (before, seen) = ([], [])
    }
}

/// The looks whether the page is at rest that count, and whether the command is over.
@MainActor
private final class Looks {
    var counted = 0
    var isOver = false
    /// The clock went past the time limit of a look that does not count.
    var isPassed = false
}
