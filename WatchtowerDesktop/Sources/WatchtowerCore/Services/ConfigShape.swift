import Foundation

/// Whether Go takes a config.yaml as settings at all (`config.LoadBytes`). A
/// file it refuses over any key is one the CLI and the daemon cannot read, so
/// the app must not read a part of it as if nothing were wrong
/// (`LocalOnlySettings`). `keys` is generated from Go's `Config`; the rules
/// here are those of its weak decoding and of `AIConfig.Validate`. A value
/// that only Go's rarest conversions would take ("0x10" as text) counts as
/// refused.
enum ConfigShape {
    enum Kind {
        case section, flag, number, duration, text, texts
    }

    /// `root` is the decoded YAML document; an empty one is an empty config.
    static func accepts(_ root: Any?) -> Bool {
        var leaves: [String: Any] = [:]
        var buckets: Set<String> = []
        guard fits(root, at: [], &leaves, &buckets) else { return false }
        func text(_ path: String) -> String {
            leaves[path].flatMap(ClaudeAIConnectorSwitches.scalarText) ?? ""
        }
        let provider = text("ai.provider").isEmpty ? "claude" : text("ai.provider")
        let reserve = text("ai.fallback.provider")
        let isReserveOn = leaves["ai.fallback.enabled"].flatMap { try? ClaudeAIConnectorSwitches.weakBool($0, key: "") } ?? false
        guard providers.contains(provider), buckets.isSubset(of: providers) else { return false }
        if reserve.isEmpty { return !isReserveOn }
        return pair.contains(reserve) && reserve != provider && (!isReserveOn || pair.contains(provider))
    }

    private static let providers: Set<String> = ["claude", "codex", "ollama"]
    /// The two that can stand in for each other.
    private static let pair: Set<String> = ["claude", "codex"]

    /// Walks the document as viper flattens it: keys in lower case, a dot
    /// splits a key, an empty value says nothing.
    private static func fits(
        _ value: Any?, at path: [String], _ leaves: inout [String: Any], _ buckets: inout Set<String>
    ) -> Bool {
        if path.count > 2, path[0] == "ai", path[1] == "providers" { buckets.insert(path[2]) }
        guard let value, !(value is NSNull) else { return true }
        if let map = value as? [AnyHashable: Any] {
            return map.allSatisfy { key, value in
                let names = String(describing: key.base).lowercased().components(separatedBy: ".")
                return fits(value, at: path + names, &leaves, &buckets)
            }
        }
        leaves[path.joined(separator: ".")] = value
        switch place(of: path) {
        case .unknown: return true
        case .insideAValue: return false
        case let .known(kind): return takes(value, as: kind)
        }
    }

    private enum Place {
        case known(Kind)
        /// Go has no such key and skips it.
        case unknown
        /// Under a key that holds one value.
        case insideAValue
    }

    private static func place(of path: [String]) -> Place {
        var known = ""
        var kind = Kind.section
        for name in path {
            guard kind == .section else { return .insideAValue }
            let prefix = known.isEmpty ? "" : known + "."
            guard let next = [prefix + name, prefix + "*"].first(where: { keys[$0] != nil }), let found = keys[next] else {
                return .unknown
            }
            (known, kind) = (next, found)
        }
        return .known(kind)
    }

    private static func takes(_ value: Any, as kind: Kind) -> Bool {
        let text = value as? String
        let isScalar = ClaudeAIConnectorSwitches.scalarText(value) != nil
        switch kind {
        case .section: return false
        case .flag: return (try? ClaudeAIConnectorSwitches.weakBool(value, key: "")) != nil
        case .number: return text.map { $0.isEmpty || Int($0) != nil } ?? isScalar
        case .duration: return text.map(isDuration) ?? isScalar
        case .text: return isScalar
        case .texts:
            guard let list = value as? [Any] else { return isScalar }
            return list.allSatisfy { $0 is NSNull || ClaudeAIConnectorSwitches.scalarText($0) != nil }
        }
    }

    /// Go's `time.ParseDuration`: "1h30m", "0".
    private static func isDuration(_ text: String) -> Bool {
        text.range(of: #"^[-+]?(0|(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+)$"#, options: .regularExpression) != nil
    }
}
