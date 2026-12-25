import ChatUI
import Network
import SwiftUI
import UIKit
import WebKit
import XCTest
@testable import WatchtowerMobile

/// CHAT-05 on the phone, in a real web view: an html artifact runs no script of its own (#3347, ask #2819), and WebRTC
/// is removed in its frame and in an `about:blank` iframe besides (peer connections are not loads the content rules can
/// block). The page is the phone's artifact viewer, `ChatUI`'s `SandboxedArtifactWebView`, hosted as the sheet hosts
/// it.
@MainActor
final class PhoneArtifactWebRTCTests: XCTestCase {
    private static let page = """
        <html><body><script>
        const frame = document.createElement('iframe');
        document.body.appendChild(frame);
        document.title = [typeof RTCPeerConnection, typeof webkitRTCPeerConnection, typeof RTCDataChannel,
          typeof frames[0].RTCPeerConnection, typeof frame.contentWindow.RTCDataChannel].join(',');
        </script></body></html>
        """

    /// The page's verdict, delivered by events: the page writes it into `document.title`, and the web view's
    /// KVO-observable `title` changes once the script has run. If a load finishes (`isLoading` true to false, or
    /// already over: the web view has a URL) with no title, the title is read once more and, if still empty, "" comes back so the assertions fail with their
    /// messages instead of the suite hanging. No polling budget and no timer.
    private func result(of webView: WKWebView) async -> String {
        var observations: [NSKeyValueObservation] = []
        let value = await withCheckedContinuation { (continuation: CheckedContinuation<String, Never>) in
            var resumed = false
            func finish(_ value: String) {
                guard !resumed else { return }
                resumed = true
                continuation.resume(returning: value)
            }
            var sawLoading = false
            observations.append(webView.observe(\.title, options: [.initial, .new]) { web, _ in
                if let title = web.title, !title.isEmpty { finish(title) }
            })
            observations.append(webView.observe(\.isLoading, options: [.initial, .new]) { web, _ in
                if web.isLoading { sawLoading = true; return }
                guard sawLoading || web.url != nil, !resumed else { return }
                Task { @MainActor in
                    let title = try? await web.evaluateJavaScript("document.title") as? String
                    finish(title ?? "")
                }
            })
        }
        observations.forEach { $0.invalidate() }
        return value
    }

    func testNoPeerConnectionInThePageOrAScriptMadeIframe() async throws {
        // The control: a plain web view runs the page's script and has WebRTC, so the results below are the sandbox's.
        let plain = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        plain.loadHTMLString(Self.page, baseURL: nil)
        let control = await result(of: plain)
        XCTAssertEqual(control.split(separator: ",").first, "function", "a plain web view exposes RTCPeerConnection")

        let webView = try await Self.hostedViewer(html: Self.page)
        let sandboxed = await result(of: webView)
        XCTAssertEqual(sandboxed, "", "the page's own script does not run")
        // WebRTC stays removed too: the app's script makes the iframe and reads what the page's script would have.
        let probe = try await webView.evaluateJavaScript("""
            (() => { const frame = document.createElement('iframe'); document.body.appendChild(frame);
              return [typeof RTCPeerConnection, typeof webkitRTCPeerConnection, typeof RTCDataChannel,
                typeof frames[0].RTCPeerConnection, typeof frame.contentWindow.RTCDataChannel].join(','); })()
            """) as? String
        XCTAssertEqual(probe, "undefined,undefined,undefined,undefined,undefined")
    }

    /// #1203, #3347 (CHAT-05, ask #2819): a script's link click preconnects to the link's host even when the navigation
    /// is cancelled, and the phone has no public switch for it, so the viewer runs no page script: the page's own
    /// `a.click()` reaches no server. The control (a plain web view running the same page, aimed at a second listener)
    /// shows the click does connect, and its connection is the barrier: it is made after the viewer's page loaded.
    /// Link previews are off too.
    func testNoPageScriptLinkClickReachesTheNetwork() async throws {
        let counter = try await HitCounter.start()
        defer { counter.stop() }
        let webView = try await Self.hostedViewer(html: Self.clickPage(counter.base))
        XCTAssertFalse(webView.configuration.defaultWebpagePreferences.allowsContentJavaScript)
        XCTAssertFalse(webView.allowsLinkPreview)
        let sandboxed = await result(of: webView)
        XCTAssertEqual(sandboxed, "", "the page's own script does not run")
        let shown = try await webView.evaluateJavaScript("document.getElementById('shown') !== null") as? Bool
        XCTAssertEqual(shown, true, "the page itself is shown, not the error page")

        let control = try await HitCounter.start()
        defer { control.stop() }
        let plain = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        let staying = StayOnPage()
        plain.navigationDelegate = staying
        plain.loadHTMLString(Self.clickPage(control.base), baseURL: nil)
        await control.firstHit()
        withExtendedLifetime(staying) {}
        XCTAssertEqual(counter.hits, 0, "no page script's link click reached a server")
    }

    /// #3347 (CHAT-05): a click on a link in the page's own markup needs no page script and would preconnect too. Each
    /// link is clicked from the app's content world with `click()`, the event a tap ends in; the control clicks the same
    /// markup in a plain web view that cancels the navigation, and does connect. `rel=preconnect` hints in the markup,
    /// which need no click, connect to nothing either (their control only loads them). In-page links still work.
    func testNoLinkInTheMarkupReachesTheNetwork() async throws {
        let counter = try await HitCounter.start()
        defer { counter.stop() }
        let webView = try await Self.hostedViewer(html: Self.linkPage(counter.base, hints: true))
        _ = await result(of: webView) // no title: returns once the page and its frame have loaded
        let clicked = try await webView.evaluateJavaScript(Self.clickLinks, in: nil, contentWorld: .defaultClient) as? String
        XCTAssertEqual(clicked, "plain,area,open:none,closed:none,frame:empty,svg:false,moving:false,math:false,svg-here:true,bare:true,#here")

        let control = try await HitCounter.start()
        defer { control.stop() }
        let plain = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        let staying = StayOnPage()
        plain.navigationDelegate = staying
        plain.loadHTMLString(Self.linkPage(control.base), baseURL: nil)
        _ = await result(of: plain)
        _ = try await plain.evaluateJavaScript("document.getElementById('plain').click()", in: nil, contentWorld: .defaultClient)
        await control.firstHit()
        withExtendedLifetime(staying) {}

        let hinted = try await HitCounter.start()
        defer { hinted.stop() }
        let hints = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        hints.loadHTMLString(Self.linkPage(hinted.base, hints: true), baseURL: nil)
        await hinted.firstHit()
        XCTAssertEqual(counter.hits, 0, "no link in the markup reached a server")
    }

    private static func linkPage(_ base: String, hints: Bool = false) -> String {
        let hint = hints ? "<link rel='preconnect' href='\(base)'><link rel='preconnect' href='\(base)' crossorigin>" : ""
        return """
        <html><head>\(hint)</head><body>\(hint)
        <a id="plain" href="\(base)/plain"><b>x</b></a>
        <map name="m"><area id="area" href="\(base)/area"></map>
        <div id="open"><template shadowrootmode="open"><a href="\(base)/open">x</a></template></div>
        <div id="closed"><template ShadowRootMode=closed><a href="\(base)/closed">x</a></template></div>
        <iframe srcdoc="<a href='\(base)/framed'>x</a>"></iframe>
        <svg><a id="svg" href="\(base)/svg"><text>x</text></a><a id="svg-here" href="#svg-here"><text>x</text></a>
        <a id="moving" href="#x"><set attributeName="href" to="\(base)/moving" begin="0s" fill="freeze"/><text>x</text></a></svg>
        <form><input name="getAttributeNS"><input name="localName"><math><mi id="math" href="\(base)/math">x</mi></math></form>
        <a id="bare" name="bare">x</a>
        <a id="here" href="#here">x</a>
        </body></html>
        """
    }

    /// Clicks every link; the dispatched clicks report whether they went through, a shadow host reports `none` when its template stayed inert, and WebKit drops
    /// `srcdoc` from a page without JavaScript, so its frame is empty.
    private static let clickLinks = """
    (() => {
      const done = [];
      for (const id of ["plain", "area"]) { document.getElementById(id).click(); done.push(id); }
      for (const id of ["open", "closed"]) {
        done.push(id + ":" + (document.getElementById(id).querySelector("template") ? "none" : "root"));
      }
      const framed = frames[0].document.querySelector("a");
      if (framed) framed.click();
      done.push("frame:" + (framed ? "link" : "empty"));
      for (const id of ["svg", "moving", "math", "svg-here", "bare"]) {
        const click = new MouseEvent("click", { bubbles: true, cancelable: true });
        done.push(id + ":" + document.getElementById(id).dispatchEvent(click));
      }
      document.getElementById("here").click();
      done.push(location.hash);
      return done.join(",");
    })()
    """

    private static func clickPage(_ base: String) -> String {
        "<html><body><p id='shown'></p><script>const a = document.createElement('a'); a.href = '\(base)/l?d=secret'; "
            + "document.body.appendChild(a); a.click(); document.title = 'clicked';</script></body></html>"
    }

    /// The viewer hosted as the sheet hosts it, and its web view.
    private static func hostedViewer(html: String) async throws -> WKWebView {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 320, height: 480))
        window.rootViewController = UIHostingController(rootView: SandboxedArtifactWebView(html: html))
        window.makeKeyAndVisible()
        hostWindows.append(window)
        var found: WKWebView?
        for _ in 0..<2_000 where found == nil {
            window.layoutIfNeeded()
            found = webView(in: window)
            await Task.yield()
        }
        return try XCTUnwrap(found, "the viewer hosts a web view")
    }

    private static var hostWindows: [UIWindow] = []

    override func tearDown() async throws {
        Self.hostWindows.forEach { $0.isHidden = true }
        Self.hostWindows = []
        try await super.tearDown()
    }

    private static func webView(in view: UIView) -> WKWebView? {
        if let web = view as? WKWebView { return web }
        for child in view.subviews {
            if let web = webView(in: child) { return web }
        }
        return nil
    }
}

/// Cancels every navigation away from the page, so a connection a click makes is WebKit's preconnect.
private final class StayOnPage: NSObject, WKNavigationDelegate {
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        action.request.url?.scheme == "about" ? .allow : .cancel
    }
}

/// A loopback listener that counts every connection made to it and answers each with an empty 200.
private final class HitCounter: @unchecked Sendable {
    private let listener: NWListener
    private let queue = DispatchQueue(label: "test.hit-counter")
    private let lock = NSLock()
    private var connections = 0
    private var accepted: [NWConnection] = []
    private var waiters: [CheckedContinuation<Void, Never>] = []
    let base: String

    var hits: Int { lock.withLock { connections } }

    private init(listener: NWListener, port: UInt16) {
        self.listener = listener
        base = "http://127.0.0.1:\(port)"
    }

    static func start() async throws -> HitCounter {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: .any)
        let listener = try NWListener(using: parameters)
        let port: UInt16 = try await withCheckedThrowingContinuation { continuation in
            let lock = NSLock()
            var pending: CheckedContinuation<UInt16, Error>? = continuation
            func resume(_ result: Result<UInt16, Error>) {
                lock.withLock {
                    pending?.resume(with: result)
                    pending = nil
                }
            }
            listener.stateUpdateHandler = { state in
                switch state {
                case .ready: resume(.success(listener.port?.rawValue ?? 0))
                case let .failed(error): resume(.failure(error))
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

    /// Returns once a connection has come in (at once if one already has).
    func firstHit() async {
        await withCheckedContinuation { continuation in
            let now = lock.withLock { () -> Bool in
                if connections > 0 { return true }
                waiters.append(continuation)
                return false
            }
            if now { continuation.resume() }
        }
    }

    private func accept(_ connection: NWConnection) {
        let woken = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            connections += 1
            accepted.append(connection)
            defer { waiters = [] }
            return waiters
        }
        woken.forEach { $0.resume() }
        connection.start(queue: queue)
        let reply = Data("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".utf8)
        connection.receive(minimumIncompleteLength: 1, maximumLength: 8192) { _, _, _, _ in
            connection.send(content: reply, completion: .contentProcessed { _ in connection.cancel() })
        }
    }

    /// A preconnect sends nothing, so its connection ends only here.
    func stop() {
        listener.cancel()
        lock.withLock { accepted }.forEach { $0.cancel() }
    }
}
