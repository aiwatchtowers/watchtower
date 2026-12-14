import AppKit
import os
import SwiftUI
import WatchtowerChatText
import WatchtowerCore
import WebKit

private let welcomeTourLog = Logger(subsystem: Constants.bundleID, category: "welcome-tour")

/// The welcome tour's bundled page (`WelcomeTourWeb/index.html`) in a locked
/// down `WKWebView`, after `SandboxedHTMLView`'s rules: a non-persistent data
/// store; a content rule list blocking every `http(s)` and `ws(s)` load,
/// compiled before the first load (when it cannot be compiled nothing loads
/// and `onMessage(.error)` fires); file access to the `WelcomeTourWeb`
/// folder only; WebRTC, DNS prefetch and link preconnect off
/// (`SandboxedHTMLView.lockDown`, `HTMLPreviewPolicy.removeWebRTC`,
/// `WebKitLinkPreconnect`); every navigation but the page itself cancelled;
/// a UI delegate that opens no window, grants no camera or microphone and
/// picks no file; and one message handler, `tour`, whose messages
/// (`WelcomeTourMessage`) reach `onMessage`.
///
/// `data` is read once, when the view is made. `mode` goes to the page
/// through `WT.setMode`, except a mode the page reported itself. Once the
/// page is ready the web view takes the keyboard through `keyboard`, so Esc
/// and the arrow keys reach the page without a click. While not
/// `interactive` (hidden, before ready) the page takes no click, scroll,
/// mouse movement, cursor change or keyboard (`WelcomeTourPageWebView`);
/// its `ready` makes it interactive before it takes the keyboard.
struct WelcomeTourWebView: NSViewRepresentable {
    let data: WelcomeTourInjected
    let mode: WelcomeTourMode
    var keyboard: WelcomeTourKeyboard?
    var interactive = true
    let onMessage: @MainActor (WelcomeTourMessage) -> Void

    /// The message handler's name, the page's `window.webkit.messageHandlers.tour`.
    static let handlerName = "tour"

    func makeCoordinator() -> Coordinator {
        Coordinator(data: data, mode: mode, onMessage: onMessage)
    }

    func makeNSView(context: Context) -> WelcomeTourPageWebView {
        let coordinator = context.coordinator
        let webView = Self.makeWebView(coordinator: coordinator)
        webView.inert = !interactive
        coordinator.keyboard = keyboard
        coordinator.startTask = Task { await coordinator.start(rules: WelcomeTourRules.list) }
        return webView
    }

    func updateNSView(_ webView: WelcomeTourPageWebView, context: Context) {
        webView.inert = !interactive
        context.coordinator.onMessage = onMessage
        context.coordinator.keyboard = keyboard
        context.coordinator.update(mode: mode)
    }

    static func dismantleNSView(_ webView: WelcomeTourPageWebView, coordinator: Coordinator) {
        coordinator.startTask?.cancel()
        webView.stopLoading()
        webView.configuration.userContentController.removeScriptMessageHandler(forName: handlerName)
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
    }

    /// Test seam: a web view with this view's whole configuration, its page
    /// loading. `blockingRules: false` leaves the rule list out — for the
    /// control test only, which proves its listener can see a load.
    func makeConfiguredWebView(blockingRules: Bool = true) async throws -> WKWebView {
        let coordinator = makeCoordinator()
        let webView = Self.makeWebView(coordinator: coordinator)
        let rules: (@MainActor () async throws -> WKContentRuleList)? = blockingRules ? WelcomeTourRules.list : nil
        try await coordinator.load(rules: rules)
        return webView
    }

    /// A web view with the whole configuration but the rule list (`load`
    /// installs it), driven by `coordinator`; nothing is loaded yet.
    static func makeWebView(coordinator: Coordinator) -> WelcomeTourPageWebView {
        let config = WKWebViewConfiguration()
        if let failure = SandboxedHTMLView.lockDown(config.preferences) {
            welcomeTourLog.error("WebRTC stays on in the preferences (\(failure, privacy: .public)); the page script removes it")
        }
        config.websiteDataStore = .nonPersistent()
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        config.defaultWebpagePreferences.allowsContentJavaScript = true
        if let failure = WebKitLinkPreconnect.disable(in: config.preferences) {
            // The tour has no outside links and every http(s) load is blocked,
            // so a preconnect could only name a host the page itself wrote.
            welcomeTourLog.error("Link preconnect stays on (\(failure, privacy: .public))")
        }
        config.userContentController.addUserScript(
            WKUserScript(source: HTMLPreviewPolicy.removeWebRTC, injectionTime: .atDocumentStart, forMainFrameOnly: false)
        )
        config.userContentController.add(coordinator, name: handlerName)
        let webView = WelcomeTourPageWebView(frame: .zero, configuration: config)
        webView.allowsLinkPreview = false
        webView.navigationDelegate = coordinator
        webView.uiDelegate = coordinator
        coordinator.webView = webView
        return webView
    }

    @MainActor
    final class Coordinator: NSObject, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler {
        weak var webView: WKWebView?
        var onMessage: @MainActor (WelcomeTourMessage) -> Void
        var keyboard: WelcomeTourKeyboard?
        var startTask: Task<Void, Never>?
        private let data: WelcomeTourInjected
        /// The mode the app asks for.
        private var requested: WelcomeTourMode
        /// The mode the page shows, as far as the app knows: what it last
        /// reported or was set to; nil until it is ready.
        private var shown: WelcomeTourMode?
        /// The page file; the only navigation allowed.
        private var page: URL?

        init(data: WelcomeTourInjected, mode: WelcomeTourMode, onMessage: @escaping @MainActor (WelcomeTourMessage) -> Void) {
            self.data = data
            requested = mode
            self.onMessage = onMessage
        }

        /// `load`, reporting a failure through `onMessage(.error)`.
        func start(rules: @escaping @MainActor () async throws -> WKContentRuleList) async {
            do {
                try await load(rules: rules)
            } catch is CancellationError {
                return
            } catch {
                welcomeTourLog.error("Welcome tour did not load: \(error.localizedDescription, privacy: .public)")
                onMessage(.error("The tour could not be prepared: \(error.localizedDescription)"))
            }
        }

        /// Installs the rule list (`rules`; nil only for the control test),
        /// then the data script, then loads the page. Throws — with nothing
        /// loaded — when the rules do not compile, the data does not encode
        /// or the page is not in the app bundle.
        func load(rules: (@MainActor () async throws -> WKContentRuleList)?) async throws {
            let compiled = try await rules?()
            try Task.checkCancellation()
            guard let webView else { throw LoadError.viewGone }
            guard let folder = AppBundle.resources.url(forResource: "WelcomeTourWeb", withExtension: nil) else {
                throw LoadError.pageMissing
            }
            let script = try data.documentStartScript()
            let controller = webView.configuration.userContentController
            if let compiled { controller.add(compiled) }
            controller.addUserScript(WKUserScript(source: script, injectionTime: .atDocumentStart, forMainFrameOnly: true))
            let index = folder.appendingPathComponent("index.html")
            page = index
            webView.loadFileURL(index, allowingReadAccessTo: folder)
        }

        enum LoadError: LocalizedError {
            case viewGone, pageMissing

            var errorDescription: String? {
                switch self {
                case .viewGone: "its view is gone."
                case .pageMissing: "the tour page is not in the app."
                }
            }
        }

        /// Asks the page for `mode` unless it shows it already; before the
        /// page is ready, it is applied on `ready`.
        func update(mode: WelcomeTourMode) {
            requested = mode
            guard let shown, shown != mode else { return }
            setPageMode(mode)
        }

        private func setPageMode(_ mode: WelcomeTourMode) {
            shown = mode
            guard let webView else { return }
            Task { @MainActor [weak self] in
                do {
                    _ = try await webView.callAsyncJavaScript(
                        "WT.setMode(mode)", arguments: ["mode": mode.rawValue], in: nil, contentWorld: .page
                    )
                } catch {
                    welcomeTourLog.error("Welcome tour mode did not apply: \(error.localizedDescription, privacy: .public)")
                    self?.onMessage(.error("The tour could not switch to \(mode.rawValue): \(error.localizedDescription)"))
                }
            }
        }

        // MARK: WKScriptMessageHandler

        func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
            guard message.frameInfo.isMainFrame, let parsed = WelcomeTourMessage.parse(message.body) else {
                welcomeTourLog.error("Welcome tour posted a message the app does not take")
                return
            }
            if case .ready = parsed, let hold = Self.readyHold {
                Task { @MainActor [weak self] in
                    await hold()
                    self?.deliver(parsed)
                }
                return
            }
            deliver(parsed)
        }

        /// Test seam, nil in the app: awaited before the page's `ready` is
        /// acted on, so a test can look at the screen while the page is
        /// loaded but has not yet answered.
        static var readyHold: (@MainActor () async -> Void)?

        private func deliver(_ parsed: WelcomeTourMessage) {
            switch parsed {
            case .ready:
                shown = .explore
                if requested != .explore { setPageMode(requested) }
                // Interactive before the take: an inert page refuses the
                // keyboard. The screen's next update agrees (phase ready).
                (webView as? WelcomeTourPageWebView)?.inert = false
                if let webView, let window = webView.window { keyboard?.take(in: window, for: webView) }
            case let .mode(mode):
                shown = mode
            case let .error(text):
                welcomeTourLog.error("Welcome tour page reported an error: \(text, privacy: .public)")
            default:
                break
            }
            onMessage(parsed)
        }

        // MARK: WKNavigationDelegate

        func webView(
            _ webView: WKWebView,
            decidePolicyFor navigationAction: WKNavigationAction,
            decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void
        ) {
            decisionHandler(Self.allows(navigationAction.request.url, isMainFrame: navigationAction.targetFrame?.isMainFrame ?? true,
                                        page: page) ? .allow : .cancel)
        }

        /// Only the page itself (any fragment) in the main frame.
        static func allows(_ url: URL?, isMainFrame: Bool, page: URL?) -> Bool {
            guard isMainFrame, let url, let page, url.isFileURL else { return false }
            var bare = URLComponents(url: url, resolvingAgainstBaseURL: false)
            bare?.fragment = nil
            return bare?.url?.standardizedFileURL == page.standardizedFileURL
        }

        func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
            welcomeTourLog.error("Welcome tour web content process ended")
            shown = nil
            onMessage(.error("web content process terminated"))
        }

        // MARK: WKUIDelegate — nothing leaves the view

        func webView(
            _ webView: WKWebView,
            createWebViewWith configuration: WKWebViewConfiguration,
            for navigationAction: WKNavigationAction,
            windowFeatures: WKWindowFeatures
        ) -> WKWebView? {
            nil
        }

        func webView(
            _ webView: WKWebView,
            requestMediaCapturePermissionFor origin: WKSecurityOrigin,
            initiatedByFrame frame: WKFrameInfo,
            type: WKMediaCaptureType,
            decisionHandler: @escaping @MainActor @Sendable (WKPermissionDecision) -> Void
        ) {
            decisionHandler(.deny)
        }

        func webView(
            _ webView: WKWebView,
            runOpenPanelWith parameters: WKOpenPanelParameters,
            initiatedByFrame frame: WKFrameInfo,
            completionHandler: @escaping @MainActor @Sendable ([URL]?) -> Void
        ) {
            completionHandler(nil)
        }
    }
}

/// The tour's web view, which can go inert: hidden under the slow fallback
/// the page still loads, but SwiftUI's opacity and hit-testing do not stop
/// WebKit's own tracking areas, so mouse movement would still reach the
/// page (hover states, cursor changes) through the fallback, nor keep Tab
/// from landing in it.
final class WelcomeTourPageWebView: WKWebView {
    /// No click, scroll, mouse movement, cursor update or keyboard reaches
    /// the page; it is out of the key-view loop.
    var inert = false

    override var acceptsFirstResponder: Bool {
        inert ? false : super.acceptsFirstResponder
    }

    override var canBecomeKeyView: Bool {
        inert ? false : super.canBecomeKeyView
    }

    override func becomeFirstResponder() -> Bool {
        inert ? false : super.becomeFirstResponder()
    }

    override func hitTest(_ point: NSPoint) -> NSView? {
        inert ? nil : super.hitTest(point)
    }

    override func mouseMoved(with event: NSEvent) {
        if !inert { super.mouseMoved(with: event) }
    }

    override func mouseEntered(with event: NSEvent) {
        if !inert { super.mouseEntered(with: event) }
    }

    override func mouseExited(with event: NSEvent) {
        if !inert { super.mouseExited(with: event) }
    }

    override func cursorUpdate(with event: NSEvent) {
        if !inert { super.cursorUpdate(with: event) }
    }
}

/// The tour's content rule list: every `http(s)` and `ws(s)` load blocked.
/// Compiled once per launch — one compile in flight — into WebKit's default
/// store; a failed compile is tried again by the next view.
@MainActor
enum WelcomeTourRules {
    private static var compiled: Task<WKContentRuleList, Error>?
    static let identifier = "watchtower.welcome-tour.v1"

    /// Content-rule regexes have no `|`: one rule per scheme family.
    static let rules = """
    [{"trigger":{"url-filter":"^https?:"},"action":{"type":"block"}},\
    {"trigger":{"url-filter":"^wss?:"},"action":{"type":"block"}}]
    """

    struct Unavailable: LocalizedError {
        var errorDescription: String? { "WebKit's content rule store is unavailable." }
    }

    static func list() async throws -> WKContentRuleList {
        if let compiled { return try await compiled.value }
        let task = Task { @MainActor () throws -> WKContentRuleList in
            guard let store = WKContentRuleListStore.default(),
                  let list = try await store.compileContentRuleList(forIdentifier: identifier, encodedContentRuleList: rules)
            else { throw Unavailable() }
            return list
        }
        compiled = task
        do {
            return try await task.value
        } catch {
            compiled = nil
            throw error
        }
    }
}
