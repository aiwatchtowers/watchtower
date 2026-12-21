import Foundation
import WebKit

/// The network boundary of one browser: the page goes only to the hosts the owner
/// granted, and loads from these and from public sites (`BrowserAddress`), whoever
/// or whatever starts the request.
///
/// Two layers. The content rules (`BrowserRules`) refuse a load to any other address
/// before it connects: subresources, fetch, WebSocket, workers, redirects of all
/// those. The navigation delegate refuses a page of a host that is not granted, and
/// puts the blocked page in its place; a frame inside the page it lets go to a public
/// site as well.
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
    enum Starter {
        case owner, agent, page
        /// The load of the page the owner signs in on, with its redirects. Like a page's,
        /// but a host its server sends him to is offered to him.
        case signin
    }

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

    /// The owner has the wheel: the hosts are open or about to be.
    var ownerHolds = false

    /// Whether the page is one of a sign-in host.
    var isOnSigninHost: Bool {
        guard blockedURL == nil, let force, let shown, Self.isWeb(shown), let host = shown.host(percentEncoded: true) else { return false }
        return !BrowserDomain.allowed(host, in: force.domains)
    }

    /// What the blocked page stands for; nil when another page is shown.
    private(set) var blockedURL: URL?

    /// The address of the page that is there; nil before the first.
    private(set) var shown: URL?

    /// Counts what happened to the main frame, for a command that waits for it.
    struct Loads {
        /// Navigations let through, pages that came and loads that failed.
        var begun = 0
        /// What takes the page away: counted where it is let through and again where it
        /// starts. Not a move to another part of the same page.
        var leaving = 0
        /// One let through that is either, until what follows tells.
        var unclear: (url: URL, since: ContinuousClock.Instant)?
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

    /// Whether the page may be about to leave. Nothing follows one the page gave up.
    var mayLeave: Bool { loads.unclear.map { $0.since.duration(to: .now) < .seconds(1) } ?? false }

    /// What `load` asked for last, while its fate is open.
    private var coming: Coming?

    private struct Coming {
        var page: WKNavigation
        let url: URL
        let starter: Starter
        /// Asked for a second time already.
        let isAgain: Bool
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

    /// How often the owner went to another page in this one: a link or a new window right
    /// after he pressed something. A link to another part of the page counts as well. Not
    /// a redirect, nor what a script does to the part after "#".
    private(set) var ownerMoves = 0

    /// How often the end of a sign-in took the page away: that is no crash.
    private(set) var replacements = 0

    /// How often a sign-in opened its hosts, or ended the page that was there.
    private(set) var signinOpenings = 0

    /// Whether the page may load a host that is the owner's alone.
    var isSigninInForce: Bool { (signinOpen || ownerHolds) && !signinHosts.isEmpty }

    /// The frames of the page that were let through, the oldest first. WebKit has
    /// no list of them; one that is gone stays here until the next page.
    private(set) var frames: [WKFrameInfo] = []
    static let frameLimit = 50

    /// A command of the agent acts on the page. What the page then opens is the
    /// agent's, unless the owner just pressed something.
    var agentActs = false

    /// A script of the agent ran in the page. It may have left a timer or a link
    /// behind, so whatever this document opens is the agent's, a click of the
    /// owner's included, until another takes its place.
    private(set) var isAgentTouched = false

    /// The scripts of the agent that run now. WebKit may tell of a page after one
    /// already runs in it: while there are any, a new page is touched too.
    private var scripts = (running: 0, pages: 0)

    /// Give what it returns to `scriptEnds`.
    func scriptBegins() -> Int {
        scripts.running += 1
        isAgentTouched = true
        return scripts.pages
    }

    func scriptEnds(_ pages: Int) {
        // Those of a page that was ended are gone with it.
        guard pages == scripts.pages else { return }
        scripts.running -= 1
        isAgentTouched = true
    }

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
    private var offer: (host: String, url: URL, isSignins: Bool)?
    private var asked: (url: URL, starter: Starter, page: URL?)?
    private var lastMain: (url: URL, starter: Starter)?
    /// Whether the page of `lastMain` is there, so that no redirect of it can come.
    private var isLastMainShown = false
    /// The blocked page on its way, and the address it stands for.
    private var blocking: (page: WKNavigation?, url: URL)?
    /// `endPage` runs: the end of the page's process is no crash.
    private var isEndingPage = false
    private var moves: NSKeyValueObservation?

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
        guard let script = BrowserScripts.agent(for: grant.domains) else {
            throw BrowserScripts.missing
        }
        let rules = try await compile("grant-\(grant.id)-\(UUID().uuidString)", grant.domains)
        return { [self] in
            overtakeOpenings()
            force = Force(grantID: grant.id, domains: grant.domains, rules: rules)
            (signinHosts, signinOpen, ownerGestureAt) = ([], false, nil)
            (asked, lastMain, shown, blockedURL, blocking, offer) = (nil, nil, nil, nil, nil, nil)
            (frames, agentActs, isAgentTouched) = ([], false, false)
            ends(.lost)
            scripts = (0, scripts.pages + 1)
            view.configuration.userContentController.add(rules)
            view.configuration.userContentController.addUserScript(script)
            view.navigationDelegate = self
            view.uiDelegate = self
            moves = view.observe(\.url) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.didMove(to: view.url) }
            }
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
    ///
    /// An opening ends a page a script of the agent ran in, before the hosts may
    /// load: that page is loading anew when this returns, and what was typed into
    /// it is lost.
    func apply(domains: [String], signin: [String], signinOpen open: Bool) async throws {
        guard let instance, instance.closed == nil, let force, force.domains == domains else {
            throw BrowserWire.Failure(.noGrant, "these are not the domains of the grant in force")
        }
        guard signin.allSatisfy({ BrowserDomain.normalized($0) == $0 }) else {
            throw BrowserWire.Failure(.badArgs, "not a host that can be allowed")
        }
        if open, !signin.isEmpty { return try await openSignin(signin) }
        closeSignin()
        if open { try endTouchedPage() }
        signinHosts = signin
        signinOpen = open
    }

    /// `apply` with what is in force: for whoever passes the wheel.
    func setSigninOpen(_ open: Bool) async throws {
        try await apply(domains: force?.domains ?? [], signin: signinHosts, signinOpen: open)
    }

    /// Closes them at once, for a wheel that goes back to the agent; an opening on its
    /// way is void.
    func closeSigninHosts() { closeSignin() }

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
        try endTouchedPage()
        // The new list goes in before the old one comes out.
        let controller = instance.webView.configuration.userContentController
        controller.add(compiled.rules)
        controller.remove(now.wide?.rules ?? now.rules)
        force?.wide = compiled
        signinHosts = compiled.hosts
        signinOpen = true
        signinOpenings += 1
        instance.signinHostsOpened()
        if let old = now.wide, !Set(old.hosts).isSubset(of: compiled.hosts) { replacePage(in: instance.webView) }
    }

    /// What a script of the agent left behind, a timer say, must not be there when
    /// the owner signs in.
    private func endTouchedPage() throws {
        guard isAgentTouched else { return }
        guard restartPage() else {
            throw BrowserWire.Failure(.failed, "this macOS does not let Watchtower close the page before a sign-in")
        }
        signinOpenings += 1
    }

    /// A closing or a newer grant came first, which is no failure of macOS.
    static let overtaken = BrowserWire.Failure(.closed, "the sign-in was closed meanwhile")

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
        replacements += 1
        reopenPage(in: view)
    }

    /// Ends the page and shows it anew, with all that ran in it gone: for one that
    /// answers nothing, or that a script of the agent ran in. False where this
    /// macOS cannot.
    func restartPage() -> Bool {
        guard canEndPage, let instance, instance.closed == nil else { return false }
        reopenPage(in: instance.webView)
        return true
    }

    private func reopenPage(in view: WKWebView) {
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
        (frames, isAgentTouched) = ([], false)
        scripts = (0, scripts.pages + 1)
    }

    // MARK: - Allow

    /// The owner's Allow: `host` is kept on the grant's row with an audit line, in
    /// one transaction. When a sign-in is open or opening or the owner has the wheel it
    /// loads too, once the agent's command that runs has ended (the caller then opens
    /// `offeredURL`). Returns only when the host is allowed in the grant the owner saw.
    /// Never call it from a call of the browser's queue: it may wait for that. Throws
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
            // The opening under way has its turn in the queue. Should it end before this
            // one, the hosts are in force or the owner has the wheel: no script of the
            // agent's and no action begins until they close, which voids this one.
            return try await openSignin(Self.union(opening.hosts, signinHosts))
        }
        guard signinOpen || ownerHolds else { return }
        // It may take the page away, so not from under a command that runs.
        try await instance.nextTurn { [self] in
            if let closed = instance.closed { throw closed }
            guard force?.grantID == grant else {
                throw BrowserWire.Failure(.noGrant, "the grant ended before the host was open")
            }
            guard signinOpen || ownerHolds else { throw Self.overtaken }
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

    /// A sign-in is over, and with it what its page offered.
    func dropSigninOffer() {
        if offer?.isSignins == true { offer = nil }
    }

    /// The owner was turned away before the hosts were open again: goes where he wanted.
    func openOffered() {
        guard let offer, blockedURL == offer.url, allows(offer.url, for: .owner) else { return }
        load(offer.url, for: .owner)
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
    func load(_ url: URL, for starter: Starter) -> Int {
        loads.asked = (loads.asked.id + 1, .coming)
        load(url, for: starter, isAgain: false)
        return loads.asked.id
    }

    /// Gives up what `load` was asked for in the call `id`. A later load goes on, and so
    /// does one that took its place or that the owner may have started since.
    func stopLoad(_ id: Int) {
        guard loads.asked.id == id else { return }
        if case .lost = loads.asked.fate { return }
        let isOver = coming.map { $0.hasRival } ?? ownerHolds
        ends(.lost)
        guard !isOver else { return }
        instance?.webView.stopLoading()
    }

    private func load(_ url: URL, for starter: Starter, isAgain: Bool) {
        guard let instance, instance.closed == nil, force != nil else { return }
        let view = instance.webView
        guard allows(url, for: starter) else {
            view.stopLoading()
            return refuse(url, startedBy: starter, from: shown, in: view)
        }
        let page = view.url
        coming = view.load(URLRequest(url: url)).map { Coming(page: $0, url: url, starter: starter, isAgain: isAgain) }
        // As WebKit spells it, which is how the delegate gets it.
        asked = (view.url ?? url, starter, page)
    }

    func isOwnerInitiated(_ action: WKNavigationAction, now: Date) -> Bool { starter(of: action, now: now) == .owner }

    private func starter(of action: WKNavigationAction, now: Date) -> Starter {
        let redirected = redirect(action)
        if redirected == .yes, let lastMain { return lastMain.starter }
        if let asked, action.navigationType == .other, action.request.url == asked.url { return asked.starter }
        // WebKit does not tell. What may be a redirect of a load that was not the
        // owner's is not the owner's either: it is not offered, and one of the
        // agent's enters no sign-in host.
        if redirected == .unknown, let lastMain, lastMain.starter != .owner, !isLastMainShown,
           action.navigationType == .other, action.targetFrame?.isMainFrame == true { return lastMain.starter }
        return !isAgentTouched && isAfterGesture(now) ? .owner : pageStarter
    }

    private func isAfterGesture(_ now: Date) -> Bool {
        ownerGestureAt.map { (0...Self.gestureWindow).contains(now.timeIntervalSince($0)) } ?? false
    }

    /// Whom a navigation belongs to that nobody is seen to have started.
    private var pageStarter: Starter { agentActs || isAgentTouched ? .agent : .page }

    static func isWeb(_ url: URL) -> Bool { ["https", "http"].contains(url.scheme?.lowercased()) }

    /// Whether the grant itself has `url`, without what a sign-in adds.
    func isGranted(_ url: URL) -> Bool { allows(url, for: .agent) }

    private func allows(_ url: URL, for starter: Starter) -> Bool {
        if url.absoluteString == "about:blank" { return true }
        guard let force, Self.isWeb(url), !BrowserAddress.hasOtherPort(url),
              let host = url.host(percentEncoded: true) else { return false }
        if BrowserDomain.allowed(host, in: force.domains) { return true }
        return signinOpen && starter != .agent && BrowserDomain.allowed(host, in: signinHosts)
    }

    /// Whether a frame inside the page may go to `url`, whoever has the wheel: the
    /// content rules let the page load from there as well.
    private func allowsInFrame(_ url: URL) -> Bool { allows(url, for: pageStarter) || BrowserAddress.isPublic(url) }

    private func decide(_ action: WKNavigationAction, in view: WKWebView) -> Bool {
        guard let url = action.request.url else { return false }
        guard view === instance?.webView, instance?.closed == nil else { return false }
        let isWindow = action.targetFrame == nil
        if let frame = action.targetFrame, !frame.isMainFrame {
            guard !action.shouldPerformDownload, allowsInFrame(url) else { return false }
            frames.append(frame)
            if frames.count > Self.frameLimit { frames.removeFirst() }
            return true
        }
        let starter = starter(of: action, now: clock())
        let from = redirect(action) == .yes ? lastMain?.url : shown
        // A download leaves the page as it is, and the load that may be on its way.
        if action.shouldPerformDownload { return false }
        // The view has the address `load` asked for already.
        let isAsked = !isWindow && asked?.url == url
        let page = isAsked ? asked?.page : view.url
        if !isWindow {
            if isAsked { asked = nil }
            lastMain = (url, starter)
            isLastMainShown = false
        }
        if allows(url, for: starter) {
            if !isWindow {
                loads.begun += 1
                let course = Self.course(action, from: page)
                countOwnerMove(action, course, isAsked: isAsked)
                if isAsked, coming?.course == nil {
                    coming?.course = course
                } else if coming?.course != nil, course != .move, redirect(action) != .yes {
                    // Not a redirect, of the page asked for or of the one before it.
                    coming?.hasRival = true
                }
                switch course {
                case .load: loads.leaving += 1
                case .move: break
                case .unclear: loads.unclear = (url, .now)
                }
            }
            return true
        }
        refuse(url, startedBy: starter, from: from, in: isWindow ? nil : view, isRedirect: redirect(action) == .yes)
        return false
    }

    /// His also where an agent's script ran: nobody else pressed anything. Within the page
    /// only a link is: a script that changes the part after "#" does it at any time.
    private func countOwnerMove(_ action: WKNavigationAction, _ course: Course, isAsked: Bool) {
        let isLink = action.navigationType == .linkActivated
        if !isAsked, course != .move || isLink, redirect(action) != .yes, isAfterGesture(clock()) { ownerMoves += 1 }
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

    /// Shows that `url` may not open, and offers the host to the owner when he asked for
    /// it, or when the server did that the page of his sign-in was asked from.
    private func refuse(_ url: URL, startedBy starter: Starter, from: URL?, in view: WKWebView?, isRedirect: Bool = false) {
        if let view {
            showBlocked(url, in: view)
        } else {
            loads.refusedWindows += 1
            loads.refusedWindow = url
        }
        let isSignins = starter == .signin && isRedirect && signinOpen && view != nil
        guard starter == .owner || isSignins, Self.isWeb(url), !BrowserAddress.hasOtherPort(url),
              let host = url.host(percentEncoded: true).flatMap(BrowserDomain.normalized) else { return }
        // The gesture is used up, also for what it let through and is still on its way.
        ownerGestureAt = nil
        if let asked, [.owner, .signin].contains(asked.starter) { self.asked?.starter = .page }
        if let lastMain, [.owner, .signin].contains(lastMain.starter) { self.lastMain?.starter = .page }
        offer = (host, url, instance?.signin?.state == .open)
        onOwnerOffGrant?(from.flatMap { $0.host(percentEncoded: true) } ?? "", host)
    }

    // MARK: - The blocked page

    private func showBlocked(_ url: URL, in view: WKWebView) {
        loads.blocked += 1
        ends(.lost)
        blockedURL = url
        blocking = (view.loadHTMLString(Self.blockedPage(Self.name(url)), baseURL: nil), url)
    }

    /// The host, with a port that is in the way; the scheme of an address without one.
    private static func name(_ url: URL) -> String {
        guard let host = url.host(percentEncoded: true), !host.isEmpty else { return (url.scheme ?? "") + ":" }
        return BrowserAddress.hasOtherPort(url) ? "\(host):\(url.port ?? 0)" : host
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
        let isAllowed = webView === instance?.webView && instance?.closed == nil && response.url.map {
            navigationResponse.isForMainFrame ? allows($0, for: lastMain?.starter ?? .page) : allowsInFrame($0)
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
        instance?.facts.didStart()
    }

    /// Whether a start at `url` is the page of the part that `load` asked for. WebKit loads
    /// a plain http page anew for its "#", by itself: with a navigation of its own, and it
    /// does not ask. Any other page was let through since, or is at another address.
    private func isAnew(_ url: URL?) -> Bool {
        guard let coming, coming.course == .move, !coming.hasRival, let url, let lastMain else { return false }
        return Self.isSamePage(url, lastMain.url)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        guard webView === instance?.webView else { return }
        loads.committed += 1
        (frames, isAgentTouched) = ([], scripts.running > 0)
        shown = webView.url
        if shown != nil, shown == lastMain?.url { isLastMainShown = true }
        // The page before it may still commit after the blocked one was asked for.
        blockedURL = blocking.flatMap { navigation != nil && navigation === $0.page ? $0.url : nil }
        instance?.didShow(webView.url)
        guard let coming else { return }
        if coming.page === navigation { return ends(.shown) }
        // When the page before it comes a second time, WebKit drops the one asked for
        // and tells nobody. One more try: a second drop is the end of it.
        guard coming.isOvertaken else { return }
        if coming.isAgain { return ends(.lost) }
        load(coming.url, for: coming.starter, isAgain: true)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation?, withError error: Error) {
        failed(webView, navigation, error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation?, withError error: Error) {
        failed(webView, navigation, error)
    }

    private func failed(_ view: WKWebView, _ navigation: WKNavigation?, _ error: Error) {
        guard view === instance?.webView else { return }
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
            let page = webView.url
            if isAfterGesture(clock()) { ownerMoves += 1 }
            ends(.lost)
            webView.load(navigationAction.request)
            asked = (webView.url ?? url, starter, page)
        } else {
            refuse(url, startedBy: starter, from: shown, in: nil)
        }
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

    /// The agent hears of those of the grant's own pages only.
    private func note(_ kind: BrowserDialog.Kind, _ text: String, by frame: WKFrameInfo, in view: WKWebView) {
        guard view === instance?.webView else { return }
        if isSigninInForce {
            let hosts = [shown?.host(percentEncoded: true), frame.securityOrigin.host]
            guard let force, hosts.allSatisfy({ BrowserDomain.allowed($0 ?? "", in: force.domains) }) else { return }
        }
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
