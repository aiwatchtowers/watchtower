import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// What an agent does with its browser, over the real socket and against pages
/// served on the loopback.
@MainActor
final class BrowserCommandTests: XCTestCase {
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
        try await super.tearDown()
    }

    private func fixture(_ domains: [String] = [BoundaryFixture.allowed], window: Bool = false) async throws -> BoundaryFixture {
        if window { try WindowServerTestGate.skipIfAbsent() }
        let fixture = try await BoundaryFixture(domains)
        made.append(fixture)
        if window { windows.append(fixture.window()) }
        return fixture
    }

    // MARK: - open

    func testOpenAnswersAddressAndTitle() async throws {
        let browser = try await fixture()
        let answer = try await browser.open("form")
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/form")
        XCTAssertEqual(answer.text("title"), "Order")
    }

    func testOpenTakesASchemeInAnyCase() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/upper", .html("<title>Upper</title>"))
        for url in ["HTTP://allowed.example.com/upper", "Http://allowed.example.com:80/upper"] {
            let answer = try await browser.command("open", ["url": url])
            XCTAssertEqual(answer.text("title"), "Upper", "\(url): \(answer.line)")
        }
        let outside = try await browser.command("open", ["url": "HTTP://other.example.net/"])
        XCTAssertEqual(outside.error?.code, .outsideGrant)
        let port = try await browser.command("open", ["url": "HTTP://allowed.example.com:8080/upper"])
        XCTAssertEqual(port.error?.code, .outsideGrant)
        browser.assertNotContacted()
    }

    /// A browser starts with an empty page, which may come after `open` has asked for
    /// its own.
    func testOpenWaitsForItsOwnPageWhileTheEmptyOneComes() async throws {
        let browser = try await fixture()
        for turn in 1...10 {
            XCTAssertTrue(try browser.boundary.restartPage())
            let answer = try await browser.open(html: "<title>Own \(turn)</title>", at: "/own\(turn)")
            XCTAssertEqual(answer.text("title"), "Own \(turn)", answer.line)
            try await browser.run("location.replace('about:blank')")
            await eventually("the page is empty again") { (try? browser.boundary.shown)??.absoluteString == "about:blank" }
        }
    }

    func testOpenRefusesAnotherHostBeforeItIsContacted() async throws {
        let browser = try await fixture()
        let answer = try await browser.command("open", ["url": "http://other.example.net/"])
        XCTAssertEqual(answer.error?.code, .outsideGrant)
        // The empty page the browser starts with may still come before the blocked one.
        try await eventually("the blocked page is there") { try browser.boundary.blockedURL?.host() == "other.example.net" }
        browser.assertNotContacted()
    }

    func testOpenRefusesARedirectToAnotherHost() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/away", .redirect("http://other.example.net/"))
        let answer = try await browser.command("open", ["url": "http://allowed.example.com/away"])
        XCTAssertEqual(answer.error?.code, .outsideGrant)
        browser.assertNotContacted()
    }

    func testOpenRefusesWhatIsNoWebAddress() async throws {
        let browser = try await fixture()
        for url in ["", "about:blank", "file:///etc/hosts", "javascript:alert(1)", "example"] {
            let answer = try await browser.command("open", ["url": url])
            XCTAssertEqual(answer.error?.code, .badArgs, url)
            XCTAssertTrue(answer.error?.message.contains("web address") ?? false, answer.line)
        }
        let without = try await browser.command("open")
        XCTAssertEqual(without.error?.code, .badArgs)
        XCTAssertTrue(without.error?.message.contains("open takes url") ?? false, without.line)
    }

    /// Pages read the words after the engine's own to tell Safari from a half one.
    func testPagesSeeACompleteUserAgent() async throws {
        let browser = try await fixture()
        try await browser.open("form")
        let agent = try await browser.text("navigator.userAgent")
        XCTAssertTrue(agent.hasPrefix("Mozilla/5.0 (Macintosh; "), agent)
        XCTAssertNotNil(agent.firstMatch(of: #/ AppleWebKit\/\S+ \(KHTML, like Gecko\) Version\/\d+(\.\d+)* Safari\/605\.1\.15$/#), agent)
        XCTAssertEqual(browser.view.customUserAgent ?? "", "")
    }

    // MARK: - read

    func testOutlineHasRefsAndIsShort() async throws {
        let browser = try await fixture()
        try await browser.open("login")
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"textbox "Email" [o1]"#), outline)
        XCTAssertTrue(outline.contains(#"textbox "Password" [o2]"#), outline)
        XCTAssertTrue(outline.contains(#"button "Sign in" [o3]"#), outline)
        print("outline of the login page: \(outline.count) characters, \(outline.count / 4) tokens")
        XCTAssertLessThanOrEqual(outline.count / 4, 120, outline)
    }

    func testAriaUsesPlaywrightRefs() async throws {
        let browser = try await fixture()
        try await browser.open("login")
        let aria = try await browser.read("aria")
        XCTAssertTrue(aria.contains("[ref=e"), aria)
        XCTAssertTrue(aria.contains(#"button "Sign in""#), aria)
    }

    /// The owner may have typed one into a page the agent reads.
    func testReadNeverShowsAPassword() async throws {
        let browser = try await fixture()
        try await browser.open(html: #"<label>Key <input type="password" value="hunter22"></label><input aria-label="Name" value="Ann">"#)
        for mode in ["outline", "aria"] {
            let text = try await browser.read(mode)
            XCTAssertFalse(text.contains("hunter22"), text)
            XCTAssertTrue(text.contains("(filled)"), text)
            XCTAssertTrue(text.contains("Ann"), text)
        }
        let still = try await browser.text("document.querySelector('input').value")
        XCTAssertEqual(still, "hunter22")
    }

    /// What the owner types while he signs in is his: a password the page shows as text,
    /// a code, whatever the page made its field of. The text around it stays readable.
    func testReadHidesWhatFieldsHoldDuringASignin() async throws {
        let browser = try await fixture(["allowed.example.com", "frames.example.org"])
        browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        let fields = """
            <label>Key <input id=key type=password value=SECRET1></label>
            <label>Code <input autocomplete=one-time-code value=SECRET2></label>
            <label>Number <input type=number value=775533></label>
            <label>Search <input type=search role=combobox value=SECRET3></label>
            <label>Note <textarea>SECRET4</textarea></label>
            <div contenteditable=true aria-label=Pad>SECRET5 <b>SECRET5b</b><table><tr><td>SECRET5c</table><a href="/s">SECRET5d</a></div>
            <div role=textbox aria-label=Box tabindex=0><p>SECRET6</p></div>
            """
        browser.proxy.serve("frames.example.org/inner", .html("<p>Inner text</p>" + fields))
        browser.proxy.serve("allowed.example.com/same", .html("<p>Same text</p>" + fields))
        try await browser.open(html: """
            <h1 id=head>Welcome <span role=textbox>SECRET7</span></h1><p>Shown text</p>\(fields)
            <button aria-labelledby=pad2>x</button><div id=pad2 contenteditable=true>SECRET8</div>
            <input aria-label=Empty><input type=checkbox aria-label=Keep checked>
            <select aria-label=Land><option selected>Norway</select>
            <table><tr><td>Cell text<td><div contenteditable=true>SECRET9</div></table>
            <a href="/next">Go <span contenteditable=true>SECRET10</span></a>
            <iframe src="http://frames.example.org/inner"></iframe><iframe src="/same"></iframe>
            """)
        try await browser.run("document.getElementById('key').type = 'text'")
        let modes = ["outline", "aria", "text", "tables", "links"]
        var before: [String: String] = [:]
        // An element whose words changed gets a new number in aria.
        func readUnnumbered(_ mode: String) async throws -> String {
            try await browser.read(mode).replacing(#/\[ref=e\d+\]/#, with: "[ref]")
        }
        for mode in modes { before[mode] = try await readUnnumbered(mode) }
        XCTAssertTrue(before["outline"]?.contains("SECRET1") ?? false, "as ever while nobody signs in: \(before)")

        let opened = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(opened.error)
        for mode in modes {
            let text = try await browser.read(mode)
            XCTAssertFalse(text.contains("SECRET") || text.contains("775533"), "\(mode): \(text)")
            XCTAssertTrue(text.contains("(filled)"), "\(mode): \(text)")
            let found = try await browser.read(mode, ["find": "SECRET"])
            XCTAssertEqual(found, "", mode)
        }
        let outline = try await browser.read()
        for line in [#"textbox "Key" [o1] = (filled)"#, #"textbox "Empty" ["#, #"checkbox "Keep" ["#, #"combobox "Land" ["#, "Norway", " [x]",
                     #"textbox "Pad" ["#, #"textbox "Box" ["#] {
            XCTAssertTrue(outline.contains(line), "\(line) is not in \(outline)")
        }
        XCTAssertFalse(outline.contains(#/"Empty" \[o\d+\] = /#), outline)
        let text = try await browser.read("text")
        for part in ["Welcome (filled)", "Shown text", "Cell text", "Inner text", "Same text"] {
            XCTAssertTrue(text.contains(part), "\(part) is not in \(text)")
        }
        let tables = try await browser.read("tables")
        XCTAssertTrue(tables.contains("Cell text | (filled)"), tables)

        // The page is as it was, and reads as it did.
        let value = try await browser.text("document.getElementById('key').value")
        XCTAssertEqual(value, "SECRET1")
        try await browser.instance.endSignin(.done)
        for mode in modes {
            let after = try await readUnnumbered(mode)
            XCTAssertEqual(after, before[mode], mode)
        }
    }

    func testReadPagingAndFind() async throws {
        let browser = try await fixture()
        try await browser.open("links")
        let first = try await browser.command("read", ["mode": "text", "max_chars": 100])
        XCTAssertEqual(first.text("text").unicodeScalars.count, 100)
        XCTAssertEqual(first.number("next_offset"), 100)
        let total = try XCTUnwrap(first.number("total_chars"))
        XCTAssertGreaterThan(total, 100)
        let rest = try await browser.command("read", ["mode": "text", "offset": 100])
        XCTAssertNil(rest["next_offset"])
        XCTAssertEqual(rest.text("text").unicodeScalars.count, total - 100)
        let past = try await browser.command("read", ["mode": "text", "offset": total + 5])
        XCTAssertEqual(past.text("text"), "")
        XCTAssertNil(past["next_offset"])

        let found = try await browser.read("text", ["find": "PLUMS"])
        XCTAssertEqual(found, "Third paragraph about plums.")
        let nothing = try await browser.read("text", ["find": "cherries"])
        XCTAssertEqual(nothing, "")
        let line = try await browser.read("outline", ["find": "two"])
        XCTAssertTrue(line.contains(#"link "Two" [o2]"#), line)
    }

    func testTablesAndLinks() async throws {
        let browser = try await fixture()
        try await browser.open("table")
        let table = try await browser.read("tables")
        XCTAssertEqual(table, "Name | Price\nPear | 3")
        try await browser.open("links")
        let links = try await browser.read("links")
        XCTAssertTrue(links.contains(#""Two" -> http://allowed.example.com/two"#), links)
    }

    func testReadRefusesBadArguments() async throws {
        let browser = try await fixture()
        try await browser.open("links")
        for args: [String: Any] in [["mode": "pdf"], ["offset": -1], ["max_chars": 0], ["max_chars": "many"]] {
            let answer = try await browser.command("read", args)
            XCTAssertEqual(answer.error?.code, .badArgs, "\(args)")
        }
    }

    func testCrossOriginFrameMarked() async throws {
        let browser = try await fixture()
        browser.proxy.serve("frames.allowed.example.com/inner", .html("<p>Inner text</p><button>Inner button</button>"))
        browser.proxy.serve("allowed.example.com/same", .html("<p>Same text</p><button>Same button</button>"))
        try await browser.open("frames")
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Outer text"), text)
        XCTAssertTrue(text.contains("[blocked frame: other.example.net]"), text)
        XCTAssertTrue(text.contains("[frame: frames.allowed.example.com]\nInner text"), text)
        XCTAssertTrue(text.contains("[frame: allowed.example.com]\nSame text"), text)
        browser.assertNotContacted()

        // A ref is given only where an action can reach.
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"button "Same button" [o1]"#), outline)
        XCTAssertTrue(outline.contains(#"button "Inner button""#), outline)
        XCTAssertFalse(outline.contains(#"button "Inner button" ["#), outline)
    }

    // MARK: - act

    func testActClickTypeSubmitsForm() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("form")
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"textbox "Item" [o2]"#), outline)
        let typed = try await browser.act("o2", "type", "x")
        XCTAssertNil(typed.error)
        let clicked = try await browser.act("o3")
        XCTAssertNil(clicked.error)
        XCTAssertEqual(clicked["changed"], .bool(true))
        guard case .object = clicked["point"] else { return XCTFail("no point: \(clicked.line)") }
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Ordered: x s"), text)
    }

    func testActSelectAndPress() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("form")
        _ = try await browser.read()
        let selected = try await browser.act("o4", "select", "Large")
        XCTAssertNil(selected.error)
        _ = try await browser.act("o2", "type", "Grün 🍐")
        let pressed = try await browser.act("o2", "press", "Enter")
        XCTAssertNil(pressed.error)
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Ordered: Grün 🍐 l"), text)
        let missing = try await browser.act("o4", "select", "Huge")
        XCTAssertEqual(missing.error?.code, .badArgs)
        // A native menu would hold the whole app.
        let menu = try await browser.act("o4")
        XCTAssertEqual(menu.error?.code, .badArgs)
        // Command keys of the app's own menu.
        let quit = try await browser.act("o2", "press", "Meta+q")
        XCTAssertEqual(quit.error?.code, .badArgs)
    }

    /// A key opens the same windows of the system's as a click does.
    func testPressOpensNoWindowOfTheSystem() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: """
            <select aria-label=Size onkeydown="document.title = 'pressed'"><option>S<option>L</select>
            <input type=color aria-label=Paint onkeydown="document.title = 'pressed'">
            """)
        _ = try await browser.read()
        for ref in ["o1", "o2"] {
            let clicked = try await browser.act(ref)
            for key in ["Space", "Enter", "ArrowDown", "a"] {
                let pressed = try await browser.act(ref, "press", key)
                XCTAssertEqual(pressed.error?.code, .badArgs, "\(ref) \(key)")
                XCTAssertEqual(pressed.error?.message, clicked.error?.message, "the same hint as for a click")
            }
        }
        XCTAssertNotEqual(browser.view.title, "pressed")
    }

    func testActUsesAriaRefsAndFrames() async throws {
        let browser = try await fixture(window: true)
        browser.proxy.serve("allowed.example.com/same", .html("<button onclick=\"document.title = 'clicked'\">Same button</button>"))
        try await browser.open("frames")
        _ = try await browser.read()
        let inFrame = try await browser.act("o1")
        XCTAssertNil(inFrame.error)
        let title = try await browser.text("document.querySelectorAll('iframe')[2].contentDocument.title")
        XCTAssertEqual(title, "clicked")

        try await browser.open("form")
        let aria = try await browser.read("aria")
        let line = try XCTUnwrap(aria.split(separator: "\n").first { $0.contains(#"button "Send""#) })
        // Of the second page: Playwright puts its number before the ref.
        let ref = try XCTUnwrap(line.firstMatch(of: #/\[ref=(f\d+e\d+)\]/#)?.1, aria)
        let clicked = try await browser.act(String(ref))
        XCTAssertNil(clicked.error)
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Ordered:"), "the click on \(ref) did not land: \(text)")
    }

    func testActWorksWhileAppInactive() async throws {
        let browser = try await fixture(window: true)
        guard let front = NSWorkspace.shared.frontmostApplication, front != .current else {
            throw XCTSkip("no other app is in front")
        }
        XCTAssertFalse(NSApplication.shared.isActive)
        try await browser.open("form")
        _ = try await browser.read()
        _ = try await browser.act("o2", "type", "x")
        _ = try await browser.act("o3")
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Ordered: x s"), text)
    }

    func testStaleRefAfterNavigation() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("form")
        _ = try await browser.read()
        try await browser.open("login")
        let answer = try await browser.act("o2")
        XCTAssertEqual(answer.error?.code, .badArgs)
        XCTAssertTrue(answer.error?.message.contains("ref gone, read again") ?? false, answer.line)
        let odd = try await browser.act("button")
        XCTAssertEqual(odd.error?.code, .badArgs)
    }

    func testActOnWhatIsCoveredSaysSo() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: """
            <button onclick="document.title = 'clicked'">Under</button>
            <div style="position:fixed; inset:0; background:white">SECRET WORDS</div>
            """)
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.code, .failed)
        XCTAssertFalse(answer.line.contains("SECRET WORDS"), "the page's words under Watchtower's name")
        XCTAssertEqual(browser.view.title, "")
    }

    func testClickFollowsALink() async throws {
        let browser = try await fixture(window: true)
        browser.proxy.serve("allowed.example.com/two", .html("<title>Two</title>"))
        try await browser.open("links")
        _ = try await browser.read()
        let answer = try await browser.act("o2")
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/two")
        XCTAssertEqual(answer.text("title"), "Two")
        XCTAssertEqual(answer["changed"], .bool(true))
        try await browser.open("links")
        // The refs go on from those of the page before.
        let outline = try await browser.read()
        let three = try XCTUnwrap(outline.firstMatch(of: #/link "Three" \[(o\d+)\]/#)?.1, outline)
        let away = try await browser.act(String(three))
        XCTAssertEqual(away.error?.code, .outsideGrant)
        assertActed(away)
        browser.assertNotContacted()
        // This one finds the blocked page and never acts.
        let never = try await browser.act("o1")
        XCTAssertEqual(never.error?.code, .outsideGrant)
        XCTAssertFalse(never.error?.message.contains("done") ?? true, never.line)
    }

    /// An error of an `act` that did its work says so first: to repeat it could do it twice.
    private func assertActed(_ answer: CommandAnswer, line: UInt = #line) {
        XCTAssertTrue(answer.error?.message.hasPrefix("the action is done; ") ?? false, answer.line, line: line)
    }

    /// A link, as WebKit's rules refuse a script's `window.open` before the app is asked.
    func testActWhoseWindowIsRefusedSaysItActed() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: "<a target=_blank href='http://off.example.net/pay'>Pay</a>")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line)
        assertActed(answer)
        browser.assertNotContacted("off.example.net")
        // Only the window was refused: the page itself went nowhere.
        XCTAssertEqual(browser.view.url?.absoluteString, "http://allowed.example.com/page")
        let boundary = try browser.boundary
        XCTAssertNil(boundary.blockedURL)
        XCTAssertEqual(boundary.loads.refusedWindows, 1)
    }

    /// An `act` whose input went out, and whose page died before it was heard to have it.
    private func assertMayHaveActed(_ answer: CommandAnswer, line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .crashed, answer.line, line: line)
        XCTAssertTrue(answer.error?.message.hasPrefix(Self.mayHaveActed) ?? false, answer.line, line: line)
    }

    private static let mayHaveActed = "the action may have been done, look at the page before you repeat it; "

    /// Holds the page's process in a handler. A request tells that it is there: a title
    /// would come only after the handler.
    private static let stuck = """
        const call = new XMLHttpRequest(); call.open('GET', '/stuck', false); call.send();
        const start = Date.now(); while (Date.now() - start < 8000);
        """

    /// An input that holds its page at the click or at a key, or a list
    /// that does at its choice.
    private static let sticking: [(page: String, action: String, text: String?)] = [
        ("<input onclick=\"\(stuck)\">", "click", nil),
        ("<input onkeydown=\"\(stuck)\">", "press", "a"),
        ("<input onclick=\"\(stuck)\">", "type", "abc"),
        ("<input onkeydown=\"\(stuck)\">", "type", "a"),
        ("<select onchange=\"\(stuck)\"><option>Small<option>Large</select>", "select", "Large")
    ]

    /// Acts and ends the page's process while it is held.
    private func actAndCrash(_ browser: BoundaryFixture, _ action: String, _ text: String?) async throws -> CommandAnswer {
        browser.proxy.serve("allowed.example.com/stuck", .html(""))
        _ = try await browser.read()
        let call = Task { try await browser.act("o1", action, text) }
        await eventually("the \(action) holds the page") { browser.proxy.contacted("/stuck") }
        browser.view.perform(BrowserBoundary.endPage)
        return try await call.value
    }

    /// Loaded again, the page looks as if nothing was done. It may have been.
    func testActWhosePageCrashesUnheardSaysItMayHaveActed() async throws {
        for (page, action, text) in Self.sticking {
            let browser = try await fixture(window: true)
            try await browser.open(html: page)
            assertMayHaveActed(try await actAndCrash(browser, action, text))
        }
    }

    /// The second crash closes the browser under the call, which still says so first.
    func testActUnderTheSecondCrashSaysItMayHaveActed() async throws {
        for (page, action, text) in Self.sticking {
            let browser = try await fixture(window: true)
            try await browser.open(html: page)
            browser.instance.webContentProcessDidTerminate()
            await eventually("the page is back") { !browser.view.isLoading }
            let answer = try await actAndCrash(browser, action, text)
            assertMayHaveActed(answer)
            XCTAssertTrue(answer.error?.message.contains("crashed twice") ?? false, answer.line)
            XCTAssertEqual(browser.instance.closed?.message.hasPrefix("the page crashed twice"), true, "the browser's own end is the plain one")
            XCTAssertNil(browser.host.instance(for: browser.key))
        }
    }

    /// The page was heard to have it all; it dies while `act` waits for what comes of it.
    func testActWhosePageCrashesSaysItActed() async throws {
        let goesOn = "setInterval(() => document.body.append('x'), 20)"
        let steps = [("<input onkeyup=\"\(goesOn)\">", "type", "a"),
                     ("<select onchange=\"\(goesOn)\"><option>Small<option>Large</select>", "select", "Large")]
        for (page, action, text) in steps {
            let browser = try await fixture(window: true)
            try await browser.open(html: page)
            _ = try await browser.read()
            let call = Task { try await browser.act("o1", action, text) }
            await eventually("the \(action) is over") { browser.instance.facts.lastAct != nil }
            browser.view.perform(BrowserBoundary.endPage)
            let answer = try await call.value
            XCTAssertEqual(answer.error?.code, .crashed, answer.line)
            assertActed(answer)
        }
    }

    /// Not all of the text went out, so the action is not done, and not undone either.
    func testTypingCutOffByACrashSaysHowFarItCame() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: "<input>")
        _ = try await browser.read()
        var events = 0
        defer { browser.host.commands.beforeInput = {} }
        browser.host.commands.beforeInput = {
            events += 1
            // After the click and five keys.
            if events == 7 { browser.view.perform(BrowserBoundary.endPage) }
        }
        let answer = try await browser.act("o1", "type", String(repeating: "a", count: 40))
        XCTAssertEqual(answer.error?.code, .crashed, answer.line)
        XCTAssertTrue(answer.error?.message.hasPrefix("at least 5 of 40 characters were typed; ") ?? false, answer.line)
    }

    /// The page the click led to leaves the grant while its blocked hosts are looked for.
    func testActIsRefusedWhenThePageLeavesTheGrantMeanwhile() async throws {
        try WindowServerTestGate.skipIfAbsent()
        let browser = try await fixture()
        try await browser.holdLook("if (location.pathname === '/two') location.href = 'http://off.example.net/secret'")
        windows.append(browser.window())
        browser.proxy.serve("allowed.example.com/two", .html("<title>Two</title>"))
        try await browser.open("links")
        _ = try await browser.read()
        let answer = try await browser.act("o2")
        XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line)
        XCTAssertTrue(answer.error?.message.contains("off.example.net") ?? false, answer.line)
        assertActed(answer)
        XCTAssertTrue(browser.proxy.contacted("/two"))
        browser.assertNotContacted("off.example.net")
    }

    /// An `act` that leads to a page names the hosts it may not load from, as `open` does.
    func testActThatOpensAPageNamesItsBlockedHosts() async throws {
        let browser = try await fixture(window: true)
        browser.proxy.serve("allowed.example.com/two", .html("<title>Two</title><script src='http://cdn.example.net/two.js'></script>"))
        let first = try await browser.open("links")
        XCTAssertNil(first["blocked"], first.line)
        _ = try await browser.read()
        let answer = try await browser.act("o2")
        XCTAssertEqual(answer["changed"], .bool(true), answer.line)
        XCTAssertEqual(answer.blocked, ["cdn.example.net"], answer.line)
        browser.assertNotContacted("cdn.example.net")
    }

    /// Nothing changed, nothing new to say.
    func testActThatChangesNothingNamesNoHosts() async throws {
        let browser = try await fixture(window: true)
        let first = try await browser.open(html: "<button>Nothing</button><script src='http://cdn.example.net/app.js'></script>")
        XCTAssertEqual(first.blocked, ["cdn.example.net"], first.line)
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer["changed"], .bool(false), answer.line)
        XCTAssertNil(answer["blocked"], answer.line)
    }

    /// The page is the one whose hosts were named before: naming them after each step would
    /// only cost tokens.
    func testActThatChangesThePageInPlaceNamesNoHosts() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: """
            <button onclick="document.body.append('More text')">More</button><script src='http://cdn.example.net/app.js'></script>
            """)
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer["changed"], .bool(true), answer.line)
        XCTAssertNil(answer["blocked"], answer.line)
    }

    func testSPAUrlChangeIsSettled() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("spa")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer["changed"], .bool(true))
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/spa/detail")
    }

    /// The page is held up for two seconds before it sets its timer, as on a busy Mac: the
    /// address changes later than `lateAddress` after the click, by the app's clock. The
    /// page keeps the click to itself from the window on, as some do: it is heard before.
    func testLateAddressIsWaitedForByThePagesClock() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: """
            <button>Details</button><script>addEventListener('click', event => {
              event.stopImmediatePropagation();
              const end = performance.now() + 2000; while (performance.now() < end) {}
              setTimeout(() => history.pushState({}, '', '/spa/detail'), 1500);
            }, true)</script>
            """)
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer["changed"], .bool(true), answer.line)
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/spa/detail")
    }

    /// The same for a page that acts on the key's release, which comes after the press.
    func testLateAddressAfterAKeyIsWaitedForByThePagesClock() async throws {
        let browser = try await fixture(window: true)
        try await browser.open(html: """
            <input onkeyup="if (event.key !== 'Enter') return; const end = performance.now() + 2000;
            while (performance.now() < end) {} setTimeout(() => history.pushState({}, '', '/spa/detail'), 1500)">
            """)
        _ = try await browser.read()
        let answer = try await browser.act("o1", "press", "Enter")
        XCTAssertEqual(answer["changed"], .bool(true), answer.line)
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/spa/detail")
    }

    func testSettleCappedOnBusyPage() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("ticker")
        _ = try await browser.read()
        let start = ContinuousClock.now
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error)
        XCTAssertLessThan(start.duration(to: .now), .seconds(12))
    }

    func testDialogDoesNotHangAct() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("dialogs")
        _ = try await browser.read()
        for (ref, text) in [("o1", "alert: saved it"), ("o2", "confirm: really?")] {
            let answer = try await browser.act(ref)
            XCTAssertNil(answer.error)
            XCTAssertEqual(answer.dialogs, [text])
        }
        let left = try await browser.act("o3")
        XCTAssertNil(left.error)
        XCTAssertTrue(left.dialogs.first?.hasPrefix("beforeUnload:") ?? false, left.line)
        XCTAssertEqual(left.text("url"), "http://allowed.example.com/next")
    }

    // MARK: - eval

    func testEvalAnswersJSON() async throws {
        let browser = try await fixture()
        try await browser.open("table")
        for (script, json) in [
            ("1 + 1", "2"), ("document.title;", #""Table""#), ("({a: [1, null]})", #"{"a":[1,null]}"#),
            ("const a = 2; return a * 2", "4"), ("await Promise.resolve('later')", #""later""#), ("undefined", "undefined"),
            ("'x' // why", #""x""#)
        ] {
            let answer = try await browser.command("eval", ["js": script])
            XCTAssertEqual(answer.text("json"), json, script)
        }
    }

    func testEvalUnserialisableValue() async throws {
        let browser = try await fixture()
        try await browser.open("table")
        let window = try await browser.command("eval", ["js": "window"])
        XCTAssertEqual(window.error?.code, .failed)
        XCTAssertFalse(window.error?.message.isEmpty ?? true)
        let thrown = try await browser.command("eval", ["js": "throw new Error('boom')"])
        XCTAssertEqual(thrown.error?.code, .failed)
        XCTAssertTrue(thrown.error?.message.contains("boom") ?? false, thrown.line)
        let broken = try await browser.command("eval", ["js": "1 +"])
        XCTAssertEqual(broken.error?.code, .failed)
        let long = try await browser.command("eval", ["js": "throw new Error('x'.repeat(3e6))"])
        XCTAssertEqual(long.error?.code, .failed)
        XCTAssertLessThan(long.line.count, 10_000)
        let next = try await browser.command("eval", ["js": "1"])
        XCTAssertEqual(next.text("json"), "1")
    }

    func testEvalRunsInAgentWorld() async throws {
        let browser = try await fixture()
        try await browser.open(html: "<script>window.__x = 1</script>")
        let answer = try await browser.command("eval", ["js": "typeof window.__x"])
        XCTAssertEqual(answer.text("json"), #""undefined""#)
        _ = try await browser.command("eval", ["js": "globalThis.mine = 1"])
        let seen = try await browser.text("[typeof window.mine, typeof window.__pw, typeof window.__wt].join()")
        XCTAssertEqual(seen, "undefined,undefined,undefined")
    }

    // MARK: - Files

    func testScreenshotWritesFileNotLine() async throws {
        let browser = try await fixture(window: true)
        browser.host.commands.budget = { _ in .seconds(30) } // A loaded Mac takes long over a large picture.
        browser.view.setFrameSize(NSSize(width: 3840, height: 2160))
        try await browser.open(html: "<body style='background: linear-gradient(red, blue)'>")
        let answer = try await browser.command("screenshot")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertLessThan(answer.line.utf8.count, 1024)
        let path = answer.text("path")
        XCTAssertEqual(path, browser.grantFolder + "/shot-1.png")
        let data = try Data(contentsOf: URL(fileURLWithPath: path))
        XCTAssertEqual(Array(data.prefix(4)), [0x89, 0x50, 0x4E, 0x47])
        XCTAssertGreaterThanOrEqual(NSBitmapImageRep(data: data)?.pixelsWide ?? 0, 3840)
        XCTAssertEqual(try Self.mode(path), 0o600)
        // Only the name matters now, so a small one.
        browser.view.setFrameSize(NSSize(width: 320, height: 200))
        let second = try await browser.command("screenshot")
        XCTAssertNil(second.error, second.line)
        XCTAssertEqual(second.text("path"), browser.grantFolder + "/shot-2.png")
    }

    func testLargeResultGoesToGrantFolder() async throws {
        let browser = try await fixture()
        try await browser.open("table")
        let size = 2 << 20
        let answer = try await browser.command("eval", ["js": "'a'.repeat(\(size))"])
        XCTAssertNil(answer.error)
        XCTAssertEqual(answer.number("total_chars"), size + 2)
        let path = answer.text("path")
        XCTAssertEqual(path, browser.grantFolder + "/result-1.txt")
        XCTAssertEqual(try String(contentsOfFile: path, encoding: .utf8), "\"" + String(repeating: "a", count: size) + "\"")
        XCTAssertEqual(try Self.mode(path), 0o600)

        // Escapes count: what is under the limit as text may pass it on the line.
        try await browser.open(html: "<script>document.write('<pre>' + '\"'.repeat(700000) + '</pre>')</script>")
        let read = try await browser.command("read", ["mode": "text", "max_chars": 900_000])
        XCTAssertEqual(read.number("total_chars"), 700_000)
        XCTAssertEqual(read.text("path"), browser.grantFolder + "/result-2.txt")
    }

    private static func mode(_ path: String) throws -> Int? {
        try FileManager.default.attributesOfItem(atPath: path)[.posixPermissions] as? Int
    }

    // MARK: - cookies

    func testCookiesForHost() async throws {
        let browser = try await fixture(["allowed.example.com", "example.org"])
        browser.proxy.serve("allowed.example.com/in", .init(headers: ["Set-Cookie": "sid=42; Path=/; HttpOnly; SameSite=Lax"]))
        _ = try await browser.command("open", ["url": "http://allowed.example.com/in"])
        let answer = try await browser.command("cookies", ["host": "allowed.example.com"])
        guard case let .array(all) = answer.response.result else { return XCTFail(answer.line) }
        let cookies = try all.map { try $0.decoded(as: BrowserCookie.self) }
        XCTAssertEqual(cookies, [BrowserCookie(
            name: "sid", value: "42", domain: "allowed.example.com", path: "/", expires: -1, httpOnly: true, secure: false, sameSite: "Lax"
        )])
        let none = try await browser.command("cookies", ["host": "example.org"])
        XCTAssertEqual(none.response.result, .array([]))
        let outside = try await browser.command("cookies", ["host": "other.example.net"])
        XCTAssertEqual(outside.error?.code, .outsideGrant)
    }

    /// A login of the parent domain reaches the granted host, and that host alone.
    func testCookiesOfTheParentDomain() async throws {
        let browser = try await fixture()
        func cookie(_ name: String, _ domain: String) -> String {
            #"{"name":"\#(name)","value":"1","domain":"\#(domain)","path":"/","expires":-1,"httpOnly":false,"secure":false,"sameSite":"Lax"}"#
        }
        let refusal = try await browser.install([BoundaryFixture.allowed], cookies: [
            cookie("parent", ".example.com"), cookie("hostonly", "example.com"), cookie("suffix", ".com"),
            cookie("sister", ".other.example.com"), cookie("own", "allowed.example.com")
        ].joined(separator: ",")).error
        XCTAssertNil(refusal)
        let jar = browser.view.configuration.websiteDataStore.httpCookieStore
        let there = await jar.allCookies().map(\.name).sorted()
        XCTAssertEqual(there, ["own", "parent"])
        try await browser.open(html: "One")
        let sent = try await browser.text("document.cookie")
        XCTAssertTrue(sent.contains("parent=1"), sent)
        // Saving the login takes the same ones back.
        let answer = try await browser.command("cookies", ["host": "allowed.example.com"])
        guard case let .array(all) = answer.response.result else { return XCTFail(answer.line) }
        XCTAssertEqual(try all.map { try $0.decoded(as: BrowserCookie.self).name }.sorted(), ["own", "parent"])
    }

    // MARK: - The grant

    func testNothingRunsWithoutAGrant() async throws {
        let browser = try await fixture([])
        let calls: [(String, [String: Any])] = [
            ("open", ["url": "http://allowed.example.com/"]), ("read", [:]), ("act", ["ref": "o1", "action": "click"]),
            ("eval", ["js": "1"]), ("screenshot", [:]), ("cookies", ["host": "allowed.example.com"]),
            ("login_open", ["host": "allowed.example.com", "ref": "ask:1"]), ("login_state", [:])
        ]
        for (cmd, args) in calls {
            let answer = try await browser.command(cmd, args)
            XCTAssertEqual(answer.error?.code, .noGrant, cmd)
        }
        let unknown = try await browser.command("dance")
        XCTAssertEqual(unknown.error?.code, .badArgs)
        XCTAssertEqual(browser.proxy.log, [])
    }

    func testReadBeforeAnyPageSaysSo() async throws {
        let browser = try await fixture()
        for cmd in ["read", "screenshot"] {
            let answer = try await browser.command(cmd)
            XCTAssertEqual(answer.error?.code, .failed)
            XCTAssertTrue(answer.error?.message.contains("open") ?? false, answer.line)
        }
    }
}
