#if os(iOS)
import os
import SwiftUI
import WatchtowerChatText
import WebKit

/// An html artifact (mockup 3b, CHAT-05): a `WKWebView` with a non-persistent store, the content rules above
/// installed before anything loads (if they cannot be compiled the page is never shown), no script message
/// handlers, every navigation away from the page cancelled, no JavaScript in the page, no new windows, no camera or
/// microphone. No page script (#3347, ask #2819) and no link activation (`deadLinks`): WebKit preconnects to a clicked
/// link's host, whoever clicks, before the navigation is cancelled (#1203); the Mac turns that off through a private
/// `WKPreferences` switch App Store review refuses (guideline 2.5.1), and no public setting holds it (CSP, Lockdown
/// Mode and a dead proxy were tried).
public struct SandboxedArtifactWebView: UIViewRepresentable {
    /// The compiled content-rule list's name (the rules: `HTMLPreviewPolicy.contentRules(allowFiles: false)`, the
    /// Mac's chat-artifact rules — no network of any scheme).
    static let rulesIdentifier = "watchtower.chat-artifact.page.v1"
    static let unavailable = "The page could not be shown: its sandbox could not be prepared."

    /// Runs in every frame, in the app's content world (which runs with page JavaScript off): a click on a link out of
    /// the page is stopped before WebKit activates the link and preconnects to its host. In-page `#` links work.
    /// Covers HTML, SVG (the attribute and its animated value) and MathML links; an address that does not parse counts as
    /// out of the page. Attributes are read through the prototype: a form's named fields can shadow its own methods.
    static let deadLinks = """
    (() => {
      const read = Element.prototype.getAttributeNS;
      const targets = n => {
        if (!(n instanceof Element)) return [];
        if (n.localName !== "a" && n.localName !== "area" && !(n instanceof MathMLElement)) return [];
        const animated = n instanceof SVGElement ? n.href?.animVal || null : null;
        return [read.call(n, null, "href"), read.call(n, "http://www.w3.org/1999/xlink", "href"), animated]
          .filter(value => value !== null).map(value => [value || n.baseURI, n.baseURI]);
      };
      const leaves = ([target, base]) => !URL.canParse(target, base) || new URL(target, base).protocol !== "about:";
      const stop = e => { if (e.composedPath().flatMap(targets).some(leaves)) e.preventDefault(); };
      for (const type of ["click", "auxclick"]) window.addEventListener(type, stop, true);
    })();
    """

    /// The page with its declarative shadow roots left as inert templates: a click inside a closed one does not show
    /// its link to `deadLinks`. An attribute name cannot be written with character references, so the text is enough.
    /// The word in a page's visible text changes too: telling the two apart needs an HTML parser, and a miss leaks.
    static func withoutShadowRoots(_ html: String) -> String {
        html.replacingOccurrences(of: "shadowrootmode", with: "data-shadowroot", options: [.caseInsensitive, .literal])
    }

    let html: String

    public init(html: String) {
        self.html = html
    }

    public func makeCoordinator() -> Coordinator { Coordinator() }

    public func makeUIView(context: Context) -> WKWebView {
        let webView = Self.makeWebView(coordinator: context.coordinator)
        context.coordinator.show(html)
        return webView
    }

    /// The web view with the whole configuration, driven by `coordinator` (whose `show` loads a page once the rules
    /// are in); the tests build theirs here too.
    @MainActor
    static func makeWebView(coordinator: Coordinator) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        // A link click preconnects to the link's host even when the navigation is cancelled (#1203).
        config.defaultWebpagePreferences.allowsContentJavaScript = false
        config.allowsInlineMediaPlayback = false
        config.userContentController.addUserScript(
            WKUserScript(source: HTMLPreviewPolicy.removeWebRTC, injectionTime: .atDocumentStart, forMainFrameOnly: false)
        )
        config.userContentController.addUserScript(
            WKUserScript(source: deadLinks, injectionTime: .atDocumentStart, forMainFrameOnly: false, in: .defaultClient)
        )
        let webView = WKWebView(frame: .zero, configuration: config)
        webView.allowsLinkPreview = false
        webView.navigationDelegate = coordinator
        webView.uiDelegate = coordinator
        webView.isOpaque = false
        coordinator.webView = webView
        return webView
    }

    public func updateUIView(_ webView: WKWebView, context: Context) {
        context.coordinator.show(html)
    }

    public static func dismantleUIView(_ webView: WKWebView, coordinator: Coordinator) {
        coordinator.load?.cancel()
        webView.stopLoading()
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
    }

    @MainActor
    public final class Coordinator: NSObject, WKNavigationDelegate, WKUIDelegate {
        weak var webView: WKWebView?
        var load: Task<Void, Never>?
        private var shown: String?
        nonisolated static let logger = Logger(subsystem: "WatchtowerChat", category: "ArtifactWebView")

        func show(_ html: String) {
            guard shown != html else { return }
            shown = html
            load?.cancel()
            load = Task { [weak self] in
                let rules: WKContentRuleList
                do {
                    rules = try await Self.rules()
                } catch {
                    Self.logger.error("artifact rules did not compile: \(String(describing: type(of: error)), privacy: .public)")
                    self?.webView?.loadHTMLString("<p style=\"font:15px -apple-system\">\(SandboxedArtifactWebView.unavailable)</p>", baseURL: nil)
                    return
                }
                guard !Task.isCancelled, let webView = self?.webView else { return }
                webView.configuration.userContentController.removeAllContentRuleLists()
                webView.configuration.userContentController.add(rules)
                webView.loadHTMLString(SandboxedArtifactWebView.withoutShadowRoots(html), baseURL: nil)
            }
        }

        private static func rules() async throws -> WKContentRuleList {
            guard let store = WKContentRuleListStore.default(),
                  let list = try await store.compileContentRuleList(
                    forIdentifier: SandboxedArtifactWebView.rulesIdentifier,
                    encodedContentRuleList: HTMLPreviewPolicy.contentRules(allowFiles: false)
                  )
            else { throw RulesUnavailable() }
            return list
        }

        struct RulesUnavailable: Error {}

        public func webView(
            _ webView: WKWebView,
            decidePolicyFor navigationAction: WKNavigationAction,
            decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void
        ) {
            decisionHandler(HTMLPreviewPolicy.allowsNavigation(
                to: navigationAction.request.url, isMainFrame: navigationAction.targetFrame?.isMainFrame ?? true, page: nil
            ) ? .allow : .cancel)
        }

        public func webView(
            _ webView: WKWebView,
            createWebViewWith configuration: WKWebViewConfiguration,
            for navigationAction: WKNavigationAction,
            windowFeatures: WKWindowFeatures
        ) -> WKWebView? {
            nil
        }

        public func webView(
            _ webView: WKWebView,
            requestMediaCapturePermissionFor origin: WKSecurityOrigin,
            initiatedByFrame frame: WKFrameInfo,
            type: WKMediaCaptureType,
            decisionHandler: @escaping @MainActor @Sendable (WKPermissionDecision) -> Void
        ) {
            decisionHandler(.deny)
        }
    }
}
#endif
