import Foundation

/// The agent browser's two chat cards (#3215) as the shared card reads them: `browser_grant` asks whether the agent may
/// open the named sites and with which logins, `browser_signin` waits for the owner to sign in to one in the browser
/// panel. Watchtower files both (Go `internal/agentbrowser`), never the model; an answer names an option, so neither
/// has a plain Approve. The names, options and answers are pinned to Go's by `testdata/chat_cards.json`.
public struct BrowserCardProposal: Equatable, Sendable {
    /// Go's `db.BrowserGrantCardTool`.
    public static let grantTool = "browser_grant"
    /// Go's `db.BrowserSigninCardTool`.
    public static let signinTool = "browser_signin"

    /// The grant card's options; rawValues are Go's labels, sent verbatim.
    public enum Option: String, CaseIterable, Codable, Sendable {
        case savedLogins = "Allow, saved logins"
        case chromeCookies = "Allow, cookies from Chrome"
        case firefoxCookies = "Allow, cookies from Firefox"
        case noCookies = "Allow, no cookies"

        /// The button's words (mockup state 9).
        public var title: String { self == .savedLogins ? "Allow, with my saved logins" : rawValue }

        /// What the option gives the agent (Go's description).
        public var help: String {
            switch self {
            case .savedLogins: "Logins saved by earlier sessions or sign-ins"
            case .chromeCookies: "Saved logins plus these domains' cookies from your Chrome (asks the Keychain)"
            case .firefoxCookies: "Saved logins plus these domains' cookies from your Firefox"
            case .noCookies: "A clean browser, signed in nowhere"
            }
        }
    }

    /// The card's sites: the ones asked for, or the ones the owner put in their place once answered.
    public let hosts: [String]
    /// The agent's reason on one line, so no line of it can pass for the card's own.
    public let reason: String
    /// The browser the card is about ("chat:7").
    public let instanceKey: String
    /// The option an answered grant card was allowed with.
    public let option: Option?
    private let asked: [String]

    /// Nil for another tool and for args this device cannot read whole: the card then offers no Allow.
    public init?(action: ChatAgentAction) {
        guard action.isBrowserCard else { return nil }
        let args = action.args
        guard let asked = args["hosts"] as? [String], !asked.isEmpty else { return nil }
        let answer = ((args["answer"] as? [String: Any])?["answers"] as? [[String: Any]])?.first
        let edited = Self.sites(answer?["other"] as? String ?? "")
        self.asked = asked
        hosts = edited.isEmpty ? asked : edited
        reason = (args["reason"] as? String ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        instanceKey = args["instance_key"] as? String ?? ""
        option = (answer?["labels"] as? [String])?.first.flatMap(Option.init)
    }

    /// The owner's answer to a grant card: `option` for the sites asked, or for the list typed in their place. Nil when
    /// that list names none.
    public func answer(_ option: Option, sites: String?) -> BrowserCardAnswer? {
        let edited = sites.map(Self.sites) ?? asked
        guard !edited.isEmpty else { return nil }
        return BrowserCardAnswer(id: "access", label: option.rawValue, other: edited == asked ? "" : edited.joined(separator: ", "))
    }

    /// A typed list of sites, separated as Go reads it: by commas, semicolons or white space.
    static func sites(_ text: String) -> [String] {
        text.split { $0 == "," || $0 == ";" || $0.isWhitespace }.map(String.init)
    }

    // MARK: - Words

    /// The card's title while it waits and its one line once settled. Watchtower's own words: the agent's reason is
    /// never among them.
    public static func headline(for action: ChatAgentAction) -> String {
        let hosts = Self(action: action)?.hosts ?? []
        if action.tool == signinTool {
            return hosts.first.map { "Sign in to \(shortHost($0))" } ?? ActionToolCatalog.title(for: signinTool)
        }
        if action.isPending { return "Let the agent open these sites?" }
        guard !hosts.isEmpty else { return ActionToolCatalog.title(for: grantTool) }
        let more = hosts.count > 2 ? " +\(hosts.count - 2)" : ""
        return "Agent's browser · " + hosts.prefix(2).map(shortHost).joined(separator: ", ") + more
    }

    /// A host as a title names it: cut in the middle, so its own domain at the end stays.
    static func shortHost(_ host: String) -> String { ActionHeadline.middleTruncated(host, limit: 60) }

    public static func statusLabel(for action: ChatAgentAction) -> String {
        let signin = action.tool == signinTool
        switch action.status {
        case "pending": return "Waiting for you"
        case "approved", "executing": return "Sending your answer…"
        case "applied": return signin ? "Done" : "Allowed"
        case "rejected": return signin ? "Cancelled" : "Denied"
        case "failed": return "Closed"
        default: return action.status
        }
    }
}

/// The answer a browser card sends, in the shape of the Inbox ask's (Go `asks` answers): one question, one label and,
/// for a grant, the owner's own list of sites.
public struct BrowserCardAnswer: Codable, Hashable, Sendable {
    public struct Item: Codable, Hashable, Sendable {
        public let id: String
        public let labels: [String]
        public let other: String
    }

    public let answers: [Item]

    init(id: String, label: String, other: String = "") {
        answers = [Item(id: id, labels: [label], other: other)]
    }

    /// A sign-in card's Done.
    public static let signinDone = Self(id: "signin", label: "Done")

    /// The answer as the Mac's `actions approve --patch` carries it. It never says who answered: Go adds that.
    public var patch: String? {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        guard let data = try? encoder.encode(["answer": self]) else { return nil }
        return String(data: data, encoding: .utf8)
    }
}

extension ChatAgentAction {
    /// One of the agent browser's cards (`BrowserCardProposal`): an approve needs the card's answer, so no plain Approve
    /// and no Approve all.
    public var isBrowserCard: Bool {
        tool == BrowserCardProposal.grantTool || tool == BrowserCardProposal.signinTool
    }
}
