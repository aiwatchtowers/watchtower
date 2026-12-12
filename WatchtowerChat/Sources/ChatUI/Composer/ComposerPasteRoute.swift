import Foundation
import WatchtowerChatText

/// Where a pasted or dropped image or text goes (#2065 §6, #2833 §4.2):
/// - an image: a token in the field with `inlinePastes` (the Workchat), else an attachment chip;
/// - a text that is one `http(s)` address longer than `linkChipLength` characters: a link chip in the field;
/// - a long text (`PasteClassifier.isLong`): the Workchat's own token with `inlinePastes`, else a field chip
///   (`ComposerFieldState.paste`);
/// - anything else: plain text.
public enum ComposerPasteRoute: Equatable {
    case plain, token, chip, linkChip, fieldChip

    /// A pasted address is a chip from this many characters plus one.
    private static let linkChipLength = 40

    public static func route(isImage: Bool, text: String?, inlinePastes: Bool) -> Self {
        if isImage { return inlinePastes ? .token : .chip }
        guard let text else { return .plain }
        if isLink(text) { return .linkChip }
        guard PasteClassifier.isLong(text) else { return .plain }
        return inlinePastes ? .token : .fieldChip
    }

    /// One web address and nothing else (whitespace around it aside), longer than `linkChipLength`.
    private static func isLink(_ text: String) -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.count > linkChipLength && !trimmed.contains(where: \.isWhitespace)
            && LinkLabel.make(trimmed) != nil
    }
}
