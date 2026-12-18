import Foundation
import WebKit

/// The network boundary of one browser: the page loads and contacts only the
/// hosts the owner granted, whoever or whatever starts the request.
///
/// Two layers. The content rules (`BrowserRules`) refuse a load to any other host
/// before it connects: subresources, fetch, WebSocket, workers, redirects of all
/// those. The navigation delegate refuses a document of any other host, in the
/// page or a frame, and puts the blocked page in the main frame's place.
///
/// The view is never without a boundary: until `prepare`'s step runs, the
/// instance's own delegate refuses everything but the empty page.
///
/// Sign-in hosts (spec §7.2) are no part of the grant. The owner allows them for
/// this grant only, they load while a sign-in is open, and never for the agent.
@MainActor
final class BrowserBoundary: NSObject, BrowserBoundaryApplying {
    /// Who started a navigation of the main frame. A server redirect belongs to
    /// whoever started what it redirects.
    enum Starter { case owner, agent, page }

    /// The owner went to `host`, outside the grant, from `from` (empty on the
    /// start page): the panel may offer to allow it. Never for what the agent or a
    /// script started, nor for a host that cannot be allowed.
    var onOwnerOffGrant: ((_ from: String, _ host: String) -> Void)?

    /// When the owner last pressed a mouse button or a key in the page.
    var ownerGestureAt: Date?

    /// How long after it a navigation counts as the owner's.
    static let gestureWindow: TimeInterval = 1

    /// Hosts the owner allowed for signing in, as stored on the grant's row.
    private(set) var signinHosts: [String] = []

    /// Whether they load now.
    private(set) var signinOpen = false

    /// What the blocked page stands for; nil when another page is shown.
    private(set) var blockedURL: URL?

    private struct Force {
        let grantID: Int64
        let domains: [String]
        let rules: WKContentRuleList
        /// Takes the place of `rules` while a sign-in is open.
        var wide: WKContentRuleList?
    }

    private weak var instance: BrowserInstance?
    private let store: BrowserGrantStore
    private let clock: () -> Date
    private let compile: (String, [String]) async throws -> WKContentRuleList
    private var force: Force?
    /// Goes up with every change; a change that waited and finds it moved is void.
    private var generation = 0
    private var asked: (url: URL, starter: Starter)?
    private var lastMain: (url: URL, starter: Starter)?
    private var shown: URL?
    /// The blocked page on its way, and the address it stands for.
    private var blocking: (page: WKNavigation?, url: URL)?

    init(
        instance: BrowserInstance,
        store: BrowserGrantStore,
        clock: @escaping () -> Date = Date.init,
        compile: @escaping (String, [String]) async throws -> WKContentRuleList = BrowserRules.compile
    ) {
        self.instance = instance
        self.store = store
        self.clock = clock
        self.compile = compile
    }

    // MARK: - The grant

    func prepare(_ grant: LiveGrant, for view: WKWebView) async throws -> @MainActor () -> Void {
        if let failure = BrowserLockdown.failure(in: view.configuration.preferences) {
            BrowserSocketServer.log.error("agent browser: the view cannot be locked down: \(failure, privacy: .public)")
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close the browser's side doors")
        }
        let rules = try await compile("grant-\(grant.id)", grant.domains)
        return { [self] in
            generation += 1
            force = Force(grantID: grant.id, domains: grant.domains, rules: rules)
            (signinHosts, signinOpen, ownerGestureAt) = ([], false, nil)
            (asked, lastMain, shown, blockedURL, blocking) = (nil, nil, nil, nil, nil)
            view.configuration.userContentController.add(rules)
            view.navigationDelegate = self
            view.uiDelegate = self
        }
    }

    /// Opens or closes the sign-in hosts of the grant in force; `domains` must be
    /// its own. Closing takes effect before this returns or waits for anything: the
    /// hosts stop loading, and a page on one becomes the blocked page. Of two
    /// changes the last one called wins; an opening that was overtaken throws.
    func apply(domains: [String], signin: [String], signinOpen open: Bool) async throws {
        guard let instance, instance.closed == nil, let force, force.domains == domains else {
            throw BrowserWire.Failure(.noGrant, "these are not the domains of the grant in force")
        }
        guard signin.allSatisfy({ BrowserDomain.normalized($0) == $0 }) else {
            throw BrowserWire.Failure(.badArgs, "not a host that can be allowed")
        }
        guard open, !signin.isEmpty else {
            closeSignin()
            signinHosts = signin
            signinOpen = open
            return
        }
        generation += 1
        let mine = generation
        let wide = try await compile("grant-\(force.grantID)-signin", domains + signin)
        guard generation == mine, instance.closed == nil, let now = self.force else {
            throw BrowserWire.Failure(.closed, "the sign-in was closed meanwhile")
        }
        // The new list goes in before the old one comes out.
        let controller = instance.webView.configuration.userContentController
        controller.add(wide)
        controller.remove(now.rules)
        if let old = now.wide, old !== wide { controller.remove(old) }
        self.force?.wide = wide
        signinHosts = signin
        signinOpen = true
    }

    /// `apply` with what is in force: for whoever passes the wheel.
    func setSigninOpen(_ open: Bool) async throws {
        try await apply(domains: force?.domains ?? [], signin: signinHosts, signinOpen: open)
    }

    private func closeSignin() {
        generation += 1
        signinOpen = false
        guard let instance, let force, let wide = force.wide else { return }
        let view = instance.webView, controller = view.configuration.userContentController
        controller.add(force.rules)
        controller.remove(wide)
        self.force?.wide = nil
        // The page shown and the one on its way.
        if let off = [view.url, shown].compactMap({ $0 }).first(where: { Self.isWeb($0) && !allows($0, for: .page) }) {
            view.stopLoading()
            showBlocked(off, in: view)
        }
    }

    /// The owner's Allow: `host` is kept on the grant's row with an audit line, in
    /// one transaction, and loads at once when a sign-in is open (the caller then
    /// opens `blockedURL` again). Throws when the host cannot be allowed or the grant
    /// ended meanwhile, and nothing is kept; or when its rules cannot be put in
    /// place, and then it is kept and stays closed until a sign-in opens again.
    func allowSignin(host: String) async throws {
        guard let host = BrowserDomain.normalized(host) else {
            throw BrowserWire.Failure(.badArgs, "an IP address or a shared suffix cannot be allowed")
        }
        guard let instance, instance.closed == nil, let grant = force?.grantID, let key = instance.grant.map({ _ in instance.key })
        else { throw BrowserWire.Failure(.noGrant, "the browser has no grant") }
        let store = store, now = clock()
        let hosts = try await Task.detached { try store.allowSignin(host, grantID: grant, key: key, at: now) }.value
        // A newer grant starts without sign-in hosts.
        guard force?.grantID == grant, instance.closed == nil else { return }
        signinHosts = hosts
        if signinOpen { try await setSigninOpen(true) }
    }

    // MARK: - Loading

    /// Opens an address for the agent or, typed into the address bar, the owner.
    /// The answer is seen in the page: one that may not open ends as the blocked
    /// page (`blockedURL`).
    ///
    /// The only way for the app to open an address. `WKWebView.load` connects to
    /// the host before it asks the delegate, and the content rules do not stop that;
    /// so the address is judged here first.
    func load(_ url: URL, for starter: Starter) {
        guard let instance, instance.closed == nil, force != nil else { return }
        let view = instance.webView
        guard allows(url, for: starter) else {
            view.stopLoading()
            return refuse(url, startedBy: starter, from: shown, in: view)
        }
        view.load(URLRequest(url: url))
        // As WebKit spells it, which is how the delegate gets it.
        asked = (view.url ?? url, starter)
    }

    func isOwnerInitiated(_ action: WKNavigationAction, now: Date) -> Bool { starter(of: action, now: now) == .owner }

    private func starter(of action: WKNavigationAction, now: Date) -> Starter {
        if action.isServerRedirect, let lastMain { return lastMain.starter }
        if let asked, action.navigationType == .other, action.request.url == asked.url { return asked.starter }
        guard let ownerGestureAt else { return .page }
        return (0...Self.gestureWindow).contains(now.timeIntervalSince(ownerGestureAt)) ? .owner : .page
    }

    private static func isWeb(_ url: URL) -> Bool { url.scheme == "https" || url.scheme == "http" }

    private func allows(_ url: URL, for starter: Starter) -> Bool {
        if url.absoluteString == "about:blank" { return true }
        // WebKit drops the scheme's own port from an address.
        guard let force, Self.isWeb(url), url.port == nil, let host = url.host(percentEncoded: true) else { return false }
        if BrowserDomain.allowed(host, in: force.domains) { return true }
        return signinOpen && starter != .agent && BrowserDomain.allowed(host, in: signinHosts)
    }

    private func decide(_ action: WKNavigationAction, in view: WKWebView) -> Bool {
        guard let url = action.request.url else { return false }
        guard view === instance?.webView, instance?.closed == nil else { return false }
        let isWindow = action.targetFrame == nil
        if let frame = action.targetFrame, !frame.isMainFrame {
            return !action.shouldPerformDownload && allows(url, for: .page)
        }
        let starter = starter(of: action, now: clock())
        let from = action.isServerRedirect ? lastMain?.url : shown
        if !isWindow {
            if asked?.url == url { asked = nil }
            lastMain = (url, starter)
        }
        // A download leaves the page as it is.
        if action.shouldPerformDownload { return false }
        if allows(url, for: starter) { return true }
        refuse(url, startedBy: starter, from: from, in: isWindow ? nil : view)
        return false
    }

    private func refuse(_ url: URL, startedBy starter: Starter, from: URL?, in view: WKWebView?) {
        if let view { showBlocked(url, in: view) }
        guard starter == .owner, Self.isWeb(url), url.port == nil,
              let host = url.host(percentEncoded: true).flatMap(BrowserDomain.normalized) else { return }
        onOwnerOffGrant?(from.flatMap { $0.host(percentEncoded: true) } ?? "", host)
    }

    // MARK: - The blocked page

    private func showBlocked(_ url: URL, in view: WKWebView) {
        blockedURL = url
        blocking = (view.loadHTMLString(Self.blockedPage(Self.name(url)), baseURL: nil), url)
    }

    /// The host, with a port that is in the way; the scheme of an address without one.
    private static func name(_ url: URL) -> String {
        guard let host = url.host(percentEncoded: true), !host.isEmpty else { return (url.scheme ?? "") + ":" }
        return url.port.map { "\(host):\($0)" } ?? host
    }

    static func blockedPage(_ host: String) -> String {
        let bundle = AppBundle.resources
        let file = bundle.url(forResource: "blocked", withExtension: "html")
            ?? bundle.url(forResource: "blocked", withExtension: "html", subdirectory: "AgentBrowser")
        let page = file.flatMap { try? String(contentsOf: $0, encoding: .utf8) } ?? "<!doctype html><p>Blocked: {{host}}</p>"
        let escaped = host
            .replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
        return page.replacingOccurrences(of: "{{host}}", with: escaped)
    }
}

// MARK: - Navigations

extension BrowserBoundary: WKNavigationDelegate {
    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping @MainActor (WKNavigationActionPolicy) -> Void
    ) {
        decisionHandler(decide(navigationAction, in: webView) ? .allow : .cancel)
    }

    /// The answer of an address that was let through: a host that was closed while
    /// it was on its way is refused, and so is all that is not a page to show, for
    /// the browser saves no files.
    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationResponse: WKNavigationResponse,
        decisionHandler: @escaping @MainActor (WKNavigationResponsePolicy) -> Void
    ) {
        let response = navigationResponse.response
        let disposition = (response as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition") ?? ""
        let isFile = disposition.trimmingCharacters(in: .whitespaces).lowercased().hasPrefix("attachment")
        let starter = navigationResponse.isForMainFrame ? lastMain?.starter ?? .page : .page
        let isAllowed = webView === instance?.webView && instance?.closed == nil
            && response.url.map { allows($0, for: starter) } ?? false
        decisionHandler(isAllowed && navigationResponse.canShowMIMEType && !isFile ? .allow : .cancel)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        guard webView === instance?.webView else { return }
        shown = webView.url
        // The page before it may still commit after the blocked one was asked for.
        blockedURL = blocking.flatMap { navigation != nil && navigation === $0.page ? $0.url : nil }
        instance?.didShow(webView.url)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard webView === instance?.webView else { return }
        instance?.webContentProcessDidTerminate()
    }
}

// MARK: - Windows and dialogs

extension BrowserBoundary: WKUIDelegate {
    /// Never a window: an allowed address opens in this view, another is refused
    /// and the page stays.
    func webView(
        _ webView: WKWebView,
        createWebViewWith _: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures _: WKWindowFeatures
    ) -> WKWebView? {
        guard webView === instance?.webView, instance?.closed == nil,
              let url = navigationAction.request.url, Self.isWeb(url) else { return nil }
        let starter = starter(of: navigationAction, now: clock())
        if allows(url, for: starter) {
            webView.load(navigationAction.request)
            asked = (webView.url ?? url, starter)
        } else {
            refuse(url, startedBy: starter, from: shown, in: nil)
        }
        return nil
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptAlertPanelWithMessage message: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor () -> Void
    ) {
        note(.alert, message, in: webView)
        completionHandler()
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptConfirmPanelWithMessage message: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) {
        note(.confirm, message, in: webView)
        completionHandler(false)
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptTextInputPanelWithPrompt prompt: String,
        defaultText _: String?,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (String?) -> Void
    ) {
        note(.prompt, prompt, in: webView)
        completionHandler(nil)
    }

    /// "Leave this page?" is answered with yes. Not public: a WebKit that does not
    /// know the method leaves without asking.
    @objc(_webView:runBeforeUnloadConfirmPanelWithMessage:initiatedByFrame:completionHandler:)
    func webView(
        _ webView: WKWebView,
        runBeforeUnloadConfirmPanelWithMessage message: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) {
        note(.beforeUnload, message, in: webView)
        completionHandler(true)
    }

    func webView(
        _: WKWebView,
        runOpenPanelWith _: WKOpenPanelParameters,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor ([URL]?) -> Void
    ) { completionHandler(nil) }

    func webView(
        _: WKWebView,
        requestMediaCapturePermissionFor _: WKSecurityOrigin,
        initiatedByFrame _: WKFrameInfo,
        type _: WKMediaCaptureType,
        decisionHandler: @escaping @MainActor (WKPermissionDecision) -> Void
    ) { decisionHandler(.deny) }

    private func note(_ kind: BrowserDialog.Kind, _ text: String, in view: WKWebView) {
        guard view === instance?.webView else { return }
        instance?.didDismiss(BrowserDialog(kind: kind, text: text))
    }
}

private extension WKNavigationAction {
    /// Not public; without it a redirect counts as the page's own, which is never
    /// offered to the owner.
    var isServerRedirect: Bool {
        let selector = NSSelectorFromString("_isRedirect")
        guard responds(to: selector) else { return false }
        typealias Getter = @convention(c) (AnyObject, Selector) -> Bool
        return unsafeBitCast(method(for: selector), to: Getter.self)(self, selector)
    }
}
