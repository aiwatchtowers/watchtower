#if os(macOS)
import AppKit

/// The size of the macOS dictation mic, and of the room a field keeps for it.
public enum DictationMicMetrics {
    public static let size: CGFloat = 26
    /// From the field's right and lower edges.
    public static let inset: CGFloat = 6
    /// What a field keeps free on its right: the mic and its inset.
    public static let room: CGFloat = 32
}

/// A text view whose host keeps `dictationMicRoom` points free on the right
/// of its scroll view: the mic stands there, and the text never reaches it.
@MainActor
public protocol DictationMicRoom: NSTextView {
    var dictationMicRoom: CGFloat { get }
}
#endif
