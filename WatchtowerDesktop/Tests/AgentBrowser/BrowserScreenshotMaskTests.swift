import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// A screenshot shows no frame the main document's script cannot enter (D2): each is
/// painted grey before the picture leaves the app, and a page that changes while the
/// picture is taken gets none.
@MainActor
final class BrowserScreenshotMaskTests: XCTestCase {
    private var made: [BoundaryFixture] = []
    private var windows: [NSWindow] = []
    private let world = BrowserScripts.world

    override func tearDown() async throws {
        made.forEach { $0.end() }
        (made, windows) = ([], [])
        BrowserScripts.world = world
        try await super.tearDown()
    }

    private func fixture() async throws -> BoundaryFixture {
        try WindowServerTestGate.skipIfAbsent()
        let fixture = try await BoundaryFixture()
        made.append(fixture)
        windows.append(fixture.window())
        fixture.host.commands.budget = { _ in .seconds(30) } // A loaded Mac takes long over a picture.
        return fixture
    }

    private static let captcha = "captcha.example.net"
    private static let hiddenText = "this page hides a frame of another site: ask the owner to do this step"

    /// A red page at `host/name` that tells it has loaded.
    private func serveRed(_ browser: BoundaryFixture, _ host: String, _ name: String) {
        browser.proxy.serve("\(host)/\(name)", .html(#"<body style="margin:0;background:red"><script>fetch('/\#(name)-loaded')</script>"#))
    }

    private func waitForLoaded(_ browser: BoundaryFixture, _ marks: [String], line: UInt = #line) async {
        await eventually("the frames have loaded", line: line) { marks.allSatisfy { browser.proxy.contacted($0) } }
    }

    /// A red frame of another site, its red border included, at `left`, `top`: 206 by 106.
    private static func foreignFrame(_ name: String, left: Int, top: Int) -> String {
        #"<iframe id=f style="position:absolute;left:\#(left)px;top:\#(top)px;width:200px;height:100px;border:3px solid red" "#
            + #"src="http://\#(captcha)/\#(name)"></iframe>"#
    }

    /// Takes a screenshot and reads it back.
    private func shot(_ browser: BoundaryFixture, line: UInt = #line) async throws -> Picture {
        let answer = try await browser.command("screenshot")
        XCTAssertNil(answer.error, answer.line, line: line)
        let data = try Data(contentsOf: URL(fileURLWithPath: answer.text("path")))
        let image = try XCTUnwrap(NSBitmapImageRep(data: data)?.cgImage, line: line)
        return try Picture(image, points: browser.view.bounds.size, zoom: browser.view.pageZoom * browser.view.magnification)
    }

    // MARK: - Frames of the main page

    func testScreenshotPaintsForeignFramesGrey() async throws {
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "c")
        serveRed(browser, "frames.allowed.example.com", "red")
        try await browser.open(html: #"""
            <body style="margin:0;height:3000px">
            \#(Self.foreignFrame("c", left: 10, top: 20))
            <iframe id=g style="position:absolute;left:250px;top:20px;width:200px;height:100px;border:0"
              src="http://frames.allowed.example.com/red"></iframe>
            <div style="position:absolute;left:500px;top:20px;width:100px;height:100px;background:red"></div>
            """#)
        await waitForLoaded(browser, [Self.captcha + "/c-loaded", "frames.allowed.example.com/red-loaded"])

        // As it is; scrolled, so that the foreign frame is cut by the edge; at twice the scale.
        for (scroll, zoom) in [(0.0, 1.0), (70.0, 1.0), (0.0, 2.0)] {
            browser.view.pageZoom = zoom
            try await browser.run("scrollTo(0, \(scroll))")
            let picture = try await shot(browser)
            let at = "scroll \(scroll), zoom \(zoom)"
            let foreign = CGRect(x: 10, y: 20 - scroll, width: 206, height: 106)
            let granted = CGRect(x: 250, y: 20 - scroll, width: 200, height: 100)
            for frame in [foreign, granted] {
                XCTAssertFalse(picture.hasRed(in: frame), "\(at): a red pixel in \(frame)")
                XCTAssertTrue(picture.isGrey(at: picture.middle(of: frame)), "\(at): \(picture.describe(picture.middle(of: frame)))")
            }
            let own = CGPoint(x: 550, y: 70 - scroll)
            XCTAssertTrue(picture.isRed(at: own), "\(at): the page's own block is shown: \(picture.describe(own))")
        }
    }

    // MARK: - Frames inside frames of the page's own site

    /// An own page with a foreign frame 100 px down and a lime block beside it, scrolled
    /// by 40 px: the foreign frame shows at 0, 60 of its viewport, the lime block at 250, 60.
    private func serveInner(_ browser: BoundaryFixture, _ name: String) {
        serveRed(browser, Self.captcha, name)
        browser.proxy.serve("\(BoundaryFixture.allowed)/\(name)", .html(#"""
            <body style="margin:0;height:1000px">
            \#(Self.foreignFrame(name, left: 0, top: 100))
            <div style="position:absolute;left:250px;top:100px;width:80px;height:80px;background:lime"></div>
            <script>scrollTo(0, 40); fetch('/\#(name)-ready')</script>
            """#))
    }

    private static let ownFrame = "border:10px solid blue;padding:20px;width:400px;height:300px"

    func testScreenshotPaintsAForeignFrameInsideAnOwnOne() async throws {
        let browser = try await fixture()

        // One level: the outer frame's page starts at 50 + 10 + 20.
        serveInner(browser, "inner1")
        try await browser.open(html: #"""
            <body style="margin:0"><iframe style="position:absolute;left:50px;top:50px;\#(Self.ownFrame)" src="/inner1"></iframe>
            """#)
        await waitForLoaded(browser, [Self.captcha + "/inner1-loaded", "/inner1-ready"])
        try await assertMasked(browser, origin: CGPoint(x: 80, y: 80), "one level")

        // Two levels: 20 + 5 + 5, then 30 + 10 + 20.
        serveInner(browser, "inner2")
        browser.proxy.serve("\(BoundaryFixture.allowed)/mid", .html(#"""
            <body style="margin:0"><iframe style="position:absolute;left:30px;top:30px;\#(Self.ownFrame)" src="/inner2"></iframe>
            """#))
        try await browser.open(html: #"""
            <body style="margin:0">
            <iframe style="position:absolute;left:20px;top:20px;width:600px;height:500px;border:5px solid blue;padding:5px" src="/mid"></iframe>
            """#, at: "/two")
        await waitForLoaded(browser, [Self.captcha + "/inner2-loaded", "/inner2-ready"])
        try await assertMasked(browser, origin: CGPoint(x: 90, y: 90), "two levels")

        // Drawn at half its size: no arithmetic, the outer frame is grey whole.
        serveInner(browser, "inner3")
        try await browser.open(html: #"""
            <body style="margin:0"><iframe style="position:absolute;left:50px;top:50px;\#(Self.ownFrame);
              transform:scale(.5);transform-origin:0 0" src="/inner3"></iframe>
            """#, at: "/scaled")
        await waitForLoaded(browser, [Self.captcha + "/inner3-loaded", "/inner3-ready"])
        let picture = try await shot(browser)
        let outer = CGRect(x: 50, y: 50, width: 230, height: 180)
        XCTAssertFalse(picture.hasRed(in: outer), "scaled: a red pixel")
        XCTAssertTrue(picture.isGreyWhole(outer), "scaled: the outer frame is not grey whole")
    }

    /// The foreign frame of `serveInner` is grey, its own lime block beside it is shown.
    private func assertMasked(_ browser: BoundaryFixture, origin: CGPoint, _ what: String, line: UInt = #line) async throws {
        let picture = try await shot(browser, line: line)
        let foreign = CGRect(x: origin.x, y: origin.y + 60, width: 206, height: 106)
        XCTAssertFalse(picture.hasRed(in: foreign), "\(what): a red pixel in \(foreign)", line: line)
        XCTAssertTrue(picture.isGrey(at: picture.middle(of: foreign)), "\(what): \(picture.describe(picture.middle(of: foreign)))", line: line)
        let lime = CGPoint(x: origin.x + 290, y: origin.y + 100)
        XCTAssertTrue(picture.isLime(at: lime), "\(what): the own content is shown: \(picture.describe(lime))", line: line)
    }

    // MARK: - Closed shadow roots

    /// A shadow root the page closes, with `html` in it or in one more closed root inside.
    private static func closedRoot(_ html: String, nested: Bool) -> String {
        let text = String(data: (try? JSONEncoder().encode(html)) ?? Data(), encoding: .utf8) ?? "''"
        return """
            <div id=host></div>
            <script>
            let inner = host.attachShadow({ mode: 'closed' });
            if (\(nested)) {
              const deeper = document.createElement('div');
              inner.append(deeper);
              inner = deeper.attachShadow({ mode: 'closed' });
            }
            inner.innerHTML = \(text);
            </script>
            """
    }

    func testScreenshotPaintsAFrameInAClosedShadowRoot() async throws {
        XCTAssertTrue(BrowserScripts.seesClosedRoots, "this macOS has no world for closed shadow roots")
        let browser = try await fixture()
        for nested in [false, true] {
            let name = "shadow-\(nested)"
            serveRed(browser, Self.captcha, name)
            try await browser.open(html: #"<body style="margin:0">"# + Self.closedRoot(Self.foreignFrame(name, left: 10, top: 20), nested: nested),
                                   at: "/\(name)")
            await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded"])
            let picture = try await shot(browser)
            let frame = CGRect(x: 10, y: 20, width: 206, height: 106)
            XCTAssertFalse(picture.hasRed(in: frame), "nested \(nested): a red pixel")
            XCTAssertTrue(picture.isGrey(at: picture.middle(of: frame)), "nested \(nested): \(picture.describe(picture.middle(of: frame)))")
        }
    }

    /// Where the world cannot see closed roots, a page that hides a frame there gets no
    /// picture at all.
    func testScreenshotRefusedWhenAFrameIsHidden() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        XCTAssertFalse(BrowserScripts.seesClosedRoots)
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "c")
        try await browser.open(html: #"<body style="margin:0">"# + Self.closedRoot(Self.foreignFrame("c", left: 10, top: 20), nested: false))
        await waitForLoaded(browser, [Self.captcha + "/c-loaded"])
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, .failed, answer.line)
        XCTAssertEqual(answer.error?.message, Self.hiddenText, answer.line)
        XCTAssertEqual(browser.files(), [])
    }

    // MARK: - A page that changes meanwhile

    /// F15: a frame that moves between the two reads of the frames gets no picture.
    func testScreenshotRefusedWhenFramesMove() async throws {
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "c")
        try await browser.open(html: #"<body style="margin:0">"# + Self.foreignFrame("c", left: 10, top: 20))
        await waitForLoaded(browser, [Self.captcha + "/c-loaded"])
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "f.style.left = '300px'") }
        try await assertRefused(browser, Self.changedText)

        // Still, it is taken again.
        browser.host.commands.beforeShot = {}
        let picture = try await shot(browser)
        XCTAssertFalse(picture.hasRed(in: CGRect(x: 300, y: 20, width: 206, height: 106)))
    }

    private static let changedText = "the page changed while the picture was taken: take it again"

    /// A script of the test in the page from a seam, which cannot throw: its error fails the test.
    private static func runOrFail(_ browser: BoundaryFixture, _ script: String, line: UInt = #line) async {
        do { try await browser.run(script) } catch { XCTFail("the test's script failed: \(error)", line: line) }
    }

    /// The screenshot fails with `message` and leaves no file.
    private func assertRefused(
        _ browser: BoundaryFixture, _ message: String, code: BrowserWire.Code = .failed, line: UInt = #line
    ) async throws {
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, code, answer.line, line: line)
        XCTAssertEqual(answer.error?.message, message, answer.line, line: line)
        XCTAssertEqual(browser.files(), [], line: line)
    }

    /// A red foreign frame at 10, 20 of a plain page, loaded.
    private func openWithForeignFrame(_ browser: BoundaryFixture, _ name: String = "c", more: String = "") async throws {
        serveRed(browser, Self.captcha, name)
        try await browser.open(html: #"<body style="margin:0">"# + Self.foreignFrame(name, left: 10, top: 20) + more, at: "/\(name)")
        await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded"])
    }

    private static let view = CGRect(x: 0, y: 0, width: 1280, height: 800)

    /// Frame f's computed visibility and its whole style attribute.
    private static let frameStyle = "getComputedStyle(f).visibility + '|' + f.getAttribute('style')"

    /// The page puts a fresh frame in the place of the hidden one while the picture is
    /// taken, and the hidden one out of view, its style untouched: the rectangles are
    /// the same, but the new frame was never hidden.
    func testScreenshotRefusedWhenAFrameIsSwapped() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = {
            await Self.runOrFail(browser, """
                const fresh = document.createElement('iframe');
                fresh.style.cssText = f.style.cssText;
                fresh.style.removeProperty('visibility');
                fresh.style.removeProperty('transition');
                fresh.src = f.src;
                document.body.append(fresh);
                const away = document.createElement('div');
                away.style.cssText = 'position:absolute;left:-3000px;top:0';
                document.body.append(away);
                away.append(f);
                """)
        }
        try await assertRefused(browser, Self.changedText)
    }

    /// The page shows a hidden frame and hides it again with the very same style while
    /// the picture is taken: nothing differs after it, but the write is seen.
    func testScreenshotRefusedWhenAFrameIsShownAndHiddenAgain() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = {
            await Self.runOrFail(browser, """
                const hiding = f.getAttribute('style');
                f.style.setProperty('visibility', 'visible', 'important');
                f.getBoundingClientRect();
                f.setAttribute('style', hiding);
                """)
        }
        try await assertRefused(browser, Self.changedText)
    }

    /// The command's time ends after the frames were hidden: they are shown again with
    /// time of their own, though the command's is over.
    func testScreenshotShowsTheFramesAgainAfterItsTimeEnded() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        let ownStyle = try await browser.text(Self.frameStyle)
        XCTAssertTrue(ownStyle.hasPrefix("visible|"), ownStyle)
        var ahead: Duration = .zero
        defer {
            browser.host.commands.beforeShot = {}
            browser.host.commands.clock = { .now }
        }
        browser.host.commands.clock = { .now + ahead }
        browser.host.commands.beforeShot = { ahead = .seconds(3600) }
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, .timeout, answer.line)
        XCTAssertEqual(browser.files(), [])
        let style = try await browser.text(Self.frameStyle)
        XCTAssertEqual(style, ownStyle, "the frame is shown again")
    }

    /// A frame that moves away and back while the picture is taken, its own style
    /// untouched, leaves both reads equal; it is hidden all the while, so nothing of it
    /// shows anywhere. (A write to its own style refuses the picture.)
    func testScreenshotShowsNothingOfAFrameThatMovesAndReturns() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = {
            await Self.runOrFail(browser, """
                document.body.style.cssText = 'margin:0;position:relative;left:300px';
                f.getBoundingClientRect();
                document.body.style.cssText = 'margin:0';
                """)
        }
        let picture = try await shot(browser)
        XCTAssertFalse(picture.hasRedTint(in: Self.view), "a red pixel")
        XCTAssertTrue(picture.isGreyWhole(CGRect(x: 10, y: 20, width: 206, height: 106)))
    }

    /// A frame hidden in a closed root while the picture is taken, where the world cannot
    /// see closed roots: the look after the picture refuses it.
    func testScreenshotRefusedWhenAFrameIsHiddenDuringThePicture() async throws {
        BrowserScripts.world = WKContentWorld.world(name: "agent-plain")
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "late")
        try await browser.open(html: #"""
            <body style="margin:0"><div id=host></div><script>window.root = host.attachShadow({ mode: 'closed' })</script>
            """#)
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = {
            await Self.runOrFail(browser, "root.innerHTML = '<iframe src=\"http://\(Self.captcha)/late\"></iframe>'")
        }
        try await assertRefused(browser, Self.hiddenText)
    }

    func testScreenshotRefusedWhenTheViewIsResized() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.beforeShot = {} }
        // The frame stays inside the smaller view: both reads are equal, the view's
        // size is what differs.
        var reads: [Any?] = []
        browser.host.commands.frameReply = { reads.append($0); return $0 }
        browser.host.commands.beforeShot = { browser.view.setFrameSize(NSSize(width: 1000, height: 700)) }
        try await assertRefused(browser, Self.changedText)
        XCTAssertEqual(reads.count, 2)
        XCTAssertEqual(reads.first.map { "\($0 ?? "nil")" }, reads.last.map { "\($0 ?? "nil")" })
    }

    func testScreenshotFailsWhenThePaintFails() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.paint = { BrowserScreenshotMask.paint($0, frames: $1, viewport: $2) } }
        var painted = 0
        browser.host.commands.paint = { _, _, _ in
            painted += 1
            return nil
        }
        try await assertRefused(browser, "the page gave no picture")
        XCTAssertEqual(painted, 1, "the paint ran")
    }

    /// A second read of the frames that gives no list, or none of rectangles, is a page
    /// that changed; the first such read is a page that cannot be read.
    func testScreenshotRefusedWhenAReadOfTheFramesIsBad() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        defer { browser.host.commands.frameReply = { $0 } }
        let ownStyle = try await browser.text(Self.frameStyle)
        let bad: [(String, Any?)] = [
            ("no script", nil),
            ("no list", "none"),
            ("no rectangle", [[1, 2, 3]]),
            ("not finite", [[1, 2, 3, Double.infinity]])
        ]
        for (what, reply) in bad {
            for (read, message) in [(2, Self.changedText), (1, "no page is open that can be read; call open first")] {
                var reads = 0
                browser.host.commands.frameReply = { found in
                    reads += 1
                    return reads == read ? reply : found
                }
                let answer = try await browser.command("screenshot")
                XCTAssertEqual(answer.error?.code, .failed, "\(what), read \(read): \(answer.line)")
                XCTAssertEqual(answer.error?.message, message, "\(what), read \(read)")
                XCTAssertEqual(browser.files(), [], "\(what), read \(read)")
                let style = try await browser.text(Self.frameStyle)
                XCTAssertEqual(style, ownStyle, "\(what), read \(read): the frame is shown again")
            }
        }
    }

    /// The browser stopped between the first read and the picture: the call ends as
    /// closed, and no file is left.
    func testScreenshotEndsWhenTheBrowserStopsMeanwhile() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser)
        let (host, key) = (browser.host, browser.key)
        defer { host.commands.beforeShot = {} }
        host.commands.beforeShot = { await host.stopBrowser(key) }
        try await assertRefused(browser, "the owner stopped the browser", code: .closed)
    }

    // MARK: - What paints outside a frame's box

    /// A filter around a foreign frame would spread its pixels beyond the frame's box;
    /// hidden while the picture is taken, it has none to spread. In the main page and
    /// in a frame of the page's own site.
    func testScreenshotLeavesNoRedUnderAFilter() async throws {
        let browser = try await fixture()
        for (index, filter) in ["blur(8px)", "drop-shadow(40px 40px 0 red)"].enumerated() {
            let name = "filter\(index)"
            serveRed(browser, Self.captcha, name)
            try await browser.open(html: #"<body style="margin:0"><div style="filter:\#(filter)">"#
                + Self.foreignFrame(name, left: 10, top: 20) + "</div>", at: "/\(name)")
            await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded"])
            let picture = try await shot(browser)
            XCTAssertFalse(picture.hasRedTint(in: Self.view), "\(filter): a red pixel")
            XCTAssertTrue(picture.isGreyWhole(CGRect(x: 10, y: 20, width: 206, height: 106)), "\(filter): the frame is not grey")
        }

        // In a page of the own site, inside a frame.
        serveRed(browser, Self.captcha, "deep")
        browser.proxy.serve("\(BoundaryFixture.allowed)/blurred", .html(#"""
            <body style="margin:0"><div style="filter:blur(8px)">\#(Self.foreignFrame("deep", left: 30, top: 30))</div>
            <script>fetch('/blurred-ready')</script>
            """#))
        try await browser.open(html: #"""
            <body style="margin:0"><iframe style="position:absolute;left:50px;top:50px;\#(Self.ownFrame)" src="/blurred"></iframe>
            """#, at: "/outer-blurred")
        await waitForLoaded(browser, [Self.captcha + "/deep-loaded", "/blurred-ready"])
        let picture = try await shot(browser)
        XCTAssertFalse(picture.hasRedTint(in: Self.view), "inner filter: a red pixel")
    }

    /// A reflection of a foreign frame, and a blur behind glass over one: no red is left.
    func testScreenshotLeavesNoRedInAReflectionOrBehindGlass() async throws {
        let browser = try await fixture()
        let pages = [
            // The frame in the flow of its box, reflected below it at 10, 126.
            ("reflection", #"<div style="position:absolute;left:10px;top:20px;-webkit-box-reflect:below 0">"#
                + #"<iframe style="display:block;width:200px;height:100px;border:3px solid red" "#
                + #"src="http://\#(Self.captcha)/glass0"></iframe></div>"#),
            ("glass", Self.foreignFrame("glass1", left: 10, top: 20)
                + #"<div style="position:absolute;left:0;top:0;width:400px;height:300px;backdrop-filter:blur(10px)"></div>"#)
        ]
        for (index, (what, html)) in pages.enumerated() {
            let name = "glass\(index)"
            serveRed(browser, Self.captcha, name)
            try await browser.open(html: #"<body style="margin:0">"# + html, at: "/\(name)")
            await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded"])
            let picture = try await shot(browser)
            XCTAssertFalse(picture.hasRedTint(in: Self.view), "\(what): a red pixel")
        }
    }

    /// A foreign frame under a wrapper that is not shown, with a filter: the picture is
    /// the page, not a grey view.
    func testScreenshotOfAPageWithAFrameThatIsNotShown() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser, "unshown", more: #"""
            <div style="display:none;filter:blur(4px)"><iframe src="http://\#(Self.captcha)/unshown"></iframe></div>
            <div style="position:absolute;left:500px;top:20px;width:100px;height:100px;background:red"></div>
            """#)
        let picture = try await shot(browser)
        XCTAssertTrue(picture.isRed(at: CGPoint(x: 550, y: 70)), "the page's own block: \(picture.describe(CGPoint(x: 550, y: 70)))")
        XCTAssertFalse(picture.isGreyWhole(Self.view))
    }

    // MARK: - Pages that keep changing

    /// A page whose text and style change all the time, no frame moving: the picture is
    /// taken, the foreign frame grey.
    func testScreenshotOfAPageThatKeepsChanging() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser, "busy", more: #"""
            <div id=ticker style="position:absolute;left:500px;top:300px">0</div>
            <script>
            let ticks = 0;
            const tick = () => { ticker.textContent = ++ticks; ticker.style.color = ticks % 2 ? 'blue' : 'green'; };
            setInterval(tick, 1);
            const frame = () => { tick(); requestAnimationFrame(frame); };
            requestAnimationFrame(frame);
            </script>
            """#)
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = {
            await Self.runOrFail(browser, "for (let i = 0; i < 50; i++) { tick(); ticker.getBoundingClientRect(); }")
        }
        let picture = try await shot(browser)
        XCTAssertFalse(picture.hasRedTint(in: Self.view), "a red pixel")
        XCTAssertTrue(picture.isGreyWhole(CGRect(x: 10, y: 20, width: 206, height: 106)))
    }

    // MARK: - The frames' own style

    /// After a picture, and after a refused one, each foreign frame's style attribute
    /// is what the page had: the same text, a longhand kept, none where there was none.
    func testScreenshotGivesTheFramesTheirStyleBack() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser, "own", more: #"""
            <style>#h { position:absolute; left:20px; top:300px; width:100px; height:100px }</style>
            <iframe id=g style="position:absolute;left:300px;top:20px;width:100px;height:100px;visibility:visible;transition:opacity 2s"
              src="http://\#(Self.captcha)/own"></iframe>
            <iframe id=h src="http://\#(Self.captcha)/own"></iframe>
            <iframe id=k style="position:absolute;left:300px;top:300px;width:100px;height:100px;transition-duration:2s"
              src="http://\#(Self.captcha)/own"></iframe>
            """#)
        let style = "[f, g, h, k].map(e => e.hasAttribute('style') ? e.getAttribute('style') : '(none)').join(' | ')"
        let before = try await browser.text(style)
        XCTAssertTrue(before.contains("visibility:visible;transition:opacity 2s"), before)
        XCTAssertTrue(before.contains(" | (none) | "), before)
        XCTAssertTrue(before.hasSuffix("transition-duration:2s"), before)

        _ = try await shot(browser)
        let afterShot = try await browser.text(style)
        XCTAssertEqual(afterShot, before, "after a picture")

        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "document.body.style.cssText = 'position:relative;left:5px'") }
        try await assertRefusedAfterAShot(browser)
        let afterRefusal = try await browser.text(style)
        XCTAssertEqual(afterRefusal, before, "after a refusal")

        // A page that writes another property of a hidden frame keeps it; the hiding is taken back.
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "g.style.left = '600px'") }
        try await assertRefusedAfterAShot(browser)
        let moved = try await browser.text("g.getAttribute('style')")
        XCTAssertEqual(
            moved, "position: absolute; left: 600px; top: 20px; width: 100px; height: 100px; visibility: visible; transition: opacity 2s;"
        )

        // A page that shows a frame while the picture is taken gets none, and keeps its own value.
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "f.style.setProperty('visibility', 'visible', 'important')") }
        try await assertRefusedAfterAShot(browser)
        let shown = try await browser.text("f.style.getPropertyValue('visibility') + '!' + f.style.getPropertyPriority('visibility')")
        XCTAssertEqual(shown, "visible!important")
    }

    /// A page whose policy refuses style attributes keeps its frames shown: the hiding
    /// is taken back through the style object, which the policy does not govern, after
    /// a picture and after a refused one (I1).
    func testScreenshotGivesTheFramesTheirStyleBackUnderAStrictPolicy() async throws {
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "csp")
        var page = BrowserProxy.Reply.html(#"""
            <iframe id=f src="http://\#(Self.captcha)/csp"></iframe>
            <script>f.style.cssText = 'position:absolute;left:10px;top:20px;width:200px;height:100px;transition:opacity 2s'</script>
            """#)
        page.headers = ["Content-Security-Policy": "style-src 'none'"]
        browser.proxy.serve(BoundaryFixture.allowed + "/csp", page)
        let opened = try await browser.command("open", ["url": "http://\(BoundaryFixture.allowed)/csp"])
        XCTAssertNil(opened.error, opened.line)
        await waitForLoaded(browser, [Self.captcha + "/csp-loaded"])
        let before = try await browser.text(Self.frameStyle)
        XCTAssertTrue(before.hasPrefix("visible|"), before)

        _ = try await shot(browser)
        let afterShot = try await browser.text(Self.frameStyle)
        XCTAssertEqual(afterShot, before, "after a picture")

        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "f.style.left = '30px'") }
        try await assertRefusedAfterAShot(browser)
        let afterRefusal = try await browser.text("getComputedStyle(f).visibility + '|' + f.style.transition")
        XCTAssertEqual(afterRefusal, "visible|opacity 2s", "after a refusal")
    }

    /// A transition the page gave through a variable has no longhands to copy: a page
    /// that wrote another property of the hidden frame keeps it as it was (I1).
    func testScreenshotGivesBackATransitionGivenThroughAVariable() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser, "var", more: #"""
            <style>:root { --moves: opacity 2s }</style>
            <iframe id=g style="position:absolute;left:300px;top:20px;width:100px;height:100px;transition:var(--moves)"
              src="http://\#(Self.captcha)/var"></iframe>
            """#)
        let before = try await browser.text("g.style.getPropertyValue('transition')")
        XCTAssertEqual(before, "var(--moves)")
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "g.style.left = '600px'") }
        try await assertRefused(browser, Self.changedText)
        let after = try await browser.text("g.style.left + '|' + g.style.getPropertyValue('transition') + '|' + getComputedStyle(g).visibility")
        XCTAssertEqual(after, "600px|var(--moves)|visible")
    }

    /// A page that wrote one transition longhand of a hidden frame keeps it, and the
    /// others the hiding wrote go back one by one: the frame's transitions work (N2).
    func testScreenshotGivesBackTheTransitionLonghandsThePageLeft() async throws {
        let browser = try await fixture()
        try await openWithForeignFrame(browser, "long", more: #"""
            <iframe id=g style="position:absolute;left:300px;top:20px;width:100px;height:100px;transition:opacity 2s ease-in 1s"
              src="http://\#(Self.captcha)/long"></iframe>
            """#)
        let longhands = """
            ['property', 'duration', 'timing-function', 'delay'].map(name => {
              const longhand = 'transition-' + name;
              return g.style.getPropertyValue(longhand) + (g.style.getPropertyPriority(longhand) ? '!' : '');
            }).join('|')
            """
        let before = try await browser.text(longhands)
        XCTAssertEqual(before, "opacity|2s|ease-in|1s")
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "g.style.transitionDuration = '3s'") }
        try await assertRefused(browser, Self.changedText)
        let after = try await browser.text(longhands + " + '|' + getComputedStyle(g).visibility")
        XCTAssertEqual(after, "opacity|3s|ease-in|1s|visible")
    }

    /// An SVG document of the grant holds a frame through a foreign object: its
    /// elements have no style of their own, and every hidden frame is shown again (I1).
    func testScreenshotGivesTheFramesBackInAnSVGDocument() async throws {
        let browser = try await fixture()
        serveRed(browser, Self.captcha, "svg")
        let frame = #"style="width:200px;height:100px;border:0" src="http://\#(Self.captcha)/svg"></iframe>"#
        browser.proxy.serve(BoundaryFixture.allowed + "/drawing", BrowserProxy.Reply(type: "image/svg+xml", body: #"""
            <svg xmlns="http://www.w3.org/2000/svg" width="800" height="400">
              <foreignObject x="10" y="20" width="700" height="300">
                <div xmlns="http://www.w3.org/1999/xhtml"><iframe id="f" \#(frame)<iframe id="g" \#(frame)</div>
              </foreignObject>
            </svg>
            """#))
        let opened = try await browser.command("open", ["url": "http://\(BoundaryFixture.allowed)/drawing"])
        XCTAssertNil(opened.error, opened.line)
        await waitForLoaded(browser, [Self.captcha + "/svg-loaded"])
        let style = "['f', 'g'].map(id => getComputedStyle(document.getElementById(id)).visibility).join('|')"
        let before = try await browser.text(style)
        XCTAssertEqual(before, "visible|visible")
        defer { browser.host.commands.beforeShot = {} }
        browser.host.commands.beforeShot = { await Self.runOrFail(browser, "document.getElementById('f').style.left = '5px'") }
        try await assertRefused(browser, Self.changedText)
        let after = try await browser.text(style)
        XCTAssertEqual(after, "visible|visible")
    }

    /// A frame put in and taken out again while the picture is taken leaves the frames
    /// as they were, here and in an open shadow root: it may have been drawn, never
    /// hidden, so the picture is refused (codex P1).
    func testScreenshotRefusedWhenAFrameComesAndGoesDuringThePicture() async throws {
        for place in ["document.body", "root"] {
            let browser = try await fixture()
            try await openWithForeignFrame(browser, more: #"""
                <div id=host></div><script>window.root = host.attachShadow({ mode: 'open' })</script>
                """#)
            defer { browser.host.commands.beforeShot = {} }
            browser.host.commands.beforeShot = {
                await Self.runOrFail(browser, """
                    const late = document.createElement('iframe');
                    late.src = 'http://\(Self.captcha)/c';
                    \(place).append(late);
                    late.getBoundingClientRect();
                    late.remove();
                    """)
            }
            try await assertRefused(browser, Self.changedText)
        }
    }

    /// A CSS zoom around a foreign frame, or on the frame itself: no red is left.
    func testScreenshotPaintsAZoomedForeignFrame() async throws {
        let browser = try await fixture()
        let pages = [
            ("container", #"<div style="zoom:2">"# + Self.foreignFrame("zoom0", left: 10, top: 20) + "</div>"),
            ("frame", Self.foreignFrame("zoom1", left: 10, top: 20).replacingOccurrences(of: "style=\"", with: "style=\"zoom:2;"))
        ]
        for (index, (what, html)) in pages.enumerated() {
            let name = "zoom\(index)"
            serveRed(browser, Self.captcha, name)
            try await browser.open(html: #"<body style="margin:0">"# + html, at: "/\(name)")
            await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded"])
            let picture = try await shot(browser)
            XCTAssertFalse(picture.hasRedTint(in: Self.view), "zoom on the \(what): a red pixel")
            let frame = CGRect(x: 20, y: 40, width: 412, height: 212)
            XCTAssertTrue(picture.isGrey(at: picture.middle(of: frame)), "zoom on the \(what): \(picture.describe(picture.middle(of: frame)))")
        }
    }

    /// The screenshot is refused as a changed page and leaves no file beside the one
    /// picture taken before.
    private func assertRefusedAfterAShot(_ browser: BoundaryFixture, line: UInt = #line) async throws {
        let answer = try await browser.command("screenshot")
        XCTAssertEqual(answer.error?.code, .failed, answer.line, line: line)
        XCTAssertEqual(answer.error?.message, Self.changedText, answer.line, line: line)
        XCTAssertEqual(browser.files(), ["shot-1.png"], line: line)
    }

    // MARK: - Frames slotted into a shadow root

    /// An own frame slotted into a shadow root, where a wrapper inside the shadow tree
    /// draws it at half its size: no arithmetic, the outer frame is grey whole.
    func testScreenshotPaintsASlottedScaledFrameWhole() async throws {
        let browser = try await fixture()
        for mode in ["open", "closed"] {
            let name = "slot-\(mode)"
            serveInner(browser, name)
            try await browser.open(html: #"""
                <body style="margin:0"><div id=host><iframe slot=s style="display:block;\#(Self.ownFrame)" src="/\#(name)"></iframe></div>
                <script>
                host.attachShadow({ mode: '\#(mode)' }).innerHTML =
                  '<div style="position:absolute;left:50px;top:50px;transform:scale(.5);transform-origin:0 0"><slot name=s></slot></div>';
                </script>
                """#, at: "/outer-\(name)")
            await waitForLoaded(browser, [Self.captcha + "/\(name)-loaded", "/\(name)-ready"])
            let picture = try await shot(browser)
            let outer = CGRect(x: 50, y: 50, width: 230, height: 180)
            XCTAssertFalse(picture.hasRed(in: outer), "\(mode): a red pixel")
            XCTAssertTrue(picture.isGreyWhole(outer), "\(mode): the outer frame is not grey whole")
        }
    }

    // MARK: - The paint itself

    /// A rectangle in points grows to whole pixels of a picture at twice the scale.
    func testMaskGrowsToWholePixels() throws {
        let red = try Self.redImage(pixels: 20, points: 10)
        let painted = try XCTUnwrap(BrowserScreenshotMask.paint(
            red, frames: [CGRect(x: 2.3, y: 3.7, width: 4.2, height: 1.1)], viewport: CGSize(width: 10, height: 10)
        ))
        XCTAssertEqual(painted.size, red.size)
        let image = try XCTUnwrap(painted.cgImage(forProposedRect: nil, context: nil, hints: nil))
        XCTAssertEqual(image.width, 20)
        let picture = try Picture(image, points: CGSize(width: 10, height: 10), zoom: 1)
        // x 4.6 ..< 13, y 7.4 ..< 9.6: pixels 4 ... 12 and 7 ... 9 are grey.
        for x in 4...12 { for y in 7...9 { XCTAssertTrue(picture.isGreyPixel(x, y), "pixel \(x), \(y)") } }
        for (x, y) in [(3, 8), (13, 8), (8, 6), (8, 10)] { XCTAssertTrue(picture.isRedPixel(x, y), "pixel \(x), \(y)") }

        let unreadable = CGRect(x: CGFloat.nan, y: 0, width: 1, height: 1)
        XCTAssertNil(BrowserScreenshotMask.paint(red, frames: [unreadable], viewport: CGSize(width: 10, height: 10)))
        XCTAssertNil(BrowserScreenshotMask.paint(red, frames: [], viewport: .zero))
    }

    private static func redImage(pixels: Int, points: CGFloat) throws -> NSImage {
        let space = try XCTUnwrap(CGColorSpace(name: CGColorSpace.sRGB))
        let context = try XCTUnwrap(CGContext(
            data: nil, width: pixels, height: pixels, bitsPerComponent: 8, bytesPerRow: 0, space: space,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ))
        context.setFillColor(CGColor(srgbRed: 1, green: 0, blue: 0, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: pixels, height: pixels))
        return NSImage(cgImage: try XCTUnwrap(context.makeImage()), size: CGSize(width: points, height: points))
    }
}

/// A picture's pixels in sRGB, read in the page's CSS pixels.
private struct Picture {
    let width: Int
    let height: Int
    let bytes: [UInt8]
    /// Pixels per CSS pixel.
    let scale: CGFloat

    init(_ image: CGImage, points: CGSize, zoom: CGFloat) throws {
        (width, height) = (image.width, image.height)
        let space = try XCTUnwrap(CGColorSpace(name: CGColorSpace.sRGB))
        var bytes = [UInt8](repeating: 0, count: width * height * 4)
        let drawn: Bool = bytes.withUnsafeMutableBytes { buffer in
            guard let context = CGContext(
                data: buffer.baseAddress, width: image.width, height: image.height, bitsPerComponent: 8, bytesPerRow: image.width * 4,
                space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
            ) else { return false }
            context.draw(image, in: CGRect(x: 0, y: 0, width: image.width, height: image.height))
            return true
        }
        XCTAssertTrue(drawn)
        self.bytes = bytes
        scale = CGFloat(width) / points.width * zoom
    }

    private func rgb(_ x: Int, _ y: Int) -> (Int, Int, Int) {
        let at = (y * width + x) * 4
        return (Int(bytes[at]), Int(bytes[at + 1]), Int(bytes[at + 2]))
    }

    private func pixel(_ point: CGPoint) -> (Int, Int) { (Int(point.x * scale), Int(point.y * scale)) }

    func middle(of rect: CGRect) -> CGPoint {
        let seen = rect.intersection(CGRect(x: 0, y: 0, width: CGFloat(width) / scale, height: CGFloat(height) / scale))
        return CGPoint(x: seen.midX, y: seen.midY)
    }

    func describe(_ point: CGPoint) -> String {
        let (x, y) = pixel(point)
        return "pixel \(x), \(y) is \(rgb(x, y))"
    }

    func isRedPixel(_ x: Int, _ y: Int) -> Bool {
        let (r, g, b) = rgb(x, y)
        return r > 200 && g < 90 && b < 90
    }

    func isGreyPixel(_ x: Int, _ y: Int) -> Bool {
        let (r, g, b) = rgb(x, y)
        return [r, g, b].allSatisfy { abs($0 - 128) <= 3 }
    }

    func isRed(at point: CGPoint) -> Bool { let (x, y) = pixel(point); return isRedPixel(x, y) }
    func isGrey(at point: CGPoint) -> Bool { let (x, y) = pixel(point); return isGreyPixel(x, y) }

    func isLime(at point: CGPoint) -> Bool {
        let (r, g, b) = rgb(pixel(point).0, pixel(point).1)
        return r < 90 && g > 200 && b < 90
    }

    /// Every pixel the rect touches, within the picture.
    private func pixels(touching rect: CGRect) -> [(Int, Int)] {
        let left = max(Int((rect.minX * scale).rounded(.down)), 0)
        let top = max(Int((rect.minY * scale).rounded(.down)), 0)
        let right = min(Int((rect.maxX * scale).rounded(.up)), width)
        let bottom = min(Int((rect.maxY * scale).rounded(.up)), height)
        guard left < right, top < bottom else { return [] }
        return (top..<bottom).flatMap { y in (left..<right).map { ($0, y) } }
    }

    func hasRed(in rect: CGRect) -> Bool { pixels(touching: rect).contains { isRedPixel($0.0, $0.1) } }

    /// Any pixel tinted red, also one a blur left faint.
    func hasRedTint(in rect: CGRect) -> Bool {
        pixels(touching: rect).contains { x, y in
            let (r, g, b) = rgb(x, y)
            return r - max(g, b) > 40
        }
    }

    /// Every pixel wholly inside the rect is grey.
    func isGreyWhole(_ rect: CGRect) -> Bool {
        let inside = rect.insetBy(dx: 1 / scale, dy: 1 / scale)
        return pixels(touching: inside).allSatisfy { isGreyPixel($0.0, $0.1) }
    }
}
