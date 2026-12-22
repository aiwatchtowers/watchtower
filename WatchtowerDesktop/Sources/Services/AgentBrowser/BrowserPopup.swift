import Observation
import WebKit

/// A sign-in window (spec §5): a view over the page that the page opened under the
/// owner's own press, so that `window.opener` works. No `NSWindow` opens.
///
/// Its view is made from the configuration WebKit passed in, with nothing added: the
/// rule list, the scripts and the switches of `BrowserLockdown` come with it. It is the
/// delegate of its own view and asks the page's boundary for every address, so the
/// same rules apply. No command sees it: commands use the page's view only.
///
/// It may share the page's web process, so it is closed by taking its view away and
/// never by ending the process. One at a time: a new one replaces the old, whose late
/// callbacks then do nothing.
@MainActor
@Observable
final class BrowserPopup: NSObject {
    let view: WKWebView
    /// What it shows, or the address it was refused and shows the blocked page for.
    private(set) var shown: URL?
    /// Downloads and files it was refused.
    @ObservationIgnored private(set) var refusals = 0
    @ObservationIgnored private(set) var isClosed = false
    /// The load of the blocked page, whose commit names the page before it.
    @ObservationIgnored private var blockedPage: WKNavigation?
    @ObservationIgnored private weak var instance: BrowserInstance?
    @ObservationIgnored private weak var boundary: BrowserBoundary?

    var host: String? { shown?.host(percentEncoded: true) }

    init(_ configuration: WKWebViewConfiguration, of instance: BrowserInstance, boundary: BrowserBoundary) {
        let view = BrowserWebView(frame: instance.webView.frame, configuration: configuration)
        view.allowsLinkPreview = false
        view.browser = instance
        // Its page does not take the keyboard from the page under it; the owner's click
        // in it does that in any case.
        view.mayTakeKeyboard = false
        self.view = view
        self.instance = instance
        self.boundary = boundary
        super.init()
        view.navigationDelegate = self
        view.uiDelegate = self
    }

    /// Takes the view away. The page under it stays.
    func close() {
        guard !isClosed else { return }
        isClosed = true
        view.stopLoading()
        view.loadHTMLString("", baseURL: nil)
        view.removeFromSuperview()
        instance?.popupClosed(self)
    }

    /// The popup of now, and `webView` its view.
    private func isCurrent(_ webView: WKWebView) -> Bool {
        guard webView === view, !isClosed, let instance, instance.closed == nil, instance.popup === self else { return false }
        return instance.boundary as? BrowserBoundary === boundary
    }

    private func mayLoad(_ url: URL, inMainFrame: Bool) -> Bool {
        boundary?.mayLoad(url, inMainFrame: inMainFrame) ?? false
    }

    private func showBlocked(_ url: URL) {
        guard let boundary else { return }
        shown = url
        blockedPage = view.loadHTMLString(
            BrowserBoundary.blockedPage(BrowserBoundary.name(url), because: boundary.reason(url)), baseURL: nil
        )
    }

    /// Camera and microphone: never.
    func decideCapture(_ decisionHandler: @MainActor (WKPermissionDecision) -> Void) { decisionHandler(.deny) }
}

// MARK: - Navigations

extension BrowserPopup: WKNavigationDelegate {
    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping @MainActor (WKNavigationActionPolicy) -> Void
    ) {
        guard let url = navigationAction.request.url else { return decisionHandler(.cancel) }
        // What `close` loads, and the blocked page.
        let isBlank = url.absoluteString == "about:blank"
        guard isCurrent(webView) else { return decisionHandler(isBlank ? .allow : .cancel) }
        if navigationAction.shouldPerformDownload {
            refusals += 1
            return decisionHandler(.cancel)
        }
        let isMainFrame = navigationAction.targetFrame?.isMainFrame ?? true
        if mayLoad(url, inMainFrame: isMainFrame) { return decisionHandler(.allow) }
        decisionHandler(.cancel)
        if navigationAction.targetFrame?.isMainFrame == true { showBlocked(url) }
    }

    /// Only a page to show: the browser saves no files.
    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationResponse: WKNavigationResponse,
        decisionHandler: @escaping @MainActor (WKNavigationResponsePolicy) -> Void
    ) {
        let response = navigationResponse.response
        let disposition = (response as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition") ?? ""
        let isFile = disposition.trimmingCharacters(in: .whitespaces).lowercased().hasPrefix("attachment")
        let isAllowed = isCurrent(webView) && response.url.map {
            mayLoad($0, inMainFrame: navigationResponse.isForMainFrame)
        } ?? false
        if isAllowed, !navigationResponse.canShowMIMEType || isFile { refusals += 1 }
        decisionHandler(isAllowed && navigationResponse.canShowMIMEType && !isFile ? .allow : .cancel)
    }

    /// The page committed, not `webView.url`, which may already name the next one on its way.
    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation?) {
        guard isCurrent(webView), !isBlockedPage(navigation),
              let url = boundary?.committed(in: webView), BrowserBoundary.isWeb(url) else { return }
        // The wheel may have come back while it was on its way.
        guard mayLoad(url, inMainFrame: true) else {
            view.stopLoading()
            return showBlocked(url)
        }
        (shown, blockedPage) = (url, nil)
    }

    /// The same page as at its commit; a page on its way changes nothing here.
    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation?) {
        guard isCurrent(webView), !isBlockedPage(navigation), let url = boundary?.committed(in: webView),
              BrowserBoundary.isWeb(url), mayLoad(url, inMainFrame: true) else { return }
        shown = url
    }

    /// The blocked page shows `shown`; the history still has the page before it.
    private func isBlockedPage(_ navigation: WKNavigation?) -> Bool {
        guard let blockedPage else { return false }
        return navigation === blockedPage || view.url?.absoluteString == "about:blank"
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard isCurrent(webView) else { return }
        close()
    }
}

// MARK: - Windows and dialogs

extension BrowserPopup: WKUIDelegate {
    /// A new window of the popup loads in the popup.
    func webView(
        _ webView: WKWebView,
        createWebViewWith _: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures _: WKWindowFeatures
    ) -> WKWebView? {
        // Checked before the load: WebKit may connect to the address before it asks
        // the navigation delegate.
        guard isCurrent(webView), boundary?.ownerMayRoam == true, let url = navigationAction.request.url,
              mayLoad(url, inMainFrame: true) else { return nil }
        webView.load(navigationAction.request)
        return nil
    }

    func webViewDidClose(_ webView: WKWebView) {
        guard isCurrent(webView) else { return }
        close()
    }

    // The agent hears of no dialog of a sign-in window.

    func webView(
        _: WKWebView,
        runJavaScriptAlertPanelWithMessage _: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor () -> Void
    ) { completionHandler() }

    func webView(
        _: WKWebView,
        runJavaScriptConfirmPanelWithMessage _: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) { completionHandler(false) }

    func webView(
        _: WKWebView,
        runJavaScriptTextInputPanelWithPrompt _: String,
        defaultText _: String?,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (String?) -> Void
    ) { completionHandler(nil) }

    /// "Leave this page?" is answered with yes. Not public, as in `BrowserBoundary`.
    @objc(_webView:runBeforeUnloadConfirmPanelWithMessage:initiatedByFrame:completionHandler:)
    func webView(
        _: WKWebView,
        runBeforeUnloadConfirmPanelWithMessage _: String,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor (Bool) -> Void
    ) { completionHandler(true) }

    func webView(
        _: WKWebView,
        runOpenPanelWith _: WKOpenPanelParameters,
        initiatedByFrame _: WKFrameInfo,
        completionHandler: @escaping @MainActor ([URL]?) -> Void
    ) {
        refusals += 1
        completionHandler(nil)
    }

    func webView(
        _: WKWebView,
        requestMediaCapturePermissionFor _: WKSecurityOrigin,
        initiatedByFrame _: WKFrameInfo,
        type _: WKMediaCaptureType,
        decisionHandler: @escaping @MainActor (WKPermissionDecision) -> Void
    ) { decideCapture(decisionHandler) }
}
