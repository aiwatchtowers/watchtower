import WatchtowerChatText

/// Where a pasted image or text goes (#2065 §6). With `inlinePastes` (the Workchat) an image and a long text
/// (`PasteClassifier.isLong`) go into the field as a token; without it (the AI chat) an image is a chip and a long
/// text routes to `.offerAsFile`, which the field no longer acts on (the "Attach as file" offer is gone, D6): it is
/// inserted as it is, like a shorter text either way.
public enum ComposerPasteRoute: Equatable {
    case plain, offerAsFile, token, chip

    public static func route(isImage: Bool, text: String, inlinePastes: Bool) -> Self {
        if isImage { return inlinePastes ? .token : .chip }
        guard PasteClassifier.isLong(text) else { return .plain }
        return inlinePastes ? .token : .offerAsFile
    }
}
