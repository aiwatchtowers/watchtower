import Foundation
import Observation
import WatchtowerCore
import WebKit

/// The panel of one session's or chat's agent browser: what it shows, and what
/// the owner does there. The model outlives the browsers: a stopped one leaves the
/// start page, and the next one of the same key comes in here.
///
/// It only reads the engine and calls it. The wheel, the grant and the pages are
/// the engine's; every call goes through the main actor, so what the owner presses
/// counts in the order he pressed it.
@MainActor
@Observable
final class BrowserPanelModel {
    enum State: Equatable {
        case start
        case page(url: URL, title: String)
        /// The blocked page is there, for this host.
        case blocked(String)
        /// The page of this host was closed when the wheel returned.
        case closed(host: String)
        /// The page of an owner's step was closed when the step ended.
        case closedAfterStep
    }

    /// Who may act, as the line above the page tells it.
    enum Status: Equatable {
        case agent, owner
        case signin(String)
    }

    /// How the panel of a session opens on the first page, by itself.
    enum Opening { case no, behind, inFront }

    let key: BrowserKey
    private let host: BrowserHost
    /// Where a session is now. Without it (a chat) the panel always opens, in front.
    @ObservationIgnored var opening: (@MainActor () -> Opening)?
    /// A chat's answer to the first page: true while the owner edits an artifact there. The panel then opens behind it.
    @ObservationIgnored var opensBehind: (@MainActor () -> Bool)?
    /// Answers what the owner was asked the sign-in with: `ref` and the end he chose.
    /// Nil when that is settled, else why it is still open.
    @ObservationIgnored var answer: (@MainActor (_ ref: String, _ end: BrowserSignin.State) async -> String?)?
    /// The panel closed, by the owner or with its browser.
    @ObservationIgnored var onClose: (@MainActor () -> Void)?

    /// The connect run of this browser is over: nothing comes in here any more.
    @ObservationIgnored var onRunOver: (@MainActor () -> Void)?

    /// The panel is there: the owner opened it or it opened by itself.
    private(set) var isOpen = false
    /// It opened by itself for the browser there is now, which it does once.
    private(set) var autoOpened = false
    /// It was open at some time in this run of the app.
    private(set) var wasOpened = false
    /// The place it shares has a tab for it.
    var isOffered: Bool { browser != nil || isOpen || wasOpened }
    /// Of the tabs it shares its place with, the browser's is in front.
    private(set) var isInFront = false
    /// The owner made the panel cover the session beside it.
    private(set) var isExpanded = false
    /// Why there is no browser any more, when that was nobody's wish.
    private(set) var notice: String?
    private(set) var signinFailure: String?

    private var instance: BrowserInstance?
    /// How the grant got its cookies: the grant and the column's value.
    private var cookies: (grant: Int64, source: String)?

    /// Nothing happened before the panel was there that it could have missed.
    @ObservationIgnored private var isFollowing = false
    @ObservationIgnored private var isStopping = false
    @ObservationIgnored private var following: Task<Void, Never>?

    init(key: BrowserKey, host: BrowserHost, opening: (@MainActor () -> Opening)? = nil) {
        self.key = key
        self.host = host
        self.opening = opening
        let changes = host.instancesChanged
        sync()
        isFollowing = true
        following = Task { [weak self] in
            for await _ in changes {
                guard let self else { return }
                sync()
            }
        }
    }

    deinit { following?.cancel() }

    // MARK: - What it shows

    /// The browser there is now; nil when it was closed.
    var browser: BrowserInstance? { instance.flatMap { $0.closed == nil ? $0 : nil } }

    private var boundary: BrowserBoundary? { browser?.boundary as? BrowserBoundary }

    var webView: WKWebView? { browser?.webView }

    var state: State {
        guard let browser, let boundary, browser.grant != nil else { return .start }
        // The boundary is not observed; what it has for a page changes with these.
        _ = (browser.facts.shows, browser.facts.url)
        if let blocked = boundary.blockedURL { return .blocked(Self.host(of: blocked)) }
        if boundary.isAfterOwnersStep { return .closedAfterStep }
        if let closed = boundary.closedURL { return .closed(host: Self.host(of: closed)) }
        guard let url = pageURL else { return .start }
        return .page(url: url, title: browser.facts.title)
    }

    /// The page that is there. The web view already names the next one while that
    /// loads; a page that only changed its own address is told by the web view alone.
    private var pageURL: URL? {
        guard let shown = boundary?.shown, BrowserBoundary.isWeb(shown) else { return nil }
        guard let url = browser?.facts.url, BrowserBoundary.isWeb(url), url.host() == shown.host() else { return shown }
        return url
    }

    /// Whether there is anything but the start page.
    var hasPage: Bool { state != .start }

    /// The address shown: the blocked one on the blocked page.
    var address: URL? {
        _ = browser?.facts.shows
        return boundary?.blockedURL ?? pageURL
    }

    /// An address can be typed: the agent has a grant.
    var canNavigate: Bool { browser?.grant != nil }
    var canGoBack: Bool { canNavigate && browser?.facts.canGoBack == true }
    var canGoForward: Bool { canNavigate && browser?.facts.canGoForward == true }
    var canReload: Bool { canNavigate && address != nil }
    var isLoading: Bool { browser?.facts.isLoading == true }

    /// Who holds the wheel; nil without a browser.
    var wheel: BrowserWheel? { browser?.wheel }

    /// Nil while there is no grant: nobody uses the browser yet.
    var status: Status? {
        guard let browser, browser.grant != nil else { return nil }
        if let signin = browser.signin, signin.state == .open { return .signin(signin.host) }
        return browser.wheel.holder == .owner ? .owner : .agent
    }

    /// What the lines call the agent where it has no name of its own.
    static let theAgent = "the agent"

    static func atStart(_ agent: String) -> String { agent.prefix(1).uppercased() + agent.dropFirst() }

    /// The page is the owner's until his step is done: no Give back.
    var isSealed: Bool { wheel?.isSealed == true }

    /// The run of this browser is over; giving it back closes it.
    var isRetired: Bool { wheel?.isRetired == true }

    /// There is a page or a sign-in the owner does not see now, or a browser kept
    /// for him alone, which only he can close.
    var canShow: Bool {
        guard !isOpen, let browser else { return false }
        return browser.facts.hasOpened || browser.signin?.state == .open || isRetired
    }

    var grantLine: String? { grantLine(agent: Self.theAgent) }

    /// Where the agent works, under the address. The owner may go anywhere else.
    func grantLine(agent: String) -> String? {
        guard let grant = browser?.grant, let status else { return nil }
        let allowed = "\(Self.atStart(agent)) works on: " + grant.domains.joined(separator: ", ")
        guard status == .agent || (status == .owner && isSealed),
              let cookies, cookies.grant == grant.id, let name = Self.cookieNames[cookies.source] else { return allowed }
        return allowed + " · cookies: " + name
    }

    var statusLines: [String] { statusLines(agent: Self.theAgent) }

    /// The row above the page: who uses the browser, then a warning if there is one.
    func statusLines(agent: String) -> [String] {
        guard let browser, let status else { return [] }
        switch status {
        case .agent: return ["● \(Self.atStart(agent)) is using the browser"]
        case let .signin(host): return ["🔑 Sign in to \(host), then press Done"]
        case .owner:
            // The boundary is not observed; what it has for a page changes with this.
            _ = browser.facts.shows
            let boundary = boundary
            let line = isSealed || boundary?.isOnForeignPage == true
                ? "✋ You are using the browser · hidden from \(agent)"
                : "✋ You are using the browser · \(agent) waits"
            guard boundary?.scriptRan == true else { return [line] }
            return [line, (agent == Self.theAgent ? "An agent" : agent) + "'s script ran on this page · reload it before you type a password"]
        }
    }

    private static let cookieNames = [
        "logins": "saved logins", "chrome": "Chrome", "firefox": "Firefox", "none": "none"
    ]

    /// What went wrong, the latest first.
    var problem: String? {
        if let notice { return notice }
        guard let browser else { return nil }
        if let signinFailure { return signinFailure }
        return browser.facts.failure.map { "The page did not open: \($0)" }
    }

    /// Where the agent last clicked or typed, until another page is there.
    var lastAct: BrowserPageFacts.Act? { browser?.facts.lastAct }

    // MARK: - The panel

    /// The owner's click on the chip or on a card.
    func open() { (isOpen, isInFront, wasOpened) = (true, true, true) }

    private func openBehind() { (isOpen, wasOpened) = (true, true) }

    /// The owner closed the panel. The browser goes on and the chip stays.
    func close() {
        (isOpen, isInFront, isExpanded) = (false, false, false)
        onClose?()
    }

    /// The owner's ✕ on a connect run's browser: it goes on out of sight, or
    /// closes when no agent is left to use it, under a secret card too.
    func dismiss() {
        if let wheel, wheel.isRetired { wheel.discard() } else { close() }
    }

    /// Another tab of the same place is in front now.
    func showBehind() { isInFront = false }

    func bringToFront() { isInFront = isOpen }

    func setExpanded(_ expanded: Bool) { isExpanded = expanded && isOpen }

    /// The asks of the same place changed. A new one takes nothing from the owner: its tab
    /// tells. With the last one closed the browser is what is left.
    func asksChanged(hasAsk: Bool) { if !hasAsk { bringToFront() } }

    // MARK: - Moving

    /// Opens a typed address. False when it is none: nothing happened then.
    @discardableResult
    func go(to text: String) -> Bool {
        guard canNavigate, let browser, let boundary, let url = Self.address(from: text) else { return false }
        browser.wheel.takeOver()
        load(url, boundary)
        return true
    }

    func back() {
        guard let browser else { return }
        browser.ownerPressed()
        browser.webView.goBack()
    }

    func forward() {
        guard let browser else { return }
        browser.ownerPressed()
        browser.webView.goForward()
    }

    /// Asks for the same address again, past the boundary like any other. A page
    /// that came from a sent form is asked for without the form.
    func reload() {
        guard let browser, let boundary, let url = address else { return }
        browser.wheel.takeOver()
        load(url, boundary)
    }

    private func load(_ url: URL, _ boundary: BrowserBoundary) {
        signinFailure = nil
        boundary.load(url)
    }

    static let addressHint = "Type a web address that starts with https:// or http://"

    /// The address a text stands for: http or https with a host, no name or
    /// password in it. Without a scheme it is https.
    static func address(from text: String) -> URL? {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, text.rangeOfCharacter(from: .whitespacesAndNewlines) == nil,
              let parts = URLComponents(string: text.contains("://") ? text : "https://" + text),
              let scheme = parts.scheme?.lowercased(), ["http", "https"].contains(scheme),
              parts.user == nil, parts.password == nil, parts.host?.isEmpty == false else { return nil }
        return parts.url
    }

    static func host(of url: URL) -> String { url.host(percentEncoded: true) ?? url.absoluteString }

    // MARK: - The wheel

    func takeOver() { browser?.wheel.takeOver() }

    func giveBack() { browser?.wheel.giveBack() }

    /// Closes the browser and ends its grant. The panel stays, on the start page.
    @discardableResult
    func stop() -> Task<Void, Never> {
        isStopping = true
        return Task {
            await host.stopBrowser(key)
            sync()
            isStopping = false
        }
    }

    // MARK: - The question about a script

    /// The agent's script that waits for the owner's answer.
    var question: BrowserQuestion? { browser?.question }

    /// Run once runs the script on the agent's page: only while the agent has the wheel.
    var canRunOnce: Bool {
        guard let browser, browser.question != nil else { return false }
        return browser.wheel.holder == .agent && browser.signin?.state != .open
    }

    /// Runs the script of `shown`, the question whose script the owner saw; a newer
    /// one in its place gets nothing.
    func runOnce(_ shown: BrowserQuestion) {
        guard canRunOnce, question === shown else { return }
        shown.give(.runOnce)
    }

    func doNotRun(_ shown: BrowserQuestion) {
        guard question === shown else { return }
        shown.give(.doNotRun)
    }

    // MARK: - The sign-in window

    /// The window a page opened under the owner's press, over the page.
    var popup: BrowserPopup? { browser?.popup }

    func closePopup() { popup?.close() }

    // MARK: - Signing in

    /// The sign-in page once more, when it did not load or the owner went astray.
    func loadSigninAgain() {
        guard case let .signin(name) = status, let browser, let boundary,
              let url = host.commands.signinAddress(name) else { return }
        browser.wheel.takeOver()
        load(url, boundary)
    }

    @discardableResult
    func signinDone() -> Task<Void, Never>? { endSignin(.done) }

    @discardableResult
    func signinCancel() -> Task<Void, Never>? { endSignin(.cancelled) }

    /// First the sign-in ends, then its question is answered: the agent that the answer
    /// wakes finds no page of the owner's.
    private func endSignin(_ end: BrowserSignin.State) -> Task<Void, Never>? {
        guard let browser, let signin = browser.signin, signin.state == .open else { return nil }
        signinFailure = nil
        return Task {
            // Pressed twice, or the CLI ended it first.
            guard browser.signin == signin else { return }
            let question = Self.signinQuestion(of: signin)
            browser.endSignin(end)
            guard let reason = await answer?(signin.ref, end), self.browser === browser else { return }
            signinFailure = "The sign-in is over, but \(question) is still open: \(Self.unended(reason)). Answer \(question) to tell the agent."
        }
    }

    private static func unended(_ text: String) -> Substring { text.hasSuffix(".") ? text.dropLast() : text[...] }

    /// What the owner was asked the sign-in with, as he finds it.
    private static func signinQuestion(of signin: BrowserSignin) -> String {
        signin.ref.hasPrefix("ask:") ? "ask #" + signin.ref.dropFirst("ask:".count) : "the card \u{201C}Sign in to \(signin.host)\u{201D}"
    }

    // MARK: - Following the engine

    private func sync() {
        let next = host.instance(for: key)
        if next !== instance {
            let old = instance
            instance = next
            (signinFailure, cookies) = (nil, nil)
            if let next {
                (autoOpened, notice) = (false, nil)
                openOnFirstPage(of: next)
                openForOwnersStep(of: next)
            } else if !isStopping, let reason = old?.closed {
                if reason.code == .crashed {
                    notice = "The page crashed twice in a minute, so the browser was closed."
                } else {
                    close()
                }
            }
        }
        readCookies()
        if let run = key.connectRun, host.isConnectRunOver(run) { onRunOver?() }
    }

    /// A connect run waits for a step of the owner's on the page: the page
    /// comes back in sight, each time such a step starts.
    private func openForOwnersStep(of browser: BrowserInstance) {
        guard key.connectRun != nil, instance === browser else { return }
        let isSealed = withObservationTracking {
            browser.wheel.isSealed
        } onChange: { [weak self, weak browser] in
            // It tells before the value is there.
            Task { @MainActor in
                guard let self, let browser else { return }
                self.openForOwnersStep(of: browser)
            }
        }
        if isSealed, browser.facts.hasOpened { open() }
    }

    /// The panel opens by itself on the first page the agent opened, once for a browser, and
    /// for a session only where a new ask would open then. That moment passes: a panel that
    /// had no place, or was not there yet, waits for the owner's click on the chip.
    private func openOnFirstPage(of browser: BrowserInstance) {
        guard instance === browser, !autoOpened else { return }
        let hasOpened = withObservationTracking {
            browser.facts.hasOpened
        } onChange: { [weak self, weak browser] in
            // It tells before the value is there.
            Task { @MainActor in
                guard let self, let browser else { return }
                self.openOnFirstPage(of: browser)
            }
        }
        guard hasOpened else { return }
        autoOpened = true
        guard let opening else { return opensBehind?() == true ? openBehind() : open() }
        guard isFollowing, !isOpen else { return }
        switch opening() {
        case .no: break
        case .behind: openBehind()
        case .inFront: open()
        }
    }

    private func readCookies() {
        guard let browser, let grant = browser.grant?.id, cookies?.grant != grant else { return }
        Task {
            guard let source = await host.cookieSource(of: grant), self.browser?.grant?.id == grant else { return }
            cookies = (grant, source)
        }
    }
}
