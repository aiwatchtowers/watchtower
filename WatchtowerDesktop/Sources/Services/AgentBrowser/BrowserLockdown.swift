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

    /// What Safari has behind the engine's own words. Without it pages take the view for
    /// a broken or unknown browser. It is the engine it says it is, so nothing more:
    /// a site that wants no embedded browser may still refuse it.
    static let userAgentSuffix: String = {
        let system = ProcessInfo.processInfo.operatingSystemVersion
        // Safari has the number of the system since 26, and was three ahead before.
        let major = system.majorVersion >= 26 ? system.majorVersion : system.majorVersion + 3
        return "Version/\(major).\(system.minorVersion) Safari/605.1.15"
    }()

    static func configuration(_ store: WKWebsiteDataStore) -> WKWebViewConfiguration {
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = store
        configuration.applicationNameForUserAgent = userAgentSuffix
        // A failure shows again in `failure(in:)`, which no grant gets past.
        _ = failure(in: configuration.preferences)
        setKeepsPages(false, in: configuration.preferences)
        configuration.preferences.javaScriptCanOpenWindowsAutomatically = false
        configuration.allowsAirPlayForMediaPlayback = false
        configuration.userContentController.addUserScript(
            WKUserScript(source: HTMLPreviewPolicy.removeWebRTC, injectionTime: .atDocumentStart, forMainFrameOnly: false)
        )
        return configuration
    }

    // MARK: - Pages kept for going back

    /// Not public. WebKit keeps a page that was left, with its frames, and lets it
    /// run on when history goes back to it, without a request the rules could stop.
    private static let setUsesPageCache = NSSelectorFromString("_setUsesPageCache:")
    static let usesPageCache = NSSelectorFromString("_usesPageCache")

    /// Whether that may happen; also when WebKit does not tell. No sign-in opens
    /// then: its frames could come back after the close.
    static func keepsPages(_ preferences: WKPreferences, getter: Selector = usesPageCache) -> Bool {
        guard preferences.responds(to: getter) else { return true }
        typealias Getter = @convention(c) (AnyObject, Selector) -> Bool
        return unsafeBitCast(preferences.method(for: getter), to: Getter.self)(preferences, getter)
    }

    /// Nothing where WebKit has no such switch; `keepsPages` tells.
    static func setKeepsPages(_ keeps: Bool, in preferences: WKPreferences) {
        guard preferences.responds(to: setUsesPageCache) else { return }
        typealias Setter = @convention(c) (AnyObject, Selector, Bool) -> Void
        unsafeBitCast(preferences.method(for: setUsesPageCache), to: Setter.self)(preferences, setUsesPageCache, keeps)
    }

    // MARK: - Features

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
