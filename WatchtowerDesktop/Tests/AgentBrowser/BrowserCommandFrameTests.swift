import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// A frame of another site loads on a granted page (D1), and the agent stays out of
/// it (D2): it reads the frame's host only, and no click or key of its lands there.
@MainActor
final class BrowserCommandFrameTests: XCTestCase {
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []
    private let world = BrowserScripts.world
    private let framesSelector = BrowserPageReader.framesSelector

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
        BrowserScripts.world = world
        BrowserPageReader.framesSelector = framesSelector
        try await super.tearDown()
    }

    private func fixture(window: Bool = true) async throws -> BoundaryFixture {
        if window { try WindowServerTestGate.skipIfAbsent() }
        let fixture = try await BoundaryFixture()
        made.append(fixture)
        if window { windows.append(fixture.window()) }
        return fixture
    }

    private static let captcha = "captcha.example.net"
    private static let foreignLine = "[frame of another site: captcha.example.net]"
    private static let refused = "that is a frame of another site"

    /// A page of another site that tells its host of every click and key it gets, and
    /// that it has loaded.
    private func serveForeign(_ browser: BoundaryFixture) {
        browser.proxy.serve(Self.captcha + "/c", .html("""
            <p>CAPTCHA TEXT</p><input id=box>
            <script>
            for (const kind of ['mousedown', 'keydown']) addEventListener(kind, event => fetch('/heard-' + event.type), true);
            fetch('/loaded');
            </script>
            """))
    }

    /// A frame of the foreign page, `style` placed.
    private static func frame(_ style: String = "", id: String = "c") -> String {
        #"<iframe id=\#(id) style="\#(style)" src="http://captcha.example.net/c"></iframe>"#
    }

    /// Over the top left corner, where a button lies under it.
    private static let over = "position:absolute;left:0;top:0;width:300px;height:200px;border:0"

    private func opened(_ browser: BoundaryFixture, _ html: String, line: UInt = #line) async throws {
        serveForeign(browser)
        try await browser.open(html: html, line: line)
        await eventually("the foreign frame has loaded", line: line) { browser.proxy.contacted(Self.captcha + "/loaded") }
    }

    /// Nothing the agent did reached the foreign frame.
    private func assertNothingHeard(_ browser: BoundaryFixture, line: UInt = #line) async throws {
        try await browser.settle(line: line)
        XCTAssertFalse(browser.proxy.contacted(Self.captcha + "/heard-"), "\(browser.proxy.log)", line: line)
    }

    private func assertRefused(_ answer: CommandAnswer, notRun: Bool, line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .failed, answer.line, line: line)
        XCTAssertEqual(answer.error?.message, Self.refused, answer.line, line: line)
        XCTAssertEqual(answer.error?.notRun, notRun ? true : nil, answer.line, line: line)
    }

    /// The ref Playwright gives the frame element.
    private func frameRef(_ browser: BoundaryFixture, line: UInt = #line) async throws -> String {
        let aria = try await browser.read("aria", line: line)
        let found = aria.firstMatch(of: #/iframe[^\n]*\[ref=((?:f\d+)?e\d+)\]/#)
        return try XCTUnwrap(found.map { String($0.output.1) }, aria, line: line)
    }

    /// A shadow root the page closes, made by its script, with `html` in it or in one
    /// more closed root inside. `focusFrame()` gives the keyboard to the frame there.
    private static func closedRoot(_ html: String, nested: Bool = false) -> String {
        let text = String(data: (try? JSONEncoder().encode(html)) ?? Data(), encoding: .utf8) ?? "''"
        return """
            <div id=host></div>
            <script>
            const root = host.attachShadow({ mode: 'closed' });
            let inner = root;
            if (\(nested)) {
              const deeper = document.createElement('div');
              root.append(deeper);
              inner = deeper.attachShadow({ mode: 'closed' });
            }
            inner.innerHTML = \(text);
            window.focusFrame = () => inner.getElementById('c').focus();
            </script>
            """
    }

    // MARK: - The world

    /// The world of the agent's scripts sees what a page keeps in a closed shadow root.
    /// Never skipped: a macOS without it turns this red, and does not fall back in silence.
    func testAgentWorldSeesClosedShadowRoots() async throws {
        XCTAssertTrue(BrowserScripts.seesClosedRoots, "this macOS has no world for closed shadow roots")
        let browser = try await fixture(window: false)
        try await opened(browser, Self.closedRoot(Self.frame()))
        let found = try await browser.view.callAsyncJavaScript(
            "return document.getElementById('host').shadowRoot?.querySelectorAll('iframe').length ?? -1",
            contentWorld: BrowserScripts.world
        )
        XCTAssertEqual(found as? Int, 1, "this macOS has no world for closed shadow roots")
        let page = try await browser.view.callAsyncJavaScript(
            "return document.getElementById('host').shadowRoot === null", contentWorld: .page
        )
        XCTAssertEqual(page as? Bool, true, "the page's own world is not changed")
    }

    // MARK: - Reading

    func testForeignFrameShownByHostOnly() async throws {
        let browser = try await fixture(window: false)
        // One that loads, and one that cannot: no grant has another port.
        try await opened(browser, """
            <p>Outer text</p>\(Self.frame())<iframe src="http://captcha.example.net:8443/fails"></iframe>
            """)
        for mode in ["outline", "text", "aria"] {
            let text = try await browser.read(mode)
            XCTAssertEqual(text.components(separatedBy: Self.foreignLine).count - 1, 2, "\(mode): \(text)")
            XCTAssertFalse(text.contains("CAPTCHA TEXT"), "\(mode): \(text)")
            XCTAssertFalse(text.contains("blocked frame"), "\(mode): \(text)")
        }
    }

    /// A frame of the grant inside one of another site: the page around it is not the
    /// grant's, so it may be there to be clicked in by mistake (Review Focus 4).
    func testGrantedFrameInsideAForeignOneIsNotRead() async throws {
        let browser = try await fixture(window: false)
        browser.proxy.serve("frames.allowed.example.com/inner", .html("""
            <p>INNER SECRET</p><button>Inner button</button><script>onload = () => fetch('/inner-loaded')</script>
            """))
        browser.proxy.serve(Self.captcha + "/outer", .html(#"<iframe src="http://frames.allowed.example.com/inner"></iframe>"#))
        try await browser.open(html: #"<p>Outer text</p><iframe src="http://captcha.example.net/outer"></iframe>"#)
        await eventually("the inner frame has loaded") { browser.proxy.contacted("frames.allowed.example.com/inner-loaded") }
        for mode in ["outline", "text"] {
            let text = try await browser.read(mode)
            XCTAssertTrue(text.contains(Self.foreignLine), "\(mode): \(text)")
            XCTAssertFalse(text.contains("INNER SECRET"), "\(mode): \(text)")
            XCTAssertFalse(text.contains("Inner button"), "\(mode): \(text)")
            XCTAssertFalse(text.contains("frames.allowed.example.com"), "\(mode): \(text)")
            XCTAssertFalse(text.contains("[o"), "\(mode): \(text)")
        }
    }

    /// A sandboxed frame of another site has an opaque origin, "null" among the inner
    /// frame's ancestors: it is no host of the grant, and the granted frame in it is
    /// not read (N1).
    func testGrantedFrameInsideASandboxedForeignOneIsNotRead() async throws {
        let browser = try await fixture(window: false)
        browser.proxy.serve("frames.allowed.example.com/inner", .html("""
            <p>INNER SECRET</p><button>Inner button</button><script>onload = () => fetch('/inner-loaded')</script>
            """))
        browser.proxy.serve(Self.captcha + "/outer", .html(#"<iframe src="http://frames.allowed.example.com/inner"></iframe>"#))
        try await browser.open(html: """
            <p>Outer text</p><iframe sandbox="allow-scripts" src="http://captcha.example.net/outer"></iframe>
            """)
        await eventually("the inner frame has loaded") { browser.proxy.contacted("frames.allowed.example.com/inner-loaded") }
        for mode in ["outline", "text"] {
            let text = try await browser.read(mode)
            XCTAssertTrue(text.contains(Self.foreignLine), "\(mode): \(text)")
            XCTAssertFalse(text.contains("INNER SECRET"), "\(mode): \(text)")
            XCTAssertFalse(text.contains("Inner button"), "\(mode): \(text)")
        }
    }

    /// A sandboxed frame of a granted address has an opaque origin too: its host is
    /// the host of its address, and it is read (N1).
    func testSandboxedFrameOfAGrantedAddressIsRead() async throws {
        let browser = try await fixture(window: false)
        browser.proxy.serve("frames.allowed.example.com/inner", .html("""
            <p>Inner text</p><script>onload = () => fetch('/inner-loaded')</script>
            """))
        try await browser.open(html: """
            <p>Outer text</p><iframe sandbox="allow-scripts" src="http://frames.allowed.example.com/inner"></iframe>
            """)
        await eventually("the inner frame has loaded") { browser.proxy.contacted("frames.allowed.example.com/inner-loaded") }
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("[frame: frames.allowed.example.com]\nInner text"), text)
    }

    // MARK: - Acts

    func testClickIntoAForeignFrameRefused() async throws {
        let browser = try await fixture()
        try await opened(browser, #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"# + Self.frame(Self.over))
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains(#"button "Under" [o1]"#), outline)
        assertRefused(try await browser.act("o1"), notRun: true)
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
    }

    func testKeyIntoAForeignFrameRefused() async throws {
        let browser = try await fixture()
        // The field hands the keyboard to the frame after two characters.
        try await opened(browser, """
            <input id=late onkeyup="if (this.value.length === 2) c.focus()">\(Self.frame())
            """)
        _ = try await browser.read()
        assertRefused(try await browser.act(try await frameRef(browser), "press", "a"), notRun: true)
        _ = try await browser.read()
        let typed = try await browser.act("o1", "type", "abcd")
        assertRefused(typed, notRun: false)
        let late = try await browser.text("late.value")
        XCTAssertEqual(late, "ab")
        try await assertNothingHeard(browser)
    }

    /// Each key of a long text is checked before it is sent, so one the page hands to a
    /// frame the agent cannot enter is the last to go (F1).
    func testLongTextNearAForeignFrameIsCheckedKeyByKey() async throws {
        let browser = try await fixture()
        try await opened(browser, """
            <input id=late onkeyup="if (this.value.length === 40) c.focus()">\(Self.frame())
            """)
        _ = try await browser.read()
        let text = String(repeating: "abcdefghij", count: 6)
        assertRefused(try await browser.act("o1", "type", text), notRun: false)
        let late = try await browser.text("late.value")
        XCTAssertEqual(late, String(text.prefix(40)))
        try await assertNothingHeard(browser)
    }

    /// Focus is checked before every key: a frame of another site that the page puts
    /// in and gives the keyboard in the middle of a long text, where nothing was
    /// before, gets no key, the Enter and the Tab after it included (spec §4).
    func testFrameMountedInTheMiddleOfALongTextGetsNoKey() async throws {
        let browser = try await fixture()
        serveForeign(browser)
        // After the 36th key the page puts the frame in and gives it the keyboard once
        // it has loaded; each key meanwhile holds the page a while, so it does load.
        try await browser.open(html: """
            <input id=late onkeyup="if (this.value.length === 36 && !window.c) put()"
              onkeydown="if (window.c) { const end = performance.now() + 40; while (performance.now() < end) {} }">
            <script>
            function put() {
              const frame = document.createElement('iframe');
              frame.id = 'c';
              frame.onload = () => frame.focus();
              frame.src = 'http://captcha.example.net/c';
              document.body.append(frame);
            }
            </script>
            """)
        _ = try await browser.read()
        let text = String(repeating: "abcdefghij", count: 4) + "klmnopqrs\ntuvw\txyz"
        assertRefused(try await browser.act("o1", "type", text), notRun: false)
        await eventually("the frame has loaded") { browser.proxy.contacted(Self.captcha + "/loaded") }
        let late = try await browser.text("late.value")
        XCTAssertTrue(text.hasPrefix(late) && late.count >= 36, late)
        XCTAssertFalse(late.contains("\n"), late)
        try await assertNothingHeard(browser)
    }

    /// A frame whose address is of the grant may show another site since: a redirect,
    /// or its own script went on. The agent neither clicks nor types into it (F2).
    func testFrameThatLeftTheGrantIsForeignToActs() async throws {
        for (path, reply) in [
            ("hop", BrowserProxy.Reply.redirect("http://captcha.example.net/c")),
            ("go", .html("<script>location.href = 'http://captcha.example.net/c'</script>"))
        ] {
            let browser = try await fixture()
            browser.proxy.serve("allowed.example.com/\(path)", reply)
            try await opened(browser, """
                <button onclick="out.textContent += 'A'">Under</button><p id=out></p>
                <div style="margin-top:300px"><input id=late onkeyup="if (this.value.length === 2) c.focus()"></div>
                <iframe id=c style="\(Self.over)" src="http://allowed.example.com/\(path)"></iframe>
                """)
            let outline = try await browser.read()
            XCTAssertTrue(outline.contains(#"button "Under" [o1]"#), outline)
            assertRefused(try await browser.act("o1"), notRun: true)
            let frame = try await frameRef(browser)
            assertRefused(try await browser.act(frame), notRun: true)
            assertRefused(try await browser.act(frame, "press", "a"), notRun: true)
            _ = try await browser.read()
            let typed = try await browser.act("o2", "type", "abcd")
            XCTAssertEqual(typed.error?.code, .failed, "\(path): \(typed.line)")
            let late = try await browser.text("late.value")
            XCTAssertEqual(late, "ab", path)
            try await assertNothingHeard(browser)
            let out = try await browser.text("out.textContent")
            XCTAssertEqual(out, "", path)
        }
    }

    /// A click on a frame of the grant lands in what lies at that point inside it: one
    /// of another site there refuses it (F3).
    func testClickThroughAGrantedFrameIntoAForeignOneRefused() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/inner", .html("<p>Inner</p>" + Self.frame(Self.over)))
        try await opened(browser, #"<iframe id=outer src="/inner"></iframe>"#)
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
    }

    /// The last key may move the keyboard: to a frame of another site too, once it was
    /// taken. Only what would come after it is refused (F4).
    func testLastKeyThatMovesIntoAForeignFrameIsASuccess() async throws {
        let browser = try await fixture()
        try await opened(browser, """
            <input id=f onkeydown="if (event.key === 'Tab') { event.preventDefault(); c.focus() }">\(Self.frame())
            """)
        _ = try await browser.read()
        // The end of that key goes to the frame, where the agent's script does not hear
        // it (the frame's page may): nothing to wait for. The frame hears no key press.
        var waits = 0
        browser.host.commands.waitedInVain = { waits += 1 }
        let answer = try await browser.act("o1", "type", "ab\t")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(waits, 0, "the typing waited for the end of a key that went into the frame")
        let value = try await browser.text("f.value")
        XCTAssertEqual(value, "ab")
        try await assertNothingHeard(browser)
    }

    /// A frame of another site that comes under the point while the act looks is
    /// found by the last check before the click (H1).
    func testFrameThatComesUnderThePointMeanwhileRefusesTheClick() async throws {
        let browser = try await fixture()
        serveForeign(browser)
        try await browser.open(html: #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"#)
        _ = try await browser.read()
        defer { browser.host.commands.beforeAct = {} }
        browser.host.commands.beforeAct = {
            browser.host.commands.beforeAct = {}
            try? await browser.run("document.body.insertAdjacentHTML('beforeend', '\(Self.frame(Self.over))')")
            await eventually("the foreign frame has loaded") { browser.proxy.contacted(Self.captcha + "/loaded") }
        }
        assertRefused(try await browser.act("o1"), notRun: true)
        try await assertNothingHeard(browser)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
    }

    /// The keyboard the page hands to a frame of another site while the act looks
    /// is found by the last check before the key (H1). The press gave the field the
    /// keyboard first, which runs the page's focus handlers: no "not run" (L4).
    func testKeyboardMovedIntoAForeignFrameMeanwhileRefusesThePress() async throws {
        let browser = try await fixture()
        try await opened(browser, "<input id=f>" + Self.frame())
        _ = try await browser.read()
        defer { browser.host.commands.beforeAct = {} }
        browser.host.commands.beforeAct = {
            browser.host.commands.beforeAct = {}
            try? await browser.run("c.focus()")
        }
        assertRefused(try await browser.act("o1", "press", "a"), notRun: false)
        try await assertNothingHeard(browser)
        let value = try await browser.text("f.value")
        XCTAssertEqual(value, "")
    }

    /// A frame's page starts inside its border and its padding: a frame of another
    /// site there is found where the click lands (H2).
    func testClickThroughAPaddedFrameFindsTheForeignOneInside() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p>Inner</p>"# + Self.frame("position:absolute;left:0;top:0;width:300px;height:200px;border:0")
        ))
        try await opened(browser, #"""
            <iframe id=outer style="border:0;padding:0 0 0 200px;width:500px;height:300px" src="/inner"></iframe>
            """#)
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
    }

    /// A frame drawn scaled or turned has no point inside it that can be worked out
    /// from outside: a click into it is refused while a frame of another site is in it (H2).
    func testClickIntoATransformedFrameThatHoldsAForeignOneRefused() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p>Inner</p>"# + Self.frame("position:absolute;left:0;top:0;width:200px;height:100px;border:0")
        ))
        try await opened(browser, #"""
            <iframe id=outer style="border:0;width:300px;height:150px;transform:scale(2);transform-origin:0 0" src="/inner"></iframe>
            """#)
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
    }

    /// The first ref of a role in the outline.
    private func ref(_ role: String, _ browser: BoundaryFixture, line: UInt = #line) async throws -> String {
        let outline = try await browser.read(line: line)
        let found = outline.firstMatch(of: try Regex(role + #"[^\n]*\[(o\d+)\]"#))
        return try XCTUnwrap(found.flatMap { $0.output[1].substring.map(String.init) }, outline, line: line)
    }

    /// An outer frame of the grant, `style` placed, whose page holds `html` and a frame of
    /// another site in its top left corner, 200 by 100.
    private func framed(_ browser: BoundaryFixture, _ style: String, _ html: String = "") async throws {
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p id=out></p>"# + html
                + Self.frame("position:absolute;left:0;top:0;width:200px;height:100px;border:0")
        ))
        try await opened(browser, #"<iframe id=outer style="border:0;\#(style)" src="/inner"></iframe>"#)
    }

    /// A key is not sent to a point: a frame drawn scaled does not refuse it (K2).
    func testKeyIntoATransformedFrameIsPressed() async throws {
        let browser = try await fixture()
        try await framed(browser, "width:300px;height:300px;transform:scale(2);transform-origin:0 0",
                         #"<input id=f style="position:absolute;left:0;top:200px">"#)
        let answer = try await browser.act(try await ref("textbox", browser), "press", "a")
        XCTAssertNil(answer.error, answer.line)
        let value = try await browser.text("outer.contentDocument.getElementById('f').value")
        XCTAssertEqual(value, "a")
        try await assertNothingHeard(browser)
    }

    /// A frame only moved in depth is drawn where its box is: a click into it goes (K2).
    func testClickIntoAFrameMovedInDepthGoes() async throws {
        let browser = try await fixture()
        try await framed(browser, "width:300px;height:300px;transform:translate3d(0,0,1px)", """
            <button style="position:absolute;left:0;top:200px" onclick="out.textContent += 'A'">Inner</button>
            """)
        let answer = try await browser.act(try await ref("button", browser))
        XCTAssertNil(answer.error, answer.line)
        let out = try await browser.text("outer.contentDocument.getElementById('out').textContent")
        XCTAssertEqual(out, "A")
        try await assertNothingHeard(browser)
    }

    /// A zoomed frame is drawn scaled as well (K2).
    func testClickIntoAZoomedFrameThatHoldsAForeignOneRefused() async throws {
        let browser = try await fixture()
        try await framed(browser, "width:300px;height:150px;zoom:2")
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
    }

    /// A field the page turns into a color field while the act looks is not clicked:
    /// that opens a window of the Mac (K3).
    func testFieldTurnedIntoAColorFieldMeanwhileIsNotClicked() async throws {
        let browser = try await fixture()
        try await browser.open(html: "<input id=box>")
        _ = try await browser.read()
        defer {
            browser.host.commands.beforeAct = {}
            if NSColorPanel.sharedColorPanelExists { NSColorPanel.shared.orderOut(nil) }
        }
        browser.host.commands.beforeAct = { try? await browser.run("box.type = 'color'") }
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.message, "a color field opens a window of the Mac; use eval", answer.line)
        XCTAssertFalse(NSColorPanel.sharedColorPanelExists && NSColorPanel.shared.isVisible)
    }

    /// No click or key went out when the time ran out at the last look: the answer
    /// says it did not run (K4).
    func testTimeUpAtTheLastLookDidNotRun() async throws {
        let browser = try await fixture()
        try await browser.open(html: #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"#)
        _ = try await browser.read()
        let time = BrowserTestTime()
        browser.host.commands.use(time)
        defer { browser.host.commands.beforeAim = {} }
        var aimed = 0
        browser.host.commands.beforeAim = {
            aimed += 1
            try? await browser.run("setTimeout(() => { for (;;) {} }, 0)")
            // The look that hangs, then the ping after it, find their times up.
            time.jumpAtNextSleeps([.seconds(20), .seconds(2)])
        }
        let answer = try await browser.act("o1")
        time.reset()
        XCTAssertEqual(aimed, 1)
        XCTAssertGreaterThan(time.jumped, 0, "the time was never moved")
        XCTAssertEqual(answer.error?.code, .timeout, answer.line)
        XCTAssertEqual(answer.error?.notRun, true, answer.line)
    }

    /// Where the world cannot see closed roots, a frame the page hides after the last
    /// look for one and before the last look at the point closes the act (K1).
    func testFrameHiddenAfterTheLastLookClosesTheAct() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        let browser = try await fixture()
        serveForeign(browser)
        try await browser.open(html: #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"#)
        _ = try await browser.read()
        defer { browser.host.commands.beforeAim = {} }
        browser.host.commands.beforeAim = {
            try? await browser.run("""
                const holder = document.createElement('div'); document.body.append(holder);
                holder.attachShadow({ mode: 'closed' }).innerHTML = '<iframe src="http://captcha.example.net/c"></iframe>'
                """)
        }
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.message, "this page hides a frame of another site: ask the owner to do this step", answer.line)
        XCTAssertEqual(answer.error?.notRun, true, answer.line)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
    }

    /// Where the world cannot see closed roots, a frame the page hides while the act
    /// finds its element still closes it, right before the click (F5).
    func testFrameHiddenWhileTheActLooksClosesIt() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        let browser = try await fixture()
        serveForeign(browser)
        try await browser.open(html: #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"#)
        _ = try await browser.read()
        defer { browser.host.commands.beforeAct = {} }
        browser.host.commands.beforeAct = {
            try? await browser.run("""
                const holder = document.createElement('div'); document.body.append(holder);
                holder.attachShadow({ mode: 'closed' }).innerHTML = '<iframe src="http://captcha.example.net/c"></iframe>'
                """)
        }
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.message, "this page hides a frame of another site: ask the owner to do this step", answer.line)
        XCTAssertEqual(answer.error?.notRun, true, answer.line)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
    }

    /// The frame list is compared before the last aim, which is the last look at the
    /// page before the click: a layout change after the compare moves the click with
    /// the element, and a seen frame that came then is no hidden one (L1).
    func testLastAimComesAfterTheFrameCompare() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        let browser = try await fixture()
        try await browser.open(html: #"<button id=b onclick="out.textContent += 'A'">Under</button><p id=out></p>"#)
        _ = try await browser.read()
        defer { browser.host.commands.beforeLastAim = {} }
        browser.host.commands.beforeLastAim = {
            browser.host.commands.beforeLastAim = {}
            try? await browser.run("""
                b.style.marginLeft = '300px';
                document.body.insertAdjacentHTML('beforeend', '<iframe srcdoc="<p>seen</p>" style="width:50px;height:50px"></iframe>')
                """)
        }
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error, answer.line)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "A")
    }

    /// A frame moved in depth under a perspective is drawn scaled: a click into it is
    /// refused while a frame of another site is in it. Flat, it is a move (L3).
    func testClickIntoAFrameInPerspectiveThatHoldsAForeignOneRefused() async throws {
        let browser = try await fixture()
        // The frame of another site sits in a corner the click is not worked out to.
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p id=out></p>"# + Self.frame("position:absolute;left:0;top:0;width:100px;height:50px;border:0")
        ))
        try await opened(browser, #"""
            <div style="perspective:500px">
            <iframe id=outer style="border:0;width:300px;height:150px;transform:translateZ(50px)" src="/inner"></iframe>
            </div>
            """#)
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)

        try await browser.run("outer.style.transform = 'translate(10px, 0) translateZ(0)'")
        let flat = try await browser.act(try await frameRef(browser))
        XCTAssertNil(flat.error, flat.line)
        try await assertNothingHeard(browser)
    }

    /// A translate whose length nests one function in another moves in depth too: the
    /// third part counts, not a piece of the first (I2). One that does not split into
    /// one to three lengths is taken for depth.
    func testClickIntoAFrameMovedInDepthByNestedMathRefused() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p id=out></p>"# + Self.frame("position:absolute;left:0;top:0;width:100px;height:50px;border:0")
        ))
        try await opened(browser, #"""
            <div style="perspective:500px">
            <iframe id=outer style="border:0;width:300px;height:150px;translate:min(max(10%, 1px), 20px) 0px 30px" src="/inner"></iframe>
            </div>
            """#)
        let computed = try await browser.text("getComputedStyle(outer).translate")
        XCTAssertEqual(computed, "min(max(10%, 1px), 20px) 0px 30px", "the test needs the nested form")
        assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
        try await assertNothingHeard(browser)
    }

    /// The frames of another site do not take the places of the grant's in the app's
    /// list of frames, which holds 50: a page with many of them still reads its own
    /// frame (codex P2).
    func testManyForeignFramesLeaveTheGrantedFrameRead() async throws {
        let browser = try await fixture()
        browser.proxy.serve("frames.allowed.example.com/inner", .html("<p>Inner text</p>"))
        let foreign = (1...60).map { #"<iframe src="http://captcha.example.net/c?\#($0)"></iframe>"# }.joined()
        try await browser.open(html: #"<p>Outer</p><iframe src="http://frames.allowed.example.com/inner"></iframe>"# + foreign)
        await eventually("every foreign frame was asked for") {
            browser.proxy.requests.filter { $0.hasPrefix("GET \(Self.captcha)/c?") }.count >= 60
        }
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("[frame: frames.allowed.example.com]\nInner text"), text)
    }

    /// A page whose address spells its host with a trailing dot is the grant's host:
    /// its frames of the grant are read (codex P3).
    func testFrameUnderAHostWithATrailingDotIsRead() async throws {
        let browser = try await fixture()
        browser.proxy.serve("frames.allowed.example.com/inner", .html("<p>Inner text</p>"))
        let page = #"<p>Outer</p><iframe src="http://frames.allowed.example.com/inner"></iframe>"#
        browser.proxy.serve("allowed.example.com./dot", .html(page))
        let answer = try await browser.command("open", ["url": "http://allowed.example.com./dot"])
        XCTAssertNil(answer.error, answer.line)
        await eventually("the frame was asked for") { browser.proxy.requests.contains("GET frames.allowed.example.com/inner") }
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Outer"), text)
        XCTAssertTrue(text.contains("[frame: frames.allowed.example.com]\nInner text"), text)
    }

    /// The press gives the field the keyboard, which runs the page's focus handlers:
    /// a time that runs out after that is no "not run" (L4).
    func testTimeUpAfterThePressGaveTheKeyboardIsNoNotRun() async throws {
        let browser = try await fixture()
        try await browser.open(html: #"<input id=f onfocus="out.textContent += 'F'"><p id=out></p>"#)
        _ = try await browser.read()
        let time = BrowserTestTime()
        browser.host.commands.use(time)
        defer { browser.host.commands.beforeAct = {} }
        var looked = 0
        browser.host.commands.beforeAct = {
            looked += 1
            try? await browser.run("setTimeout(() => { for (;;) {} }, 0)")
            time.jumpAtNextSleeps([.seconds(20), .seconds(2)])
        }
        let answer = try await browser.act("o1", "press", "a")
        time.reset()
        XCTAssertEqual(looked, 1)
        XCTAssertGreaterThan(time.jumped, 0, "the time was never moved")
        XCTAssertEqual(answer.error?.code, .timeout, answer.line)
        XCTAssertNil(answer.error?.notRun, answer.line)
    }

    /// The press's last look at the keyboard asks what the click's last aim asks: a
    /// field turned into a color field gets no key, which would open a window of the
    /// Mac. The field had the keyboard already, so nothing ran (L5).
    func testFieldTurnedIntoAColorFieldBeforeTheKeyGetsNone() async throws {
        let browser = try await fixture()
        try await browser.open(html: #"<input id=box onkeydown="out.textContent += 'K'"><p id=out></p>"#)
        _ = try await browser.read()
        try await browser.run("box.focus()")
        defer {
            browser.host.commands.beforeAim = {}
            if NSColorPanel.sharedColorPanelExists { NSColorPanel.shared.orderOut(nil) }
        }
        browser.host.commands.beforeAim = { try? await browser.run("box.type = 'color'") }
        let answer = try await browser.act("o1", "press", "Space")
        XCTAssertEqual(answer.error?.message, "a color field opens a window of the Mac; use eval", answer.line)
        XCTAssertEqual(answer.error?.code, .badArgs, answer.line)
        try await browser.settle()
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
        XCTAssertFalse(NSColorPanel.sharedColorPanelExists && NSColorPanel.shared.isVisible)
    }

    /// A press on a container whose field has the keyboard gives the container the
    /// keyboard: only the element itself holding it skips that (M2).
    func testPressOnAContainerWhoseFieldHasTheKeyboardGoesToTheContainer() async throws {
        let browser = try await fixture()
        try await browser.open(html: """
            <div id=box role=group aria-label=Box tabindex=0 onkeydown="out.textContent += event.target.id">
            <input id=f aria-label=Field></div><p id=out></p>
            """)
        let aria = try await browser.read("aria")
        let found = aria.firstMatch(of: #/group "Box"[^\n]*\[ref=((?:f\d+)?e\d+)\]/#)
        let box = try XCTUnwrap(found.map { String($0.output.1) }, aria)
        try await browser.run("f.focus()")
        let answer = try await browser.act(box, "press", "a")
        XCTAssertNil(answer.error, answer.line)
        try await browser.settle()
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "box")
    }

    /// A time that is up before the press's focus script goes out: nothing ran (M5).
    func testTimeUpBeforeThePressGaveTheKeyboardDidNotRun() async throws {
        let browser = try await fixture()
        try await browser.open(html: #"<input id=f onfocus="out.textContent += 'F'"><p id=out></p>"#)
        _ = try await browser.read()
        let time = BrowserTestTime()
        browser.host.commands.use(time)
        defer { browser.host.commands.beforeFocus = {} }
        var focused = 0
        // The command's end passes, so no script of it can go out after.
        browser.host.commands.beforeFocus = {
            focused += 1
            time.jump(by: .seconds(20))
        }
        let answer = try await browser.act("o1", "press", "a")
        time.reset()
        XCTAssertEqual(focused, 1)
        XCTAssertEqual(answer.error?.code, .timeout, answer.line)
        XCTAssertEqual(answer.error?.notRun, true, answer.line)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")
    }

    /// A translate with a calc() in it is a flat move under a perspective too (M4).
    func testClickIntoAFrameMovedByACalcUnderAPerspectiveGoes() async throws {
        let browser = try await fixture()
        browser.proxy.serve("allowed.example.com/inner", .html(
            #"<body style="margin:0"><p id=out></p>"# + Self.frame("position:absolute;left:0;top:0;width:100px;height:50px;border:0")
        ))
        try await opened(browser, #"""
            <div style="perspective:500px">
            <iframe id=outer style="border:0;width:300px;height:150px;translate:calc(10% + 10px) 0px" src="/inner"></iframe>
            </div>
            """#)
        let answer = try await browser.act(try await frameRef(browser))
        XCTAssertNil(answer.error, answer.line)
        try await assertNothingHeard(browser)
    }

    func testFrameInAClosedShadowRootIsForeignToo() async throws {
        for nested in [false, true] {
            let browser = try await fixture()
            try await opened(browser, """
                <button onclick="out.textContent += 'A'">Under</button><p id=out></p><input onfocus="focusFrame()">
                \(Self.closedRoot(Self.frame(Self.over), nested: nested))
                """)
            let outline = try await browser.read()
            XCTAssertTrue(outline.contains(Self.foreignLine), "nested \(nested): \(outline)")
            XCTAssertFalse(outline.contains("CAPTCHA TEXT"), outline)
            assertRefused(try await browser.act("o1"), notRun: true)
            assertRefused(try await browser.act(try await frameRef(browser)), notRun: true)
            _ = try await browser.read()
            assertRefused(try await browser.act("o2", "press", "a"), notRun: true)
            try await assertNothingHeard(browser)
            let out = try await browser.text("out.textContent")
            XCTAssertEqual(out, "", "nested \(nested)")
        }
    }

    /// Where the world cannot see closed roots, WebKit's count of frames tells that one
    /// is hidden.
    func testHiddenFrameClosesTheActs() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        XCTAssertFalse(BrowserScripts.seesClosedRoots)
        let browser = try await fixture()
        try await opened(browser, #"<button onclick="out.textContent += 'A'">Under</button><p id=out></p>"#
            + Self.closedRoot(Self.frame(Self.over)))
        let outline = try await browser.read()
        XCTAssertTrue(outline.contains("[a frame of another site is hidden on this page]"), outline)
        XCTAssertTrue(outline.contains(#"button "Under" [o1]"#), outline)
        let answer = try await browser.act("o1")
        XCTAssertEqual(answer.error?.code, .failed, answer.line)
        XCTAssertEqual(answer.error?.message, "this page hides a frame of another site: ask the owner to do this step", answer.line)
        XCTAssertEqual(answer.error?.notRun, true, answer.line)
        try await assertNothingHeard(browser)
        let out = try await browser.text("out.textContent")
        XCTAssertEqual(out, "")

        // Only frames that can be seen: as usual.
        try await opened(browser, #"<button onclick="out.textContent += 'A'">Seen</button><p id=out></p>"# + Self.frame())
        let seen = try await browser.read()
        XCTAssertFalse(seen.contains("is hidden"), seen)
        let acted = try await browser.act("o2")
        XCTAssertNil(acted.error, acted.line)
        let after = try await browser.text("out.textContent")
        XCTAssertEqual(after, "A")

        // A WebKit without its list of frames tells nothing: the acts stay closed.
        BrowserPageReader.framesSelector = NSSelectorFromString("_noSuchFrames:")
        _ = try await browser.read()
        let blind = try await browser.act("o2")
        XCTAssertEqual(blind.error?.message, "this page hides a frame of another site: ask the owner to do this step", blind.line)
        XCTAssertEqual(blind.error?.notRun, true, blind.line)
    }
}
