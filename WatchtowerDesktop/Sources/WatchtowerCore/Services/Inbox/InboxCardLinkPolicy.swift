import Foundation
import WatchtowerChatText

/// The press-time check of a card link (`link`, an action's `open`). Go
/// refuses any other link at write time; this is defence in depth against a
/// row written some other way: http(s) to a host, a `watchtower-nav://` link
/// to a screen the main window shows, or one of the known Settings links
/// (`settingsLinks`) when the card's screen set has `settings`. Never `file`,
/// `smb`, `mailto`, `slack` or a relative URL.
package enum InboxCardLinkPolicy {
    package static func permits(_ url: URL, navScreens: Set<String>) -> Bool {
        route(url, navScreens: navScreens) != nil
    }

    /// Where a permitted link goes.
    package enum Route: Equatable, Sendable {
        /// An app screen, rebuilt as `watchtower-nav://<screen>`: `NavLink`
        /// compares the scheme as written, and an author may write it in caps.
        case screen(URL)
        /// A Settings tab, scrolled to `anchor`.
        case settings(tab: SettingsTab, anchor: SettingsAnchor?)
        case web(URL)
    }

    /// The nav host of a Settings link. Only Inbox cards carry it in their
    /// screen set (`AppState.inboxCardScreenIDs`); chat and Markdown do not.
    package static let settingsHost = "settings"

    /// The Settings links a card may carry, by the URL's path and fragment
    /// (`watchtower-nav://settings/mobile#always-on-host`). Any other
    /// `settings/…` link is refused like an unknown screen.
    private static let settingsLinks: [String: Route] = [
        "/mobile#always-on-host": .settings(tab: .mobile, anchor: .alwaysOnHost)
    ]

    /// What a press opens; nil when the link is refused.
    package static func route(_ url: URL, navScreens: Set<String>) -> Route? {
        // `URL.scheme` keeps the author's casing.
        switch url.scheme?.lowercased() {
        case "http", "https":
            return (url.host ?? "").isEmpty ? nil : .web(url)
        case NavLink.scheme:
            guard let screen = url.host, navScreens.contains(screen) else { return nil }
            if screen == settingsHost {
                return settingsLinks[url.path + "#" + (url.fragment ?? "")]
            }
            return .screen(NavLink.url(screen))
        default:
            return nil
        }
    }
}
