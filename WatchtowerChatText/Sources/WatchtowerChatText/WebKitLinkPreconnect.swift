#if os(macOS)
import Foundation

/// WebKit's link preconnect (#1203). When a page activates a link, WebKit
/// opens a connection to the link's host before the navigation policy is
/// asked and outside the content rules, so even a cancelled navigation —
/// a script's `a.click()` on a link that is detached, inside a shadow root
/// or anywhere else — carries text out in a host name. The Mac's sandboxed
/// html views turn it off in their preferences.
///
/// Mac only: App Store review refuses private API (guideline 2.5.1) and scans the binary for selector names, so
/// none of this is compiled for iOS (#3347); the phone's artifact viewer runs without JavaScript instead.
///
/// No public API: it takes a `WKPreferences` as an `NSObject` and reaches
/// the experimental-feature switch through its selectors, so this package
/// stays free of WebKit.
public enum WebKitLinkPreconnect {
    /// The experimental-feature key.
    public static let featureKey = "LinkPreconnect"

    /// Turns link preconnect off in `preferences` (a `WKPreferences`). Nil
    /// when it is off, else why not (a WebKit without the feature or its
    /// selectors): the caller logs it, and a test pins the WebKit in use.
    @MainActor
    public static func disable(in preferences: NSObject, featureKey: String = featureKey) -> String? {
        setEnabled(false, in: preferences, featureKey: featureKey)
    }

    /// Sets link preconnect in `preferences` (a test turns it back on for its
    /// control). Nil when it reads `enabled` afterwards, else why not.
    @MainActor
    public static func setEnabled(_ enabled: Bool, in preferences: NSObject, featureKey: String = featureKey) -> String? {
        let feature: NSObject
        switch self.feature(featureKey, of: preferences) {
        case let .success(found): feature = found
        case let .failure(reason): return reason.text
        }
        typealias Setter = @convention(c) (AnyObject, Selector, Bool, AnyObject) -> Void
        unsafeBitCast(preferences.method(for: setter), to: Setter.self)(preferences, setter, enabled, feature)
        let now = read(feature, in: preferences)
        return now == enabled ? nil : "\(featureKey) still reads \(now)"
    }

    /// Whether link preconnect is on in `preferences`; true when it cannot be
    /// read (it is on unless shown off).
    @MainActor
    public static func isEnabled(in preferences: NSObject, featureKey: String = featureKey) -> Bool {
        guard case let .success(feature) = self.feature(featureKey, of: preferences) else { return true }
        return read(feature, in: preferences)
    }

    private struct Missing: Error { let text: String }
    private static let list = NSSelectorFromString("_features")
    private static let setter = NSSelectorFromString("_setEnabled:forFeature:")
    private static let getter = NSSelectorFromString("_isEnabledForFeature:")
    /// A feature's `key`; checked before KVC so a renamed property fails safe, never raises.
    private static let keyGetter = NSSelectorFromString("key")

    private static func feature(_ key: String, of preferences: NSObject) -> Result<NSObject, Missing> {
        let type: AnyObject = Swift.type(of: preferences)
        guard type.responds(to: list), preferences.responds(to: setter), preferences.responds(to: getter) else {
            return .failure(Missing(text: "the preferences have no feature selectors"))
        }
        guard let features = type.perform(list)?.takeUnretainedValue() as? [NSObject],
              let feature = features.first(where: {
                  $0.responds(to: keyGetter) && ($0.value(forKey: "key") as? String) == key
              }) else {
            return .failure(Missing(text: "WebKit has no \(key) feature"))
        }
        return .success(feature)
    }

    private static func read(_ feature: NSObject, in preferences: NSObject) -> Bool {
        typealias Getter = @convention(c) (AnyObject, Selector, AnyObject) -> Bool
        return unsafeBitCast(preferences.method(for: getter), to: Getter.self)(preferences, getter, feature)
    }
}
#endif
