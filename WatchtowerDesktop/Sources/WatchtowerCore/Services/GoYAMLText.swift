import Foundation
import Yams

/// The one walk over a composed config both writers share (Settings'
/// `ConfigService.writeLocked`, the onboarding path patch) and the readers
/// go through (#2850). It does not reproduce yaml.v3: a write keeps only
/// what fits a closed allowlist and refuses the rest, naming the key; a read
/// takes only the constructs yaml.v3 refuses to decode as an unreadable file.
///
/// The allowlist (a write proceeds only if every node fits):
/// 1. A mapping key is a scalar that reads as a string: quoted, or plain
///    text Yams resolves as a string. A key that is a sequence or mapping,
///    explicitly tagged (`!!binary` included), plain text read as null, a
///    boolean or a number (`1:`, `~:`, `true:`) is refused. Yams's composer
///    resolves a key's tag in place, so `! x` and `!!str x` arrive as a
///    plain `!!str x`: when `x` alone would read as another type (`<<`,
///    `1`), Go reads the two differently and the key is ambiguous, refused.
/// 2. A scalar value is untagged, `!!str`, or `!!binary` whose bytes are
///    text Go and Swift read alike (written as that plain text). Any other
///    explicit tag, the non-specific `!` included, is refused.
/// 3. A plain `<<` (the merge tag) merges a mapping or a sequence of
///    mappings; any other operand is refused.
/// 4. Sequences and mappings are otherwise free.
package enum GoYAMLText {
    /// A node outside the allowlist: nothing is written.
    package struct Unwritable: LocalizedError, Equatable {
        package let key: String
        package let reason: String
        package var errorDescription: String? { "\(key) \(reason); nothing was written" }
    }

    /// The file holds a construct yaml.v3 refuses to decode, so Go reads
    /// no config from it at all: undecodable `!!binary`, a core tag its
    /// text does not read as (`!!int allowed`; any `!!timestamp`, fail
    /// closed), a key that is a sequence or mapping, a `<<` merging
    /// something that is no mapping, or an ambiguous key (`! 1`, `!!str <<`:
    /// fail closed).
    package struct GoRejects: LocalizedError, Equatable {
        package let key: String
        package let reason: String
        package var errorDescription: String? { "\(key) \(reason), so Go cannot read config.yaml" }
    }

    /// A config as a read sees it.
    package struct Read {
        /// The file as Yams constructs it after the walk.
        package let value: Any?
        /// Key paths of the mappings below the root holding a key Go reads
        /// as no string: yaml.v3 decodes such a mapping as `map[any]any`,
        /// so Go's `ai.(map[string]any)` finds nothing in it.
        package let anyKeyed: Set<String>
    }

    /// `!!binary` bytes as Go reads them into a string: their UTF-8 text;
    /// bytes that are not UTF-8, or start with a BOM (Go keeps it,
    /// Foundation drops it), read as "binary <base64>", an id no row has.
    package static func binary(_ data: Data) -> String {
        text(data) ?? "binary " + data.base64EncodedString()
    }

    /// `!!binary` bytes as the text Go reads from them; nil when no Swift
    /// string carries those bytes (not UTF-8, or a leading BOM).
    package static func text(_ data: Data) -> String? {
        data.starts(with: [0xEF, 0xBB, 0xBF]) ? nil : String(bytes: data, encoding: .utf8)
    }

    /// A `!!binary` scalar's bytes as Go's `base64.StdEncoding` decodes
    /// them: line breaks skipped; then whole 4-character groups of the
    /// standard alphabet, with at most two `=` and only at the end. Nil when
    /// Go refuses it (Foundation alone reads `YQ===` as "a").
    package static func base64(_ scalar: String) -> Data? {
        let text = scalar.filter { $0 != "\r" && $0 != "\n" && $0 != "\r\n" }
        let bytes = Array(text.utf8)
        let padding = bytes.reversed().prefix { $0 == UInt8(ascii: "=") }.count
        guard bytes.count.isMultiple(of: 4), padding <= 2, bytes.dropLast(padding).allSatisfy(isBase64Alphabet) else {
            return nil
        }
        return Data(base64Encoded: text)
    }

    /// The config as a reader sees it. Throws `GoRejects` when Go reads no
    /// config from the file. A `!!binary` value whose bytes are no text
    /// stays `Data` (on `workbench.default_agent`, either part in any case,
    /// "binary <base64>", an id no row has, as no session row has the raw
    /// bytes).
    package static func read(yaml: String) throws -> Read {
        guard let root = try Parser(yaml: yaml).singleRoot() else { return Read(value: nil, anyKeyed: []) }
        var walk = Walk(reading: true)
        let node = walk.node(root, keyPath: "")
        if let rejects = walk.rejects { throw rejects }
        return Read(value: node.any, anyKeyed: walk.anyKeyed)
    }

    /// `read(yaml:)`'s value. `forWrite` (Settings' re-read under the lock)
    /// throws `Unwritable` instead on a node outside the allowlist; a
    /// `!!binary` value that is no text stays `Data` there (an undecodable
    /// one an empty `Data`, a default agent too), refused after the edit
    /// unless the edit replaced it (`unwritableBinary`).
    package static func load(yaml: String, forWrite: Bool = false) throws -> Any? {
        guard forWrite else { return try read(yaml: yaml).value }
        guard let root = try Parser(yaml: yaml).singleRoot() else { return nil }
        var walk = Walk(reading: false)
        let node = walk.node(root, keyPath: "")
        if let unwritable = walk.unwritable { throw unwritable }
        return node.any
    }

    /// `node` (the onboarding patch) as it is written: every node fits the
    /// allowlist, a `!!binary` value as its plain text, or this throws
    /// `Unwritable` naming the key. The key the patch set is a plain string
    /// by now: its new value wins over whatever it held.
    package static func writable(_ node: Node) throws -> Node {
        var walk = Walk(reading: false)
        let written = walk.node(node, keyPath: "")
        if let unwritable = walk.unwritable ?? walk.binary { throw unwritable }
        return written
    }

    /// Whether a mapping key merges: a plain `<<` under the merge tag. A
    /// quoted "<<" is a string; a plain one tagged `!` or `!!str` is
    /// ambiguous and refused by the walk.
    package static func isMergeKey(_ key: Node) -> Bool {
        keyKind(key) == .merge
    }

    /// The first value in `value` (a config as `load` read it) that is still
    /// `Data`: a `!!binary` value Go cannot read as text, which no write
    /// keeps. A value an edit replaced is a string by then.
    package static func unwritableBinary(in value: Any, keyPath: String = "") -> Unwritable? {
        switch value {
        case is Data:
            return Unwritable(key: keyPath.isEmpty ? "config.yaml" : keyPath, reason: notText)
        case let map as [AnyHashable: Any]:
            for (key, child) in map.sorted(by: { "\($0.key.base)" < "\($1.key.base)" }) {
                let name = "\(key.base)"
                if let found = unwritableBinary(in: child, keyPath: keyPath.isEmpty ? name : "\(keyPath).\(name)") {
                    return found
                }
            }
            return nil
        case let seq as [Any]:
            for (index, child) in seq.enumerated() {
                if let found = unwritableBinary(in: child, keyPath: "\(keyPath)[\(index)]") { return found }
            }
            return nil
        default:
            return nil
        }
    }

    /// An integer spelling as Go yaml.v3 reads it (`resolve`): underscores
    /// dropped, then `strconv.ParseInt` with base 0 — a sign, `0x` / `0o` /
    /// `0b` (either case), a leading `0` octal. Nil when Go would not read
    /// `text` as an int64.
    private static func goInt(_ text: String) -> Int64? {
        var digits = Substring(text.replacingOccurrences(of: "_", with: ""))
        var negative = false
        if let sign = digits.first, sign == "-" || sign == "+" {
            negative = sign == "-"
            digits = digits.dropFirst()
        }
        var radix = 10
        switch digits.prefix(2).lowercased() {
        case "0x": radix = 16
        case "0o": radix = 8
        case "0b": radix = 2
        default: break
        }
        if radix != 10 {
            digits = digits.dropFirst(2)
        } else if digits.count > 1, digits.first == "0" {
            radix = 8
            digits = digits.dropFirst()
        }
        guard let first = digits.first, first != "+", first != "-",
              let magnitude = UInt64(digits, radix: radix) else { return nil }
        if negative {
            return magnitude <= UInt64(Int64.max) + 1 ? Int64(truncatingIfNeeded: 0 &- magnitude) : nil
        }
        return magnitude <= UInt64(Int64.max) ? Int64(magnitude) : nil
    }

    private static let defaultAgentKey = "workbench.default_agent"
    private static let notText = "holds !!binary data Go does not read as text (not valid base64, or bytes that are not UTF-8 text)"
    private static let notBase64 = "holds !!binary data that is not valid base64"

    /// How a composed mapping key reads (rule 1).
    private enum KeyKind: Equatable {
        case string, merge
        /// A scalar Go reads as no string (`1`, `~`, `true`, `!!binary`,
        /// a custom tag): yaml.v3 decodes its mapping as `map[any]any`.
        case notString
        /// `! x` or `!!str x` for an `x` that alone reads as another type.
        case ambiguous
        /// A sequence or mapping.
        case complex
    }

    private static func keyKind(_ key: Node) -> KeyKind {
        guard case let .scalar(scalar) = key else { return .complex }
        // A key a writer built (`Node("agents")`) is still implicit: resolved here.
        let tag = key.tag.rawValue
        let plain = scalar.style == .plain || scalar.style == .any
        if tag == Tag.Name.str.rawValue {
            guard plain else { return .string }
            return scalar.string == "<<" || Node(scalar.string).tag.rawValue != tag ? .ambiguous : .string
        }
        if plain, scalar.string == "<<", tag == Tag.Name.merge.rawValue {
            return .merge
        }
        return .notString
    }

    /// One pass over a composed tree: what falls outside the allowlist,
    /// what Go refuses, and the mappings Go decodes as `map[any]any`. A
    /// `!!binary` value becomes the plain text Go reads from it; one that is
    /// no text stays as it is (Yams constructs `Data`), an undecodable one
    /// an empty `Data`. Yams composes an alias as a copy of its anchored
    /// value, so each copy is judged by its own key; a merge operand's keys
    /// belong to the mapping that merges them.
    private struct Walk {
        /// A read: a `!!binary` default agent that is no text becomes its
        /// "binary <base64>" placeholder, an id no row has.
        let reading: Bool
        /// The first node outside rules 1–3.
        var unwritable: Unwritable?
        /// The first `!!binary` value that is no text Go and Swift read alike.
        var binary: Unwritable?
        var rejects: GoRejects?
        var anyKeyed: Set<String> = []

        mutating func node(_ node: Node, keyPath: String, operand: Bool = false) -> Node {
            switch node {
            case let .scalar(scalar):
                return value(scalar, keyPath: keyPath)
            case let .mapping(map):
                return .mapping(mapping(map, keyPath: keyPath, operand: operand))
            case var .sequence(seq):
                for index in seq.indices {
                    seq[index] = self.node(seq[index], keyPath: "\(keyPath)[\(index)]")
                }
                return .sequence(seq)
            default:
                return node
            }
        }

        private mutating func mapping(_ map: Node.Mapping, keyPath: String, operand: Bool) -> Node.Mapping {
            var map = map
            let parent = keyPath.isEmpty ? "config.yaml" : keyPath
            for index in map.indices {
                let key = map[index].key
                let path = key.string.map { keyPath.isEmpty ? $0 : "\(keyPath).\($0)" } ?? parent
                switch GoYAMLText.keyKind(key) {
                case .string:
                    map[index].value = node(map[index].value, keyPath: path)
                    continue
                case .merge:
                    map[index].value = merged(map[index].value, keyPath: keyPath, at: path)
                    continue
                case .complex:
                    refuse(parent, "has a key that is a sequence or mapping", rejects: true)
                case .ambiguous:
                    // Go reads `! 1` as an int key and `! <<` as a merge,
                    // `!!str 1` and `!!str <<` as strings; Yams cannot tell
                    // them apart, so a read fails closed.
                    refuse(path, "is a key tagged `!` or `!!str` that Go and Yams read differently", rejects: true)
                case .notString:
                    // A tag Yams resolved from plain text is no explicit one.
                    if case let .scalar(scalar) = key, scalar.style != .plain
                        || Node(scalar.string).tag.rawValue != scalar.tag.rawValue {
                        check(tag: scalar, at: path)
                    }
                    refuse(path, "is not a plain string key", rejects: false)
                    if !keyPath.isEmpty, !operand { anyKeyed.insert(keyPath) }
                }
                map[index].value = node(map[index].value, keyPath: path)
            }
            return map
        }

        /// A merge key's operand (rule 3): a mapping, or a sequence of them.
        private mutating func merged(_ value: Node, keyPath: String, at path: String) -> Node {
            switch value {
            case .mapping:
                return node(value, keyPath: keyPath, operand: true)
            case var .sequence(seq) where seq.allSatisfy { $0.mapping != nil }:
                for index in seq.indices {
                    seq[index] = node(seq[index], keyPath: keyPath, operand: true)
                }
                return .sequence(seq)
            default:
                refuse(path, "merges something that is not a mapping or a list of mappings", rejects: true)
                return value
            }
        }

        private mutating func value(_ scalar: Node.Scalar, keyPath: String) -> Node {
            let tag = scalar.tag.rawValue
            let key = keyPath.isEmpty ? "config.yaml" : keyPath
            if tag == Tag.Name.implicit.rawValue || tag == Tag.Name.str.rawValue { return .scalar(scalar) }
            guard tag == Tag.Name.binary.rawValue else {
                check(tag: scalar, at: key)
                refuse(key, "has an explicit \(GoYAMLText.short(tag)) tag", rejects: false)
                return .scalar(scalar)
            }
            guard let data = GoYAMLText.base64(scalar.string) else {
                rejects = rejects ?? GoRejects(key: key, reason: GoYAMLText.notBase64)
                binary = binary ?? Unwritable(key: key, reason: GoYAMLText.notBase64)
                return .scalar(Node.Scalar("", Tag(.binary)))
            }
            if let text = GoYAMLText.text(data) { return GoYAMLText.string(text) }
            if reading, keyPath.caseInsensitiveCompare(GoYAMLText.defaultAgentKey) == .orderedSame {
                return GoYAMLText.string(GoYAMLText.binary(data))
            }
            binary = binary ?? Unwritable(key: key, reason: "holds !!binary bytes that are not UTF-8 text")
            return .scalar(scalar)
        }

        /// Whether Go decodes `scalar` under its explicit tag: an undecodable
        /// `!!binary`, or a core tag its text does not read as, makes Go
        /// refuse the file.
        private mutating func check(tag scalar: Node.Scalar, at key: String) {
            let tag = scalar.tag.rawValue
            let reads: Bool
            switch tag {
            case Tag.Name.binary.rawValue: reads = GoYAMLText.base64(scalar.string) != nil
            case Tag.Name.null.rawValue, Tag.Name.bool.rawValue, Tag.Name.int.rawValue, Tag.Name.float.rawValue,
                 Tag.Name.timestamp.rawValue:
                reads = GoYAMLText.goReads(scalar.string, as: tag)
            default: reads = true
            }
            if !reads {
                let name = GoYAMLText.short(tag)
                rejects = rejects ?? GoRejects(key: key, reason: "holds \(name) \(scalar.string), which is no \(name)")
            }
        }

        private mutating func refuse(_ key: String, _ reason: String, rejects goRejects: Bool) {
            unwritable = unwritable ?? Unwritable(key: key, reason: reason + ", which no write keeps")
            if goRejects { rejects = rejects ?? GoRejects(key: key, reason: reason) }
        }
    }

    /// Whether yaml.v3's `resolve` reads `text` as the core `tag`. A
    /// `!!timestamp` is never taken as read (fail closed).
    private static func goReads(_ text: String, as tag: String) -> Bool {
        switch tag {
        case Tag.Name.null.rawValue: return ["", "~", "null", "Null", "NULL"].contains(text)
        case Tag.Name.bool.rawValue: return ["true", "True", "TRUE", "false", "False", "FALSE"].contains(text)
        case Tag.Name.int.rawValue: return goInt(text) != nil
        case Tag.Name.float.rawValue:
            let unsigned = text.first == "+" || text.first == "-" ? String(text.dropFirst()) : text
            return goInt(text) != nil || [".nan", ".NaN", ".NAN"].contains(text) || [".inf", ".Inf", ".INF"].contains(unsigned)
                || text.replacingOccurrences(of: "_", with: "")
                    .range(of: #"^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$"#, options: .regularExpression) != nil
        default: return false
        }
    }

    /// `tag:yaml.org,2002:int` as `!!int`; any other tag as written.
    private static func short(_ tag: String) -> String {
        tag.hasPrefix("tag:yaml.org,2002:") ? "!!" + tag.dropFirst("tag:yaml.org,2002:".count) : tag
    }

    private static func string(_ text: String) -> Node {
        .scalar(Node.Scalar(text, Tag(.str), .doubleQuoted))
    }

    private static func isBase64Alphabet(_ byte: UInt8) -> Bool {
        switch byte {
        case UInt8(ascii: "A")...UInt8(ascii: "Z"), UInt8(ascii: "a")...UInt8(ascii: "z"),
             UInt8(ascii: "0")...UInt8(ascii: "9"), UInt8(ascii: "+"), UInt8(ascii: "/"):
            return true
        default:
            return false
        }
    }
}
