import AppKit
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// A browser of a real host with the real boundary, whose whole network is a
/// `BrowserProxy`.
@MainActor
final class BoundaryFixture {
    let space: BrowserWorkspace
    let proxy: BrowserProxy
    let host: BrowserHost
    let client: BrowserTestClient
    let instance: BrowserInstance
    let key: BrowserKey

    static let allowed = "allowed.example.com"
    static let other = "other.example.net"

    /// With a grant on `domains`; none when empty. `compile` stands before the
    /// rules of the boundary, `kept` between the write of an allowed host and what
    /// follows it; `redirect` takes the place of WebKit's own word.
    init(
        _ domains: [String] = [allowed],
        chat: Bool = false,
        wheelClock: any Clock<Duration> = ContinuousClock(),
        placement: BrowserPlacement? = nil,
        cookies: String = "",
        compile: (@MainActor (String, [String]) async throws -> Void)? = nil,
        kept: (@MainActor (String) async -> Void)? = nil,
        redirect: ((WKNavigationAction) -> BrowserBoundary.Redirect)? = nil
    ) async throws {
        space = try BrowserWorkspace()
        proxy = try BrowserProxy()
        let proxy = proxy
        try await ending("the proxy's start") { await proxy.start() }
        let space = space
        host = space.host {
            $0.makeDataStore = { proxy.dataStore() }
            $0.wheelClock = wheelClock
            $0.placement = placement
            guard compile != nil || kept != nil || redirect != nil else { return }
            $0.makeBoundary = { instance in
                BrowserBoundary(instance: instance, store: space.store, clock: { space.now }, compile: { id, domains in
                    try await compile?(id, domains)
                    return try await BrowserRules.compile(id, domains)
                }, keep: { host, grant, key, now in
                    let hosts = try await space.store.allowSignin(host, grantID: grant, key: key, at: now)
                    await kept?(host)
                    return hosts
                }, redirect: redirect ?? { $0.redirect })
            }
        }
        try host.start()
        let host = host
        try await ending("the host's start") { await host.started() }
        if chat {
            let id = try space.chat()
            key = .chat(id)
            client = try await space.client(key, cwd: space.ownFolder(chat: id))
        } else {
            key = .session(space.session)
            client = try await space.client()
        }
        _ = try await client.ensure()
        instance = try XCTUnwrap(host.instance(for: key))
        if !domains.isEmpty {
            let refusal = try await install(domains, cookies: cookies).error
            XCTAssertNil(refusal)
        }
    }

    func end() {
        host.stop()
        proxy.stop()
    }

    var boundary: BrowserBoundary {
        get throws { try XCTUnwrap(instance.boundary as? BrowserBoundary) }
    }

    var view: WKWebView { instance.webView }

    @discardableResult
    func install(_ domains: [String], cookies: String = "", also: String = "") async throws -> BrowserWire.Response {
        let id = try space.grant(key, instance: instance.id.uuidString, granted: domains).id
        return try await client.call("install_grant", args: #"{"grant_id":\#(id)\#(also),"cookies":[\#(cookies)]}"#)
    }

    static func url(_ text: String) throws -> URL { try XCTUnwrap(URL(string: text)) }

    func go(_ url: String) throws { try boundary.load(Self.url(url), for: .agent) }

    /// Puts the view in a window, which is never on the screen, and clicks in it.
    /// Media and "leave this page?" need that.
    func window() -> NSWindow {
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        return window
    }

    func click(in window: NSWindow) throws {
        for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            let event = try XCTUnwrap(NSEvent.mouseEvent(
                with: type, location: NSPoint(x: 300, y: 300), modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: 1, pressure: 1
            ))
            if type == .leftMouseDown { view.mouseDown(with: event) } else { view.mouseUp(with: event) }
        }
    }

    /// Opens a page of the proxy and waits until it has loaded.
    func show(_ path: String, _ body: String = "", file: StaticString = #filePath, line: UInt = #line) async throws {
        proxy.serve(Self.allowed + path, .html(body))
        try go("http://\(Self.allowed)\(path)")
        await shown("http://\(Self.allowed)\(path)", file: file, line: line)
    }

    func shown(_ url: String, file: StaticString = #filePath, line: UInt = #line) async {
        await eventually("\(url) is shown, not \(view.url?.absoluteString ?? "nothing")", file: file, line: line) {
            view.url?.absoluteString == url && !view.isLoading
        }
    }

    /// The main frame ended as the blocked page, which names `host`.
    func assertBlocked(_ host: String = other, file: StaticString = #filePath, line: UInt = #line) async throws {
        await eventually("the page is blocked", file: file, line: line) {
            (try? boundary.blockedURL) != nil && !view.isLoading && view.url?.absoluteString == "about:blank"
        }
        let name = try await text("document.getElementById('host') ? document.getElementById('host').textContent : ''")
        XCTAssertEqual(name, host, file: file, line: line)
    }

    /// A script in the page, with the rights of a click when `byClick`.
    @discardableResult
    func text(_ script: String) async throws -> String {
        String(describing: try await evaluate("String(\(script))") ?? "")
    }

    /// Runs statements in the page and does not wait for what they cause.
    func run(_ script: String) async throws {
        _ = try await evaluate("{ \(script) }; 0")
    }

    /// A page that never answers fails the test and does not hang it.
    private func evaluate(_ script: String) async throws -> Any? {
        try await withCheckedThrowingContinuation { continuation in
            var waiting: CheckedContinuation<Any?, Error>? = continuation
            let limit = Task {
                guard (try? await Task.sleep(for: .seconds(30))) != nil else { return }
                waiting?.resume(throwing: BrowserWire.Failure(.failed, "the page did not answer the test's script"))
                waiting = nil
            }
            view.evaluateJavaScript(script) { result, error in
                limit.cancel()
                if let error { waiting?.resume(throwing: error) } else { waiting?.resume(returning: result) }
                waiting = nil
            }
        }
    }

    /// Follows a link to a new window. (`window.open` from a script of the app does
    /// not get as far as the boundary.)
    func popup(_ url: String) async throws {
        try await run("const a = document.createElement('a'); a.target = '_blank'; a.href = '\(url)'; document.body.append(a); a.click()")
    }

    /// What the page asked for has had its time: a later request of the same page
    /// has come and gone.
    ///
    /// The page asks again when its request failed without an answer: on macOS 26 one
    /// right after `history.back()` did, though the page was there and ran on.
    ///
    /// `what` the page did before, for the failure to name.
    func settle(after what: String = "", file: StaticString = #filePath, line: UInt = #line) async throws {
        let mark = "/mark-\(UUID().uuidString)"
        try await run("""
            window.mark = 'is on its way'
            window.marks = 0
            const ask = () => {
                marks += 1
                fetch('\(mark)').then(() => { mark = 'ended' }, error => {
                    mark = String(error)
                    if (marks < 500) setTimeout(ask, 20)
                })
            }
            ask()
            """)
        let hasCome = await eventually("the page still loads \(what)", file: file, line: line) { proxy.contacted(mark) }
        if !hasCome {
            let fetched = (try? await text("window.mark + ' after ' + window.marks + ' tries on ' + location.href")) ?? "no answer"
            XCTFail("""
                the request \(fetched); the view is at \(view.url?.absoluteString ?? "nothing"), loading: \(view.isLoading), \
                blocked: \((try? boundary.blockedURL)?.absoluteString ?? "no"); \(proxy.log.suffix(8))
                """, file: file, line: line)
        }
        try await Task.sleep(for: .milliseconds(200))
    }

    func assertNotContacted(_ host: String = other, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(proxy.contacted(host), "\(proxy.log)", file: file, line: line)
    }
}
