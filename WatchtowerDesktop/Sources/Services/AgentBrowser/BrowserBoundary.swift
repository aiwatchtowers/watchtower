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

    /// Whether a server redirected here, as far as WebKit tells.
    enum Redirect { case yes, no, unknown }

    /// The owner went to `host`, outside the grant, from `from` (empty on the
    /// start page): the panel may offer to allow it. Never for what the agent or a
    /// script started, nor for a host that cannot be allowed.
    var onOwnerOffGrant: ((_ from: String, _ host: String) -> Void)?

    /// When the owner last pressed a mouse button or a key in the page. One press
    /// gives at most one offer, which takes it away.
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
        /// Takes the place of `rules` while a sign-in is open, for `hosts` too.
        var wide: (rules: WKContentRuleList, hosts: [String])?
    }

    private weak var instance: BrowserInstance?
    private let clock: () -> Date
    private let compile: (String, [String]) async throws -> WKContentRuleList
    private let keep: (_ host: String, _ grant: Int64, BrowserKey, Date) async throws -> [String]
    private let redirect: (WKNavigationAction) -> Redirect
    private let endPageSelector: Selector
    private var force: Force?
    /// Goes up with every grant and every closing; an opening or an Allow that
    /// waited and finds it moved is void.
    private var generation = 0
    /// The openings under way, and the hosts the last of them is for.
    private var opening: (running: Int, hosts: [String]) = (0, [])
    private var offer: (host: String, url: URL)?
    private var asked: (url: URL, starter: Starter)?
    private var lastMain: (url: URL, starter: Starter)?
    /// Whether the page of `lastMain` is there, so that no redirect of it can come.
    private var isLastMainShown = false
    private var shown: URL?
    /// The blocked page on its way, and the address it stands for.
    private var blocking: (page: WKNavigation?, url: URL)?
    /// `endPage` runs: the end of the page's process is no crash.
    private var isEndingPage = false

    init(
        instance: BrowserInstance,
        store: BrowserGrantStore,
        clock: @escaping () -> Date = Date.init,
        compile: @escaping (String, [String]) async throws -> WKContentRuleList = BrowserRules.compile,
        keep: ((_ host: String, _ grant: Int64, BrowserKey, Date) async throws -> [String])? = nil,
        redirect: @escaping (WKNavigationAction) -> Redirect = { $0.redirect },
        endPage: Selector = BrowserBoundary.endPage
    ) {
        self.instance = instance
        self.clock = clock
        self.compile = compile
        self.keep = keep ?? { host, grant, key, now in
            // Detached: the owner's Allow is written also when the caller is cancelled.
            try await Task.detached { try await store.allowSignin(host, grantID: grant, key: key, at: now) }.value
        }
        self.redirect = redirect
        endPageSelector = endPage
    }

    // MARK: - The grant

    func prepare(_ grant: LiveGrant, for view: WKWebView) async throws -> @MainActor () -> Void {
        if let failure = BrowserLockdown.failure(in: view.configuration.preferences) {
            BrowserSocketServer.log.error("agent browser: the view cannot be locked down: \(failure, privacy: .public)")
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close the browser's side doors")
        }
        let rules = try await compile("grant-\(grant.id)-\(UUID().uuidString)", grant.domains)
        return { [self] in
            overtakeOpenings()
            force = Force(grantID: grant.id, domains: grant.domains, rules: rules)
            (signinHosts, signinOpen, ownerGestureAt) = ([], false, nil)
            (asked, lastMain, shown, blockedURL, blocking, offer) = (nil, nil, nil, nil, nil, nil)
            view.configuration.userContentController.add(rules)
            view.navigationDelegate = self
            view.uiDelegate = self
        }
    }

    /// Opens or closes the sign-in hosts of the grant in force; `domains` must be
    /// its own.
    ///
    /// Closing takes effect before this returns or waits for anything: the hosts
    /// stop loading, and the page that lived under them ends with its frames and
    /// sockets, whatever its address. One on a granted host loads again (what was
    /// typed into it is lost); one on a sign-in host becomes the blocked page; the
    /// blocked page and the empty one are shown anew.
    ///
    /// Of two changes the last one called wins. An opening overtaken by a closing
    /// or a newer grant throws; one overtaken by another opening ends with the hosts
    /// of that one.
    func apply(domains: [String], signin: [String], signinOpen open: Bool) async throws {
        guard let instance, instance.closed == nil, let force, force.domains == domains else {
            throw BrowserWire.Failure(.noGrant, "these are not the domains of the grant in force")
        }
        guard signin.allSatisfy({ BrowserDomain.normalized($0) == $0 }) else {
            throw BrowserWire.Failure(.badArgs, "not a host that can be allowed")
        }
        if open, !signin.isEmpty { return try await openSignin(signin) }
        closeSignin()
        signinHosts = signin
        signinOpen = open
    }

    /// `apply` with what is in force: for whoever passes the wheel.
    func setSigninOpen(_ open: Bool) async throws {
        try await apply(domains: force?.domains ?? [], signin: signinHosts, signinOpen: open)
    }

    private func openSignin(_ hosts: [String]) async throws {
        guard canEndPage, let view = instance?.webView, !BrowserLockdown.keepsPages(view.configuration.preferences) else {
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close a sign-in again")
        }
        let mine = generation
        opening = (opening.running + 1, hosts)
        defer { if generation == mine { opening.running -= 1 } }
        var compiled: (rules: WKContentRuleList, hosts: [String])
        repeat {
            guard let force else { throw Self.overtaken }
            let hosts = opening.hosts
            // WebKit keeps and removes lists by name: each has its own.
            let name = "grant-\(force.grantID)-signin-\(UUID().uuidString)"
            compiled = (try await compile(name, force.domains + hosts), hosts)
            guard generation == mine, instance?.closed == nil else { throw Self.overtaken }
        } while compiled.hosts != opening.hosts
        guard let instance, let now = force else { throw Self.overtaken }
        // The new list goes in before the old one comes out.
        let controller = instance.webView.configuration.userContentController
        controller.add(compiled.rules)
        controller.remove(now.wide?.rules ?? now.rules)
        force?.wide = compiled
        signinHosts = compiled.hosts
        signinOpen = true
        if let old = now.wide, !Set(old.hosts).isSubset(of: compiled.hosts) { replacePage(in: instance.webView) }
    }

    private static let overtaken = BrowserWire.Failure(.closed, "the sign-in was closed meanwhile")

    /// Those still compiling are void at once: an Allow from now on must not take
    /// one for an open sign-in.
    private func overtakeOpenings() {
        generation += 1
        opening = (0, [])
    }

    private func closeSignin() {
        overtakeOpenings()
        signinOpen = false
        guard let instance, let force, let wide = force.wide else { return }
        let controller = instance.webView.configuration.userContentController
        controller.add(force.rules)
        controller.remove(wide.rules)
        self.force?.wide = nil
        replacePage(in: instance.webView)
    }

    /// Ends the page that lived under a list just withdrawn, whatever its address:
    /// a script can give an empty page a frame or a socket as well. The addresses
    /// decide only what is shown next.
    private func replacePage(in view: WKWebView) {
        // The page on its way and the one shown.
        let pages = [view.url, shown].compactMap { $0 }.filter(Self.isWeb)
        let refused = pages.first { !allows($0, for: .page) } ?? (view.url.map(Self.isWeb) == true ? nil : blockedURL)
        view.stopLoading()
        endPage(of: view)
        (asked, shown, blockedURL, blocking) = (nil, nil, nil, nil)
        if let refused {
            showBlocked(refused, in: view)
        } else if let page = pages.first ?? URL(string: "about:blank") {
            load(page, for: .page)
        }
    }

    // MARK: - The end of a page

    /// Not public. A load or an empty page would leave the old one running until
    /// the new one is there; this ends its process, and with it every frame and
    /// socket, before it returns. The view, its rules and its cookies stay.
    static let endPage = NSSelectorFromString("_killWebContentProcessAndResetState")

    /// Without it no sign-in opens: it could not be closed again.
    private var canEndPage: Bool { instance?.webView.responds(to: endPageSelector) ?? false }

    private func endPage(of view: WKWebView) {
        isEndingPage = true
        defer { isEndingPage = false }
        view.perform(endPageSelector)
    }

    // MARK: - Allow

    /// The owner's Allow: `host` is kept on the grant's row with an audit line, in
    /// one transaction, and loads at once when a sign-in is open or opening (the
    /// caller then opens `offeredURL`). Returns only when the host is allowed in the
    /// grant the owner saw. Throws
    /// - when the host cannot be allowed or the grant ended before it was written,
    ///   and nothing is kept;
    /// - when a newer grant or a close won during the write: the row is over, and
    ///   the host with it;
    /// - when the sign-in closed or its rules failed after the write: the host is
    ///   kept and stays closed until a sign-in opens again.
    func allowSignin(host: String) async throws {
        guard let host = BrowserDomain.normalized(host) else {
            throw BrowserWire.Failure(.badArgs, "an IP address or a shared suffix cannot be allowed")
        }
        guard let instance, instance.closed == nil, let grant = force?.grantID, let key = instance.grant.map({ _ in instance.key })
        else { throw BrowserWire.Failure(.noGrant, "the browser has no grant") }
        let hosts = try await keep(host, grant, key, clock())
        if let closed = instance.closed { throw closed }
        // A newer grant starts without sign-in hosts.
        guard force?.grantID == grant else {
            throw BrowserWire.Failure(.noGrant, "the grant ended before the host was allowed")
        }
        // Hosts are only ever added to a row, so an Allow written earlier that goes
        // on later takes none away.
        signinHosts = Self.union(signinHosts, hosts)
        if opening.running > 0 {
            try await openSignin(Self.union(opening.hosts, signinHosts))
        } else if signinOpen {
            try await setSigninOpen(true)
        }
    }

    private static func union(_ hosts: [String], _ more: [String]) -> [String] {
        hosts + more.filter { !hosts.contains($0) }
    }

    /// The address the last offer was about, when it was for `host`: what to open
    /// once it is allowed. Set for a popup too, whose refusal leaves the page that
    /// opened it, and so no `blockedURL`.
    func offeredURL(_ host: String) -> URL? { offer.flatMap { $0.host == host ? $0.url : nil } }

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
        let redirected = redirect(action)
        if redirected == .yes, let lastMain { return lastMain.starter }
        if let asked, action.navigationType == .other, action.request.url == asked.url { return asked.starter }
        // WebKit does not tell. What may be a redirect of the agent's load is the
        // agent's: it enters no sign-in host and is not offered.
        if redirected == .unknown, let lastMain, lastMain.starter == .agent, !isLastMainShown,
           action.navigationType == .other, action.targetFrame?.isMainFrame == true { return .agent }
        guard let ownerGestureAt else { return .page }
        return (0...Self.gestureWindow).contains(now.timeIntervalSince(ownerGestureAt)) ? .owner : .page
    }

    private static func isWeb(_ url: URL) -> Bool { url.scheme == "https" || url.scheme == "http" }

    /// Whether `url` names a port that is not its scheme's own. WebKit drops that
    /// one from an address, but `load` gets it as it was written.
    private static func hasOtherPort(_ url: URL) -> Bool {
        guard let port = url.port else { return false }
        return port != (url.scheme == "https" ? 443 : 80)
    }

    private func allows(_ url: URL, for starter: Starter) -> Bool {
        if url.absoluteString == "about:blank" { return true }
        guard let force, Self.isWeb(url), !Self.hasOtherPort(url), let host = url.host(percentEncoded: true) else { return false }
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
        let from = redirect(action) == .yes ? lastMain?.url : shown
        // A download leaves the page as it is, and the load that may be on its way.
        if action.shouldPerformDownload { return false }
        if !isWindow {
            if asked?.url == url { asked = nil }
            lastMain = (url, starter)
            isLastMainShown = false
        }
        if allows(url, for: starter) { return true }
        refuse(url, startedBy: starter, from: from, in: isWindow ? nil : view)
        return false
    }

    private func refuse(_ url: URL, startedBy starter: Starter, from: URL?, in view: WKWebView?) {
        if let view { showBlocked(url, in: view) }
        guard starter == .owner, Self.isWeb(url), !Self.hasOtherPort(url),
              let host = url.host(percentEncoded: true).flatMap(BrowserDomain.normalized) else { return }
        // The gesture is used up, also for what it let through and is still on its way.
        ownerGestureAt = nil
        if asked?.starter == .owner { asked?.starter = .page }
        if lastMain?.starter == .owner { lastMain?.starter = .page }
        offer = (host, url)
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
        return hasOtherPort(url) ? "\(host):\(url.port ?? 0)" : host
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
        if shown != nil, shown == lastMain?.url { isLastMainShown = true }
        // The page before it may still commit after the blocked one was asked for.
        blockedURL = blocking.flatMap { navigation != nil && navigation === $0.page ? $0.url : nil }
        instance?.didShow(webView.url)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard webView === instance?.webView, !isEndingPage else { return }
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

extension WKNavigationAction {
    /// Not public; unknown without it.
    var redirect: BrowserBoundary.Redirect {
        let selector = NSSelectorFromString("_isRedirect")
        guard responds(to: selector) else { return .unknown }
        typealias Getter = @convention(c) (AnyObject, Selector) -> Bool
        return unsafeBitCast(method(for: selector), to: Getter.self)(self, selector) ? .yes : .no
    }
}
