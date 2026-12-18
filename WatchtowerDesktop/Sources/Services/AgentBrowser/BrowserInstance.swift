import Foundation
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
    func covers(host raw: String) -> Bool {
        var host = raw.lowercased()
        while host.hasSuffix(".") { host.removeLast() }
        return domains.contains { domain in
            !domain.isEmpty && (host == domain || host.hasSuffix("." + domain))
        }
    }
}

/// The network boundary of one browser. `apply` is all or nothing: when it
/// throws, what was allowed before still is and nothing more.
@MainActor
protocol BrowserBoundaryApplying: AnyObject {
    func apply(domains: [String], signin: [String], signinOpen: Bool) async throws
}

/// Stands in until there is a real boundary: every grant is refused, so nothing
/// is ever opened without one.
@MainActor
final class NoBrowserBoundary: BrowserBoundaryApplying {
    nonisolated init() {}

    func apply(domains _: [String], signin _: [String], signinOpen _: Bool) async throws {
        throw BrowserWire.Failure(.failed, "this version of Watchtower cannot open pages for agents yet")
    }
}

/// One browser: a web view with its own cookies, kept in memory only, and one
/// queue of calls. It belongs to one session or chat and is never reused: a
/// closed one stays closed, the next has a new `id`.
@MainActor
final class BrowserInstance {
    let key: BrowserKey
    let id = UUID()
    let webView: WKWebView
    private(set) var grant: LiveGrant?
    /// Why the browser is closed; nil while it is open.
    private(set) var closed: BrowserWire.Failure?
    /// The last page of the grant that was shown: what a reload after a crash opens.
    private(set) var lastAllowedURL: URL?

    var boundary: BrowserBoundaryApplying?
    /// The second crash within `crashWindow`.
    var onCrashedAgain: (() -> Void)?
    /// Opens a page after a crash (a seam for tests).
    lazy var reload: (URL) -> Void = { [weak self] url in _ = self?.webView.load(URLRequest(url: url)) }

    static let crashWindow: TimeInterval = 60

    private let clock: () -> Date
    private let navigation = BrowserInstanceNavigation()
    private var lastCrash: Date?
    private var waiting: [Call] = []
    private var running: Call?

    init(key: BrowserKey, clock: @escaping () -> Date) {
        self.key = key
        self.clock = clock
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = .nonPersistent()
        webView = WKWebView(frame: CGRect(x: 0, y: 0, width: 1280, height: 800), configuration: configuration)
        navigation.owner = self
        webView.navigationDelegate = navigation
        if let blank = URL(string: "about:blank") { webView.load(URLRequest(url: blank)) }
    }

    func install(_ grant: LiveGrant) {
        guard closed == nil else { return }
        self.grant = grant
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
    func enqueue<T>(_ op: @escaping @MainActor () async throws -> T) async throws -> T {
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
                runNext()
            }
        } onCancel: {
            // At once: the call's turn may come before the drop does.
            cancelled.withLock { $0 = true }
            Task { @MainActor in self.drop(id) }
        }
    }

    private func drop(_ id: UUID) {
        guard let index = waiting.firstIndex(where: { $0.id == id }) else { return }
        waiting.remove(at: index).fail(CancellationError())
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

    // MARK: - The end

    /// Closes the browser for good: every caller gets `reason`, the page stops.
    func close(_ reason: BrowserWire.Failure) {
        guard closed == nil else { return }
        closed = reason
        let calls = waiting
        waiting = []
        running?.fail(reason)
        calls.forEach { $0.fail(reason) }
        webView.navigationDelegate = nil
        webView.stopLoading()
        webView.loadHTMLString("", baseURL: nil)
        webView.removeFromSuperview()
    }

    /// The page's process died. Once: the last page of the grant opens again.
    /// Again within a minute: the browser is given up. Whoever takes over
    /// `webView.navigationDelegate` must pass this on.
    func webContentProcessDidTerminate() {
        guard closed == nil else { return }
        let now = clock()
        if let lastCrash, now.timeIntervalSince(lastCrash) <= Self.crashWindow {
            onCrashedAgain?()
            return
        }
        lastCrash = now
        if let url = lastAllowedURL, isAllowed(url) { reload(url) }
    }

    /// A page is being shown. Must be passed on like the crash.
    func didShow(_ url: URL?) {
        if let url, isAllowed(url) { lastAllowedURL = url }
    }

    private func isAllowed(_ url: URL) -> Bool {
        guard url.scheme == "https" || url.scheme == "http", let host = url.host() else { return false }
        return grant?.covers(host: host) ?? false
    }
}

/// Resumes a continuation with the first answer and ignores the rest.
@MainActor
private final class OneAnswer<T> {
    private var continuation: CheckedContinuation<T, Error>?

    init(_ continuation: CheckedContinuation<T, Error>) { self.continuation = continuation }

    func give(_ result: Result<T, Error>) {
        continuation?.resume(with: result)
        continuation = nil
    }
}

@MainActor
private final class BrowserInstanceNavigation: NSObject, WKNavigationDelegate {
    weak var owner: BrowserInstance?

    func webViewWebContentProcessDidTerminate(_: WKWebView) {
        owner?.webContentProcessDidTerminate()
    }

    func webView(_ webView: WKWebView, didCommit _: WKNavigation?) {
        owner?.didShow(webView.url)
    }
}
