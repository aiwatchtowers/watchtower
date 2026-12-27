import AppKit
@testable import WatchtowerDesktop
import WebKit
import XCTest

/// The bundled editor page (`CodeEditorWeb/index.html` with its own scripts
/// and policy) in a window that is never ordered in, with a small stand-in
/// for Monaco: the Monaco build is fetched, so CI's Swift tests run without
/// it. `scripts/editor-bridge-check.swift` checks the same page with the real one.
@MainActor
final class CodeEditorStubPage: NSObject {
    /// Every message the page posted, in order.
    private(set) var messages: [[String: Any]] = []
    private var webView = WKWebView()
    private let window = KeyWindow(
        contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: .borderless, backing: .buffered, defer: true
    )
    private var waiters: [(type: String, expectation: XCTestExpectation)] = []
    private var markers = 0

    /// What the page reported about its focus, in order.
    var editable: [Bool] { messages.filter { $0["type"] as? String == "editable" }.compactMap { $0["on"] as? Bool } }
    var errors: [String] { messages.filter { $0["type"] as? String == "error" }.compactMap { $0["message"] as? String } }

    static let file = "{ id: 'a', path: 'main.go', text: 'package main', rev: 0 }"

    /// Loads the page, gives its web view the keyboard and runs `script`.
    func load(then script: String) async throws {
        let config = WKWebViewConfiguration()
        config.setURLSchemeHandler(StubbedMonacoFiles(), forURLScheme: CodeEditorSchemeHandler.scheme)
        config.userContentController.add(WeakMessageHandler(self), name: "wt")
        webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 400, height: 300), configuration: config)
        window.isReleasedWhenClosed = false
        window.contentView = webView
        let ready = expectation("ready")
        webView.load(URLRequest(url: CodeEditorSchemeHandler.pageURL))
        await arrival(of: ready, timeout: 10)
        try await pageSees("focus") { XCTAssertTrue(window.makeFirstResponder(webView)) }
        try await run(script)
        XCTAssertEqual(errors, [])
    }

    func close() {
        window.contentView = nil
        window.close()
    }

    /// Runs `script`, then waits for a message posted after it, so each one it caused has arrived.
    func run(_ script: String) async throws {
        markers += 1
        let marker = "marker\(markers)"
        let seen = expectation(marker)
        // The trailing value: WebKit cannot return `undefined`.
        _ = try await webView.evaluateJavaScript("\(script); post({ type: '\(marker)' }); 0")
        await arrival(of: seen)
    }

    /// Another view of the window takes the keyboard; returns once the page has seen it.
    func loseTheKeyboard() async throws {
        try await pageSees("blur") { window.makeFirstResponder(nil) }
    }

    /// Runs `change`, then waits for the window event (`focus` or `blur`) it causes in the page.
    private func pageSees(_ event: String, after change: () -> Void) async throws {
        try await run("window.addEventListener('\(event)', function () { post({ type: 'page-\(event)' }); }, { once: true })")
        let seen = expectation("page-\(event)")
        change()
        await arrival(of: seen)
    }

    private func arrival(of expectation: XCTestExpectation, timeout: TimeInterval = 5) async {
        let result = await XCTWaiter().fulfillment(of: [expectation], timeout: timeout)
        XCTAssertEqual(result, .completed, expectation.expectationDescription)
    }

    private func expectation(_ type: String) -> XCTestExpectation {
        let expectation = XCTestExpectation(description: "the page posts \(type)")
        waiters.append((type, expectation))
        return expectation
    }
}

/// Says it is the key window: macOS 27 gives a page the focus only in one,
/// and a window that is never ordered in cannot become it.
private final class KeyWindow: NSWindow {
    override var isKeyWindow: Bool { true }
}

extension CodeEditorStubPage: WKScriptMessageHandler {
    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        guard let body = message.body as? [String: Any], let type = body["type"] as? String else { return }
        messages.append(body)
        waiters.filter { $0.type == type }.forEach { $0.expectation.fulfill() }
        waiters.removeAll { $0.type == type }
    }
}

/// The bundled files, but always the stand-in for what `fetch-monaco.sh`
/// brings, so a checkout that has the real Monaco runs the same test.
private final class StubbedMonacoFiles: NSObject, WKURLSchemeHandler {
    func webView(_ webView: WKWebView, start task: any WKURLSchemeTask) {
        let path = String((task.request.url?.path ?? "").drop { $0 == "/" })
        guard let url = task.request.url, let data = data(path),
              let response = HTTPURLResponse(
                  url: url, statusCode: 200, httpVersion: "HTTP/1.1",
                  headerFields: ["Content-Type": path.hasSuffix(".html") ? "text/html" : "text/javascript"]
              ) else { return task.didFailWithError(URLError(.fileDoesNotExist)) }
        task.didReceive(response)
        task.didReceive(data)
        task.didFinish()
    }

    func webView(_ webView: WKWebView, stop task: any WKURLSchemeTask) {}

    private func data(_ path: String) -> Data? {
        if path == "vs/loader.js" { return Data(Self.monaco.utf8) }
        guard !path.hasPrefix("vs/"), !path.hasPrefix("textmate/"),
              let folder = AppBundle.resources.url(forResource: "CodeEditorWeb", withExtension: nil) else { return nil }
        return try? Data(contentsOf: folder.appendingPathComponent(path))
    }

    /// `any` answers every call with itself. The editor's own parts are its
    /// model, its options and a real text area with the class Monaco gives it.
    private static let monaco = """
    (function () {
      var any = new Proxy(function () {}, {
        get: function (target, key) {
          if (key === Symbol.toPrimitive) { return function () { return 0; }; }
          return key === "then" ? undefined : any;
        },
        apply: function () { return any; },
        construct: function () { return any; }
      });
      function over(own) {
        return new Proxy(own, { get: function (target, key) { return key in target ? target[key] : any[key]; } });
      }
      function create(node) {
        var input = document.createElement("textarea");
        input.className = "inputarea";
        node.appendChild(input);
        var model = null, options = {}, onModel = [], onOptions = [];
        return over({
          getModel: function () { return model; },
          setModel: function (next) { model = next; onModel.forEach(function (fn) { fn({}); }); },
          onDidChangeModel: function (fn) { onModel.push(fn); },
          getOption: function (name) { return options[name]; },
          updateOptions: function (changed) {
            Object.assign(options, changed);
            onOptions.forEach(function (fn) { fn({ hasChanged: function (name) { return name in changed; } }); });
          },
          onDidChangeConfiguration: function (fn) { onOptions.push(fn); },
          focus: function () { input.focus(); }
        });
      }
      window.monaco = over({
        editor: over({
          create: create,
          createModel: function (text) { return over({ __replacing: false, getValue: function () { return text; } }); },
          EditorOption: new Proxy({}, { get: function (target, key) { return key; } })
        })
      });
      window.require = function (modules, done) { done(); };
      window.require.config = function () {};
    })();
    """
}
