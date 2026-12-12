import AppKit
import Network
import WatchtowerCore
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// The welcome tour's locked-down web view: no network load leaves it (a
/// loopback listener counts what reaches it, with a control run without the
/// rule list proving the test can see a load), a dead web content process
/// is reported, and the mode the app asks for reaches the page without
/// echoing a mode the page reported itself. Each web view sits in a window
/// that is never ordered in.
@MainActor
final class WelcomeTourWebViewTests: XCTestCase {
    private var server: PingServer!
    private var window: NSWindow?

    override func setUp() async throws {
        server = try await PingServer.start()
    }

    override func tearDown() async throws {
        server?.stop()
        server = nil
        window?.contentView = nil
        window = nil
    }

    func testControlWithoutRulesReachesTheServer() async throws {
        let (webView, _) = try await readyTour(blockingRules: false)
        let reached = server.expectRequest()
        try await run(webView, "new Image().src = '\(server.base)/ping.png'")
        await fulfillment(of: [reached], timeout: 5)
        XCTAssertEqual(server.requests, 1, "control: without the rule list the page reaches the listener")
    }

    func testNetworkLoadIsBlocked() async throws {
        let (webView, recorder) = try await readyTour(blockingRules: true)
        XCTAssertEqual(recorder.messages.first, .ready, "the page still runs under the rule list")
        let reached = server.expectRequest()
        reached.isInverted = true
        try await run(webView, """
        new Image().src = '\(server.base)/ping.png';
        fetch('\(server.base)/ping.png').catch(() => {});
        try { new WebSocket('ws://\(server.hostPort)/ping.png'); } catch (e) {}
        """)
        await fulfillment(of: [reached], timeout: 1)
        XCTAssertEqual(server.requests, 0, "no image, fetch or WebSocket reached the listener")
    }

    func testProcessTerminationReportsError() async throws {
        let (webView, recorder) = try await readyTour()
        let delegate = try XCTUnwrap(webView.navigationDelegate)
        delegate.webViewWebContentProcessDidTerminate?(webView)
        XCTAssertEqual(recorder.messages.last, .error("web content process terminated"))
    }

    func testModeChangeCallsSetMode() async throws {
        let (webView, recorder) = try await readyTour()
        let coordinator = try XCTUnwrap(webView.navigationDelegate as? WelcomeTourWebView.Coordinator)
        try await run(webView, "window.calls = []; const original = WT.setMode; WT.setMode = m => { calls.push(m); original(m); }")

        coordinator.update(mode: .flows)
        try await until(webView, "calls.join()", equals: "flows")
        let cards = try await webView.evaluateJavaScript("document.querySelectorAll('#side .card[data-f]').length") as? Int
        XCTAssertGreaterThan(cards ?? 0, 0, "the page shows the stories")

        // The page goes back to Explore itself (a module picked from the
        // story list); the parent's state follows and the view does not
        // send that mode back to the page.
        let switched = recorder.expectation { $0 == .mode(.explore) }
        try await run(webView, "document.querySelector('#map .node[data-id=\"inbox\"]').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        await fulfillment(of: [switched], timeout: 3)
        coordinator.update(mode: .explore)
        coordinator.update(mode: .whereItRuns)
        try await until(webView, "calls.join()", equals: "flows,where")
    }

    func testInitialModeIsAppliedOnReady() async throws {
        let (webView, _) = try await readyTour(mode: .whereItRuns)
        try await until(webView, "String(document.querySelectorAll('#side .wch').length > 0)", equals: "true")
    }

    func testRulesThatDoNotCompileLoadNothing() async throws {
        struct Broken: Error {}
        let recorder = Recorder()
        let view = WelcomeTourWebView(data: try Self.data(), mode: .explore, onMessage: recorder.record)
        let coordinator = view.makeCoordinator()
        let webView = WelcomeTourWebView.makeWebView(coordinator: coordinator)
        await coordinator.start { throw Broken() }
        XCTAssertNil(webView.url, "nothing loads without the rule list")
        guard case .error = recorder.messages.last else {
            return XCTFail("a rules failure is reported: \(recorder.messages)")
        }
    }

    func testNavigationAwayIsCancelled() async throws {
        let (webView, _) = try await readyTour()
        let page = try XCTUnwrap(webView.url)
        try await run(webView, "location.href = 'about:blank'")
        let settle = XCTestExpectation(description: "settle")
        settle.isInverted = true
        await fulfillment(of: [settle], timeout: 0.5)
        XCTAssertEqual(webView.url, page)
        let side = try await webView.evaluateJavaScript("document.getElementById('side') !== null") as? Bool
        XCTAssertEqual(side, true, "the tour is still shown")
    }

    // MARK: - Hosting

    private static func data() throws -> WelcomeTourInjected {
        let folder = try XCTUnwrap(AppBundle.resources.url(forResource: "WelcomeTourWeb", withExtension: nil))
        let bundle = try WelcomeTourData.load(from: folder.appendingPathComponent("data"))
        return WelcomeTourInjected(bundle: bundle, hidden: [])
    }

    private func readyTour(
        blockingRules: Bool = true, mode: WelcomeTourMode = .explore
    ) async throws -> (WKWebView, Recorder) {
        let recorder = Recorder()
        let ready = recorder.expectation { $0 == .ready }
        let view = WelcomeTourWebView(data: try Self.data(), mode: mode, onMessage: recorder.record)
        let webView = try await view.makeConfiguredWebView(blockingRules: blockingRules)
        let frame = NSRect(x: 0, y: 0, width: 1500, height: 900)
        webView.frame = frame
        // A window that is never ordered in gives the page a size to lay out at.
        let window = NSWindow(contentRect: frame, styleMask: .borderless, backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = webView
        self.window = window
        await fulfillment(of: [ready], timeout: 5)
        return (webView, recorder)
    }

    /// Runs a statement; the trailing value keeps WebKit from returning an
    /// unsupported `undefined`.
    private func run(_ webView: WKWebView, _ script: String) async throws {
        _ = try await webView.evaluateJavaScript("\(script); 0")
    }

    /// Waits (at most 5 s) until `expression` reads `expected` as a string.
    private func until(_ webView: WKWebView, _ expression: String, equals expected: String) async throws {
        let deadline = Date().addingTimeInterval(5)
        var last: String?
        while Date() < deadline {
            last = try await webView.evaluateJavaScript("String(\(expression))") as? String
            if last == expected { return }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTFail("\(expression) read \(last ?? "nil"), not \(expected)")
    }
}

/// Every message the view reports, in order.
@MainActor
private final class Recorder {
    private(set) var messages: [WelcomeTourMessage] = []
    private var waiters: [(match: (WelcomeTourMessage) -> Bool, expectation: XCTestExpectation)] = []

    func record(_ message: WelcomeTourMessage) {
        messages.append(message)
        for waiter in waiters where waiter.match(message) {
            waiter.expectation.fulfill()
        }
        waiters.removeAll { $0.match(message) }
    }

    /// Fulfilled by the next message (from now on) that matches.
    func expectation(_ match: @escaping (WelcomeTourMessage) -> Bool) -> XCTestExpectation {
        let expectation = XCTestExpectation(description: "a matching message from the tour")
        waiters.append((match, expectation))
        return expectation
    }
}

/// A loopback HTTP listener on an ephemeral port that counts the requests
/// reaching it and answers each with an empty 204.
private final class PingServer: @unchecked Sendable {
    private let listener: NWListener
    private let queue = DispatchQueue(label: "test.welcome-tour.ping")
    private let lock = NSLock()
    private var count = 0
    private var waiter: XCTestExpectation?
    let port: UInt16

    var requests: Int { lock.withLock { count } }
    var hostPort: String { "127.0.0.1:\(port)" }
    var base: String { "http://\(hostPort)" }

    private init(listener: NWListener, port: UInt16) {
        self.listener = listener
        self.port = port
    }

    static func start() async throws -> PingServer {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: .any)
        let listener = try NWListener(using: parameters)
        let port: UInt16 = try await withCheckedThrowingContinuation { continuation in
            let once = ResumeOnce(continuation)
            listener.stateUpdateHandler = { state in
                switch state {
                case .ready: once.resume(.success(listener.port?.rawValue ?? 0))
                case let .failed(error): once.resume(.failure(error))
                case .cancelled: once.resume(.failure(CancellationError()))
                default: break
                }
            }
            listener.newConnectionHandler = { $0.cancel() }
            listener.start(queue: .global())
        }
        let server = PingServer(listener: listener, port: port)
        listener.newConnectionHandler = { [server] connection in server.accept(connection) }
        return server
    }

    /// Fulfilled by the next request.
    func expectRequest() -> XCTestExpectation {
        let expectation = XCTestExpectation(description: "a request reaches the listener")
        lock.withLock { waiter = expectation }
        return expectation
    }

    private func accept(_ connection: NWConnection) {
        connection.start(queue: queue)
        let reply = Data("HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n".utf8)
        connection.receive(minimumIncompleteLength: 1, maximumLength: 8192) { [self] data, _, _, _ in
            if let data, String(bytes: data, encoding: .utf8)?.hasPrefix("GET ") == true {
                let waiting = lock.withLock { () -> XCTestExpectation? in
                    count += 1
                    defer { waiter = nil }
                    return waiter
                }
                waiting?.fulfill()
            }
            connection.send(content: reply, completion: .contentProcessed { _ in connection.cancel() })
        }
    }

    func stop() { listener.cancel() }
}

private final class ResumeOnce: @unchecked Sendable {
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
