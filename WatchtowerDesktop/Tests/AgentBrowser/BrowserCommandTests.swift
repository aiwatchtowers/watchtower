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
        XCTAssertEqual(try browser.boundary.blockedURL?.host(), "other.example.net")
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
        browser.assertNotContacted()
    }

    func testSPAUrlChangeIsSettled() async throws {
        let browser = try await fixture(window: true)
        try await browser.open("spa")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer["changed"], .bool(true))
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
        browser.view.setFrameSize(NSSize(width: 3840, height: 2160))
        try await browser.open(html: "<body style='background: linear-gradient(red, blue)'>")
        let answer = try await browser.command("screenshot")
        XCTAssertNil(answer.error)
        XCTAssertLessThan(answer.line.utf8.count, 1024)
        let path = answer.text("path")
        XCTAssertEqual(path, browser.grantFolder + "/shot-1.png")
        let data = try Data(contentsOf: URL(fileURLWithPath: path))
        XCTAssertEqual(Array(data.prefix(4)), [0x89, 0x50, 0x4E, 0x47])
        XCTAssertGreaterThanOrEqual(NSBitmapImageRep(data: data)?.pixelsWide ?? 0, 3840)
        XCTAssertEqual(try Self.mode(path), 0o600)
        let second = try await browser.command("screenshot")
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
