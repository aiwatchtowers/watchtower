import Foundation

/// How far an artifact still being written has got, in the words the feed card and the Mac's artifact panel use. The
/// live text of a reply stops at the feed's cap (40 000 characters, `textCut`) until the answer ends, so a cut draft's
/// size is a floor ("40 KB+"), never a number that pretends to grow.
public struct ArtifactWritingProgress: Equatable, Sendable {
    /// The UTF-8 size of the draft's content so far.
    public let byteCount: Int
    /// The reply's live text stopped at the cap while this draft was being written.
    public let isCut: Bool

    public init(content: String, isCut: Bool) {
        byteCount = content.utf8.count
        self.isCut = isCut
    }

    /// "34 KB", or "40 KB+" once the live text stopped.
    public var sizeLabel: String {
        Self.sizeText(bytes: byteCount) + (isCut ? "+" : "")
    }

    /// The panel's line when the live preview stopped at the cap.
    public static let panelCutNotice =
        "Still writing — the live preview stops at 40,000 characters; the full version appears when the answer ends."

    /// The feed's line under a reply still being written whose live text stopped at the cap.
    public static let feedCutNotice = "Still writing — the rest appears when the answer ends."

    /// A byte count in decimal units, English, independent of the locale: "512 bytes", "34 KB", "1.2 MB".
    public static func sizeText(bytes: Int) -> String {
        if bytes < 1000 { return bytes == 1 ? "1 byte" : "\(bytes) bytes" }
        if bytes < 999_500 { return "\(Int((Double(bytes) / 1000).rounded())) KB" }
        return String(format: "%.1f MB", Double(bytes) / 1_000_000)
    }
}
