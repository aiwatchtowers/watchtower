import ChatWire
import Foundation

/// What the agent's browser does, for the big chat's live line (spec 2026-12-19-chat-finish §9): the site it is on and
/// the action the line already shows for the running browser step. Pure: the Mac reads the panel's model into the
/// primitives of `make`; nothing here opens or creates a browser.
package struct ChatBrowserActivity: Equatable, Sendable {
    /// The host alone, never the path, the query, the port or a login.
    package let site: String
    /// The text the line shows for the step, unchanged.
    package let action: String

    package init(site: String, action: String) {
        self.site = site
        self.action = action
    }

    /// The line's text while the browser works.
    package var text: String { "\(site) · \(action)" }

    /// The activity when the site may be shown: a page is there, the agent is at the wheel (not the owner, not a sign-in,
    /// not a blocked page or a page the owner must allow), and the line's current step is a browser step (`action`).
    package static func make(address: URL?, showsPage: Bool, agentAtWheel: Bool, action: String?) -> Self? {
        guard showsPage, agentAtWheel, let action, !action.isEmpty, let site = site(of: address) else { return nil }
        return Self(site: site, action: action)
    }

    /// The host of an http(s) address, lowercased; nil for anything else.
    package static func site(of url: URL?) -> String? {
        guard let url, let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https",
              let host = url.host(percentEncoded: false)?.lowercased(), !host.isEmpty else { return nil }
        return host
    }
}
