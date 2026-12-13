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
        if linkParts(text) != nil { return .linkChip }
        guard PasteClassifier.isLong(text) else { return .plain }
        return inlinePastes ? .token : .fieldChip
    }

    /// A paste that is one web address longer than `linkChipLength`, split into the whitespace before it, the
    /// address and the whitespace after it; nil for anything else. One rule (`isSpace`) decides the edges and the
    /// inside alike, so routing, the stored address and the text kept around the label agree.
    public static func linkParts(_ text: String) -> (leading: Substring, url: Substring, trailing: Substring)? {
        let leading = text.prefix(while: isSpace)
        let rest = text.dropFirst(leading.count)
        let trailingCount = rest.reversed().prefix(while: isSpace).count
        let url = rest.dropLast(trailingCount)
        guard url.count > linkChipLength, !url.contains(where: isSpace),
              LinkLabel.make(String(url)) != nil else { return nil }
        return (leading, url, rest.suffix(trailingCount))
    }

    /// Whitespace for a pasted link: Swift's (line breaks included) or Foundation's, which also takes zero-width
    /// spaces such as U+200B, so none of them ends up inside the stored address.
    private static func isSpace(_ character: Character) -> Bool {
        character.isWhitespace
            || character.unicodeScalars.contains { CharacterSet.whitespacesAndNewlines.contains($0) }
    }
}
