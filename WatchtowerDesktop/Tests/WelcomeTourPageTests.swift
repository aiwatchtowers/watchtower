import AppKit
import WebKit
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// The bundled welcome tour page (`WelcomeTourWeb/index.html`) against its
/// contract with the app: data comes in as `window.WT_DATA` set by a
/// document-start script, and the page talks back through the `tour`
/// message handler (`ready`, `open`, `close`, `error`). A bare `WKWebView`
/// hosts it in a window that is never ordered in.
@MainActor
final class WelcomeTourPageTests: XCTestCase {
    private static let hiddenReason = "Turned off by your organization."

    private var window: NSWindow?

    override func tearDown() async throws {
        window?.contentView = nil
        window = nil
    }

    /// How long a test waits for the page to answer. Far past the product's
    /// 10 s ready deadline (`WelcomeTourModel`'s tests pin that): the suite
    /// runs under load at the gate, where a cold WebKit start can take
    /// longer, and only a missing answer should fail here.
    private static let pageWait: TimeInterval = 20

    func testPagePostsReadyFirst() async throws {
        let (_, recorder) = try makePage()
        let first = recorder.expectation { _ in true }
        await fulfillment(of: [first], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.first, ["type": "ready"])
    }

    func testOpenMessageForAModule() async throws {
        let (webView, recorder) = try await readyPage()
        let opened = recorder.expectation { $0["type"] == "open" }
        try await run(webView, "WT_test.click('inbox')")
        await fulfillment(of: [opened], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.last, ["type": "open", "module": "inbox"])
    }

    func testHiddenModuleIsDimmedAndPostsNothing() async throws {
        let (webView, recorder) = try await readyPage(hidden: [("automations", Self.hiddenReason)])
        let dimmed = try await webView.evaluateJavaScript(
            "document.querySelector('#map .node[data-id=\"automations\"]').classList.contains('off')"
        ) as? Bool
        XCTAssertEqual(dimmed, true, "a hidden module stays on the map, dimmed")
        let visible = try await webView.evaluateJavaScript(
            "document.querySelector('#map .node[data-id=\"inbox\"]').classList.contains('off')"
        ) as? Bool
        XCTAssertEqual(visible, false)

        let count = recorder.messages.count
        let anything = recorder.expectation { _ in true }
        anything.isInverted = true
        try await run(webView, "WT_test.click('automations')")
        await fulfillment(of: [anything], timeout: 0.5)
        XCTAssertEqual(recorder.messages.count, count, "\(recorder.messages)")
    }

    func testHiddenModuleInspectorSaysWhy() async throws {
        let (webView, _) = try await readyPage(hidden: [("automations", Self.hiddenReason)])
        try await run(webView, "WT_test.click('automations')")
        let side = try await webView.evaluateJavaScript("document.getElementById('side').textContent") as? String
        XCTAssertTrue(side?.contains(Self.hiddenReason) == true, side ?? "nil")
        XCTAssertTrue(side?.contains("Automations") == true, "the inspector shows the module: \(side ?? "nil")")
        let openButtons = try await webView.evaluateJavaScript("document.querySelectorAll('[data-act=open]').length") as? Int
        XCTAssertEqual(openButtons, 0, "no Open for a hidden module")

        // Control: a visible module's inspector has its Open button.
        try await run(webView, "document.querySelector('#map .node[data-id=\"inbox\"]').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        let controlButtons = try await webView.evaluateJavaScript("document.querySelectorAll('[data-act=open]').length") as? Int
        XCTAssertEqual(controlButtons, 1)
    }

    func testEscapePostsClose() async throws {
        let (webView, recorder) = try await readyPage()
        let closed = recorder.expectation { $0["type"] == "close" }
        try await run(webView, "document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))")
        await fulfillment(of: [closed], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.last, ["type": "close"])
    }

    func testInPageStartPostsClose() async throws {
        let (webView, recorder) = try await readyPage()
        let closed = recorder.expectation { $0["type"] == "close" }
        // The home inspector carries its own Start using Watchtower.
        try await run(webView, "document.querySelector('#side [data-start]').click()")
        await fulfillment(of: [closed], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.last, ["type": "close"])
    }

    func testEveryModuleIsAnAccessibleButton() async throws {
        let (webView, _) = try await readyPage()
        let catalog = try WelcomeTourData.load(from: Self.folder().appendingPathComponent("data")).modules.map(\.id)
        // Home and the iPhone have no node of their own: the stories fly to
        // the centre mark for them. Every other catalog module is a node, and
        // the page's own zone lists must not drift from the catalog.
        let atTheCentre: Set = ["home", "iphone"]
        let nodes = try await webView.evaluateJavaScript("""
        [...document.querySelectorAll('#map .node')].map(n => n.dataset.id).filter(id => id !== 'center')
        """) as? [String] ?? []
        XCTAssertEqual(nodes.count, Set(nodes).count, "one node per module")
        XCTAssertEqual(Set(nodes), Set(catalog).subtracting(atTheCentre))
        // Each one is a button: focusable and labelled.
        let bare = try await webView.evaluateJavaScript("""
        [...document.querySelectorAll('#map .node')].filter(n => n.getAttribute('role') !== 'button'
          || n.getAttribute('tabindex') !== '0' || !n.getAttribute('aria-label')).map(n => n.dataset.id).join()
        """) as? String
        XCTAssertEqual(bare, "")
        // Return on a focused module opens its view.
        try await run(webView, """
        (() => { const n = document.querySelector('#map .node[data-id="tracks"]'); n.focus();
          n.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true})); })()
        """)
        let title = try await webView.evaluateJavaScript("document.querySelector('#side h2').textContent") as? String
        XCTAssertEqual(title, "Tracks")
    }

    func testEachModeRenders() async throws {
        let (webView, recorder) = try await readyPage()
        let tour = try WelcomeTourData.load(from: Self.folder().appendingPathComponent("data"))
        let error = recorder.expectation { $0["type"] == "error" }
        error.isInverted = true

        try await run(webView, "WT.setMode('where')")
        let chapters = try await webView.evaluateJavaScript("document.querySelectorAll('#side .wch').length") as? Int
        XCTAssertEqual(chapters, tour.whereItRuns.chapters.count)
        try await run(webView, "WT.setMode('flows')")
        let cards = try await webView.evaluateJavaScript("document.querySelectorAll('#side .card[data-f]').length") as? Int
        XCTAssertEqual(cards, tour.stories.count)
        try await run(webView, "WT.setMode('explore')")
        let home = try await webView.evaluateJavaScript("document.querySelectorAll('#side .zone').length") as? Int
        XCTAssertEqual(home, 3)

        await fulfillment(of: [error], timeout: 0.5)
        XCTAssertFalse(recorder.messages.contains { $0["type"] == "error" }, "\(recorder.messages)")
    }

    func testInPageModeSwitchPostsMode() async throws {
        let (webView, recorder) = try await readyPage()
        let switched = recorder.expectation { $0["type"] == "mode" }
        // The home inspector's "See it work together →".
        try await run(webView, "document.getElementById('goFlows').click()")
        await fulfillment(of: [switched], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.last, ["type": "mode", "mode": "flows"])

        // A module picked from a story's map goes back to Explore.
        let back = recorder.expectation { $0["type"] == "mode" }
        try await run(webView, "document.querySelector('#map .node[data-id=\"inbox\"]').dispatchEvent(new MouseEvent('click', {bubbles: true}))")
        await fulfillment(of: [back], timeout: Self.pageWait)
        XCTAssertEqual(recorder.messages.last, ["type": "mode", "mode": "explore"])
    }

    func testSetModeDoesNotEcho() async throws {
        let (webView, recorder) = try await readyPage()
        let echo = recorder.expectation { $0["type"] == "mode" }
        echo.isInverted = true
        try await run(webView, "WT.setMode('where')")
        try await run(webView, "WT.setMode('flows')")
        await fulfillment(of: [echo], timeout: 0.5)
        XCTAssertFalse(recorder.messages.contains { $0["type"] == "mode" }, "\(recorder.messages)")
    }

    // MARK: - Hosting

    private static func folder() throws -> URL {
        try XCTUnwrap(AppBundle.resources.url(forResource: "WelcomeTourWeb", withExtension: nil), "WelcomeTourWeb is a bundled resource")
    }

    /// `window.WT_DATA` from the bundled data files, as the app builds it.
    private static func dataScript(hidden: [(id: String, reason: String)]) throws -> String {
        let data = try folder().appendingPathComponent("data")
        func file(_ name: String) throws -> String {
            try String(contentsOf: data.appendingPathComponent(name), encoding: .utf8)
        }
        let hiddenRows = hidden.map { ["id": $0.id, "reason": $0.reason] }
        let hiddenJSON = try XCTUnwrap(String(data: JSONSerialization.data(withJSONObject: hiddenRows), encoding: .utf8))
        return "window.WT_DATA = {catalog: \(try file("catalog.json")), io: \(try file("module-io.json")), "
            + "stories: \(try file("stories.json")), where: \(try file("where.json")), hidden: \(hiddenJSON)};"
    }

    private func makePage(hidden: [(id: String, reason: String)] = []) throws -> (WKWebView, MessageRecorder) {
        let recorder = MessageRecorder()
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.userContentController.add(recorder, name: "tour")
        config.userContentController.addUserScript(WKUserScript(
            source: try Self.dataScript(hidden: hidden), injectionTime: .atDocumentStart, forMainFrameOnly: true
        ))
        let frame = NSRect(x: 0, y: 0, width: 1500, height: 900)
        let webView = WKWebView(frame: frame, configuration: config)
        // A window that is never ordered in gives the page a size to lay out at.
        let window = NSWindow(contentRect: frame, styleMask: .borderless, backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = webView
        self.window = window
        let folder = try Self.folder()
        webView.loadFileURL(folder.appendingPathComponent("index.html"), allowingReadAccessTo: folder)
        return (webView, recorder)
    }

    private func readyPage(hidden: [(id: String, reason: String)] = []) async throws -> (WKWebView, MessageRecorder) {
        let (webView, recorder) = try makePage(hidden: hidden)
        let ready = recorder.expectation { $0["type"] == "ready" }
        await fulfillment(of: [ready], timeout: Self.pageWait)
        return (webView, recorder)
    }

    /// Runs a statement; the trailing value keeps WebKit from returning an
    /// unsupported `undefined`.
    private func run(_ webView: WKWebView, _ script: String) async throws {
        _ = try await webView.evaluateJavaScript("\(script); 0")
    }
}

/// Records every message the page posts to `tour`, flattened to strings.
@MainActor
private final class MessageRecorder: NSObject, WKScriptMessageHandler {
    private(set) var messages: [[String: String]] = []
    private var waiters: [(match: ([String: String]) -> Bool, expectation: XCTestExpectation)] = []

    /// Fulfilled by the next message (from now on) that matches.
    func expectation(_ match: @escaping ([String: String]) -> Bool) -> XCTestExpectation {
        let expectation = XCTestExpectation(description: "a matching message from the tour page")
        waiters.append((match, expectation))
        return expectation
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        let body = (message.body as? [String: Any] ?? [:]).mapValues { "\($0)" }
        messages.append(body)
        for waiter in waiters where waiter.match(body) {
            waiter.expectation.fulfill()
        }
        waiters.removeAll { $0.match(body) }
    }
}
