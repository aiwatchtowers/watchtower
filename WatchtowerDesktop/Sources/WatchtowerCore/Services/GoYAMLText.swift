import Foundation

/// How Go's YAML decoder reads a `!!binary` scalar into a string: the one
/// rule both writers share (`ConfigService.goString`, the onboarding path
/// patch), so a rewritten scalar reads back as Go read it before.
package enum GoYAMLText {
    /// `!!binary` bytes as Go reads them into a string: their UTF-8 text;
    /// bytes that are not UTF-8, or start with a BOM (Go keeps it,
    /// Foundation drops it), read as "binary <base64>", an id no row has.
    package static func binary(_ data: Data) -> String {
        if !data.starts(with: [0xEF, 0xBB, 0xBF]), let text = String(bytes: data, encoding: .utf8) { return text }
        return "binary " + data.base64EncodedString()
    }
}
