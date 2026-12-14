import AppKit
import Network
import SwiftUI
import WebKit
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerChatText
import WatchtowerTestSupport

/// The in-app view really keeps a page off the network (#535): every
/// attempt — fetch, `<img>`, WebSocket, `location =`, a form — is aimed at a
/// live loopback listener that counts its connections, and it must count
/// none. A plain `WKWebView` given the same page is the control that the
/// listener does see those attempts. Views are hosted off screen (never
/// ordered in).
///
/// No wait here runs on a clock: a page reports when its attempts have
/// settled (its title), and a connection is counted when the listener
/// accepts it — before it answers, so before the page can see the attempt
/// settle. A cancelled navigation is awaited at its policy decision; a
/// script call made after it is answered by the page only after WebKit
/// handled the cancel (one ordered channel between the two processes).
@MainActor
final class SandboxedHTMLViewTests: XCTestCase {
    private var counter: HitCounter!
    private var hosts: [NSView] = []

    override func setUp() async throws {
        counter = try await HitCounter.start()
    }

    override func tearDown() async throws {
        counter.stop()
        hosts = []
    }

    func testAPageReachesNoServerWhileItsScriptRuns() async throws {
        let base = counter.base
        let page = """
        <html><body><img src="\(base)/img.png"><iframe id="srcdoc" srcdoc="<p>frame</p>"></iframe><script>
        try { new WebSocket("ws://\(counter.hostPort)/ws"); } catch (e) {}
        const loaded = new Promise(done => window.addEventListener("load", done));
        const fetched = fetch("\(base)/fetch", { mode: "no-cors" }).then(r => "leak:" + r.type, () => "blocked");
        Promise.all([fetched, loaded]).then(([title]) => { document.title = title });
        </script></body></html>
        """
        let webView = try host(.page(page))
        let title = try await settledTitle(webView)
        XCTAssertEqual(title, "blocked", "the script ran and its fetch was refused")
        // The title is set once the fetch settled and the page loaded (its
        // image settled): a connection either made is counted before its
        // answer. The socket the sandbox blocks never settles (no close
        // event), so it has no such barrier: the block happens as the
        // script opens it, and the control below shows it reaching the
        // listener when nothing blocks it.
        XCTAssertEqual(counter.hits, 0, "no fetch, image or WebSocket reached the listener")
        XCTAssertFalse(webView.configuration.websiteDataStore.isPersistent)
        let webRTC = try await webView.evaluateJavaScript(
            "[typeof RTCPeerConnection, typeof webkitRTCPeerConnection, typeof RTCDataChannel].join()"
        ) as? String
        XCTAssertEqual(webRTC, "undefined,undefined,undefined", "WebRTC is removed before page script runs")
        let frames = try await webView.evaluateJavaScript("""
        (() => {
          const blank = document.createElement("iframe");
          document.body.appendChild(blank);
          const doc = document.getElementById("srcdoc").contentWindow;
          return [typeof blank.contentWindow.RTCPeerConnection, typeof blank.contentWindow.RTCDataChannel,
                  typeof doc.RTCPeerConnection, typeof doc.RTCDataChannel].join();
        })()
        """) as? String
        XCTAssertEqual(frames, "undefined,undefined,undefined,undefined", "a fresh about:blank and a srcdoc iframe have no WebRTC")

        let plain = WKWebView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        plain.loadHTMLString(page, baseURL: nil)
        let control = try await settledTitle(plain)
        XCTAssertEqual(control, "leak:opaque")
        XCTAssertGreaterThan(counter.hits, 0, "control: the same page in a plain web view does reach it")
        let plainRTC = try await plain.evaluateJavaScript("typeof RTCPeerConnection") as? String
        XCTAssertEqual(plainRTC, "function", "control: WebKit has WebRTC unless the sandbox removes it")
    }

    func testLocationAndFormNavigationAreCancelled() async throws {
        let base = counter.base
        let page = """
        <html><head><title>page</title></head><body>
        <form id="f" method="get" action="\(base)/form"><input name="q" value="secret"></form>
        </body></html>
        """
        let webView = try host(.page(page))
        let tap = try NavigationTap(webView)
        // The page is loaded before anything is attempted.
        let loaded = try await waitForTitle(webView) { $0 == "page" }
        XCTAssertEqual(loaded, "page")
        let before = tap.decisions.count
        // One attempt at a time, each in its own turn: a later navigation
        // would otherwise replace an earlier one before its policy check.
        // The file URL is refused by WebKit itself as the script assigns it
        // (a web page may not open a local file): no navigation starts, so
        // no policy question follows it.
        let attempts = [("location = \"\(base)/nav?d=secret\"", true), ("document.getElementById(\"f\").submit()", true),
                        ("location = \"file:///etc/hosts\"", false)]
        var asked = before
        for (attempt, asksPolicy) in attempts {
            let marker = try await webView.evaluateJavaScript("\(attempt); \"attempted\"") as? String
            XCTAssertEqual(marker, "attempted", attempt)
            // The policy decision runs after the script; the title read
            // after it sees the page as the decision left it. A navigation
            // that went through would replace the document.
            if asksPolicy {
                asked += 1
                await untilObserved { tap.decisions.count >= asked }
                XCTAssertEqual(tap.decisions.last?.allowed, false, attempt)
            }
            let title = try? await webView.evaluateJavaScript("document.title") as? String
            XCTAssertEqual(title, "page", "still on the page after: \(attempt)")
            XCTAssertEqual(webView.url?.absoluteString, "about:blank", attempt)
        }
        XCTAssertEqual(counter.hits, 0)
    }

    /// #1203 (CHAT-05 amendment, ask #1093). No script's link click reaches a
    /// server or the browser: before the fix a cancelled link navigation had
    /// already preconnected to the link's host (around the content rules), so
    /// a page could carry text out in a host name — through a detached link,
    /// a shadow root or a non-cancelable click, which no in-page listener can
    /// hold. Link preconnect is off in the preferences. The control (the same
    /// view with preconnect back on, aimed at a second listener) shows the
    /// attempt does connect, and its connection is the barrier: it is made
    /// after every attempt above it.
    /// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
    func testChat05_NoScriptLinkClickReachesTheNetwork() async throws {
        let probe = CoordinatorProbe()
        let webView = probe.makeWebView()
        var opened: [URL] = []
        probe.coordinator.openLink = { opened.append($0); return true }
        probe.coordinator.show(.page("<html><head><title>page</title></head><body><p>page</p></body></html>"), token: 0)
        _ = try await waitForTitle(webView) { $0 == "page" }
        let link = "\(counter.base)/l?d=secret"
        let attempts = [
            "const a = document.createElement('a'); a.href = L; document.body.appendChild(a); a.click()",
            "const a = document.createElement('a'); a.href = L; a.click()",
            "const a = document.createElement('a'); a.href = L; document.body.appendChild(a); a.remove(); "
                + "a.click()",
            "const a = document.createElement('a'); a.href = L; document.body.appendChild(a); "
                + "a.dispatchEvent(new MouseEvent('click', {cancelable: false}))",
            "const h = document.createElement('div'); document.body.appendChild(h); "
                + "const r = h.attachShadow({mode: 'closed'}); r.innerHTML = '<a>x</a>'; r.firstChild.href = L; r.firstChild.click()",
            "const a = document.createElement('a'); a.href = L; a.target = '_blank'; document.body.appendChild(a); a.click()",
            "const f = document.createElement('iframe'); document.body.appendChild(f); const d = f.contentDocument; "
                + "const a = d.createElement('a'); a.href = L; d.body.appendChild(a); a.click()"
        ]
        for attempt in attempts {
            _ = try await webView.evaluateJavaScript("(() => { const L = '\(link)'; \(attempt); })(); 0")
        }

        let control = try await HitCounter.start()
        defer { control.stop() }
        let controlProbe = CoordinatorProbe()
        let controlView = controlProbe.makeWebView()
        XCTAssertNil(WebKitLinkPreconnect.setEnabled(true, in: controlView.configuration.preferences))
        controlProbe.coordinator.show(.page("<html><head><title>page</title></head><body></body></html>"), token: 0)
        _ = try await waitForTitle(controlView) { $0 == "page" }
        _ = try await controlView.evaluateJavaScript(
            "(() => { const a = document.createElement('a'); a.href = '\(control.base)/l'; a.click(); })(); 0"
        )
        await until { control.hits > 0 }
        XCTAssertGreaterThan(control.hits, 0, "control: with preconnect on, a script's link click connects")
        XCTAssertEqual(counter.hits, 0, "no script's link click reached a server")
        XCTAssertEqual(opened, [], "no script's link click opened the browser")
        XCTAssertEqual(webView.url?.absoluteString, "about:blank")
    }

    /// #1203: the owner's own single click on an http link opens it in the
    /// browser, once (real mouse events, delivered to the view as AppKit
    /// does). A double-click's second click, Enter on a focused link and a
    /// link whose `href` the page changes in its own click handler open
    /// nothing; nothing reaches a server and the page stays.
    /// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
    func testChat05_TheOwnersClickOpensAWebLinkOnce() async throws {
        let probe = CoordinatorProbe()
        let webView = probe.makeWebView()
        let window = Self.offscreenWindow()
        window.contentView = webView
        var opened: [String] = []
        probe.coordinator.openLink = { opened.append($0.absoluteString); return true }
        let link = "\(counter.base)/link?d=1"
        probe.coordinator.show(.page("""
        <html><head><title>page</title><style>body{margin:0} a{position:absolute;left:0;width:100px;height:40px;display:block}</style></head>
        <body><a id="a" href="\(link)" style="top:0">a</a><a id="b" href="\(counter.base)/b" style="top:100px">b</a>
        <script>document.getElementById("b").addEventListener("click", e => { e.currentTarget.href = "\(counter.base)/swapped"; });</script>
        </body></html>
        """), token: 0)
        _ = try await waitForTitle(webView) { $0 == "page" }
        // Window points: y from the bottom of the 300 pt window.
        let onA = NSPoint(x: 10, y: 290), onB = NSPoint(x: 10, y: 180)

        click(webView, at: onA, count: 1)
        await until { opened.count >= 1 }
        XCTAssertEqual(opened, [link], "a single click opens the link")
        click(webView, at: onA, count: 2)
        click(webView, at: onB, count: 1)
        _ = try await webView.evaluateJavaScript("document.getElementById('a').focus(); 0")
        webView.keyDown(with: try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
            windowNumber: window.windowNumber, context: nil, characters: "\r", charactersIgnoringModifiers: "\r",
            isARepeat: false, keyCode: 36
        )))
        // The barrier: one more single click, opened after everything above.
        click(webView, at: onA, count: 1)
        await until { opened.count >= 2 }
        XCTAssertEqual(opened, [link, link], "a double-click's second click, a swapped href and Enter open nothing")
        XCTAssertEqual(counter.hits, 0)
        XCTAssertEqual(webView.url?.absoluteString, "about:blank")
    }

    private func click(_ view: NSView, at point: NSPoint, count: Int) {
        for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            guard let event = NSEvent.mouseEvent(
                with: type, location: point, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: view.window?.windowNumber ?? 0, context: nil, eventNumber: 0, clickCount: count, pressure: 1
            ) else { return XCTFail("no mouse event") }
            if type == .leftMouseDown { view.mouseDown(with: event) } else { view.mouseUp(with: event) }
        }
    }

    /// A bounded wait for something that will happen (a connection, an open);
    /// only the positive side of a barrier waits on a clock.
    private func until(_ done: @escaping @MainActor () -> Bool) async {
        let deadline = ContinuousClock.now + .seconds(10)
        while !done(), ContinuousClock.now < deadline {
            try? await Task.sleep(for: .milliseconds(20))
        }
    }

    /// A page that navigates itself away is still a loaded page: the
    /// policy cancel of its own navigation is no failure (the printer would
    /// otherwise report "Print failed" for a page that printed fine).
    func testASelfNavigatingPageLoadsWithoutAFailure() async throws {
        let probe = CoordinatorProbe()
        let webView = probe.makeWebView()
        let tap = try NavigationTap(webView)
        probe.coordinator.show(.page("<html><head><title>page</title></head><body><script>location='https://example.com'</script></body></html>"),
                               token: 0)
        await untilObserved { probe.loaded > 0 && tap.decisions.contains { $0.url == "https://example.com/" } }
        XCTAssertEqual(probe.loaded, 1, "the content load finished")
        // A failure callback of the cancelled navigation comes before the
        // answer to a script call made after the cancel.
        _ = try await webView.evaluateJavaScript("0")
        XCTAssertEqual(probe.failures, [], "the cancelled self-navigation is no failure")
        XCTAssertEqual(webView.url?.absoluteString, "about:blank")
    }

    func testAFilePreviewLoadsItsSiblingsButNotTheNetwork() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("sandbox-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        try "body { color: rgb(1, 2, 3); }".write(to: folder.appendingPathComponent("style.css"), atomically: true, encoding: .utf8)
        try Self.pngPixel().write(to: folder.appendingPathComponent("dot.png"))
        try "<p>other</p>".write(to: folder.appendingPathComponent("other.html"), atomically: true, encoding: .utf8)
        let base = counter.base
        let index = """
        <html><head><link rel="stylesheet" href="style.css"></head><body>
        <img id="dot" src="dot.png"><img src="\(base)/net.png">
        <script>
        const fetched = fetch("\(base)/fetch", { mode: "no-cors" }).then(() => {}, () => {});
        window.onload = () => fetched.then(() => {
          document.title = getComputedStyle(document.body).color + "|" + document.getElementById("dot").naturalWidth;
          location = "other.html";
        });
        </script></body></html>
        """
        let file = folder.appendingPathComponent("index.html")
        try index.write(to: file, atomically: true, encoding: .utf8)
        let webView = try host(.file(file, folder: folder))
        let tap = try NavigationTap(webView)
        let title = try await waitForTitle(webView) { $0.contains("|") }
        XCTAssertEqual(title, "rgb(1, 2, 3)|1", "the sibling css and image load")
        // The title is set once the images and the fetch settled; then the
        // page tries `location = "other.html"`.
        await untilObserved { tap.decisions.contains { $0.url.hasSuffix("/other.html") } }
        _ = try await webView.evaluateJavaScript("0")
        XCTAssertEqual(counter.hits, 0, "no http image or fetch reached the listener")
        XCTAssertEqual(webView.url?.lastPathComponent, "index.html", "a link to another file opens nothing")
    }

    /// WebRTC is off in the preferences themselves (#563), not only by the
    /// page script: a plain view with just these preferences has no WebRTC
    /// in its page or in a fresh iframe.
    func testWebRTCIsOffInThePreferencesForEveryFrame() async throws {
        let config = WKWebViewConfiguration()
        XCTAssertNil(SandboxedHTMLView.lockDown(config.preferences), "this WebKit can turn WebRTC off — a WebKit change shows here")
        let webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 400, height: 300), configuration: config)
        webView.loadHTMLString("<html><head><title>p</title></head><body></body></html>", baseURL: nil)
        _ = try await waitForTitle(webView) { $0 == "p" }
        let types = try await webView.evaluateJavaScript("""
        (() => {
          const frame = document.createElement("iframe");
          document.body.appendChild(frame);
          return [typeof RTCPeerConnection, typeof webkitRTCPeerConnection,
                  typeof frame.contentWindow.RTCPeerConnection, typeof frame.contentWindow.webkitRTCPeerConnection].join();
        })()
        """) as? String
        XCTAssertEqual(types, "undefined,undefined,undefined,undefined")
    }

    /// A WebKit without the private preference: `lockDown` says why instead
    /// of raising, and the view still shows the page with the WebRTC globals
    /// removed by its script.
    func testLockDownFallsBackWithAReasonOnAMissingSelector() async throws {
        let config = WKWebViewConfiguration()
        var selectors = SandboxedHTMLView.LockDownSelectors()
        selectors.setPeerConnection = "_setNoSuchPreference:"
        XCTAssertEqual(SandboxedHTMLView.lockDown(config.preferences, selectors: selectors), "WKPreferences has no _setNoSuchPreference:")
        selectors = SandboxedHTMLView.LockDownSelectors()
        selectors.peerConnection = "_noSuchGetter"
        XCTAssertEqual(SandboxedHTMLView.lockDown(config.preferences, selectors: selectors), "WKPreferences has no _noSuchGetter")

        let webView = try host(.page("<html><head><title>page</title></head><body></body></html>"))
        let title = try await waitForTitle(webView) { $0 == "page" }
        XCTAssertEqual(title, "page")
        let rtc = try await webView.evaluateJavaScript("typeof RTCPeerConnection") as? String
        XCTAssertEqual(rtc, "undefined")
    }

    /// Without the content rules nothing of the page is ever loaded: the
    /// view shows a fixed message with the reason (the rules are the
    /// network barrier).
    func testAPageNeverLoadsWhenTheRulesFail() async throws {
        struct Broken: LocalizedError {
            var errorDescription: String? { "rules broke" }
        }
        let webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        let coordinator = SandboxedHTMLView.Coordinator()
        coordinator.webView = webView
        coordinator.rules = { _ in throw Broken() }
        coordinator.show(.page("<html><head><title>secret page</title></head><body><img src=\"\(counter.base)/x.png\"></body></html>"),
                         token: 0)
        let text = try await waitForText(webView) { $0.contains("could not be prepared") }
        XCTAssertEqual(text, "The preview could not be prepared: rules broke")
        let title = try await webView.evaluateJavaScript("document.title") as? String
        XCTAssertEqual(title, "", "the page itself never loaded")
        XCTAssertEqual(counter.hits, 0)
    }

    /// The rules failing reports once through `onFailed`, and the message
    /// page shown instead is never reported as the loaded content.
    func testRulesFailureReportsOnceAndNeverLoaded() async throws {
        struct Broken: LocalizedError {
            var errorDescription: String? { "rules broke" }
        }
        let probe = CoordinatorProbe()
        probe.coordinator.rules = { _ in throw Broken() }
        let webView = probe.makeWebView()
        probe.coordinator.show(.page("<html><head><title>secret page</title></head><body></body></html>"), token: 0)
        let text = try await waitForText(webView) { $0.contains("could not be prepared") }
        XCTAssertEqual(text, "The preview could not be prepared: rules broke")
        // The message page has finished: its text is read once loading ended.
        XCTAssertFalse(webView.isLoading)
        XCTAssertEqual(probe.failures, ["The preview could not be prepared: rules broke"])
        XCTAssertEqual(probe.loaded, 0, "the message page is not the content")
    }

    /// The printer's offscreen view (`makeWebView`) has the same network
    /// barrier as the in-app view.
    func testThePrinterRouteLoadsNothingFromTheNetwork() async throws {
        let probe = CoordinatorProbe()
        _ = probe.makeWebView()
        probe.coordinator.show(.page("<html><body><img src=\"\(counter.base)/x.png\"><p>doc</p></body></html>"), token: 0)
        await untilObserved { probe.loaded > 0 }
        // The load finishes after the image settled.
        XCTAssertEqual(counter.hits, 0, "the image never reached the listener")
        XCTAssertEqual(probe.failures, [])
    }

    /// A content navigation that fails reports once through `onFailed`
    /// (an unreadable page fails its scheme task, which is no cancel; a
    /// missing one would load a 404 page instead).
    func testAFailedContentNavigationReportsOnce() async throws {
        let (folder, page) = try Self.unreadablePage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let probe = CoordinatorProbe()
        _ = probe.makeWebView()
        probe.coordinator.show(.file(page, folder: folder), token: 0)
        await untilObserved { !probe.failures.isEmpty }
        // The message page shown for the failure finishes loading; a second
        // report of the content navigation would come before that.
        let webView = try XCTUnwrap(probe.coordinator.webView)
        _ = try await waitForText(webView) { $0.hasPrefix("The page could not be loaded:") }
        XCTAssertEqual(probe.failures.count, 1, "\(probe.failures)")
        XCTAssertTrue(probe.failures.first?.hasPrefix("The page could not be loaded:") == true, "\(probe.failures)")
        XCTAssertEqual(probe.loaded, 0)
    }

    /// The web content process ending reports through `onFailed` once,
    /// however often WebKit says so.
    func testAnEndedContentProcessReportsOnce() async throws {
        let probe = CoordinatorProbe()
        probe.coordinator.rules = Self.neverReadyRules
        let webView = probe.makeWebView()
        probe.coordinator.show(.page("<p>doc</p>"), token: 0)
        probe.coordinator.webViewWebContentProcessDidTerminate(webView)
        probe.coordinator.webViewWebContentProcessDidTerminate(webView)
        XCTAssertEqual(probe.failures, ["The page stopped: its web content process ended."])
        probe.coordinator.cancel()
    }

    // MARK: ArtifactPrinter — every way a job ends drops it

    /// A page that never finishes loading ends the job after the timeout
    /// with a notice, instead of a Print… that silently does nothing.
    func testThePrinterTimesOutAPageThatNeverLoads() async throws {
        let coordinator = SandboxedHTMLView.Coordinator()
        coordinator.rules = Self.neverReadyRules
        let errors = ErrorLog()
        let timeout = OpenOnceGate()
        let job = ArtifactPrinter(
            title: "t", coordinator: coordinator, sleep: { _ in await timeout.wait() },
            onError: { errors.list.append($0) }
        )
        let window = Self.offscreenWindow()
        ArtifactPrinter.start(job, .page("<p>doc</p>"), window: window)
        XCTAssertTrue(ArtifactPrinter.isRunning(job))
        XCTAssertEqual(errors.list, [], "nothing before the timeout passes")
        timeout.open()
        await job.loadTimeoutTask?.value
        XCTAssertEqual(errors.list, ["Print failed: the page did not finish loading."])
        XCTAssertFalse(ArtifactPrinter.isRunning(job), "the timed-out job is dropped")
    }

    /// The content process ending fails the job exactly once: no second
    /// report from WebKit or from the load timeout afterwards.
    func testThePrinterFailsOnceWhenTheContentProcessEnds() async throws {
        let coordinator = SandboxedHTMLView.Coordinator()
        coordinator.rules = Self.neverReadyRules
        let errors = ErrorLog()
        let timeout = OpenOnceGate()
        let job = ArtifactPrinter(
            title: "t", coordinator: coordinator, sleep: { _ in await timeout.wait() },
            onError: { errors.list.append($0) }
        )
        let window = Self.offscreenWindow()
        ArtifactPrinter.start(job, .page("<p>doc</p>"), window: window)
        let webView = try XCTUnwrap(coordinator.webView)
        coordinator.webViewWebContentProcessDidTerminate(webView)
        coordinator.webViewWebContentProcessDidTerminate(webView)
        XCTAssertEqual(errors.list, ["Print failed: The page stopped: its web content process ended."])
        XCTAssertFalse(ArtifactPrinter.isRunning(job), "the failed job is dropped")
        // Past the timeout: it was cancelled with the job.
        timeout.open()
        await job.loadTimeoutTask?.value
        XCTAssertEqual(errors.list.count, 1, "\(errors.list)")
    }

    /// A content navigation that fails ends the job with its reason.
    func testThePrinterFailsWhenTheContentNavigationFails() async throws {
        let (folder, page) = try Self.unreadablePage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let errors = ErrorLog()
        let job = ArtifactPrinter(title: "t") { errors.list.append($0) }
        let window = Self.offscreenWindow()
        ArtifactPrinter.start(job, .file(page, folder: folder), window: window)
        await untilObserved { !errors.list.isEmpty }
        XCTAssertEqual(errors.list.count, 1, "\(errors.list)")
        XCTAssertTrue(errors.list.first?.hasPrefix("Print failed: The page could not be loaded:") == true, "\(errors.list)")
        XCTAssertFalse(ArtifactPrinter.isRunning(job), "the failed job is dropped")
    }

    /// A page that exists but cannot be opened: the scheme handler fails
    /// its task. The folder is the caller's to remove.
    private static func unreadablePage() throws -> (folder: URL, page: URL) {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("sandbox-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let page = folder.appendingPathComponent("locked.html")
        try "<p>locked</p>".write(to: page, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: page.path)
        return (folder, page)
    }

    /// Rules that are never ready: the content never starts loading, until
    /// the load is cancelled.
    private static let neverReadyRules: @MainActor (Bool) async throws -> WKContentRuleList = { _ in
        let (stream, continuation) = AsyncStream<Never>.makeStream()
        for await _ in stream {} // ends only when the load task is cancelled
        continuation.finish()
        throw CancellationError()
    }

    /// Never ordered in (no window on screen during tests).
    private static func offscreenWindow() -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: .borderless, backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        return window
    }

    /// A file preview (#563) loads its folder's visible files only — no
    /// dotfile as a script or in a frame, none through a symlink with a
    /// visible name (`notes.js` → `.secrets/config.js`, a folder link to
    /// `.git`) — and nothing from a host off the CDN allowlist, even over
    /// https; its folder may sit in a hidden one.
    func testAFilePreviewLoadsNoDotfileAndNoHostOffTheAllowlist() async throws {
        let manager = FileManager.default
        let base = manager.temporaryDirectory.appendingPathComponent("sandbox-\(UUID().uuidString)")
        let folder = base.appendingPathComponent(".claude/worktrees/deck")
        try manager.createDirectory(at: folder.appendingPathComponent(".secrets"), withIntermediateDirectories: true)
        try manager.createDirectory(at: folder.appendingPathComponent(".git"), withIntermediateDirectories: true)
        defer { try? manager.removeItem(at: base) }
        try "body { color: rgb(1, 2, 3); }".write(to: folder.appendingPathComponent("style.css"), atomically: true, encoding: .utf8)
        try "window.leaked = 1;".write(to: folder.appendingPathComponent(".secrets/config.js"), atomically: true, encoding: .utf8)
        try "window.gitLeaked = 1;".write(to: folder.appendingPathComponent(".git/hook.js"), atomically: true, encoding: .utf8)
        try manager.createSymbolicLink(atPath: folder.appendingPathComponent("notes.js").path, withDestinationPath: ".secrets/config.js")
        try manager.createSymbolicLink(atPath: folder.appendingPathComponent("x").path, withDestinationPath: ".git")
        try "<script>parent.postMessage(\"hidden\", \"*\")</script>"
            .write(to: folder.appendingPathComponent(".hidden.html"), atomically: true, encoding: .utf8)
        // A framed own page renders with its folder's style sheet, in an
        // opaque origin (#563).
        try """
        <html><head><link rel="stylesheet" href="style.css"></head><body><script>
        window.onload = () => parent.postMessage("ok:" + getComputedStyle(document.body).color, "*");
        </script></body></html>
        """.write(to: folder.appendingPathComponent("ok.html"), atomically: true, encoding: .utf8)
        try "TOPSECRET".write(to: folder.appendingPathComponent("secret.txt"), atomically: true, encoding: .utf8)
        try #"{"key":"TOPSECRET"}"#.write(to: folder.appendingPathComponent("config.json"), atomically: true, encoding: .utf8)
        // A sibling's data as a JSON module: static, dynamic and through an
        // import map — none loads (#563).
        let modules = """
        <script type="importmap">{"imports":{"cfg":"./config.json"}}</script>
        <script type="module">import j from "./config.json" with { type: "json" }; window.jsonStatic = j.key;</script>
        <script type="module">
        window.dynamicSettled = import("./config.json", { with: { type: "json" } }).then(m => { window.jsonDynamic = m.default.key })
          .catch(() => { window.jsonDynamic = "blocked" });
        window.mappedSettled = import("cfg", { with: { type: "json" } }).then(m => { window.jsonMapped = m.default.key })
          .catch(() => { window.jsonMapped = "blocked" });
        </script>
        """
        let index = """
        <html><head>\(modules)<link rel="stylesheet" href="style.css"><script src=".secrets/config.js"></script>
        <script src="notes.js"></script><script src="x/hook.js"></script></head><body>
        <img src="https://\(counter.hostPort)/net.png"><iframe src=".hidden.html"></iframe><iframe id="ok" src="ok.html"></iframe>
        <iframe id="secret" src="secret.txt"></iframe>
        <script>
        const readable = (id) => {
          try { const doc = document.getElementById(id).contentDocument; return doc ? "read:" + doc.body.innerText : "opaque" }
          catch (e) { return "opaque" }
        };
        const framed = [];
        let fetched = "pending";
        let evaluated = "off";
        try { evaluated = String(new Function("return 6 * 7")()) } catch (e) {}
        const okFramed = new Promise(done => window.addEventListener("message", (e) => {
          framed.push(e.data);
          if (String(e.data).startsWith("ok:")) { done(); }
        }));
        const fetchSettled = fetch("style.css").then(r => r.text()).then(() => { fetched = "read" }).catch(() => { fetched = "blocked" });
        const loaded = new Promise(done => { window.onload = done; });
        const settled = (p) => p.then(() => {}, () => {});
        // Every attempt settled: the window load (images, frames, scripts —
        // the module scripts, which start the imports, run before it), the
        // own frame's message, the fetch and the module imports; then one
        // more task, so a message queued by any frame before that is in.
        loaded.then(() => Promise.all([okFramed, fetchSettled, settled(window.dynamicSettled), settled(window.mappedSettled)]))
          .then(() => new Promise(done => setTimeout(done, 0))).then(() => {
          document.title = [getComputedStyle(document.body).color, window.leaked || 0, window.gitLeaked || 0,
                            framed.sort().join("+"), fetched, evaluated, readable("secret"), readable("ok"),
                            window.jsonStatic || "blocked", window.jsonDynamic || "pending", window.jsonMapped || "pending"].join("|");
        });
        </script></body></html>
        """
        let file = folder.appendingPathComponent("index.html")
        try index.write(to: file, atomically: true, encoding: .utf8)
        let webView = try host(.file(file, folder: folder))
        let title = try await waitForTitle(webView) { $0.contains("|") }
        XCTAssertEqual(title, "rgb(1, 2, 3)|0|0|ok:rgb(1, 2, 3)|blocked|42|opaque|opaque|blocked|blocked|blocked",
                       "visible siblings load and frame (with their own style sheet); no dotfile does, directly or by a link; "
                           + "no script reads a file as text, by fetch or through a frame; new Function runs")
        // The title is set once the image (in the window load) settled.
        XCTAssertEqual(counter.hits, 0, "an https image off the allowlist never connects")
    }

    // MARK: helpers

    /// The body text once `done` accepts it, read again whenever a load
    /// starts or ends or the title changes.
    private func waitForText(_ webView: WKWebView, until done: (String) -> Bool) async throws -> String {
        let (changes, continuation) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let observers = [
            webView.observe(\.isLoading, options: [.initial, .new]) { _, _ in continuation.yield() },
            webView.observe(\.title, options: [.new]) { _, _ in continuation.yield() }
        ]
        defer { observers.forEach { $0.invalidate() } }
        for await _ in changes {
            let text = (try? await webView.evaluateJavaScript("document.body ? document.body.innerText : ''") as? String) ?? ""
            if done(text), !webView.isLoading { return text }
        }
        return ""
    }

    private func host(_ content: SandboxedHTMLContent) throws -> WKWebView {
        let host = NSHostingView(rootView: SandboxedHTMLView(content: content).frame(width: 400, height: 300))
        host.frame = NSRect(x: 0, y: 0, width: 400, height: 300)
        host.layoutSubtreeIfNeeded()
        hosts.append(host)
        return try XCTUnwrap(Self.findWebView(in: host))
    }

    /// The page's title once `done` accepts it, read on every title change.
    private func waitForTitle(_ webView: WKWebView, until done: (String) -> Bool) async throws -> String {
        let (changes, continuation) = AsyncStream<String>.makeStream()
        let observer = webView.observe(\.title, options: [.initial, .new]) { view, _ in continuation.yield(view.title ?? "") }
        defer { observer.invalidate() }
        for await title in changes where done(title) {
            return title
        }
        return ""
    }

    private func settledTitle(_ webView: WKWebView) async throws -> String {
        try await waitForTitle(webView) { $0 == "blocked" || $0.hasPrefix("leak:") }
    }

    private static func findWebView(in view: NSView) -> WKWebView? {
        if let web = view as? WKWebView { return web }
        for sub in view.subviews {
            if let web = findWebView(in: sub) { return web }
        }
        return nil
    }

    private static func pngPixel() throws -> Data {
        let rep = try XCTUnwrap(NSBitmapImageRep(
            bitmapDataPlanes: nil, pixelsWide: 1, pixelsHigh: 1, bitsPerSample: 8, samplesPerPixel: 4,
            hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
        ))
        return try XCTUnwrap(rep.representation(using: .png, properties: [:]))
    }
}

/// A coordinator with an offscreen web view made the printer's way
/// (`SandboxedHTMLView.makeWebView`), recording its callbacks.
@MainActor
@Observable
private final class CoordinatorProbe {
    @ObservationIgnored let coordinator = SandboxedHTMLView.Coordinator()
    private(set) var loaded = 0
    private(set) var failures: [String] = []
    @ObservationIgnored private var webView: WKWebView?

    init() {
        coordinator.onLoaded = { [weak self] _ in self?.loaded += 1 }
        coordinator.onFailed = { [weak self] in self?.failures.append($0) }
    }

    /// The probe keeps the view alive (the coordinator holds it weakly).
    func makeWebView() -> WKWebView {
        let view = SandboxedHTMLView.makeWebView(coordinator: coordinator, frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        webView = view
        return view
    }
}

/// What a printer job reported through `onError`.
@MainActor
@Observable
private final class ErrorLog {
    var list: [String] = []
}

/// Sits between a web view and its coordinator, forwarding every navigation
/// callback and recording each navigation-policy answer after it is given.
@MainActor
@Observable
private final class NavigationTap: NSObject, WKNavigationDelegate {
    struct Decision {
        let url: String
        let allowed: Bool
    }

    private(set) var decisions: [Decision] = []
    @ObservationIgnored private let coordinator: SandboxedHTMLView.Coordinator

    init(_ webView: WKWebView) throws {
        coordinator = try XCTUnwrap(webView.navigationDelegate as? SandboxedHTMLView.Coordinator)
        super.init()
        webView.navigationDelegate = self
    }

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void
    ) {
        let url = navigationAction.request.url?.absoluteString ?? ""
        coordinator.webView(webView, decidePolicyFor: navigationAction) { [weak self] policy in
            decisionHandler(policy)
            self?.decisions.append(Decision(url: url, allowed: policy == .allow))
        }
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        coordinator.webView(webView, didFinish: navigation)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        coordinator.webView(webView, didFail: navigation, withError: error)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        coordinator.webView(webView, didFailProvisionalNavigation: navigation, withError: error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        coordinator.webViewWebContentProcessDidTerminate(webView)
    }
}

/// A wait the test ends by hand (`open`), however often it is awaited.
@MainActor
private final class OpenOnceGate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}

/// A loopback listener that counts every connection made to it and answers
/// each with an empty 200.
private final class HitCounter: @unchecked Sendable {
    private let listener: NWListener
    private let queue = DispatchQueue(label: "test.hit-counter")
    private let lock = NSLock()
    private var count = 0
    let port: UInt16

    var hits: Int { lock.withLock { count } }
    var hostPort: String { "127.0.0.1:\(port)" }
    var base: String { "http://\(hostPort)" }

    private init(listener: NWListener, port: UInt16) {
        self.listener = listener
        self.port = port
    }

    static func start() async throws -> HitCounter {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: .any)
        let listener = try NWListener(using: parameters)
        let port: UInt16 = try await withCheckedThrowingContinuation { continuation in
            let once = OnceResume(continuation)
            listener.stateUpdateHandler = { state in
                switch state {
                case .ready: once.resume(.success(listener.port?.rawValue ?? 0))
                case let .failed(error): once.resume(.failure(error))
                default: break
                }
            }
            listener.newConnectionHandler = { _ in }
            listener.start(queue: .global())
        }
        let counter = HitCounter(listener: listener, port: port)
        listener.newConnectionHandler = { [counter] connection in counter.accept(connection) }
        return counter
    }

    private func accept(_ connection: NWConnection) {
        lock.withLock { count += 1 }
        connection.start(queue: queue)
        let reply = Data("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".utf8)
        connection.receive(minimumIncompleteLength: 1, maximumLength: 8192) { _, _, _, _ in
            connection.send(content: reply, completion: .contentProcessed { _ in connection.cancel() })
        }
    }

    func stop() { listener.cancel() }
}

private final class OnceResume: @unchecked Sendable {
    private var continuation: CheckedContinuation<UInt16, Error>?
    private let lock = NSLock()

    init(_ continuation: CheckedContinuation<UInt16, Error>) { self.continuation = continuation }

    func resume(_ result: Result<UInt16, Error>) {
        lock.withLock {
            continuation?.resume(with: result)
            continuation = nil
        }
    }
}
