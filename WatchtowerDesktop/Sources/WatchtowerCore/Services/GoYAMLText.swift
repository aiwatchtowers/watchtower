import Foundation
import Yams

/// How Go's YAML decoder reads a `!!binary` scalar into a string: the one
/// rule both config writers share (Settings' `ConfigService.writeLocked`,
/// the onboarding path patch), so a rewritten scalar reads back as Go read
/// it before.
package enum GoYAMLText {
    /// A `!!binary` value no writer can keep: its base64 is invalid (Go
    /// refuses the whole file) or its bytes are no text a Swift string
    /// carries (Go keeps them). Nothing is written.
    package struct Unwritable: LocalizedError, Equatable {
        package let key: String
        package let reason: String
        package var errorDescription: String? { "\(key) holds !!binary \(reason); nothing was written" }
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

    /// A `!!binary` scalar's bytes as Go decodes them
    /// (`base64.StdEncoding`: line breaks skipped, any other stray character
    /// refused); nil when Go refuses the base64. Yams decodes leniently.
    package static func base64(_ scalar: String) -> Data? {
        Data(base64Encoded: scalar.filter { $0 != "\r" && $0 != "\n" && $0 != "\r\n" })
    }

    /// The config text as Yams loads it, with each `!!binary` value Go reads
    /// as text already that text (`textualBinaries`); one Go cannot read as
    /// text stays `Data`, which a write refuses (`unwritableBinary`).
    package static func load(yaml: String) throws -> Any? {
        try Parser(yaml: yaml).singleRoot().map { try textualBinaries($0, refuse: false).any }
    }

    /// `node` (a composed config file) with every `!!binary` scalar, under
    /// any key, written as a string of the text Go reads from it: Yams's
    /// serializer drops the tag, which would leave its base64 text. The
    /// base64 is decoded strictly, as Go does (`base64`). A value Go cannot
    /// read as text (invalid base64, or bytes no Swift string carries)
    /// throws `Unwritable` naming its key when `refuse`, else stays as it
    /// is; on `workbench.default_agent` (either part in any case, as viper
    /// reads it) such bytes are "binary <base64>" instead, an id no row has,
    /// refused like Go's. Yams composes an alias as a copy of its anchored
    /// value, so each copy is judged by its own key. A merge key's values
    /// belong to the mapping that merges them (`isMergeKey`).
    package static func textualBinaries(_ node: Node, refuse: Bool) throws -> Node {
        try textualBinaries(node, keyPath: "", refuse: refuse)
    }

    /// Whether a mapping key merges (`<<`), as Go's yaml.v3 reads it: its
    /// resolved tag is `!!merge` (a plain `<<`), or it is a plain `<<` under
    /// the non-specific `!` tag, which Go merges and Yams reads as a string.
    /// Yams resolves `!` to `!!str` while composing, so a plain `<<` that
    /// resolves to `!!str` counts: an explicit `!!str <<` (a string to Go)
    /// is counted too, refusing a write that might have been safe, never
    /// writing one that is not. A quoted "<<" is a string to both.
    package static func isMergeKey(_ key: Node) -> Bool {
        guard case let .scalar(scalar) = key, scalar.string == "<<" else { return false }
        let tag = key.tag.rawValue
        return tag == Tag.Name.merge.rawValue || (scalar.style == .plain && tag == Tag.Name.str.rawValue)
    }

    /// The first value in `value` (a config as Yams loads it) that is still
    /// `Data` after `load`: a `!!binary` value Go cannot read as text, which
    /// no write keeps. A value an edit replaced is a string by then.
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

    private static let defaultAgentKey = "workbench.default_agent"
    private static let notText = "data Go does not read as text (not valid base64, or bytes that are not UTF-8 text)"

    private static func textualBinaries(_ node: Node, keyPath: String, refuse: Bool) throws -> Node {
        switch node {
        case let .scalar(scalar):
            guard node.tag.rawValue == Tag.Name.binary.rawValue else { return node }
            let key = keyPath.isEmpty ? "config.yaml" : keyPath
            guard let data = base64(scalar.string) else {
                if refuse { throw Unwritable(key: key, reason: "data that is not valid base64") }
                return node
            }
            if let text = text(data) { return string(text) }
            if keyPath.caseInsensitiveCompare(defaultAgentKey) == .orderedSame { return string(binary(data)) }
            if refuse { throw Unwritable(key: key, reason: "bytes that are not UTF-8 text") }
            return node
        case var .mapping(map):
            for index in map.indices {
                let (key, value) = map[index]
                if isMergeKey(key) {
                    map[index].value = try merged(value, keyPath: keyPath, refuse: refuse)
                } else {
                    let name = key.string ?? "?"
                    map[index].value = try textualBinaries(value, keyPath: keyPath.isEmpty ? name : "\(keyPath).\(name)", refuse: refuse)
                }
            }
            return .mapping(map)
        case var .sequence(seq):
            for index in seq.indices {
                seq[index] = try textualBinaries(seq[index], keyPath: "\(keyPath)[\(index)]", refuse: refuse)
            }
            return .sequence(seq)
        default:
            return node
        }
    }

    /// A merge key's value: a mapping, or a sequence of them, whose keys
    /// belong to the merging mapping at `keyPath`.
    private static func merged(_ value: Node, keyPath: String, refuse: Bool) throws -> Node {
        guard case var .sequence(seq) = value else { return try textualBinaries(value, keyPath: keyPath, refuse: refuse) }
        for index in seq.indices {
            seq[index] = try textualBinaries(seq[index], keyPath: keyPath, refuse: refuse)
        }
        return .sequence(seq)
    }

    private static func string(_ text: String) -> Node {
        .scalar(Node.Scalar(text, Tag(.str), .doubleQuoted))
    }
}
