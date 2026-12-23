/// When a click on the mic leads to "Turn on Dictation": at a repeat click
/// that brought no text since the click before it, unless macOS says that
/// dictation is on. The first click never does: macOS then offers by itself
/// to turn dictation on, and only a click after that means it did not help.
struct DictationRepeatRule {
    /// The length of the text at the click before; nil when the count starts anew.
    private var lastLength: Int?

    /// Called for every click, after the start was sent. True = show "Turn on Dictation".
    /// `preference` is read only when the answer depends on it, and never kept.
    mutating func click(length: Int, preference: () -> Int?) -> Bool {
        defer { lastLength = length }
        guard let lastLength, length <= lastLength else { return false }
        return preference() != 1
    }

    /// The app resigned active, or the target changed.
    mutating func reset() {
        lastLength = nil
    }
}
