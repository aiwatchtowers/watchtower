import Foundation
import WebKit

/// The network boundary of one browser. Who has the wheel decides where the page may go
/// (spec §3), not who started the load: with the agent's only to the hosts the owner
/// granted, with the owner's, or while he signs in, to any public site
/// (`BrowserAddress`). The page loads from both, whoever has the wheel.
///
/// Two layers. The content rules (`BrowserRules`) refuse a load to any other address
/// before it connects: subresources, fetch, WebSocket, workers, redirects of all
/// those. The navigation delegate asks `mayLoad` for each page, at the request, the
/// answer and the commit, and puts the blocked page in the place of one it refuses.
///
/// The view is never without a boundary: until `prepare`'s step runs, the
/// instance's own delegate refuses everything but the empty page.
///
/// A page of another site is **foreign**. It ends when the wheel returns
/// (`wheelReturned`), and none opens where this WebKit could not end it.
@MainActor
final class BrowserBoundary: NSObject, BrowserBoundaryApplying {
    /// Whether a server redirected here, as far as WebKit tells.
    enum Redirect { case yes, no, unknown }

    /// When the owner last pressed a mouse button or a key in the page.
    var ownerGestureAt: Date?

    /// How long after it something the page does counts as the owner's.
    static let gestureWindow: TimeInterval = 1

    /// Whether a foreign page is shown, or an empty one that it went to.
    var isOnForeignPage: Bool { foreign != nil }

    /// What the blocked page stands for; nil when another page is shown.
    private(set) var blockedURL: URL?

    /// The foreign page that was closed when the wheel returned, while the page that
    /// says so is shown.
    private(set) var closedURL: URL?

    /// The page of an owner's step was closed, and the page that says so is shown.
    private(set) var isAfterOwnersStep = false

    /// The address of the page that is there; nil before the first.
    private(set) var shown: URL?

    /// The foreign page that is there. An empty page it went to is still its own: what
    /// runs in there runs as the foreign site.
    private var foreign: URL?

    /// Counts what happened to the main frame, for a command that waits for it.
    struct Loads {
        /// Navigations let through, pages that came and loads that failed.
        var begun = 0
        /// What takes the page away: counted where it is let through and again where it
        /// starts. Not a move to another part of the same page.
        var leaving = 0
        /// One let through that is either, until what follows tells.
        var unclear: (url: URL, since: ContinuousClock.Instant)?
        /// A page let through that takes the page away and has not started yet: WebKit
        /// starts it a while later, and meanwhile tells nothing of it. Only its own start,
        /// commit or failure ends it, or the page's end; nothing tells of one WebKit drops,
        /// as `window.stop()` and `document.open()` may make it do. A move to another part
        /// of the page may drop it too, but does not end the mark: a page of another site
        /// comes all the same when its process is already on its way (seen with https).
        var starting: (url: URL, since: ContinuousClock.Instant)?
        var committed = 0
        /// What became of the page `load` asked for last, and which call that was.
        var asked = (id: 0, fate: Fate.coming)
        var failures = 0
        var failure: Error?
        /// How often the blocked page took the place of one.
        var blocked = 0
        /// Windows of other hosts, which leave the page as it is.
        var refusedWindows = 0
        var refusedWindow: URL?
    }

    /// Only the navigation that `load` began counts, with its redirects, and the one in its
    /// place that WebKit starts by itself for another part of the page. A page that
    /// something else brought is never taken for the one asked for, not even at the
    /// same address.
    enum Fate {
        case coming, shown
        case failed(Error)
        /// Another page took its place, or WebKit dropped it twice.
        case lost
    }

    private(set) var loads = Loads()

    /// The time of `mayLeave` and `isStarting` (a seam for tests).
    var now: () -> ContinuousClock.Instant = { .now }

    /// Whether the page may be about to leave. Nothing follows one the page gave up.
    var mayLeave: Bool { loads.unclear.map { $0.since.duration(to: now()) < .seconds(1) } ?? false }

    /// How long a page let through may take to start before it counts as dropped. A page of
    /// another site starts in a process of its own, which on a busy Mac took over a second;
    /// all that while WebKit shows the page before as loaded. As long as a command waits for
    /// a page to rest at all.
    private static let startLimit = BrowserSettle.cap

    /// Whether a page let through is about to start. One that WebKit drops unsaid is
    /// given up after a while.
    var isStarting: Bool { loads.starting.map { $0.since.duration(to: now()) < Self.startLimit } ?? false }

    /// What WebKit says of `url`: the page let through has started, come or failed. Not
    /// what it says of another, an earlier one say.
    /// Known limits, which the bound of `isStarting` covers: a start is matched by the
    /// view's address (WebKit gives no navigation for a page's own before it starts), and
    /// a failure or commit of an earlier try at the same address ends the mark as well.
    private func isDone(_ url: URL?) {
        guard let url, loads.starting?.url == url else { return }
        loads.starting = nil
    }

    /// What `load` asked for last, while its fate is open.
    private var coming: Coming?

    private struct Coming {
        var page: WKNavigation
        let url: URL
        /// Asked for a second time already.
        let isAgain: Bool
        /// Asked for while only the agent may move the page.
        let isAgents: Bool
        /// Nil until it is let through.
        var course: Course?
        var hasStarted = false
        /// Another page was let through after it.
        var hasRival = false
        /// The page before it started once more after it was let through.
        var isOvertaken = false
    }

    /// Whether a page that `load` asked for has yet to start. WebKit may tell of no load
    /// between the decision to let it through and its start.
    var isComing: Bool {
        coming.map { !$0.hasStarted && !$0.isOvertaken && $0.course != .move } ?? false
    }

    /// Whether `url` is what `load` asked for last and it is not there yet.
    func isComing(to url: URL) -> Bool { coming?.url == url }

    /// Whether what `load` asked for is only another part of the page that is there:
    /// nothing tells when WebKit has gone to it.
    var isMove: Bool { coming.map { !$0.hasStarted && !$0.isOvertaken && $0.course == .move } ?? false }

    private func ends(_ fate: Fate) {
        guard coming != nil else { return }
        coming = nil
        loads.asked.fate = fate
    }

    /// How often the end of the owner's turn took the page away: that is no crash.
    private(set) var replacements = 0

    /// How often a foreign page was let through.
    private(set) var foreignLoads = 0

    /// The frames of the page that were let through, the oldest first. WebKit has
    /// no list of them; one that is gone stays here until the next page.
    private(set) var frames: [WKFrameInfo] = []
    static let frameLimit = 50

    /// A script of the agent ran in the page. It may have left a timer or a link
    /// behind, until another document takes its place.
    private(set) var scriptRan = false

    /// The scripts of the agent that run now. WebKit may tell of a page after one
    /// already runs in it: while there are any, a new page is touched too.
    private var scripts = (running: 0, pages: 0)

    /// Give what it returns to `scriptEnds`.
    func scriptBegins() -> Int {
        scripts.running += 1
        scriptRan = true
        return scripts.pages
    }

    /// A script given to `scriptBegins` did not run after all. On a page that was
    /// ended meanwhile the mark is the new page's and stays.
    func scriptDidNotRun(_ pages: Int, ranBefore: Bool) {
        guard pages == scripts.pages else { return }
        scripts.running -= 1
        scriptRan = ranBefore || scripts.running > 0
    }

    func scriptEnds(_ pages: Int) {
        // Those of a page that was ended are gone with it.
        guard pages == scripts.pages else { return }
        scripts.running -= 1
        scriptRan = true
    }

    private weak var instance: BrowserInstance?
    private let compile: (String, [String]) async throws -> WKContentRuleList
    private let redirect: (WKNavigationAction) -> Redirect
    private let endPageSelector: Selector
    /// The domains of the grant in force.
    private var domains: [String]?
    /// What the views of that grant get.
    private var inForce: (rules: WKContentRuleList, script: WKUserScript)?
    /// What `load` asks for, until WebKit does, and the page it is asked from.
    private var asked: (url: URL, page: URL?)?
    /// The last page WebKit asked for.
    private var lastMain: URL?
    /// A page that was let through and is not there yet.
    private var underWay: URL?
    /// The page asked for last, when it can be asked for again: a plain GET. A form that is
    /// sent, say, is not, for nobody asked for the same address without its content.
    private var repeatable: URL?
    /// The owner's step stopped a page on its way. WebKit may still ask about a redirect
    /// of it: refused, for the wheel is the owner's by then and the page is not his.
    private var refusesRedirects = false
    /// The app's own page on its way, and the address it stands for.
    private var notice: (page: WKNavigation?, kind: Notice, url: URL)?
    private enum Notice { case blocked, closed, afterStep }
    /// `endPage` runs: the end of the page's process is no crash.
    private var isEndingPage = false
    private var moves: NSKeyValueObservation?

    init(
        instance: BrowserInstance,
        compile: @escaping (String, [String]) async throws -> WKContentRuleList = BrowserRules.compile,
        redirect: @escaping (WKNavigationAction) -> Redirect = { $0.redirect },
        endPage: Selector = BrowserBoundary.endPage
    ) {
        self.instance = instance
        self.compile = compile
        self.redirect = redirect
        endPageSelector = endPage
    }

    // MARK: - The grant

    func prepare(_ grant: LiveGrant, for view: WKWebView) async throws -> @MainActor () -> Void {
        if let failure = BrowserLockdown.failure(in: view.configuration.preferences) {
            BrowserSocketServer.log.error("agent browser: the view cannot be locked down: \(failure)")
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close the browser's side doors")
        }
        guard let script = BrowserScripts.agent(for: grant.domains) else {
            throw BrowserScripts.missing
        }
        let rules = try await compile("grant-\(grant.id)-\(UUID().uuidString)", grant.domains)
        return { [self] in
            (domains, ownerGestureAt) = (grant.domains, nil)
            forgetPage()
            lastMain = nil
            (frames, scriptRan) = ([], false)
            ends(.lost)
            scripts = (0, scripts.pages + 1)
            inForce = (rules, script)
            takeOver(view)
        }
    }

    /// Puts the grant in force in `view`. Without one its own delegate goes on refusing.
    private func takeOver(_ view: WKWebView) {
        guard let inForce else { return }
        view.configuration.userContentController.add(inForce.rules)
        view.configuration.userContentController.addUserScript(inForce.script)
        view.navigationDelegate = self
        view.uiDelegate = self
        moves = view.observe(\.url) { [weak self] view, _ in
            MainActor.assumeIsolated { self?.didMove(to: view.url) }
        }
    }

    /// Makes the page ready for a sign-in; `domains` must be those of the grant in
    /// force. What a script of the agent left behind, a timer say, must not be there
    /// when the owner signs in: a page one ran in has ended when this returns, and what
    /// was typed into it is lost. It is loading anew (`.loadedAgain`), or, when the
    /// request that brought it cannot be repeated, an empty page took its place
    /// (`.ended`). Nil when no script ran and the page stays as it is.
    @discardableResult
    func apply(domains: [String]) async throws -> Restart? {
        guard let instance, instance.closed == nil, let now = self.domains, now == domains else {
            throw BrowserWire.Failure(.noGrant, "these are not the domains of the grant in force")
        }
        guard scriptRan else { return nil }
        let restart = restartPage()
        guard restart != .cannot else {
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close the page before a sign-in")
        }
        return restart
    }

    // MARK: - The wheel comes back

    /// The owner's turn is over: a foreign page, shown or on its way, ends before this
    /// returns, with its frames and sockets, and the closed page takes its place. When
    /// a page of the grant was already on its way, that one loads instead, if a plain
    /// request asks for it. A page of the grant stays as it is.
    func wheelReturned() {
        guard let instance, instance.closed == nil, !ownerMayRoam else { return }
        let view = instance.webView
        // The view has the address of what is loading, but not from the moment it is let through.
        let pages = [underWay, view.url, shown].compactMap { $0 }.filter(Self.isWeb)
        guard let foreign = pages.first(where: { !isGranted($0) }) ?? foreign else { return }
        let next = pages.first.flatMap { isGranted($0) && $0 == repeatable ? $0 : nil }
        replacements += 1
        view.stopLoading()
        endPage(of: view)
        ends(.lost)
        forgetPage()
        if let next { load(next) } else { showClosed(foreign, in: view) }
    }

    /// The owner's step is about to begin; call it before he gets the wheel. A page that a
    /// script of the agent's ran in gives way to an empty one. Otherwise the page stays,
    /// and what the agent has on its way is stopped; what the owner has on its way goes on.
    ///
    /// Known gap: with the wheel already the owner's, a load that the page itself began
    /// after a click of the agent's looks like one of the owner's, and goes on.
    func startOwnersStep() {
        guard let instance, instance.closed == nil else { return }
        let view = instance.webView
        let hasLoad = coming != nil || underWay != nil || loads.starting != nil
        if scriptRan {
            view.stopLoading()
            endPage(of: view)
            ends(.lost)
            forgetPage()
            // Not anew: the page could lead to another site by itself, with the owner's wheel.
            if let blank = URL(string: "about:blank") { load(blank) }
        } else if hasLoad, !ownerMayRoam || coming.map({ $0.isAgents && !$0.hasRival }) == true {
            view.stopLoading()
            ends(.lost)
            (asked, underWay, repeatable, loads.starting) = (nil, nil, nil, nil)
            refusesRedirects = true
            ownerGestureAt = nil // Only a press since then is behind a page of his.
        }
    }

    /// The owner's step in a sealed browser is over: whatever page is there ends before
    /// this returns, with all that ran in it, and a text takes its place, in a fresh view:
    /// ending a page leaves the history, which would lead a later page of the agent's back
    /// to it. The cookies stay. False, and nothing happened, where this WebKit cannot end
    /// a page.
    func endOwnersStep() -> Bool {
        guard canEndPage, let instance, instance.closed == nil else { return false }
        let old = instance.webView
        replacements += 1
        old.stopLoading()
        // Before a grant the instance listens itself, and would take this end for a crash.
        old.navigationDelegate = nil
        endPage(of: old)
        instance.renewView { takeOver($0) }
        let view = instance.webView
        lastMain = nil
        ends(.lost)
        forgetPage()
        isAfterOwnersStep = true
        if let blank = URL(string: "about:blank") {
            notice = (view.loadHTMLString(Self.afterStepPage(), baseURL: nil), .afterStep, blank)
        }
        return true
    }

    /// Ends a page that came although it may not be shown.
    private func block(_ url: URL, in view: WKWebView) {
        view.stopLoading()
        endPage(of: view)
        forgetPage()
        showBlocked(url, in: view)
    }

    private func forgetPage() {
        (asked, underWay, repeatable, notice) = (nil, nil, nil, nil)
        (shown, foreign, blockedURL, closedURL) = (nil, nil, nil, nil)
        isAfterOwnersStep = false
    }

    /// What `restartPage` did.
    enum Restart: Equatable {
        /// This macOS cannot end the page, or the browser is closed: nothing happened.
        case cannot
        /// The page ended and loads anew.
        case loadedAgain
        /// The page ended and an empty one took its place: loading it anew would send a
        /// different request, or a form a second time.
        case ended
    }

    /// Ends the page and shows it anew, with all that ran in it gone: for one that
    /// answers nothing, or that a script of the agent ran in.
    @discardableResult
    func restartPage() -> Restart {
        guard canEndPage, let instance, instance.closed == nil else { return .cannot }
        return reopenPage(in: instance.webView)
    }

    private func reopenPage(in view: WKWebView) -> Restart {
        // The page on its way and the one shown.
        let pages = [view.url, shown].compactMap { $0 }.filter(Self.isWeb)
        let refused = pages.first { !mayLoad($0, inMainFrame: true) } ?? (view.url.map(Self.isWeb) == true ? nil : blockedURL)
        // Only a plain request is asked for again: a form on its way, say, is not sent
        // twice, and no other request takes its place. An empty page does instead.
        let isRepeatable = repeatable != nil
        view.stopLoading()
        endPage(of: view)
        forgetPage()
        if let refused {
            showBlocked(refused, in: view)
            return .loadedAgain
        }
        let page = isRepeatable ? pages.first : nil
        if let next = page ?? URL(string: "about:blank") { load(next) }
        return page == nil && !pages.isEmpty ? .ended : .loadedAgain
    }

    // MARK: - The end of a page

    /// Not public. A load or an empty page would leave the old one running until
    /// the new one is there; this ends its process, and with it every frame and
    /// socket, before it returns. The view, its rules and its cookies stay.
    static let endPage = NSSelectorFromString("_killWebContentProcessAndResetState")

    private var canEndPage: Bool { instance?.webView.responds(to: endPageSelector) ?? false }

    /// Whether a foreign page could be closed again: its process can be ended, and WebKit
    /// keeps no page for going back. Where it could not, none opens.
    var canCloseSites: Bool {
        canEndPage && !(instance.map { BrowserLockdown.keepsPages($0.webView.configuration.preferences) } ?? true)
    }

    private func endPage(of view: WKWebView) {
        loads.starting = nil
        guard canEndPage else { return view.stopLoading() }
        isEndingPage = true
        defer { isEndingPage = false }
        view.perform(endPageSelector)
        (frames, scriptRan) = ([], false)
        scripts = (0, scripts.pages + 1)
    }

    // MARK: - Loading

    /// Opens an address for the agent or, typed into the address bar, the owner.
    /// The answer is seen in the page: one that may not open ends as the blocked
    /// page (`blockedURL`).
    ///
    /// The only way for the app to open an address. `WKWebView.load` connects to
    /// the host before it asks the delegate, and the content rules do not stop that;
    /// so the address is judged here first.
    ///
    /// Returns which call this was, as `loads.asked` has it.
    @discardableResult
    func load(_ url: URL) -> Int {
        loads.asked = (loads.asked.id + 1, .coming)
        load(url, isAgain: false, isAgents: !ownerMayRoam)
        return loads.asked.id
    }

    /// Gives up what `load` was asked for in the call `id`. A later load goes on, and so
    /// does one that took its place or that the owner may have started since.
    func stopLoad(_ id: Int) {
        guard loads.asked.id == id else { return }
        if case .lost = loads.asked.fate { return }
        let isOver = coming.map { $0.hasRival } ?? (instance?.wheel.holder == .owner)
        ends(.lost)
        guard !isOver else { return }
        loads.starting = nil
        instance?.webView.stopLoading()
    }

    private func load(_ url: URL, isAgain: Bool, isAgents: Bool) {
        guard let instance, instance.closed == nil, domains != nil else { return }
        let view = instance.webView
        guard mayLoad(url, inMainFrame: true) else {
            loads.starting = nil
            view.stopLoading()
            return showBlocked(url, in: view)
        }
        let page = view.url
        coming = view.load(URLRequest(url: url)).map { Coming(page: $0, url: url, isAgain: isAgain, isAgents: isAgents) }
        // As WebKit spells it, which is how the delegate gets it.
        asked = (view.url ?? url, page)
        repeatable = asked?.url
    }

    // MARK: - Where a page may go

    /// The owner has the wheel or a sign-in is open.
    var ownerMayRoam: Bool { instance.map { $0.wheel.holder == .owner || $0.signin?.state == .open } ?? false }

    /// Whether `url` is of a public site outside the grant.
    func isForeign(_ url: URL?) -> Bool { url.map { !isGranted($0) && BrowserAddress.isPublic($0) } ?? false }

    /// Whether `url` may load now. The answer changes with the wheel.
    func mayLoad(_ url: URL, inMainFrame: Bool) -> Bool {
        if url.absoluteString == "about:blank" || isGranted(url) { return true }
        guard domains != nil, Self.isWeb(url), isForeign(url) else { return false }
        return !inMainFrame || ownerMayRoam && canCloseSites
    }

    static func isWeb(_ url: URL) -> Bool { ["https", "http"].contains(url.scheme?.lowercased()) }

    /// Whether the grant has `url`.
    func isGranted(_ url: URL) -> Bool {
        guard let domains, Self.isWeb(url), !BrowserAddress.hasOtherPort(url),
              let host = url.host(percentEncoded: true) else { return false }
        return BrowserDomain.allowed(host, in: domains)
    }

    private func decide(_ action: WKNavigationAction, in view: WKWebView) -> Bool {
        guard let url = action.request.url else { return false }
        guard view === instance?.webView, instance?.closed == nil else { return false }
        let isWindow = action.targetFrame == nil
        if let frame = action.targetFrame, !frame.isMainFrame {
            guard !action.shouldPerformDownload, mayLoad(url, inMainFrame: false) else { return false }
            // Only frames of the grant are read: those of another site would push
            // them out of the list.
            if isGranted(url) {
                frames.append(frame)
                if frames.count > Self.frameLimit { frames.removeFirst() }
            }
            return true
        }
        let redirected = redirect(action)
        let isRedirect = redirected == .yes
        // The view has the address `load` asked for already.
        let isAsked = !isWindow && asked?.url == url
        // A download leaves the page as it is, and the load that may be on its way.
        if action.shouldPerformDownload { return false }
        if refusesRedirects, !isNew(action, redirected, isAsked: isAsked) { return false }
        let page = isAsked ? asked?.page : view.url
        if !isWindow {
            if isAsked { asked = nil }
            lastMain = url
        }
        if isWindow {
            // A foreign window goes on to `createWebViewWith`, which opens it over the page
            // when the owner's press is behind it; there the popup applies `mayLoad`.
            if mayLoad(url, inMainFrame: true) && !isForeign(url) || ownerMayRoam && isForeign(url) { return true }
            refuseWindow(url)
            return false
        }
        if mayLoad(url, inMainFrame: true) {
            letThrough(action, url, from: page, isAsked: isAsked, isRedirect: isRedirect)
            return true
        }
        showBlocked(url, in: view)
        return false
    }

    /// Whether `action` is no redirect of the load that the owner's step stopped. Where
    /// WebKit does not tell, only what is surely the owner's is new: an address that `load`
    /// asked for since, or a link, a form or the history with a press of his since behind
    /// it. The type alone does not do: a redirect of a link the agent clicked says "link".
    private func isNew(_ action: WKNavigationAction, _ redirected: Redirect, isAsked: Bool) -> Bool {
        switch redirected {
        case .yes: false
        case .no: true
        case .unknown:
            // A window is no redirect, and opens on a press of the owner's alone.
            isAsked || action.targetFrame == nil
                || action.navigationType != .other && instance?.ownerJustPressed == true
        }
    }

    /// Writes down the page that WebKit may now load.
    private func letThrough(_ action: WKNavigationAction, _ url: URL, from page: URL?, isAsked: Bool, isRedirect: Bool) {
        loads.begun += 1
        if !isRedirect { refusesRedirects = false }
        if isForeign(url) { foreignLoads += 1 }
        let course = Self.course(action, from: page)
        if course != .move { (underWay, repeatable) = (url, Self.isPlain(action.request) ? url : nil) }
        if isAsked, coming?.course == nil {
            coming?.course = course
        } else if coming?.course != nil, course != .move, !isRedirect {
            // Not a redirect, of the page asked for or of the one before it.
            coming?.hasRival = true
        }
        switch course {
        case .load:
            loads.leaving += 1
            // A redirect is of a page that has started already.
            if !isRedirect { loads.starting = (url, now()) }
        case .move: break
        case .unclear: loads.unclear = (url, now())
        }
    }

    private static func isPlain(_ request: URLRequest) -> Bool {
        request.httpMethod ?? "GET" == "GET" && request.httpBody == nil && request.httpBodyStream == nil
    }

    private enum Course { case load, move, unclear }

    /// Whether a navigation takes the page away or moves within it. With a "#" the
    /// address may not tell: WebKit may give the page's own late when a script has just
    /// changed it.
    private static func course(_ action: WKNavigationAction, from page: URL?) -> Course {
        guard let url = action.request.url, let page, url.fragment != nil, action.request.httpMethod ?? "GET" == "GET",
              ![.reload, .backForward].contains(action.navigationType),
              (url.scheme, url.host(), url.port) == (page.scheme, page.host(), page.port) else { return .load }
        return isSamePage(url, page) ? .move : .unclear
    }

    /// Whether the two differ at most in the part after "#".
    private static func isSamePage(_ one: URL, _ other: URL) -> Bool {
        one.absoluteString.prefix { $0 != "#" } == other.absoluteString.prefix { $0 != "#" }
    }

    /// The page shows the address of the unclear one: it is a move, or a load, which
    /// WebKit then says in the same breath.
    private func didMove(to url: URL?) {
        guard let url, let unclear = loads.unclear, Self.isSamePage(url, unclear.url) else { return }
        loads.unclear = nil
        if coming?.course == .unclear { coming?.course = .move }
    }

    /// The page that wanted the window stays.
    private func refuseWindow(_ url: URL) {
        loads.refusedWindows += 1
        loads.refusedWindow = url
    }

    // MARK: - The app's own pages

    private func showBlocked(_ url: URL, in view: WKWebView) {
        loads.blocked += 1
        ends(.lost)
        underWay = nil
        (blockedURL, closedURL, isAfterOwnersStep) = (url, nil, false)
        notice = (view.loadHTMLString(Self.blockedPage(Self.name(url), because: reason(url)), baseURL: nil), .blocked, url)
    }

    private func showClosed(_ url: URL, in view: WKWebView) {
        (closedURL, isAfterOwnersStep) = (url, false)
        let page = Self.closedPage(Self.name(url), domains: domains ?? [], agent: instance?.agentName)
        notice = (view.loadHTMLString(page, baseURL: nil), .closed, url)
    }

    func reason(_ url: URL) -> String {
        guard isForeign(url) else { return Self.closedAddress }
        return ownerMayRoam ? Self.cannotClose(for: instance?.agentName) : Self.notAllowed
    }

    static let notAllowed = "This browser opens only the sites you allowed, and this one is not among them."
    static let closedAddress
        = "This browser opens public sites only: no addresses on this Mac or your network, no other ports."
    static let cannotClose = cannotClose(for: nil)

    /// `agent`: the name of who works in the browser; nil without one.
    static func cannotClose(for agent: String?) -> String {
        "This macOS does not let Watchtower close pages of other sites, "
            + "so this browser opens only the sites \(agent ?? "the agent") works on."
    }

    /// The host, with a port that is in the way; the scheme of an address without one.
    static func name(_ url: URL) -> String {
        guard let host = url.host(percentEncoded: true), !host.isEmpty else { return (url.scheme ?? "") + ":" }
        return BrowserAddress.hasOtherPort(url) ? "\(host):\(url.port ?? 0)" : host
    }

    static func blockedPage(_ host: String, because reason: String = notAllowed) -> String {
        page("blocked", ["host": host, "reason": reason]) ?? "<!doctype html><p>Blocked: \(escaped(host))</p>"
    }

    static func closedPage(_ host: String, domains: [String], agent: String? = nil) -> String {
        page("closed", ["agent": agent ?? "The agent", "host": host, "domains": domains.joined(separator: ", ")])
            ?? "<!doctype html><p>This page is closed: \(escaped(host))</p>"
    }

    static func afterStepPage() -> String {
        page("after-step", [:]) ?? "<!doctype html><p id=\"closed\">This page was closed after your step.</p>"
    }

    /// A page of the app's, with `values` put in as text.
    private static func page(_ name: String, _ values: KeyValuePairs<String, String>) -> String? {
        let bundle = AppBundle.resources
        let file = bundle.url(forResource: name, withExtension: "html")
            ?? bundle.url(forResource: name, withExtension: "html", subdirectory: "AgentBrowser")
        guard let page = file.flatMap({ try? String(contentsOf: $0, encoding: .utf8) }) else { return nil }
        return values.reduce(page) { $0.replacingOccurrences(of: "{{\($1.key)}}", with: escaped($1.value)) }
    }

    private static func escaped(_ text: String) -> String {
        text
            .replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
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

    /// The answer of an address that was let through: a foreign page is refused when the
    /// wheel returned while it was on its way, and so is all that is not a page to show, for
    /// the browser saves no files.
    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationResponse: WKNavigationResponse,
        decisionHandler: @escaping @MainActor (WKNavigationResponsePolicy) -> Void
    ) {
        let response = navigationResponse.response
        let disposition = (response as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition") ?? ""
        let isFile = disposition.trimmingCharacters(in: .whitespaces).lowercased().hasPrefix("attachment")
        let isAllowed = webView === instance?.webView && instance?.closed == nil && response.url.map {
            mayLoad($0, inMainFrame: navigationResponse.isForMainFrame)
        } ?? false
        decisionHandler(isAllowed && navigationResponse.canShowMIMEType && !isFile ? .allow : .cancel)
    }

    /// Not called for a move within the page.
    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation?) {
        guard webView === instance?.webView else { return }
        if let navigation, isAnew(webView.url) { coming?.page = navigation }
        if let coming, coming.page === navigation {
            self.coming?.hasStarted = true
            self.coming?.isOvertaken = false
        } else if let coming, coming.course != nil {
            // Let through, then another starts. One that was let through later has taken
            // its place; one that was not is the page before it, which WebKit may start
            // a second time when a new process takes over.
            if coming.hasRival || coming.course == .move { ends(.lost) } else { self.coming?.isOvertaken = true }
        }
        loads.leaving += 1
        loads.unclear = nil
        isDone(webView.url)
        instance?.facts.didStart()
    }

    /// Whether a start at `url` is the page of the part that `load` asked for. WebKit loads
    /// a plain http page anew for its "#", by itself: with a navigation of its own, and it
    /// does not ask. Any other page was let through since, or is at another address.
    private func isAnew(_ url: URL?) -> Bool {
        guard let coming, coming.course == .move, !coming.hasRival, let url, let lastMain else { return false }
        return Self.isSamePage(url, lastMain)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        guard webView === instance?.webView else { return }
        loads.committed += 1
        isDone(Self.committedURL(of: webView) ?? webView.backForwardList.currentItem?.url)
        (frames, scriptRan) = ([], scripts.running > 0)
        // The page before it may still commit after the app's own was asked for.
        let notice = notice.flatMap { navigation != nil && navigation === $0.page ? $0 : nil }
        (shown, underWay) = (notice == nil ? committed(in: webView) : URL(string: "about:blank"), nil)
        // An empty page stays the foreign one's, Back to it too: WebKit keeps it in that site's process.
        if isForeign(shown) { foreign = shown } else if notice != nil || shown.map(Self.isWeb) == true { foreign = nil }
        blockedURL = notice?.kind == .blocked ? notice?.url : nil
        closedURL = notice?.kind == .closed ? notice?.url : nil
        isAfterOwnersStep = notice?.kind == .afterStep
        if let shown, Self.isWeb(shown), !mayLoad(shown, inMainFrame: true) {
            // Let through while the owner had the wheel, and come after it returned; or no
            // longer to be opened though he has it.
            return ownerMayRoam ? block(shown, in: webView) : wheelReturned()
        }
        instance?.didShow(shown)
        guard let coming else { return }
        if coming.page === navigation { return ends(.shown) }
        // When the page before it comes a second time, WebKit drops the one asked for
        // and tells nobody. One more try: a second drop is the end of it.
        guard coming.isOvertaken else { return }
        if coming.isAgain { return ends(.lost) }
        load(coming.url, isAgain: true, isAgents: coming.isAgents)
    }

    /// The address of the page that has just committed. `url` of the view is not it when
    /// another page was asked for between WebKit's commit and this call: it names that one,
    /// and goes on to when WebKit then drops that load, of which it tells nobody. The entry
    /// of the history is of the page that is there, except for the app's own pages; WebKit's
    /// private word agrees. Where they do not, the page counts as foreign if any of them is.
    func committed(in view: WKWebView) -> URL? {
        let entry = view.backForwardList.currentItem?.url
        let word = Self.committedURL(of: view)
        if let entry, entry == (word ?? view.url) { return entry }
        return [entry, word, view.url].compactMap { $0 }.first { isForeign($0) } ?? word ?? view.url
    }

    /// Not public; nil without it.
    private static func committedURL(of view: WKWebView) -> URL? {
        let name = "_committedURL"
        return view.responds(to: NSSelectorFromString(name)) ? view.value(forKey: name) as? URL : nil
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation?, withError error: Error) {
        failed(webView, navigation, error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation?, withError error: Error) {
        failed(webView, navigation, error)
    }

    private func failed(_ view: WKWebView, _ navigation: WKNavigation?, _ error: Error) {
        guard view === instance?.webView else { return }
        let url = (error as NSError).userInfo[NSURLErrorFailingURLErrorKey] as? URL
        if url == nil || url == underWay { underWay = nil }
        isDone(url)
        if let coming {
            // An earlier one gave way to it.
            guard coming.page === navigation else { return }
            // Nothing but another load, or the end of this one, cancels it.
            ends((error as NSError).code == NSURLErrorCancelled ? .lost : .failed(error))
        }
        loads.failures += 1
        loads.failure = error
        instance?.facts.didFail(error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard webView === instance?.webView else { return }
        // What was on its way went with the process.
        loads.starting = nil
        guard !isEndingPage else { return }
        instance?.webContentProcessDidTerminate()
    }
}

// MARK: - Windows and dialogs

extension BrowserBoundary: WKUIDelegate {
    /// With the owner's wheel or an open sign-in, the owner's own press opens a sign-in
    /// window over the page (`BrowserPopup`) for an empty, granted or foreign address.
    /// Otherwise never a window: an allowed address opens in this view, another is
    /// refused and the page stays.
    func webView(
        _ webView: WKWebView,
        createWebViewWith configuration: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures _: WKWindowFeatures
    ) -> WKWebView? {
        guard webView === instance?.webView, let instance, instance.closed == nil else { return nil }
        if ownerMayRoam {
            let url = navigationAction.request.url
            let isBlank = url.map { $0.absoluteString.isEmpty || $0.absoluteString == "about:blank" } ?? true
            guard instance.ownerJustPressed, isBlank || url.map({ isGranted($0) || isForeign($0) }) == true else {
                if let url { refuseWindow(url) }
                return nil
            }
            return instance.openPopup(configuration, boundary: self).view
        }
        guard let url = navigationAction.request.url, Self.isWeb(url) else { return nil }
        guard isGranted(url) else {
            refuseWindow(url)
            return nil
        }
        let page = webView.url
        ends(.lost)
        webView.load(navigationAction.request)
        asked = (webView.url ?? url, page)
        repeatable = Self.isPlain(navigationAction.request) ? asked?.url : nil
        return nil
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptAlertPanelWithMessage message: String,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping @MainActor () -> Void
    ) {
        note(.alert, message, by: frame, in: webView)
        completionHandler()
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptConfirmPanelWithMessage message: String,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) {
        note(.confirm, message, by: frame, in: webView)
        completionHandler(false)
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptTextInputPanelWithPrompt prompt: String,
        defaultText _: String?,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping @MainActor (String?) -> Void
    ) {
        note(.prompt, prompt, by: frame, in: webView)
        completionHandler(nil)
    }

    /// "Leave this page?" is answered with yes. Not public: a WebKit that does not
    /// know the method leaves without asking.
    @objc(_webView:runBeforeUnloadConfirmPanelWithMessage:initiatedByFrame:completionHandler:)
    func webView(
        _ webView: WKWebView,
        runBeforeUnloadConfirmPanelWithMessage message: String,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) {
        note(.beforeUnload, message, by: frame, in: webView)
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

    /// The agent hears of those of the grant's own pages only: one of a frame of another
    /// site is dropped like the frame itself.
    private func note(_ kind: BrowserDialog.Kind, _ text: String, by frame: WKFrameInfo, in view: WKWebView) {
        guard view === instance?.webView, let shown, isGranted(shown) else { return }
        guard let source = frame.securityOrigin.address, isGranted(source) else { return }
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
