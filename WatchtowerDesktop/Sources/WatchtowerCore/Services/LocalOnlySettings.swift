import Foundation
import Yams

/// `ai.local_only` in config.yaml (Go: `config.LocalOnlyConfig`): the raw text
/// of a ticked source goes only to a model on this Mac, so no chat prompt or
/// attachment may carry it. Read only: `watchtower ai local set` is the one
/// writer. Both sides must judge a file alike, so the reader refuses what Go's
/// loader refuses.
package struct LocalOnlySettings: Equatable, Sendable {
    /// In display order, with the names Settings gives them.
    package enum Source: String, CaseIterable, Sendable {
        case slack, email, meetings

        package var name: String { rawValue.capitalized }
    }

    /// Where a piece of raw text comes from. `anySource`: text that may quote
    /// any of them (an automation's output).
    package enum Origin: Equatable, Sendable {
        case source(Source)
        case anySource
    }

    /// The ticked sources while the main switch is on, in display order.
    package let ticked: [Source]

    package static let off = Self(ticked: [])
    package static let everything = Self(ticked: Source.allCases)

    package init(ticked: [Source]) {
        self.ticked = Source.allCases.filter(ticked.contains)
    }

    package func covers(_ source: Source) -> Bool { ticked.contains(source) }

    /// The ticked sources that keep text of `origin` on this Mac; none = it may
    /// go to a chat.
    package func hiding(_ origin: Origin?) -> [Source] {
        switch origin {
        case let .source(source): covers(source) ? [source] : []
        case .anySource: ticked
        case nil: []
        }
    }

    /// Why raw text of `sources` is missing (Go: `rawKeptNotice`), each named
    /// once in display order; "" for none.
    package static func notice(_ sources: [Source]) -> String {
        let names = Source.allCases.filter(sources.contains).map(\.name)
        guard let last = names.last else { return "" }
        guard names.count > 1 else {
            return "\(last) is kept on this Mac, so its raw content isn't available here. Summaries are."
        }
        return names.dropLast().joined(separator: ", ")
            + " and \(last) are kept on this Mac, so their raw content isn't available here. Summaries are."
    }

    /// The setting as the app's config file has it now. Nothing is ticked under
    /// XCTest, so no test depends on this Mac's own file.
    package static func current() -> Self {
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
            || NSClassFromString("XCTestCase") != nil {
            return .off
        }
        return current(configPath: Constants.configPath)
    }

    /// The setting as the file at `path` has it now. A file that cannot be read,
    /// or is broken and names `local_only`, keeps every source on this Mac; one
    /// broken elsewhere holds nothing up. Go's `readLocalOnly` also remembers
    /// that the switch was on; this reader does not.
    package static func current(configPath path: String) -> Self {
        guard let data = FileManager.default.contents(atPath: path) else {
            // A missing file is an install with the defaults.
            return FileManager.default.fileExists(atPath: path) ? .everything : .off
        }
        do {
            return try read(data)
        } catch {
            // Latin-1 reads any bytes: a file that is not UTF-8 is judged too.
            let text = String(data: data, encoding: .isoLatin1) ?? "local_only"
            return text.lowercased().contains("local_only") ? .everything : .off
        }
    }

    // MARK: - Reading

    private struct Refused: Error {}

    private static func read(_ data: Data) throws -> Self {
        guard let text = String(data: data, encoding: .utf8) else { throw Refused() }
        // Go's YAML 1.2 reads only true and false as a bool: "no" is a word
        // there, which its loader refuses for the switch.
        let resolver = try Resolver.default.replacing(.bool, with: "^(?:true|True|TRUE|false|False|FALSE)$")
        guard let section = try section(in: try mapping(try Yams.load(yaml: text, resolver))) else { return .off }

        let enabled = try flag(section["enabled"])
        _ = try flag(section["on_battery"])
        let sources = try names(section["sources"]).map { name in
            guard let source = Source(rawValue: name) else { throw Refused() }
            return source
        }
        let model = try scalar(section["model"]).trimmingCharacters(in: .whitespacesAndNewlines)
        guard enabled else { return .off }
        guard !model.isEmpty else { throw Refused() }
        return Self(ticked: sources)
    }

    /// The one `local_only:` section under the one `ai:`, its keys in lower
    /// case; nil when the file does not name it. Any second spelling is
    /// refused (Go: `config.CheckLocalOnlyUnambiguous`).
    private static func section(in root: [(key: String, value: Any)]) throws -> [String: Any]? {
        guard !root.contains(where: { $0.key == "ai.local_only" || $0.key.hasPrefix("ai.local_only.") }) else { throw Refused() }
        let ais = try root.filter { $0.key == "ai" }.map { try mapping($0.value) }
        let keys = ais.flatMap { $0 }
        guard !keys.contains(where: { $0.key.hasPrefix("local_only.") }) else { throw Refused() }
        let sections = keys.filter { $0.key == "local_only" }
        guard let first = sections.first else { return nil }
        guard ais.count == 1, sections.count == 1 else { throw Refused() }
        return try Dictionary(try mapping(first.value).map { ($0.key, $0.value) }) { _, _ in throw Refused() }
    }

    /// The entries of a YAML mapping, keys in lower case and possibly
    /// repeated; none for an empty value. Anything else is refused.
    private static func mapping(_ value: Any?) throws -> [(key: String, value: Any)] {
        guard let value, !(value is NSNull) else { return [] }
        guard let map = value as? [AnyHashable: Any] else { throw Refused() }
        return map.map { (key: String(describing: $0.key.base).lowercased(), value: $0.value) }
    }

    /// viper decodes weakly: a list, or one text with commas and no spaces.
    private static func names(_ value: Any?) throws -> [String] {
        if let list = value as? [Any] { return try list.map { try scalar($0) } }
        let text = try scalar(value)
        return text.isEmpty ? [] : text.components(separatedBy: ",")
    }

    private static func flag(_ value: Any?) throws -> Bool {
        guard let value, !(value is NSNull) else { return false }
        return try ClaudeAIConnectorSwitches.weakBool(value, key: "ai.local_only")
    }

    /// A scalar as text; "" for an empty value.
    private static func scalar(_ value: Any?) throws -> String {
        guard let value, !(value is NSNull) else { return "" }
        guard let text = ClaudeAIConnectorSwitches.scalarText(value) else { throw Refused() }
        return text
    }
}

package extension IdeaMention {
    /// Whose raw text the quote is; nil when it can be none of the three. An
    /// owner's chat turn may have pasted any of them; an unknown source counts
    /// the same.
    var rawOrigin: LocalOnlySettings.Origin? {
        switch Source(rawValue: source) {
        case .slack: .source(.slack)
        case .gmail, .imap: .source(.email)
        case .meeting: .source(.meetings)
        case .jira, .linear, .owner: nil
        case .chat, nil: .anySource
        }
    }
}

package extension InboxItem {
    /// Whose raw text the snippet is (the Slack triggers are Go's
    /// `slackInboxTriggers`); nil when it can be none of the three.
    var rawOrigin: LocalOnlySettings.Origin? {
        switch triggerType {
        case "mention", "dm", "thread_reply", "reaction", "stream", "decision_made", "briefing_ready": .source(.slack)
        case "email_received", "email_cc": .source(.email)
        case "target_due": nil
        default: ["jira_", "linear_", "calendar_"].contains(where: triggerType.hasPrefix) ? nil : .anySource
        }
    }
}
