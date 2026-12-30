import Foundation
import Observation
import os
import WebKit

/// The grant a browser works under: what the owner allowed, read from the
/// database.
struct LiveGrant: Equatable, Sendable {
    let id: Int64
    let domains: [String]
    /// Where results too large for one line and screenshots go.
    let folder: String

    /// Whether a host is one of the allowed domains or under one — Go's
    /// `DomainAllowed`.
    func covers(host: String) -> Bool { BrowserDomain.allowed(host, in: domains) }
}

/// The network boundary of one browser. Both steps are all or nothing: when one
/// throws, what was allowed before still is and nothing more.
@MainActor
protocol BrowserBoundaryApplying: AnyObject {
    /// Everything a new grant needs that can fail or wait, for a view that has
    /// shown nothing yet. The closure it returns puts the grant into force in that
    /// view, at once; until then, and if it is never called, nothing changes.
    func prepare(_ grant: LiveGrant, for view: WKWebView) async throws -> @MainActor () -> Void

    /// Makes the page ready for a sign-in; `domains` must be those of the grant in force.
    /// Says how the page was restarted, nil when it stays as it is.
    @discardableResult
    func apply(domains: [String]) async throws -> BrowserBoundary.Restart?
}

/// No boundary: every grant is refused, so nothing is ever opened without one.
@MainActor
final class NoBrowserBoundary: BrowserBoundaryApplying {
    nonisolated init() {}

    func prepare(_: LiveGrant, for _: WKWebView) async throws -> @MainActor () -> Void { throw refusal }

    func apply(domains _: [String]) async throws -> BrowserBoundary.Restart? { throw refusal }

    private var refusal: BrowserWire.Failure { .init(.failed, "this browser has no boundary and opens no pages") }
}

/// A dialog of the page. None is shown; each is answered at once the way that
/// lets the page go on: an alert is dismissed, confirm gets no, prompt nothing,
/// "leave this page?" yes.
struct BrowserDialog: Equatable, Sendable {
    enum Kind: String, Sendable { case alert, confirm, prompt, beforeUnload }
    let kind: Kind
    let text: String
}

/// What an `act` did before its page crashed.
enum BrowserActed {
    /// The page was heard to have had it all.
    case done
    /// The input went out; the page was not heard.
    case unheard
    /// Part of a text reached the element.
    case typed(Int, of: Int)

    var words: String {
        switch self {
        case .done: "the action is done"
        case .unheard: "the action may have been done, look at the page before you repeat it"
        case let .typed(arrived, count): "at least \(arrived) of \(count) characters were typed"
        }
    }
}

/// One browser: a web view with its own cookies, kept in memory only, and one
/// queue of calls. It belongs to one session, chat or connect run and is never reused: a
/// closed one stays closed, the next has a new `id`.
///
/// Every grant gets a view of its own with an empty data store, so no login, page
/// or request of an earlier grant reaches it. `webView` is therefore another
/// object after a replacement, and the instance is `@Observable`: a view that
/// shows `webView` reads the property and is updated. Never keep the web view.
@MainActor
@Observable
final class BrowserInstance {
    let key: BrowserKey
    let id = UUID()
    /// What the browser's own pages call the agent of a connect run; nil for others.
    @ObservationIgnored var agentName: String?
    private(set) var webView: WKWebView
    private(set) var grant: LiveGrant?
    /// Why the browser is closed; nil while it is open.
    private(set) var closed: BrowserWire.Failure?
    /// The last page of the grant that was shown: what a reload after a crash opens.
    @ObservationIgnored private(set) var lastAllowedURL: URL?

    /// The owner's sign-in in this browser, until the CLI has taken its result.
    var signin: BrowserSignin? {
        didSet { wheel.signinOpen = signin?.state == .open }
    }
    /// Who uses the browser.
    let wheel: BrowserWheel
    /// The owner's question about a script of the agent's; nil while none is open.
    private(set) var question: BrowserQuestion?
    /// What the panel shows of the page.
    let facts = BrowserPageFacts()
    /// Where the page is; nil leaves it without a window.
    @ObservationIgnored var placement: BrowserPlacement? {
        didSet { placement?.attach(webView, to: nil) }
    }
    /// An event of the agent's is being given to the web view. All others it gets
    /// are the owner's.
    @ObservationIgnored private(set) var injecting = false
    /// How often the page's process died.
    @ObservationIgnored private(set) var crashes = 0
    /// How far the `act` that runs has come; nil until its input went out. A crash
    /// loads the page again and it looks as if nothing was done, so an agent that is
    /// not told could send a form twice.
    @ObservationIgnored var acted: BrowserActed?

    /// The actions of the agent that wait for the owner's wheel or their turn.
    @ObservationIgnored let actions = BrowserActionLine()
    /// Refs are never given out twice, whatever page they are on: how many there
    /// were of either kind, and the page (`Loads.committed`) they were last read on.
    @ObservationIgnored var refs = (page: -1, outline: 0, aria: 0)

    @ObservationIgnored var boundary: BrowserBoundaryApplying?
    /// The sign-in window over the page, if one is open. No command sees it.
    private(set) var popup: BrowserPopup?
    /// The second crash within `crashWindow`.
    @ObservationIgnored var onCrashedAgain: (() -> Void)?
    /// Opens a page after a crash (a seam for tests).
    @ObservationIgnored lazy var reload: (URL) -> Void = { [weak self] url in _ = self?.webView.load(URLRequest(url: url)) }

    static let crashWindow: TimeInterval = 60
    /// How many dialogs wait for `takeDialogs`, and how much of each: a page can
    /// open them without end.
    static let dialogLimit = 20
    static let dialogTextLimit = 1000

    private let clock: () -> Date
    /// Counts the owner's time at the wheel and to answer a question.
    private let wheelClock: any Clock<Duration>
    private let makeDataStore: () -> WKWebsiteDataStore
    @ObservationIgnored private let navigation = BrowserInstanceNavigation()
    @ObservationIgnored private var lastCrash: Date?
    @ObservationIgnored private var dialogs: [BrowserDialog] = []
    @ObservationIgnored private var waiting: [Call] = []
    /// How many calls wait for their turn.
    var waitingCalls: Int { waiting.count }
    @ObservationIgnored private var running: Call?
    /// How often all calls there were at the time were cut off, and why the last time.
    @ObservationIgnored private(set) var cuts = 0
    @ObservationIgnored private(set) var cutReason: BrowserWire.Failure?

    init(
        key: BrowserKey,
        clock: @escaping () -> Date,
        wheelClock: any Clock<Duration> = ContinuousClock(),
        makeDataStore: @escaping () -> WKWebsiteDataStore = { .nonPersistent() }
    ) {
        self.key = key
        self.clock = clock
        self.makeDataStore = makeDataStore
        self.wheelClock = wheelClock
        wheel = BrowserWheel(clock: wheelClock)
        let view = Self.view(makeDataStore(), navigation)
        webView = view
        navigation.owner = self
        view.browser = self
        facts.follow(view)
        wheel.isOnForeignPage = { [weak self] in self?.isOnForeignPage ?? false }
        wheel.onInput = { [weak self] in (self?.boundary as? BrowserBoundary)?.ownerGestureAt = $0 }
        wheel.onTake = { [weak self] in self?.ownerTook() }
        wheel.onReturn = { [weak self] in self?.ownerGaveBack() }
        if key.connectRun != nil { wheel.onSigninIdle = { [weak self] in self?.endSignin(.cancelled) } }
    }

    /// A view for a new grant: an empty store, nothing shown, and every page
    /// refused until a boundary takes it over.
    func makeView() -> WKWebView {
        let view = Self.view(makeDataStore(), navigation)
        view.browser = self
        return view
    }

    /// A view without history takes the place of the one there, with the same store. Its
    /// first page is the caller's to load; `prepare` runs before anyone sees the view.
    func renewView(_ prepare: (WKWebView) -> Void) {
        let old = webView
        let view = Self.view(old.configuration.websiteDataStore, navigation, isBlank: false)
        view.browser = self
        view.mayTakeKeyboard = wheel.holder == .owner
        prepare(view)
        webView = view
        facts.follow(view)
        replace(old, by: view)
    }

    private static func view(
        _ store: WKWebsiteDataStore, _ navigation: BrowserInstanceNavigation, isBlank: Bool = true
    ) -> BrowserWebView {
        let view = BrowserWebView(
            frame: CGRect(x: 0, y: 0, width: 1280, height: 800), configuration: BrowserLockdown.configuration(store)
        )
        view.allowsLinkPreview = false
        view.mayTakeKeyboard = false
        view.stopsWhenCovered(false)
        view.navigationDelegate = navigation
        if isBlank, let blank = URL(string: "about:blank") { view.load(URLRequest(url: blank)) }
        return view
    }

    /// Puts a grant into force in the view made for it, which takes the old one's
    /// place in the panel. The old view stops, is emptied and is dropped with its
    /// store; the wheel goes to the agent, for the
    /// page the owner used is gone.
    func install(_ grant: LiveGrant, in view: WKWebView) {
        guard closed == nil else { return }
        ended(.newGrant)
        let old = webView
        self.grant = grant
        (lastAllowedURL, dialogs, signin) = (nil, [], nil)
        webView = view
        facts.follow(view)
        wheel.giveBack()
        replace(old, by: view)
    }

    private func replace(_ old: WKWebView, by view: WKWebView) {
        // In this order: without any page the helper window would go and come back.
        placement?.attach(view, to: placement?.container(of: old))
        placement?.release(old)
        Self.retire(old)
    }

    /// The page's process ends with all that ran in it: a page too busy to leave
    /// would keep its workers and their sockets for as long as the view lives.
    private static func retire(_ view: WKWebView) {
        // Weak in the view, and a view without a delegate loads anything.
        view.navigationDelegate = BrowserInstanceNavigation.refusing
        view.uiDelegate = nil
        view.stopLoading()
        if view.responds(to: BrowserBoundary.endPage) { view.perform(BrowserBoundary.endPage) }
        view.loadHTMLString("", baseURL: nil)
        view.removeFromSuperview()
    }

    /// Gives the web view an event of the agent's.
    func inject(_ send: () throws -> Void) rethrows {
        injecting = true
        defer { injecting = false }
        try send()
    }

    // MARK: - The wheel

    /// A press in the page that is not the agent's.
    func ownerPressed() { wheel.ownerInput(at: clock()) }

    private func ownerTook() { (webView as? BrowserWebView)?.mayTakeKeyboard = true }

    private func ownerGaveBack() {
        if signin?.state != .open { ended(.ownersTurnOver) }
        (webView as? BrowserWebView)?.mayTakeKeyboard = false
        (boundary as? BrowserBoundary)?.ownerGestureAt = nil
    }

    /// A press of the owner's is behind what the page asks for now.
    var ownerJustPressed: Bool {
        guard let at = (boundary as? BrowserBoundary)?.ownerGestureAt else { return false }
        let since = clock().timeIntervalSince(at)
        return since >= 0 && since <= BrowserBoundary.gestureWindow
    }

    /// A foreign page or a sign-in window is shown: the wheel stays with the owner.
    var isOnForeignPage: Bool { popup != nil || (boundary as? BrowserBoundary)?.isOnForeignPage == true }

    // MARK: - Sign-in windows

    /// Opens a sign-in window in place of the one before.
    func openPopup(_ configuration: WKWebViewConfiguration, boundary: BrowserBoundary) -> BrowserPopup {
        popup?.close()
        let popup = BrowserPopup(configuration, of: self, boundary: boundary)
        self.popup = popup
        (webView as? BrowserWebView)?.isCovered = true
        wheel.pageChanged()
        return popup
    }

    /// `popup` took its view away.
    func popupClosed(_ closed: BrowserPopup) {
        guard popup === closed else { return }
        popup = nil
        (webView as? BrowserWebView)?.isCovered = false
        wheel.pageChanged()
    }

    // MARK: - What ends

    /// What ends something that only lives for a while, such as the owner's foreign page.
    enum End {
        /// The browser: Stop, the switch, its window, a second crash.
        case closed
        case newGrant
        /// The first crash; the page is loaded again.
        case crash
        case signinOpened
        /// The wheel returned with no open sign-in, or a sign-in ended.
        case ownersTurnOver
    }

    /// Called by every way to such an end, before it does anything else and before the
    /// next command starts.
    func ended(_ end: End) {
        popup?.close()
        if end == .ownersTurnOver { (boundary as? BrowserBoundary)?.wheelReturned() }
        if let why = Self.questionEnd(end) { withdrawQuestion(why) }
    }

    // MARK: - The question about a script

    /// Opens the owner's question about `script`, shown on `host` under grant
    /// `grantID`. The caller made sure none is open.
    func ask(_ script: String, host: String, grantID: Int64) -> BrowserQuestion {
        let question = BrowserQuestion(script: script, host: host, grantID: grantID, clock: wheelClock) { [weak self] in
            if self?.question === $0 { self?.question = nil }
        }
        self.question = question
        return question
    }

    /// Takes the open question back unanswered.
    func withdrawQuestion(_ why: BrowserWire.Failure) {
        question?.give(.withdrawn(why))
    }

    static let pageChanged = BrowserWire.Failure(.failed, "the page changed while the owner was asked", notRun: true)

    /// Why an end takes the question back: the browser, the grant and a sign-in do;
    /// the first crash (the same page comes back) and the owner's turn do not.
    private static func questionEnd(_ end: End) -> BrowserWire.Failure? {
        switch end {
        // The caller is told why the browser closed.
        case .closed: BrowserWire.Failure(.closed, "the browser was closed", notRun: true)
        case .newGrant:
            BrowserWire.Failure(
                .noGrant, "the owner's new grant set the browser up anew before this command ran, so it did nothing; run it again",
                notRun: true
            )
        case .signinOpened: BrowserRun.signingIn
        case .crash, .ownersTurnOver: nil
        }
    }

    // MARK: - Dialogs

    /// The boundary answered a dialog of the page.
    func didDismiss(_ dialog: BrowserDialog) {
        dialogs.append(.init(kind: dialog.kind, text: String(dialog.text.prefix(Self.dialogTextLimit))))
        if dialogs.count > Self.dialogLimit { dialogs.removeFirst() }
    }

    /// The dialogs since the last call, oldest first. A command calls it before it
    /// acts, to drop what is not its own, and after, for its answer.
    func takeDialogs() -> [BrowserDialog] {
        defer { dialogs = [] }
        return dialogs
    }

    // MARK: - The queue

    private struct Call {
        let id: UUID
        let isCancelled: @Sendable () -> Bool
        let run: @MainActor () async -> Void
        let fail: @MainActor (Error) -> Void
    }

    /// Runs `op` after every call enqueued before it, and returns its result.
    ///
    /// A caller cancelled while its call still waits gets `CancellationError` and
    /// the call never runs; one that already runs finishes. When the browser
    /// closes, every caller gets the reason at once. An `op` must not enqueue
    /// another call and wait for it: that call waits for `op`.
    ///
    /// A call whose turn has not come by `deadline` fails and never runs. One that
    /// runs looks after its time itself.
    func enqueue<T>(until deadline: ContinuousClock.Instant? = nil, _ op: @escaping @MainActor () async throws -> T) async throws -> T {
        let id = UUID()
        let cancelled = OSAllocatedUnfairLock(initialState: false)
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                if Task.isCancelled { return continuation.resume(throwing: CancellationError()) }
                if let closed { return continuation.resume(throwing: closed) }
                let answer = OneAnswer(continuation)
                waiting.append(Call(id: id, isCancelled: { cancelled.withLock { $0 } }, run: {
                    do { answer.give(.success(try await op())) } catch { answer.give(.failure(error)) }
                }, fail: { answer.give(.failure($0)) }))
                if let deadline {
                    Task { [weak self] in
                        try? await Task.sleep(until: deadline, clock: .continuous)
                        self?.drop(id, BrowserWire.Failure(
                            .timeout, "earlier commands took too long; this one did not run", notRun: true
                        ))
                    }
                }
                runNext()
            }
        } onCancel: {
            // At once: the call's turn may come before the drop does.
            cancelled.withLock { $0 = true }
            Task { @MainActor in self.drop(id, CancellationError()) }
        }
    }

    private func drop(_ id: UUID, _ reason: Error) {
        guard let index = waiting.firstIndex(where: { $0.id == id }) else { return }
        waiting.remove(at: index).fail(reason)
    }

    private func runNext() {
        guard running == nil, !waiting.isEmpty else { return }
        let call = waiting.removeFirst()
        running = call
        Task { @MainActor in
            if call.isCancelled() { call.fail(CancellationError()) } else { await call.run() }
            running = nil
            runNext()
        }
    }

    /// Every call there is gets `why` at once, and none begins later. The one that runs
    /// stops at its next check (`checkCut`).
    func cut(_ why: BrowserWire.Failure) {
        cuts += 1
        cutReason = why
        withdrawQuestion(BrowserWire.Failure(why.code, why.message, notRun: true))
        let calls = waiting
        waiting = []
        running?.fail(why)
        calls.forEach { $0.fail(why) }
        wheel.stopWaiting()
    }

    // MARK: - The end

    /// Closes the browser for good: every caller gets `reason`, the page stops.
    func close(_ reason: BrowserWire.Failure) {
        guard closed == nil else { return }
        ended(.closed)
        closed = reason
        let calls = waiting
        waiting = []
        running?.fail(withActed(reason))
        calls.forEach { $0.fail(reason) }
        wheel.close()
        actions.close()
        facts.end()
        placement?.release(webView)
        Self.retire(webView)
    }

    /// A crash as the call that runs tells it, with what its `act` did before.
    func withActed(_ failure: BrowserWire.Failure) -> BrowserWire.Failure {
        guard failure.code == .crashed, let acted else { return failure }
        return BrowserWire.Failure(.crashed, "\(acted.words); \(failure.message)")
    }

    /// The page's process died. Once: the last page of the grant opens again.
    /// Again within a minute: the browser is given up. Whoever takes over
    /// `webView.navigationDelegate` must pass this on.
    func webContentProcessDidTerminate() {
        guard closed == nil else { return }
        crashes += 1
        let now = clock()
        if let lastCrash, now.timeIntervalSince(lastCrash) <= Self.crashWindow {
            onCrashedAgain?()
            return
        }
        ended(.crash)
        lastCrash = now
        if let url = lastAllowedURL, isAllowed(url) { reload(url) }
    }

    /// No crash opens the last page again.
    func forgetPage() { lastAllowedURL = nil }

    /// A page is being shown. Must be passed on like the crash.
    func didShow(_ url: URL?) {
        if let url, isAllowed(url) { lastAllowedURL = url }
        facts.didShow()
        wheel.pageChanged()
        // Another host: the owner was asked about a script for the one before.
        if let question, url?.host(percentEncoded: true)?.lowercased() != question.host.lowercased() {
            withdrawQuestion(Self.pageChanged)
        }
    }

    private func isAllowed(_ url: URL) -> Bool {
        guard BrowserBoundary.isWeb(url), let host = url.host() else { return false }
        return grant?.covers(host: host) ?? false
    }
}

/// Resumes a continuation with the first answer and ignores the rest.
@MainActor
final class OneAnswer<T> {
    private var continuation: CheckedContinuation<T, Error>?

    init(_ continuation: CheckedContinuation<T, Error>) { self.continuation = continuation }

    func give(_ result: Result<T, Error>) {
        continuation?.resume(with: result)
        continuation = nil
    }
}

/// The delegate of a view no boundary has: nothing but the empty page opens.
@MainActor
private final class BrowserInstanceNavigation: NSObject, WKNavigationDelegate {
    /// For views that are over; it lives as long as they can.
    static let refusing = BrowserInstanceNavigation()

    weak var owner: BrowserInstance?

    func webView(
        _: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping @MainActor (WKNavigationActionPolicy) -> Void
    ) {
        decisionHandler(navigationAction.request.url?.absoluteString == "about:blank" ? .allow : .cancel)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        if webView === owner?.webView { owner?.webContentProcessDidTerminate() }
    }
}
