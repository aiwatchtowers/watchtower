import Foundation
import Observation
import WebKit

/// What the panel shows of a browser's page, which neither the web view nor the
/// boundary can be observed for. Owned by the instance; one for all its views.
@MainActor
@Observable
final class BrowserPageFacts {
    /// Where the agent last acted: a point of the view from its top left, and how
    /// large the view then was. The point means nothing at another size.
    struct Act: Equatable {
        let label: String
        let point: CGPoint
        let size: CGSize
    }

    /// Goes up whenever another page is there, the blocked one included, or none.
    private(set) var shows = 0
    private(set) var title = ""
    private(set) var url: URL?
    private(set) var canGoBack = false
    private(set) var canGoForward = false
    private(set) var isLoading = false
    /// Gone with the page it was on.
    private(set) var lastAct: Act?
    /// Why the last load brought no page, until the next one starts.
    private(set) var failure: String?
    /// The agent opened a page with success, in whatever view of the browser.
    private(set) var hasOpened = false

    @ObservationIgnored private var observations: [NSKeyValueObservation] = []

    /// Tells of `view` from now on, and of no other: a new grant has a new one.
    func follow(_ view: WKWebView) {
        observations = [
            view.observe(\.title, options: [.initial]) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.title = view.title ?? "" }
            },
            view.observe(\.url, options: [.initial]) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.url = view.url }
            },
            view.observe(\.canGoBack, options: [.initial]) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.canGoBack = view.canGoBack }
            },
            view.observe(\.canGoForward, options: [.initial]) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.canGoForward = view.canGoForward }
            },
            view.observe(\.isLoading, options: [.initial]) { [weak self] view, _ in
                MainActor.assumeIsolated { self?.isLoading = view.isLoading }
            }
        ]
        didShow()
    }

    /// The browser is closed: nothing of its page is told any more.
    func end() {
        observations = []
        (url, title, canGoBack, canGoForward, isLoading) = (nil, "", false, false, false)
        didShow()
    }

    func didShow() {
        shows += 1
        (lastAct, failure) = (nil, nil)
    }

    func didStart() { failure = nil }

    func didFail(_ error: Error) {
        let error = error as NSError
        // Another load took its place, or the boundary refused what came.
        if error.code == NSURLErrorCancelled || (error.domain == "WebKitErrorDomain" && error.code == 102) { return }
        failure = error.localizedDescription
    }

    func didOpen() { hasOpened = true }

    func didAct(_ label: String, at point: CGPoint, in size: CGSize) {
        lastAct = Act(label: label, point: point, size: size)
    }
}
