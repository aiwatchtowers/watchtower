import Foundation
import WatchtowerChatText
import WebKit

/// What a page could reach the network with past the content rules, turned off
/// before the view is made.
@MainActor
enum BrowserLockdown {
    /// Off wherever WebKit has them. Workers a page leaves running would outlive
    /// it and keep the rules they started with; WebTransport and the early hints'
    /// preconnect are not known to ask the rules.
    static let features = [
        "ServiceWorkersEnabled", "SharedWorkerEnabled", "WebTransportEnabled", "LinkPreconnectEarlyHintsEnabled"
    ]

    static func configuration(_ store: WKWebsiteDataStore) -> WKWebViewConfiguration {
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = store
        // A failure shows again in `failure(in:)`, which no grant gets past.
        _ = failure(in: configuration.preferences)
        configuration.preferences.javaScriptCanOpenWindowsAutomatically = false
        configuration.allowsAirPlayForMediaPlayback = false
        configuration.userContentController.addUserScript(
            WKUserScript(source: HTMLPreviewPolicy.removeWebRTC, injectionTime: .atDocumentStart, forMainFrameOnly: false)
        )
        return configuration
    }

    /// Turns it all off; nil when it is off, else what is not.
    static func failure(in preferences: WKPreferences, features: [String] = features) -> String? {
        if let failure = SandboxedHTMLView.lockDown(preferences) { return failure }
        if let failure = WebKitLinkPreconnect.disable(in: preferences) { return failure }
        let known = known(preferences)
        for feature in features where known.contains(feature) {
            if let failure = WebKitLinkPreconnect.disable(in: preferences, featureKey: feature) { return failure }
        }
        return nil
    }

    /// The features this WebKit has. `WebKitLinkPreconnect` fails before this is
    /// asked when they cannot be read.
    private static func known(_ preferences: WKPreferences) -> Set<String> {
        let type: AnyObject = Swift.type(of: preferences)
        let list = NSSelectorFromString("_features"), key = NSSelectorFromString("key")
        guard type.responds(to: list), let all = type.perform(list)?.takeUnretainedValue() as? [NSObject] else { return [] }
        return Set(all.filter { $0.responds(to: key) }.compactMap { $0.value(forKey: "key") as? String })
    }
}
