import AppKit

/// A field that holds a secret but is not an `NSSecureTextField`: macOS
/// dictation is never offered in it.
@MainActor
protocol DictationExcluded: NSView {}

/// The text macOS dictation would type into now, and the view its mic stands at.
@MainActor
struct DictationTarget {
    /// The first responder: a text view, or the field editor of a text field.
    let view: NSView
    /// The field as the user sees it: the text field, or the text view's scroll view.
    let anchor: NSView
    /// The UTF-16 length of the text now. The text itself is never kept.
    let length: () -> Int

    /// nil for anything but editable text, and for every secret field. Run it
    /// one main-loop turn after a focus change: a field editor that has just
    /// become first responder is not inside its field yet.
    static func resolve(_ responder: NSResponder?) -> Self? {
        guard let text = responder as? NSTextView, text.isEditable, !holdsSecret(text),
              let anchor = anchor(of: text) else { return nil }
        return Self(view: text, anchor: anchor) { [weak text] in text?.string.utf16.count ?? 0 }
    }

    /// Fields of one window share its field editor, so the view alone does
    /// not tell them apart.
    func isSame(as other: Self?) -> Bool {
        view === other?.view && anchor === other?.anchor
    }

    /// A field editor outside a text field has no field to stand at, and
    /// nothing says whose text it holds: no anchor.
    private static func anchor(of text: NSTextView) -> NSView? {
        guard text.isFieldEditor else { return text.enclosingScrollView ?? text }
        return sequence(first: text as NSView, next: \.superview).first { $0 is NSTextField }
    }

    private static func holdsSecret(_ text: NSTextView) -> Bool {
        // The field editor of a secure field, by name: its class is private.
        if let secureEditor = NSClassFromString("NSSecureTextView"), text.isKind(of: secureEditor) { return true }
        return sequence(first: text as NSView, next: \.superview).contains {
            $0 is NSSecureTextField || $0 is any DictationExcluded
        }
    }
}
