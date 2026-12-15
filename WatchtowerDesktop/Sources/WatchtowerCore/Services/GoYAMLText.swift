import Foundation
import Yams

/// How Go's yaml.v3 reads a config, for the shapes Yams reads otherwise:
/// the one walk both config writers share (Settings'
/// `ConfigService.writeLocked`, the onboarding path patch), so a rewritten
/// file reads back as Go read it before, or the write refuses, naming the
/// key (#2850).
package enum GoYAMLText {
    /// A value or key no writer can keep: a `!!binary` value Go refuses or
    /// that holds no text a Swift string carries, a `!!binary` mapping key,
    /// or a `! <<` merge key. Nothing is written.
    package struct Unwritable: LocalizedError, Equatable {
        package let key: String
        package let reason: String
        package var errorDescription: String? { "\(key) \(reason); nothing was written" }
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

    /// The config text as Yams loads it, read as Go reads it (`walk`). A
    /// `!!binary` value Go cannot read as text stays `Data` (an undecodable
    /// one an empty `Data`), which no reader takes for a value and a write
    /// refuses unless its edit replaced it (`unwritableBinary`). `forWrite`
    /// (Settings' re-read under the lock) also throws `Unwritable` on a key
    /// no write keeps, which no edit replaces.
    package static func load(yaml: String, forWrite: Bool = false) throws -> Any? {
        try Parser(yaml: yaml).singleRoot().map { try walk($0, keyPath: "", mode: forWrite ? .write : .read).any }
    }

    /// `node` (a composed config file, the onboarding patch) as it is
    /// written: read as Go reads it (`walk`), and anything no write keeps
    /// throws `Unwritable` naming its key. The key the patch set is a plain
    /// string by now: its new value wins over whatever it held.
    package static func writable(_ node: Node) throws -> Node {
        try walk(node, keyPath: "", mode: .patch)
    }

    /// Whether a mapping key merges (`<<`), as Go's yaml.v3 reads it: a
    /// plain `<<` untagged, under the non-specific `!` tag (Go merges it,
    /// Yams reads a string), or tagged `!!merge`. A quoted "<<" is a string
    /// to both. Yams's composer hashes every key for its duplicate check,
    /// and the hash resolves the key's tag in place, so a `! <<` key reaches
    /// us as a plain `!!str <<`; a `!!str <<` as written looks the same and
    /// is taken for a merge too (`isNonSpecificMerge`).
    package static func isMergeKey(_ key: Node) -> Bool {
        guard case let .scalar(scalar) = key, scalar.string == "<<" else { return false }
        let tag = scalar.tag.rawValue
        return tag == Tag.Name.merge.rawValue || tag == Tag.Name.implicit.rawValue || isNonSpecificMerge(scalar)
    }

    /// A plain `! <<` key (see `isMergeKey`): Yams would write it as a
    /// string key and lose Go's merge.
    private static func isNonSpecificMerge(_ key: Node.Scalar) -> Bool {
        let tag = key.tag.rawValue
        return key.string == "<<" && key.style == .plain
            && (tag == Tag.Name.nonSpecific.rawValue || tag == Tag.Name.str.rawValue)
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

    /// What `walk` does with what no write keeps.
    private enum Mode {
        /// Reading: a `!!binary` value Go cannot read as text stays `Data`;
        /// every key is read as Go reads it.
        case read
        /// Settings' write: as `.read`, but a key no write keeps throws
        /// (a value stays `Data`: the edit may replace it).
        case write
        /// The onboarding patch: anything no write keeps throws.
        case patch
    }

    private static let defaultAgentKey = "workbench.default_agent"
    private static let notText = "holds !!binary data Go does not read as text (not valid base64, or bytes that are not UTF-8 text)"
    private static let notBase64 = "holds !!binary data that is not valid base64"

    /// `node` as Go reads it. Tags are judged as written (`Scalar.tag`),
    /// never through `Node.tag`, which resolves a `!` to `!!str` in place.
    /// - A plain scalar under the non-specific `!` tag is untagged: yaml.v3
    ///   reads `! null` as null and `! 12` as a number, Yams as strings. A
    ///   quoted one is a string to both and stays as it is; so does every
    ///   other node but a `!!binary` value.
    /// - Every `!!binary` value, under any key, is decoded strictly
    ///   (`base64`) and becomes the plain text Go reads from it. On
    ///   `workbench.default_agent` (either part in any case, as viper reads
    ///   it) bytes no Swift string carries are "binary <base64>", an id no
    ///   row has, refused like Go's. Otherwise such a value, or one Go
    ///   refuses, throws on `.patch` and stays `Data` on the others (an
    ///   undecodable one an empty `Data`, never Yams's fallback string).
    /// - A `! <<` merge key (Yams would write a string key and lose Go's
    ///   merge) or a `!!binary` key (written as its base64 text) throws on
    ///   `.write` and `.patch`; `.read` merges the `! <<` as Go does.
    /// Yams composes an alias as a copy of its anchored value, so each copy
    /// is judged by its own key. A merge key's values belong to the mapping
    /// that merges them.
    private static func walk(_ node: Node, keyPath: String, mode: Mode) throws -> Node {
        switch node {
        case let .scalar(scalar):
            return try value(scalar, keyPath: keyPath, mode: mode)
        case var .mapping(map):
            for index in map.indices {
                let name = map[index].key.string ?? "?"
                let path = keyPath.isEmpty ? name : "\(keyPath).\(name)"
                if case let .scalar(key) = map[index].key {
                    let tag = key.tag.rawValue
                    if mode != .read, tag == Tag.Name.binary.rawValue {
                        throw Unwritable(key: path, reason: "is a !!binary key, which no write keeps")
                    }
                    if isNonSpecificMerge(key) {
                        if mode != .read {
                            throw Unwritable(key: path, reason: "is a `! <<` merge key, which no write keeps")
                        }
                        map[index].key = untagged(key)
                    } else if tag == Tag.Name.nonSpecific.rawValue, key.style == .plain {
                        map[index].key = untagged(key)
                    }
                }
                map[index].value = isMergeKey(map[index].key)
                    ? try merged(map[index].value, keyPath: keyPath, mode: mode)
                    : try walk(map[index].value, keyPath: path, mode: mode)
            }
            return .mapping(map)
        case var .sequence(seq):
            for index in seq.indices {
                seq[index] = try walk(seq[index], keyPath: "\(keyPath)[\(index)]", mode: mode)
            }
            return .sequence(seq)
        default:
            return node
        }
    }

    private static func value(_ scalar: Node.Scalar, keyPath: String, mode: Mode) throws -> Node {
        let tag = scalar.tag.rawValue
        if tag == Tag.Name.nonSpecific.rawValue, scalar.style == .plain { return untagged(scalar) }
        guard tag == Tag.Name.binary.rawValue else { return .scalar(scalar) }
        let key = keyPath.isEmpty ? "config.yaml" : keyPath
        guard let data = base64(scalar.string) else {
            if mode == .patch { throw Unwritable(key: key, reason: notBase64) }
            return .scalar(Node.Scalar("", Tag(.binary)))
        }
        if let text = text(data) { return string(text) }
        if keyPath.caseInsensitiveCompare(defaultAgentKey) == .orderedSame { return string(binary(data)) }
        if mode == .patch { throw Unwritable(key: key, reason: "holds !!binary bytes that are not UTF-8 text") }
        return .scalar(scalar)
    }

    /// A merge key's value: a mapping, or a sequence of them, whose keys
    /// belong to the merging mapping at `keyPath`.
    private static func merged(_ value: Node, keyPath: String, mode: Mode) throws -> Node {
        guard case var .sequence(seq) = value else { return try walk(value, keyPath: keyPath, mode: mode) }
        for index in seq.indices {
            seq[index] = try walk(seq[index], keyPath: keyPath, mode: mode)
        }
        return .sequence(seq)
    }

    private static func untagged(_ scalar: Node.Scalar) -> Node {
        var scalar = scalar
        scalar.tag = Tag(.implicit)
        return .scalar(scalar)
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
