import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// BROWSER-02: the page goes only to the hosts the owner granted, and loads from
/// these and from public sites, never from an address on this Mac or its network.
@MainActor
final class BrowserBoundaryTests: XCTestCase {
    private var page: BoundaryFixture!

    private let other = "http://other.example.net"
    private let allowed = "http://allowed.example.com"
    /// Neither public nor granted: two names of the owner's network, an IP address, another
    /// port. None is of this Mac itself: WebKit would send that past the proxy, unseen.
    private let closed = ["http://nas", "http://printer.local", "http://192.0.2.1", "http://other.example.net:8443"]

    override func setUp() async throws { page = try await BoundaryFixture() }

    override func tearDown() async throws {
        page?.end()
        page = nil
    }

    // MARK: - Documents

    func testNavigateOutsideRefused() async throws {
        for url in [other + "/a", "https://notallowed.example.com/", "https://example.com/", "http://192.0.2.1/"] {
            try await page.show("/start")
            try page.go(url)
            try await page.assertBlocked(try XCTUnwrap(BoundaryFixture.url(url).host()))
            XCTAssertEqual(try page.boundary.blockedURL?.absoluteString, url)
        }
        for host in ["other.example.net", "notallowed", "192.0.2.1"] { page.assertNotContacted(host) }
        XCTAssertEqual(page.proxy.requests, Array(repeating: "GET allowed.example.com/start", count: 4))
    }

    /// An address in numbers inside a page: no request of it leaves.
    func testNumericAddressInsideThePageIsBlocked() async throws {
        try await page.show("/start", """
            <img src='http://192.0.2.1/i'><script src='http://192.0.2.1/s'></script><iframe src='http://192.0.2.1/f'></iframe>
            <script>fetch('http://192.0.2.1/x').catch(() => 0); fetch('http://[2001:db8::1]/y').catch(() => 0)</script>
            """)
        try await page.settle()
        page.assertNotContacted("192.0.2.1")
        page.assertNotContacted("2001:db8")
    }

    /// The same host on another port is another service.
    func testOtherPortRefused() async throws {
        for url in [allowed + ":8080/", "https://allowed.example.com:80/"] {
            try page.go(url)
            try await page.assertBlocked(String(url.drop { $0 != "/" }.dropFirst(2).dropLast()))
            try await page.show("/start")
        }
        page.assertNotContacted(":8080")
    }

    func testRedirectOutsideBlocked() async throws {
        page.proxy.serve("allowed.example.com/r", .redirect(other + "/landed"))
        try page.go(allowed + "/r")
        try await page.assertBlocked()
        page.assertNotContacted()
    }

    func testJSLocationOutsideBlocked() async throws {
        page.proxy.serve("allowed.example.com/js", .html("<script>location.href='\(other)/js'</script>"))
        try page.go(allowed + "/js")
        try await page.assertBlocked()
        page.assertNotContacted()
    }

    func testMetaRefreshOutsideBlocked() async throws {
        page.proxy.serve("allowed.example.com/m", .html("<meta http-equiv=refresh content='0;url=\(other)/m'>"))
        try page.go(allowed + "/m")
        try await page.assertBlocked()
        page.assertNotContacted()
    }

    /// With the agent's wheel a click goes nowhere outside; the owner's goes to any public
    /// site and to nothing on his Mac or network.
    func testOwnerClickOutsideBlocked() async throws {
        try await page.show("/links", "<a id=a href='\(other)/a'>x</a>")
        try await page.run("a.click()")
        try await page.assertBlocked()
        page.assertNotContacted()

        page.instance.wheel.takeOver()
        for (index, address) in closed.enumerated() {
            try await page.show("/links\(index)", "<a id=a href='\(address)/a' ping='\(address)/ping'>x</a>")
            try await page.run("a.click()")
            await eventually("\(address) is blocked") { (try? page.boundary.blockedURL) != nil && !page.view.isLoading }
            let reason = try await page.blockedReason()
            XCTAssertEqual(
                reason, "This browser opens public sites only: no addresses on this Mac or your network, no other ports.", address
            )
        }
        assertNothingClosedContacted()
        page.proxy.serve("other.example.net/a", .html("there"))
        try await page.show("/links", "<a id=a href='\(other)/a'>x</a>")
        try await page.run("a.click()")
        await page.shown(other + "/a")
    }

    func testFormPostOutsideBlocked() async throws {
        page.proxy.serve("allowed.example.com/form", .html("""
            <form id=f method=post action='\(other)/post'><input name=a value=b></form><script>f.submit()</script>
            """))
        try page.go(allowed + "/form")
        try await page.assertBlocked()
        page.assertNotContacted()
    }

    /// A frame of a public site loads and the agent does not see into it. One of a closed
    /// address stays empty. The page around them stays.
    func testFrameOutsideBlocked() async throws {
        page.proxy.serve("cdn.example.net/frame", .html("<p>Foreign text</p><button>Foreign button</button><iframe src='/deeper'></iframe>"))
        page.proxy.serve("allowed.example.com/public-redirect", .redirect("http://cdn.example.net/redirected"))
        var frames = "<iframe src='http://cdn.example.net/frame'></iframe><iframe src='/public-redirect'></iframe><iframe src='/in'></iframe>"
        for (index, address) in closed.enumerated() {
            page.proxy.serve("allowed.example.com/redirect\(index)", .redirect(address + "/redirected"))
            frames += "<iframe src='\(address)/frame'></iframe><iframe src='/redirect\(index)'></iframe>"
        }
        try await page.show("/frames", "<button>Own text</button>" + frames)
        try await page.settle()
        for request in ["cdn.example.net/frame", "cdn.example.net/deeper", "cdn.example.net/redirected", "allowed.example.com/in"] {
            XCTAssertTrue(page.proxy.requests.contains("GET " + request), "\(request): \(page.proxy.log)")
        }
        for index in closed.indices { XCTAssertTrue(page.proxy.contacted("/redirect\(index)")) }
        assertNothingClosedContacted()
        XCTAssertEqual(page.view.url?.path(), "/frames")
        for mode in ["outline", "text"] {
            let text = try await page.read(mode)
            XCTAssertTrue(text.contains("Own text"), text)
            XCTAssertFalse(text.contains("Foreign"), text)
        }
    }

    private func assertNothingClosedContacted(line: UInt = #line) {
        for host in [" nas", "printer.local", "192.0.2.1", ":8443"] { page.assertNotContacted(host, line: line) }
    }

    func testNonHTTPSchemeRefused() async throws {
        let file = page.space.dir + "/secret.html"
        try Data("secret".utf8).write(to: URL(fileURLWithPath: file))
        for (url, name) in [("file://\(file)", "file:"), ("data:text/html,hello", "data:"), ("about:srcdoc", "about:")] {
            try await page.show("/start")
            try page.go(url)
            try await page.assertBlocked(name)
        }
        // From the page itself.
        try await page.show("/start")
        try await page.run("location.href = URL.createObjectURL(new Blob(['x'], {type: 'text/html'}))")
        await eventually("the page is blocked") { (try? page.boundary.blockedURL) != nil }
    }

    /// Text in the blocked page is text.
    func testBlockedPageShowsTheHostAsText() {
        let html = BrowserBoundary.blockedPage("<img src=x>&")
        XCTAssertTrue(html.contains("<span id=\"host\">&lt;img src=x&gt;&amp;</span>"), html)
    }

    // MARK: - Subresources

    /// Every way a page has to ask for something: a public site is reached, a closed
    /// address is not.
    func testSubresourceOutsideBlocked() async throws {
        var (body, script, worker) = ("", "", "")
        for (index, base) in ([other] + closed).enumerated() {
            let socket = base.replacingOccurrences(of: "http:", with: "ws:")
            page.proxy.serve("allowed.example.com/img-redirect\(index)", .redirect(base + "/redirected"))
            body += """
                <img src='\(base)/img'><img src='/img-redirect\(index)'><script src='\(base)/script'></script>
                <link rel=stylesheet href='\(base)/css'><link rel=preload as=image href='\(base)/preload'>
                <link rel=prefetch href='\(base)/prefetch'><link rel=preconnect href='\(base)'>
                <link rel=dns-prefetch href='\(base)'><object data='\(base)/object'></object>
                """
            script += """
                fetch('\(base)/fetch').catch(() => {}); navigator.sendBeacon('\(base)/beacon', 'x');
                new EventSource('\(base)/events'); new WebSocket('\(socket)/ws');
                """
            worker += "fetch('\(base)/worker').catch(() => {}); new WebSocket('\(socket)/worker-ws');"
        }
        page.proxy.serve("allowed.example.com/worker.js", .init(type: "text/javascript", body: worker + "fetch('/worker-in')"))
        try await page.show("/sub", """
            \(body)<script>\(script)new WebSocket('ws://allowed.example.com/ws-in'); new Worker('/worker.js')</script>
            """)
        // Sockets and workers included.
        let reached = ["allowed.example.com/ws-in", "allowed.example.com/worker-in"]
            + ["img", "redirected", "script", "css", "fetch", "ws", "worker", "worker-ws"].map { "other.example.net/" + $0 }
        for request in reached {
            await eventually("\(request) is reached") { page.proxy.requests.contains("GET " + request) }
        }
        for index in closed.indices {
            await eventually("the redirect is asked for") { page.proxy.contacted("/img-redirect\(index + 1)") }
        }
        try await page.settle()
        assertNothingClosedContacted()
    }

    /// A public site cannot send the page's own request on to a closed address (F2).
    func testSubresourceRedirectToAClosedAddressBlocked() async throws {
        var body = ""
        for (index, address) in closed.enumerated() {
            page.proxy.serve("cdn.example.net/r\(index)", .redirect(address + "/redirected"))
            body += "<img src='http://cdn.example.net/r\(index)'>"
        }
        try await page.show("/images", body)
        for index in closed.indices { XCTAssertTrue(page.proxy.contacted("cdn.example.net/r\(index)"), "\(page.proxy.log)") }
        try await page.settle()
        assertNothingClosedContacted()
    }

    /// `data:` and `blob:` contact nobody and pages need them.
    func testInlineImagesLoad() async throws {
        let pixel = "data:image/gif;base64,R0lGODlhAQABAAAAACH5BAEKAAEALAAAAAABAAEAAAICTAEAOw=="
        try await page.show("/inline", "<img id=i onload='this.alt=\"yes\"'><img id=b onload='this.alt=\"yes\"'>")
        try await page.run("""
            i.src='\(pixel)';
            b.src=URL.createObjectURL(new Blob([Uint8Array.from(atob(i.src.split(',')[1]), c => c.charCodeAt(0))], {type: 'image/gif'}));
            """)
        for _ in 0..<100 {
            if try await page.text("i.alt + b.alt") == "yesyes" { return }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTFail("the images did not load")
    }

    /// A video's playlist names the segments; WebKit's player loads them, not the page.
    func testMediaPlaylistOutsideBlocked() async throws {
        func playlist(_ url: String) -> BrowserProxy.Reply {
            .init(type: "application/vnd.apple.mpegurl", body: "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\n\(url)\n#EXT-X-ENDLIST\n")
        }
        page.proxy.serve("allowed.example.com/in.m3u8", playlist(allowed + "/in.ts"))
        page.proxy.serve("allowed.example.com/out.m3u8", playlist(other + ":8443/out.ts"))
        // Media loads only in a window; it is never put on the screen.
        let window = page.window()
        defer { window.close() }
        page.proxy.serve("allowed.example.com/video", .html("""
            <video muted autoplay src='/out.m3u8'></video><video muted autoplay src='/in.m3u8'></video>
            """))
        try page.go(allowed + "/video")
        // The document, not the end of loading: that waits for the videos, whose own
        // process may be slow to start.
        var state = ""
        for _ in 0..<1000 where !["/video interactive", "/video complete"].contains(state) {
            // A script the new page overtakes ends with an error, which is no answer yet;
            // the fixture's own says that the page is stuck.
            do {
                state = try await page.text("location.pathname + ' ' + document.readyState")
            } catch where !(error is BrowserWire.Failure) {
                state = "\(error)"
            }
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTAssertTrue(["/video interactive", "/video complete"].contains(state), state)
        if BrowserRules.mediaIsChecked {
            await eventually("a granted segment loads") { page.proxy.contacted("/in.ts") && page.proxy.contacted("/out.m3u8") }
        }
        try await page.settle()
        assertNothingClosedContacted()
    }

    // MARK: - The spelling of a host

    func testHostSpellingMatchesGrant() async throws {
        try await page.install(["allowed.example.com", "xn--bcher-kva.example.net"])
        for url in ["http://ALLOWED.EXAMPLE.COM./a", "http://Allowed.Example.Com/b", "http://sub.allowed.example.com/c",
                    "http://xn--bcher-kva.example.net/d", "http://b\u{FC}cher.example.net/e", "http://user@allowed.example.com/f"] {
            let path = String(url.suffix(2))
            page.proxy.serve("allowed.example.com" + path, .html("<img src='/img\(path)'>"))
            var parts = try XCTUnwrap(URLComponents(string: url))
            parts.host = parts.host.flatMap { $0.allSatisfy(\.isASCII) ? $0 : BrowserDomain.key($0) }
            try page.go(XCTUnwrap(parts.string))
            await eventually("\(url) loads") { page.view.url?.path() == path && !page.view.isLoading }
            XCTAssertNil(try page.boundary.blockedURL, url)
        }
        // As the page itself writes it.
        try await page.show("/links", "<a id=a href='http://B\u{DC}CHER.example.net./g'>x</a>")
        try await page.run("a.click()")
        // The view has the address before the request is on its way.
        await eventually("the link opens") {
            page.view.url?.path() == "/g" && !page.view.isLoading && page.proxy.requests.contains { $0.hasSuffix("/g") }
        }
        let requests = page.proxy.requests
        XCTAssertEqual(requests.filter { !$0.contains("/img") }.count, 8, "\(requests)")
    }

    // MARK: - Where the rules come from

    /// An intranet name is no public one: only the grant opens it.
    func testRuleListCompiledFromDatabaseNotSocket() async throws {
        let socket = #","domains":["other.example.net","wiki.corp.internal"]"#
        let response = try await page.install(["allowed.example.com"], also: socket)
        XCTAssertNil(response.error)
        try await page.show("/start", "<img src='http://wiki.corp.internal/img'>")
        try await page.settle()
        page.assertNotContacted("wiki.corp.internal")
        try page.go(other + "/a")
        try await page.assertBlocked()
        page.assertNotContacted()

        try await page.install(["allowed.example.com", "wiki.corp.internal"])
        try await page.show("/start", "<img src='http://wiki.corp.internal/img'>")
        await eventually("the image loads") { page.proxy.requests.contains("GET wiki.corp.internal/img") }
    }

    // MARK: - Windows, files, dialogs

    func testPopupNeverOpensWindow() async throws {
        let windows = NSApp.windows.count
        try await page.show("/start", "<a id=a target=_blank href='/linked'>x</a>")
        try await page.run("window.open('/opened')")
        await page.shown(allowed + "/opened")
        try await page.show("/start", "<a id=a target=_blank href='/linked'>x</a>")
        try await page.run("a.click()")
        await page.shown(allowed + "/linked")
        XCTAssertEqual(NSApp.windows.count, windows)
    }

    /// The page stays: nothing took its place.
    func testPopupOutsideRefused() async throws {
        let windows = NSApp.windows.count
        try await page.show("/start", "<a id=a target=_blank href='\(other)/linked'>x</a>")
        try await page.run("window.open('\(other)/opened'); a.click(); window.open('about:blank')")
        try await page.settle()
        XCTAssertEqual(page.view.url?.path(), "/start")
        XCTAssertNil(try page.boundary.blockedURL)
        XCTAssertEqual(NSApp.windows.count, windows)
        page.assertNotContacted()
    }

    func testDownloadRefused() async throws {
        page.proxy.serve("allowed.example.com/zip", .init(type: "application/zip", body: "PK"))
        page.proxy.serve("allowed.example.com/att", .init(headers: ["Content-Disposition": "Attachment; filename=a.html"], body: "x"))
        try await page.show("/start", "<a id=a download href='/saved'>x</a>")
        for path in ["/zip", "/att"] {
            try page.go(allowed + path)
            await eventually("\(path) was answered") { page.proxy.contacted(path) && !page.view.isLoading }
            XCTAssertEqual(page.view.url?.path(), "/start")
        }
        try await page.run("a.click()")
        try await page.settle()
        XCTAssertFalse(page.proxy.contacted("/saved"))
        XCTAssertEqual(page.view.url?.path(), "/start")
    }

    func testDialogNeverBlocksThePage() async throws {
        try await page.show("/start")
        XCTAssertEqual(page.instance.takeDialogs(), [])
        let answers = try await page.text("[alert('one'), confirm('two?'), prompt('three?', 'x')].join('|')")
        XCTAssertEqual(answers, "|false|")
        XCTAssertEqual(page.instance.takeDialogs(), [
            .init(kind: .alert, text: "one"), .init(kind: .confirm, text: "two?"), .init(kind: .prompt, text: "three?")
        ])
        XCTAssertEqual(page.instance.takeDialogs(), [], "each is told once")

        try await page.run("for (let i = 0; i < 50; i++) alert(i + 'x'.repeat(5000))")
        let kept = page.instance.takeDialogs()
        XCTAssertEqual(kept.count, BrowserInstance.dialogLimit)
        XCTAssertTrue(kept.last?.text.hasPrefix("49x") ?? false)
        XCTAssertEqual(kept.last?.text.count, BrowserInstance.dialogTextLimit)
    }

    /// "Leave this page?" is answered with yes.
    func testBeforeUnloadLetsThePageGo() async throws {
        let window = page.window()
        defer { window.close() }
        try await page.show("/start", "<script>onmousedown = () => fetch('/clicked')</script>")
        try page.click(in: window)
        await eventually("the page is clicked") { page.proxy.contacted("/clicked") }
        try await page.run("onbeforeunload = e => { e.preventDefault(); return 'stay' }")
        let asks = NSSelectorFromString("_webView:runBeforeUnloadConfirmPanelWithMessage:initiatedByFrame:completionHandler:")
        XCTAssertTrue(try page.boundary.responds(to: asks))
        try await page.run("location.href = '/next'")
        await page.shown(allowed + "/next")
        XCTAssertEqual(page.instance.takeDialogs(), [.init(kind: .beforeUnload, text: "stay")])
    }

    // MARK: - Each layer alone

    /// The content rules without the delegate: they stop every request to a closed
    /// address, documents included.
    func testRulesAloneStopEveryPath() async throws {
        let open = OpenDelegate()
        page.view.navigationDelegate = open
        for address in closed {
            page.proxy.serve("allowed.example.com/r", .redirect(address + "/redirect"))
            let links = """
                <form id=f method=post action='\(address)/post'></form><iframe src='\(address)/frame'></iframe>
                <img src='\(address)/img'><script>fetch('\(address)/fetch').catch(() => {})</script>
                """
            for script in ["f.submit()", "location.href='/r'", "location.href='\(address)/js'"] {
                try await page.show("/sub", links)
                try await page.settle()
                let failures = open.failures
                try await page.run(script)
                await eventually("\(script) fails") { open.failures == failures + 1 }
            }
        }
        assertNothingClosedContacted()
        XCTAssertEqual(page.proxy.requests.filter { $0 == "GET allowed.example.com/r" }.count, closed.count)
    }

    /// The delegate without the rules: documents of a closed address are stopped,
    /// subresources are not. So both are needed.
    func testDelegateAloneStopsDocumentsOnly() async throws {
        page.view.configuration.userContentController.removeAllContentRuleLists()
        try await page.show("/sub", "<iframe src='http://192.0.2.1/frame'></iframe><img src='http://192.0.2.1/img'>")
        await eventually("the image loads") { page.proxy.contacted("/img") }
        page.proxy.serve("allowed.example.com/r", .redirect("http://192.0.2.1/redirect"))
        try page.go(allowed + "/r")
        try await page.assertBlocked("192.0.2.1")
        XCTAssertEqual(page.proxy.requests.filter { $0.contains("192.0.2.1") }, ["GET 192.0.2.1/img"])
    }

    // MARK: - Side doors

    /// The page is a secure one, where WebKit offers all it has.
    func testSideDoorsAreClosed() async throws {
        page.view.loadHTMLString("<p>x</p>", baseURL: try BoundaryFixture.url("https://allowed.example.com/"))
        await eventually("the page is shown") { page.view.url?.host() == "allowed.example.com" && !page.view.isLoading }
        let secure = try await page.text("isSecureContext")
        XCTAssertEqual(secure, "true")
        let found = try await page.text("""
            ['serviceWorker' in navigator, typeof SharedWorker, typeof WebTransport, typeof RTCPeerConnection,
             typeof webkitRTCPeerConnection, typeof RTCDataChannel].join()
            """)
        XCTAssertEqual(found, "false,undefined,undefined,undefined,undefined,undefined")
        XCTAssertNil(BrowserLockdown.failure(in: page.view.configuration.preferences))
        XCTAssertFalse(page.view.configuration.preferences.javaScriptCanOpenWindowsAutomatically)
    }

    func testRulesRefuseADomainNoHostMatches() {
        XCTAssertNotNil(BrowserRules.json(["allowed.example.com"], blockMedia: false))
        for domain in ["", "Allowed.example.com", "allowed.example.com.", "a/b.example.com", ".*", "b\u{FC}cher.example.com"] {
            XCTAssertNil(BrowserRules.json([domain], blockMedia: false), domain)
        }
        XCTAssertTrue(BrowserRules.json([], blockMedia: true)?.contains(#""resource-type":["media"]"#) ?? false)
    }

    /// No list of a grant stays on disk, and a grant has one: the owner's turn needs no other.
    func testNoRuleListStaysOnDisk() async throws {
        let store = try XCTUnwrap(WKContentRuleListStore.default())
        page.end()
        var compiled: [String] = []
        page = try await BoundaryFixture { id, _ in compiled.append(id) }
        XCTAssertEqual(compiled.count, 1)
        let afterInstall = await store.availableIdentifiers() ?? []
        XCTAssertEqual(afterInstall.filter(compiled.contains), [])
        try await page.visitForeign()
        page.instance.wheel.giveBack()
        try await page.assertClosed()
        XCTAssertEqual(compiled.count, 1)
        let afterTheTurn = await store.availableIdentifiers() ?? []
        XCTAssertEqual(afterTheTurn.filter(compiled.contains), [])
    }

    /// The scheme's own port, written out, is the default port; another is not.
    func testWrittenDefaultPortOpens() async throws {
        page.proxy.serve("allowed.example.com/port", .html("port"))
        try page.go("http://allowed.example.com:80/port")
        await page.shown("http://allowed.example.com/port")
        try page.go("https://allowed.example.com:443/port")
        XCTAssertNil(try page.boundary.blockedURL)
        for (url, name) in [("http://allowed.example.com:443/", "allowed.example.com:443"),
                            ("https://allowed.example.com:80/", "allowed.example.com:80"),
                            ("https://other.example.net:443/", "other.example.net")] {
            try page.go(url)
            XCTAssertNotNil(try page.boundary.blockedURL, url)
            try await page.assertBlocked(name)
        }
    }

    /// What a crash between compiling and removing left there goes at the next start.
    /// CI runs the suite in several processes that share this store: only this
    /// test's own lists count, another process may be compiling its own.
    func testLeftoverRuleListIsRemoved() async throws {
        let store = try XCTUnwrap(WKContentRuleListStore.default())
        let json = try XCTUnwrap(BrowserRules.json(["allowed.example.com"], blockMedia: false))
        let leftovers = (0..<2).map { "grant-\($0)-\(UUID().uuidString)" }
        for name in leftovers {
            _ = try await store.compileContentRuleList(forIdentifier: name, encodedContentRuleList: json)
        }
        await BrowserRules.clean()
        let left = await store.availableIdentifiers() ?? []
        XCTAssertEqual(left.filter(leftovers.contains), [])
    }
}

/// Lets every navigation through and counts those that failed.
@MainActor
private final class OpenDelegate: NSObject, WKNavigationDelegate {
    private(set) var failures = 0

    func webView(_: WKWebView, didFailProvisionalNavigation _: WKNavigation?, withError _: Error) { failures += 1 }
}
