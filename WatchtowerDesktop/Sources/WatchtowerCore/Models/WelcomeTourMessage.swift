import Foundation

// The welcome tour page's bridge to the app, in pure code: what the app
// hands the page (`WelcomeTourInjected`, set as `window.WT_DATA` before the
// page runs), the mode it asks for (`WT.setMode`), and what the page posts
// back through the `tour` message handler (`WelcomeTourMessage`).

/// The page's three modes; the raw value is the page's own name.
package enum WelcomeTourMode: String, Equatable, Sendable {
    case explore
    case whereItRuns = "where"
    case flows
}

/// A message the tour page posts to the app.
package enum WelcomeTourMessage: Equatable, Sendable {
    /// The page has drawn its first frame (or is not on screen).
    case ready
    /// **Open <module>**: the catalog id of the module to show.
    case open(module: String)
    /// Escape: the owner wants the tour gone.
    case close
    /// The page switched mode itself (never an echo of `WT.setMode`).
    case mode(WelcomeTourMode)
    /// A script error or unhandled rejection in the page.
    case error(String)

    /// The message in a script message body; nil for anything else — an
    /// unknown type, a missing or mistyped field, an unknown mode, or a
    /// module id other than lowercase letters and dashes.
    package static func parse(_ body: Any) -> Self? {
        guard let body = body as? [String: Any], let type = body["type"] as? String else { return nil }
        switch type {
        case "ready":
            return .ready
        case "close":
            return .close
        case "open":
            guard let module = body["module"] as? String, isModuleID(module) else { return nil }
            return .open(module: module)
        case "mode":
            guard let raw = body["mode"] as? String, let mode = WelcomeTourMode(rawValue: raw) else { return nil }
            return .mode(mode)
        case "error":
            guard let message = body["message"] as? String else { return nil }
            return .error(message)
        default:
            return nil
        }
    }

    /// `^[a-z-]+$`.
    private static func isModuleID(_ text: String) -> Bool {
        !text.isEmpty && text.unicodeScalars.allSatisfy { ("a"..."z").contains($0) || $0 == "-" }
    }
}

/// A module the app keeps from the owner (policy, Settings, a source not
/// connected): the page shows it dimmed with `reason` in place of Open.
package struct WelcomeTourHiddenModule: Encodable, Equatable, Sendable {
    package let id: String
    package let reason: String

    package init(id: String, reason: String) {
        self.id = id
        self.reason = reason
    }
}

/// `window.WT_DATA`: the tour's data files in their own shapes (`catalog`,
/// `io`, `stories`, `where`) plus the hidden modules.
package struct WelcomeTourInjected: Encodable, Sendable {
    private struct Catalog: Encodable, Sendable {
        let modules: [WelcomeTourModule]
    }

    private let catalog: Catalog
    private let io: [String: WelcomeTourIO]
    private let stories: [WelcomeTourStory]
    private let whereItRuns: WelcomeTourWhere
    package let hidden: [WelcomeTourHiddenModule]

    private enum CodingKeys: String, CodingKey {
        case catalog, io, stories, hidden
        case whereItRuns = "where"
    }

    package init(bundle: WelcomeTourBundle, hidden: [WelcomeTourHiddenModule]) {
        catalog = Catalog(modules: bundle.modules)
        io = bundle.io
        stories = bundle.stories
        whereItRuns = bundle.whereItRuns
        self.hidden = hidden
    }

    /// The document-start script that sets `window.WT_DATA`. The data is
    /// JSON-encoded, then handed over as one JSON string literal that the
    /// page parses: no text of the data is ever spliced into the script, so
    /// nothing in it can end the literal or run.
    package func documentStartScript() throws -> String {
        guard let json = String(bytes: try JSONEncoder().encode(self), encoding: .utf8),
              let literal = String(
                  bytes: try JSONSerialization.data(withJSONObject: json, options: [.fragmentsAllowed]), encoding: .utf8
              ) else { throw EncodingError.invalidValue(self, .init(codingPath: [], debugDescription: "not UTF-8")) }
        return "window.WT_DATA = JSON.parse(\(literal));"
    }
}
