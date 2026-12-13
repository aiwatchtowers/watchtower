import Foundation
import UniformTypeIdentifiers

/// What a ⌘V in a composer that accepts attachments does (board #534). Pure:
/// it sees only the pasteboard's type identifiers, file URLs and plain
/// string, which the text view reads inside its own user-initiated
/// `paste(_:)` (No-TCC: the pasteboard is never read programmatically).
public enum PasteAction: Equatable, Sendable {
    /// Finder copy: attach through the same path as drag-and-drop.
    case attachFiles([URL])
    /// Screenshot or copied image: attach it as a PNG.
    case attachImage
    /// PDF data with no image beside it.
    case attachPDF
    /// The normal text insert; the composer decides whether a long one
    /// (`PasteClassifier.isLong`) becomes a chip.
    case insertText
}

public enum PasteClassifier {
    /// The text attachment limit (ChatWire `ChatAttachmentLimits.textLimit`, pinned equal by
    /// `ChatUITests.testPasteClassifierTextLimitMatchesAttachmentLimits`).
    public static let textAttachmentLimit: Int64 = 256 * 1_024
    /// A paste is long from this many lines, or this many characters (ask #2387, every surface).
    public static let longTextLines = 15
    public static let longTextCharacters = 2_000
    /// Name of the attachment made from a long text paste.
    public static let pastedTextName = "Pasted text.txt"

    public static let pdfType = "com.adobe.pdf"

    /// Any type conforming to `public.image` (PNG, TIFF, JPEG, HEIC, GIF,
    /// WebP, BMP, JPEG 2000…) — what `NSImage(pasteboard:)` can read. PDF is
    /// not an image type, so it never counts here.
    public static func isImageType(_ identifier: String) -> Bool {
        UTType(identifier)?.conforms(to: .image) == true
    }

    /// Precedence: file URLs (a Finder copy also carries the file names as
    /// text and an icon image — both ignored) > text > image > PDF. Text wins
    /// over an image because a copy from a document, Slack or a spreadsheet
    /// often carries a rendered picture of the same selection; the exception
    /// is text that is only a link or blank beside an image — a browser's
    /// "Copy Image" puts the image's URL beside it, and the owner wants the
    /// image. That exception never yields to PDF: a link copied from Preview
    /// or Pages pastes as the link.
    public static func classify(types: [String], fileURLs: [URL], text: String?) -> PasteAction {
        if !fileURLs.isEmpty { return .attachFiles(fileURLs) }
        let hasImage = types.contains(where: isImageType)
        let hasPDF = types.contains(pdfType)
        if let text, !(hasImage && isLinkOrBlank(text)) {
            return .insertText
        }
        // An image and a PDF together are one selection rendered twice
        // (Preview, Keynote); the image is the smaller, model-friendlier copy.
        if hasImage { return .attachImage }
        if hasPDF { return .attachPDF }
        return .insertText
    }

    /// A paste of `longTextLines` lines or `longTextCharacters` characters or more: the composer shows it as a
    /// `[Pasted text #N +L lines]` chip.
    public static func isLong(_ text: String) -> Bool {
        PasteTokens.lineCount(text) >= longTextLines || text.count >= longTextCharacters
    }

    private static func isLinkOrBlank(_ text: String) -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return true }
        guard !trimmed.contains(where: \.isWhitespace), let url = URL(string: trimmed),
              let scheme = url.scheme?.lowercased() else { return false }
        return ["http", "https", "file", "data"].contains(scheme)
    }
}
