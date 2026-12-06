import WebKit

/// WebKit's link preconnect (#1203). When a page activates a link, WebKit
/// opens a connection to the link's host before the navigation policy is
/// asked and outside the content rules, so even a cancelled navigation —
/// a script's `a.click()` on a link that is detached, inside a shadow root
/// or anywhere else — carries text out in a host name. The sandboxed html
/// views (the Mac's `SandboxedHTMLView`, the phone's
/// `SandboxedArtifactWebView`) turn it off in their preferences.
public enum WebKitLinkPreconnect {
    /// The experimental-feature key (no public API).
    public static let featureKey = "LinkPreconnect"

    /// Turns link preconnect off in `preferences`. Nil when it is off, else
    /// why not (a WebKit without the feature or its selectors): the caller
    /// logs it, and a test pins the WebKit in use.
    @MainActor
    public static func disable(in preferences: WKPreferences, featureKey: String = featureKey) -> String? {
        setEnabled(false, in: preferences, featureKey: featureKey)
    }

    /// Sets link preconnect in `preferences` (a test turns it back on for its
    /// control). Nil when it reads `enabled` afterwards, else why not.
    @MainActor
    public static func setEnabled(_ enabled: Bool, in preferences: WKPreferences, featureKey: String = featureKey) -> String? {
        let list = NSSelectorFromString("_features")
        let set = NSSelectorFromString("_setEnabled:forFeature:")
        let get = NSSelectorFromString("_isEnabledForFeature:")
        guard WKPreferences.responds(to: list), preferences.responds(to: set), preferences.responds(to: get) else {
            return "WKPreferences has no feature selectors"
        }
        guard let features = WKPreferences.perform(list)?.takeUnretainedValue() as? [NSObject],
              let feature = features.first(where: { ($0.value(forKey: "key") as? String) == featureKey }) else {
            return "WebKit has no \(featureKey) feature"
        }
        typealias Setter = @convention(c) (AnyObject, Selector, Bool, AnyObject) -> Void
        typealias Getter = @convention(c) (AnyObject, Selector, AnyObject) -> Bool
        unsafeBitCast(preferences.method(for: set), to: Setter.self)(preferences, set, enabled, feature)
        let now = unsafeBitCast(preferences.method(for: get), to: Getter.self)(preferences, get, feature)
        return now == enabled ? nil : "\(featureKey) still reads \(now)"
    }
}
