import Foundation

/// How Go's YAML decoder reads a `!!binary` scalar into a string: the one
/// rule both writers share (`ConfigService.goString`, the onboarding path
/// patch), so a rewritten scalar reads back as Go read it before.
package enum GoYAMLText {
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
}
