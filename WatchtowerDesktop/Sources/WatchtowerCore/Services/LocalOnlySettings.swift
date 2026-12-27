import Foundation
import os
import Yams

/// `ai.local_only` in config.yaml (Go: `config.LocalOnlyConfig`): the raw text
/// of a ticked source is kept from cloud models, so no chat prompt or
/// attachment may carry it (Go's `when_unavailable` covers Watchtower's own
/// calls only). Read only: `watchtower ai local set` is the one writer. Both sides must judge a file alike, so the reader refuses what Go's
/// loader refuses.
package struct LocalOnlySettings: Equatable, Sendable {
    /// In display order, with the names Settings gives them.
    package enum Source: String, CaseIterable, Decodable, Sendable {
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

    /// "Slack, Email and Meetings": each source once, in display order; "" for
    /// none.
    package static func names(_ sources: [Source]) -> String {
        let names = Source.allCases.filter(sources.contains).map(\.name)
        guard let last = names.last, names.count > 1 else { return names.joined() }
        return names.dropLast().joined(separator: ", ") + " and " + last
    }

    /// Why raw text of `sources` is missing (Go: `rawKeptNotice`); "" for none.
    package static func notice(_ sources: [Source]) -> String {
        switch Set(sources).count {
        case 0: ""
        case 1: "\(names(sources)) is kept on this Mac, so its raw content isn't available here. Summaries are."
        default: "\(names(sources)) are kept on this Mac, so their raw content isn't available here. Summaries are."
        }
    }

    /// A source an automation run may hold raw text of, and the step it came by
    /// (Go: `rawRead`).
    package struct ScriptRead: Decodable, Equatable, Sendable {
        package let source: Source
        package let by: String

        package init(source: Source, by: String) {
            self.source = source
            self.by = by
        }
    }

    /// Why a run that made `reads` may not use a cloud model now; nil when it
    /// may (Go: `tools.KeptAfterRead`, the same words).
    package func refusal(after reads: [ScriptRead]) -> String? {
        let kept = reads.filter { covers($0.source) }
        let sources = Source.allCases.filter { source in kept.contains { $0.source == source } }.map(\.name)
        guard !sources.isEmpty else { return nil }
        var steps: [String] = []
        for read in kept where !steps.contains(read.by) { steps.append(read.by) }
        func list(_ words: [String]) -> String {
            words.count < 2 ? words.joined() : words.dropLast().joined(separator: ", ") + " and " + words[words.count - 1]
        }
        let (verb, pronoun) = sources.count > 1 ? ("are", "them") : ("is", "it")
        return "\(list(sources)) \(verb) kept on this Mac, and this run may have read \(pronoun) with \(list(steps)), "
            + "so it can no longer use a cloud model. Use llm(), which runs on this Mac, or untick \(list(sources)) "
            + "in Settings → AI → On This Mac Only."
    }

    /// The file `current()` reads inside a test's `$testConfigPath.withValue`.
    @TaskLocal package static var testConfigPath: String?

    /// The setting as the app's config file has it now. Nothing is ticked under
    /// XCTest, so no test depends on this Mac's own file.
    package static func current() -> Self {
        if let testConfigPath { return current(configPath: testConfigPath) }
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
            || NSClassFromString("XCTestCase") != nil {
            return .off
        }
        return current(configPath: Constants.configPath)
    }

    /// The setting as the file at `path` has it now. A file that cannot be read,
    /// or is broken and names `local_only`, keeps every source on this Mac; one
    /// broken elsewhere holds nothing up. Once this process has read the switch
    /// as on, and until it reads a file that loads and says off, any file that does not say otherwise keeps them all too: a file
    /// caught while something writes it is missing, empty or cut, and reads as
    /// the switch being off (Go: `readLocalOnly`). `LocalOnlyMarker` says the same
    /// to an app that starts later.
    package static func current(configPath path: String) -> Self {
        let wasOn = seenOn.withLock { $0.contains(path) } || LocalOnlyMarker.exists(for: path)
        guard let data = FileManager.default.contents(atPath: path) else {
            // A missing file is an install with the defaults.
            return wasOn || FileManager.default.fileExists(atPath: path) ? .everything : .off
        }
        do {
            let file = try read(data)
            // Refused over a key elsewhere: Go cannot read it either, and holds
            // everything unless the switch was never on.
            guard file.loads else { return wasOn || file.enabled ? .everything : .off }
            if wasOn && !file.saysEnabled { return .everything }
            if file.enabled {
                seenOn.withLock { _ = $0.insert(path) }
                LocalOnlyMarker.keepOrLog(for: path)
            } else if file.saysEnabled {
                seenOn.withLock { _ = $0.remove(path) }
            }
            return file.settings
        } catch {
            if wasOn { return .everything }
            // Latin-1 reads any bytes: a file that is not UTF-8 is judged too.
            let text = String(data: data, encoding: .isoLatin1) ?? "local_only"
            return text.lowercased().contains("local_only") ? .everything : .off
        }
    }

    /// The file says, right now, that the switch is on.
    static func saysOn(configPath path: String) -> Bool {
        guard let data = FileManager.default.contents(atPath: path) else { return false }
        return (try? read(data))?.enabled ?? false
    }

    // MARK: - Reading

    /// The files this process has read with the switch on and not cleanly off
    /// since (Go: `localOnlySeenOn`). By path, so a test's
    /// own file starts anew.
    private static let seenOn = OSAllocatedUnfairLock(initialState: Set<String>())

    private struct Refused: Error {}

    /// A file that decodes. `saysEnabled`: it gives the key a value (Go:
    /// `config.LocalOnlySpelled`). `loads`: Go takes the whole file.
    private struct File {
        var settings = LocalOnlySettings.off
        var enabled = false
        var saysEnabled = false
        var loads: Bool
    }

    private static func read(_ data: Data) throws -> File {
        guard let text = String(data: data, encoding: .utf8) else { throw Refused() }
        // Go's YAML 1.2 reads only true and false as a bool: "no" is a word
        // there, which its loader refuses for the switch. Nor is "8:30" a number.
        let resolver = try Resolver.default
            .replacing(.bool, with: "^(?:true|True|TRUE|false|False|FALSE)$")
            .replacing(.int, with: "^[-+]?(?:0b[0-1_]+|0o?[0-7_]+|0|[1-9][0-9_]*|0x[0-9a-fA-F_]+)$")
        let root = try Yams.load(yaml: text, resolver)
        let loads = ConfigShape.accepts(root)
        guard let section = try section(in: try mapping(root)) else { return File(loads: loads) }

        let enabled = try mainSwitch(section["enabled"])
        _ = try flag(section["on_battery"])
        let sources = try names(section["sources"]).map { name in
            guard let source = Source(rawValue: name) else { throw Refused() }
            return source
        }
        let model = try scalar(section["model"]).trimmingCharacters(in: .whitespacesAndNewlines)
        // "sources: []" is nothing ticked; no list, or an empty text or mapping
        // in its place, is a damaged file.
        let namesSources = section["sources"] is [Any] || !sources.isEmpty
        guard !enabled || (!model.isEmpty && namesSources) else { throw Refused() }
        let saysEnabled = section["enabled"].map { !($0 is NSNull) } ?? false
        return File(settings: enabled ? Self(ticked: sources) : .off, enabled: enabled, saysEnabled: saysEnabled, loads: loads)
    }

    /// The one `local_only:` section under the one `ai:`, its keys in lower
    /// case; nil when the file does not name it. Any second spelling is
    /// refused (Go: `config.CheckLocalOnlyUnambiguous`).
    private static func section(in root: [(key: String, value: Any)]) throws -> [String: Any]? {
        guard !root.contains(where: { $0.key == "ai.local_only" || $0.key.hasPrefix("ai.local_only.") }) else { throw Refused() }
        // An "ai" that is no mapping names no section; `ConfigShape` refuses it.
        let ais = root.filter { $0.key == "ai" }.map { (try? mapping($0.value)) ?? [] }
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

    /// `flag` takes "" for off and any number for on; for the main switch both
    /// are damage (Go: `config.LoadBytes`).
    private static func mainSwitch(_ value: Any?) throws -> Bool {
        switch value {
        case let text as String where text.isEmpty: throw Refused()
        case let number as Int where number != 0 && number != 1: throw Refused()
        case let number as Double where number != 0 && number != 1: throw Refused()
        default: return try flag(value)
        }
    }

    private static func flag(_ value: Any?) throws -> Bool {
        guard let value, !(value is NSNull) else { return false }
        return try AssistantConnectorSwitches.weakBool(value, key: "ai.local_only")
    }

    /// A scalar as text; "" for an empty value.
    private static func scalar(_ value: Any?) throws -> String {
        guard let value, !(value is NSNull) else { return "" }
        guard let text = AssistantConnectorSwitches.scalarText(value) else { throw Refused() }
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
    /// Whose raw text the snippet is, as Go's `inboxTriggerSource` has it
    /// (one table tests both); nil when it can be none of the three.
    var rawOrigin: LocalOnlySettings.Origin? {
        switch triggerType {
        case "mention", "dm", "thread_reply", "reaction": .source(.slack)
        case "email_received", "email_cc": .source(.email)
        case "decision_made", "briefing_ready", "target_due": nil
        default: ["jira_", "linear_", "calendar_"].contains(where: triggerType.hasPrefix) ? nil : .anySource
        }
    }
}
