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
/// 3. A plain `<<` (the merge tag) merges what yaml.v3 merges: a mapping
///    (in place or an alias), or a sequence written in place whose items
///    are mappings; any other operand (an alias of a sequence included) is
///    refused.
/// 4. Sequences and mappings are otherwise free, unless tagged `!!set`,
///    `!!omap` or `!!pairs` (Yams constructs them as no dictionary or
///    array, so no write keeps them); a merge operand is merged as rule 3
///    says, whatever its tag.
package enum GoYAMLText {
    /// A node outside the allowlist: nothing is written.
    package struct Unwritable: LocalizedError, Equatable {
        package let key: String
        package let reason: String
        package var errorDescription: String? { "\(key) \(reason); nothing was written" }
    }

    /// The file holds a construct yaml.v3 refuses to decode, so Go reads
    /// no config from it at all: undecodable `!!binary`, a core tag its
    /// text does not resolve to as yaml.v3 resolves it (`!!int allowed`,
    /// `!!timestamp 2001-02-30`), a key that is a sequence or mapping, a
    /// `<<` merging something yaml.v3 does not merge, or an ambiguous key
    /// (`! 1`, `!!str <<`: fail closed).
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
        /// so Go's `ai.(map[string]any)` finds nothing in it. Only the value
        /// Go decodes at a path counts, never a merged one it shadows.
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

    /// How yaml.v3 keeps an int: `ParseInt` reads it, or only `ParseUint`.
    private enum GoInt { case int64, uint64 }

    /// `plain` (underscores dropped) as Go's `strconv.ParseInt(plain, 0,
    /// 64)` reads it or, failing that, `ParseUint`; nil when neither reads
    /// it. Base 0: a sign (ParseInt only), `0x` / `0o` / `0b` (either case),
    /// a leading `0` octal.
    private static func goInt(_ plain: String) -> GoInt? {
        var digits = Substring(plain)
        var sign: Character?
        if let first = digits.first, first == "-" || first == "+" {
            sign = first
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
        if sign == "-" { return magnitude <= UInt64(Int64.max) + 1 ? .int64 : nil }
        if magnitude <= UInt64(Int64.max) { return .int64 }
        return sign == nil ? .uint64 : nil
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
    ///
    /// yaml.v3 decodes a mapping's own keys before its merge and never
    /// decodes a merged value whose key is taken: an own key shadows a
    /// merged one, the first operand holding a key the later ones. A
    /// shadowed value marks no mapping `anyKeyed`.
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
        /// Inside a value yaml.v3 does not decode: a shadowed merged one.
        private var shadowed = false

        /// Written out: before Swift 6.4 the memberwise init is private once a
        /// stored property is.
        init(reading: Bool) {
            self.reading = reading
        }

        mutating func node(_ node: Node, keyPath: String, shadowed hide: Bool = false) -> Node {
            let outer = shadowed
            shadowed = outer || hide
            defer { shadowed = outer }
            let key = keyPath.isEmpty ? "config.yaml" : keyPath
            switch node {
            case let .scalar(scalar):
                return value(scalar, keyPath: keyPath)
            case let .mapping(map):
                unkept(map.tag, at: key)
                var claimed: Set<String> = []
                return .mapping(mapping(map, keyPath: keyPath, operand: false, claimed: &claimed))
            case var .sequence(seq):
                unkept(seq.tag, at: key)
                for index in seq.indices {
                    seq[index] = self.node(seq[index], keyPath: "\(keyPath)[\(index)]")
                }
                return .sequence(seq)
            default:
                return node
            }
        }

        /// `claimed`: the keys a merging mapping (and its earlier operands)
        /// already hold when `operand`; this mapping's own keys join it.
        private mutating func mapping(
            _ map: Node.Mapping, keyPath: String, operand: Bool, claimed: inout Set<String>
        ) -> Node.Mapping {
            var map = map
            let parent = keyPath.isEmpty ? "config.yaml" : keyPath
            let taken = claimed
            claimed.formUnion(map.compactMap { GoYAMLText.keyKind($0.key) == .merge ? nil : $0.key.string })
            for index in map.indices {
                let key = map[index].key
                let path = key.string.map { keyPath.isEmpty ? $0 : "\(keyPath).\($0)" } ?? parent
                let hidden = operand && key.string.map(taken.contains) == true
                switch GoYAMLText.keyKind(key) {
                case .string:
                    map[index].value = node(map[index].value, keyPath: path, shadowed: hidden)
                    continue
                case .merge:
                    map[index].value = merged(map[index].value, key: key, keyPath: keyPath, at: path, claimed: &claimed)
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
                    if !keyPath.isEmpty, !operand, !shadowed { anyKeyed.insert(keyPath) }
                }
                map[index].value = node(map[index].value, keyPath: path, shadowed: hidden)
            }
            return map
        }

        /// A merge key's operand (rule 3), as yaml.v3's `merge` takes it: a
        /// mapping, or a sequence written in place (never an alias of one)
        /// whose items are mappings, merged in order.
        private mutating func merged(
            _ value: Node, key: Node, keyPath: String, at path: String, claimed: inout Set<String>
        ) -> Node {
            switch value {
            case let .mapping(map):
                return .mapping(mapping(map, keyPath: keyPath, operand: true, claimed: &claimed))
            case var .sequence(seq) where !seq.map(\.mapping).contains(nil) && !GoYAMLText.isAlias(value, of: key):
                for index in seq.indices {
                    guard case let .mapping(map) = seq[index] else { continue }
                    seq[index] = .mapping(mapping(map, keyPath: keyPath, operand: true, claimed: &claimed))
                }
                return .sequence(seq)
            default:
                refuse(path, "merges something that is not a mapping or a list of mappings written in place", rejects: true)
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

        /// A `!!set`, `!!omap` or `!!pairs` collection: Yams constructs no
        /// dictionary or array from it, so no write keeps it (Go reads it).
        private mutating func unkept(_ tag: Tag, at key: String) {
            let name = GoYAMLText.short(tag.rawValue)
            if ["!!set", "!!omap", "!!pairs"].contains(name) { refuse(key, "has an explicit \(name) tag", rejects: false) }
        }

        private mutating func refuse(_ key: String, _ reason: String, rejects goRejects: Bool) {
            unwritable = unwritable ?? Unwritable(key: key, reason: reason + ", which no write keeps")
            if goRejects { rejects = rejects ?? GoRejects(key: key, reason: reason) }
        }
    }

    /// Whether yaml.v3's `resolve` reads `text` as the core `tag`: the tag
    /// it resolves `text` to under that explicit tag, or an int that fits
    /// int64 under `!!float` (a uint64 one does not).
    private static func goReads(_ text: String, as tag: String) -> Bool {
        let resolved = goResolve(text, as: tag)
        return resolved.tag == tag || (tag == Tag.Name.float.rawValue && resolved.tag == Tag.Name.int.rawValue && resolved.int64)
    }

    /// yaml.v3's `resolve` of `text` under an explicit core `tag`: the
    /// fixed spellings first; then by the first character a `.` float, or
    /// for a digit or sign a timestamp (only under `!!timestamp`), an int
    /// (underscores dropped), a finite float; anything else is a string.
    private static func goResolve(_ text: String, as tag: String) -> (tag: String, int64: Bool) {
        if let fixed = goFixed[text] { return (fixed, false) }
        let string = (Tag.Name.str.rawValue, false)
        guard let first = text.first else { return string }
        let plain = text.replacingOccurrences(of: "_", with: "")
        if first == "." {
            // Go's ParseFloat: underscores only between digits.
            return text.range(of: goDotFloat, options: .regularExpression) != nil && Double(plain)?.isFinite == true
                ? (Tag.Name.float.rawValue, false) : string
        }
        guard "0123456789+-".contains(first) else { return string }
        if tag == Tag.Name.timestamp.rawValue, goTimestamp(text) { return (tag, false) }
        if let int = goInt(plain) { return (Tag.Name.int.rawValue, int == .int64) }
        if plain.range(of: goStyleFloat, options: .regularExpression) != nil, Double(plain)?.isFinite == true {
            return (Tag.Name.float.rawValue, false)
        }
        return string
    }

    /// yaml.v3's `resolveMap`: the spellings resolved before anything else.
    private static let goFixed: [String: String] = {
        var fixed: [String: String] = [:]
        for text in ["", "~", "null", "Null", "NULL"] { fixed[text] = Tag.Name.null.rawValue }
        for text in ["true", "True", "TRUE", "false", "False", "FALSE"] { fixed[text] = Tag.Name.bool.rawValue }
        for text in [".nan", ".NaN", ".NAN"] + ["", "+", "-"].flatMap({ [$0 + ".inf", $0 + ".Inf", $0 + ".INF"] }) {
            fixed[text] = Tag.Name.float.rawValue
        }
        return fixed
    }()

    /// yaml.v3's `yamlStyleFloat`.
    private static let goStyleFloat = #"^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$"#
    /// A float Go's `ParseFloat` reads that starts with `.`.
    private static let goDotFloat = #"^\.[0-9]+(_[0-9]+)*([eE][-+]?[0-9]+(_[0-9]+)*)?$"#
    /// yaml.v3's timestamp layouts: `2006-1-2T15:4:5.999999999Z07:00` (`T`
    /// or `t`), `2006-1-2 15:4:5.999999999`, `2006-1-2`.
    private static let goTimestampLayouts =
        #"([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})(?:[Tt]([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(?:[.,][0-9]+)?"#
            + #"(?:Z|[+-]([0-9]{2}):([0-9]{2}))| +([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(?:[.,][0-9]+)?)?"#

    /// Whether Go's `time.Parse` reads `text` in one of yaml.v3's layouts:
    /// the layout matches and every field is in range (the day within its
    /// month, a zone offset up to 24:60).
    private static func goTimestamp(_ text: String) -> Bool {
        guard let match = try? Regex(goTimestampLayouts).wholeMatch(in: text) else { return false }
        let field = { (index: Int) -> Int? in match.output[index].substring.flatMap { Int($0) } }
        guard let year = field(1), let month = field(2), let day = field(3), (1...12).contains(month) else { return false }
        let leap = year.isMultiple(of: 4) && (!year.isMultiple(of: 100) || year.isMultiple(of: 400))
        let days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1]
        guard (1...days).contains(day) else { return false }
        let hour = field(4) ?? field(9) ?? 0, minute = field(5) ?? field(10) ?? 0, second = field(6) ?? field(11) ?? 0
        return hour < 24 && minute < 60 && second < 60 && (field(7) ?? 0) <= 24 && (field(8) ?? 0) <= 60
    }

    /// Whether `value`, composed as `key`'s value, is an alias: Yams
    /// composes an alias as its anchored node, defined (so starting) before
    /// the key; a value written in place starts after it.
    private static func isAlias(_ value: Node, of key: Node) -> Bool {
        guard let start = value.mark, let keyStart = key.mark else { return false }
        return (start.line, start.column) < (keyStart.line, keyStart.column)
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
