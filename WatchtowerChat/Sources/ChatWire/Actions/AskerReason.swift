import Foundation

/// An approval's reason split from the line that says which helper of the answer asked: its last line, written by Go
/// `reasonWithAsker` (`tools.AskedByPrefix`; change both together). The model wrote the name, so it is shown as plain
/// text only.
public struct AskerReason: Equatable, Sendable {
    /// "Asked by: …", nil for the chat's own call.
    public let askedByLine: String?
    /// The reason without that line.
    public let reason: String

    private static let prefix = "Asked by: "

    public init(_ text: String) {
        guard let last = text.split(whereSeparator: \.isNewline).last, last.hasPrefix(Self.prefix) else {
            askedByLine = nil
            reason = text
            return
        }
        askedByLine = String(last)
        reason = text[..<last.startIndex].trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
