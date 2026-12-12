#if os(iOS)
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The phone's text field in the shared composer field (`PastingTextField`): it grows with its text up to six lines
/// and reports the real caret (the `@`/`/` picker reads the query before it); a pasted image goes to `onPasteData`
/// as "Pasted image.<ext>". Return adds a line; Send sends.
struct ChatComposerTextInput: View {
    @Binding var text: String
    @Binding var height: CGFloat
    let placeholder: String
    var maxHeight: CGFloat
    var onEscape: (() -> Void)?
    var onArrowUpWhenEmpty: (() -> Void)?
    var onPasteData: ((Data, String) async -> Bool)?
    var onAttachFiles: (([URL]) -> Void)?
    var onLongTextPaste: ((LongPaste) -> Void)?
    /// The Mac's inline paste tokens (#2065 §6); the phone has none.
    var onInlinePaste: ((InlinePaste) async -> String?)?
    var onInlinePasteDropped: ((String) -> Void)?
    var livePastes: [Int: PasteKind] = [:]
    var onCursorChange: ((String, Int) -> Void)?
    var onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)?
    /// The Mac's ⌥↓; the phone has no arrow keys.
    var onOptionArrowDown: (() -> Bool)?
    var autoFocus: Bool
    var focusRequest: UUID?
    /// The Mac's paperclip "Paste …" item; the phone has none.
    var pasteRequest: UUID?
    let onSubmit: () -> Void

    var body: some View {
        PastingTextField(text: $text, placeholder: placeholder, onPasteImages: pasteImages, onCursorChange: onCursorChange)
            .accessibilityIdentifier("chat.composer.field")
    }

    /// Each pasted image through the composer's paste hook, one after another; nil without the hook (text only).
    private var pasteImages: (([Data]) -> Void)? {
        guard let onPasteData else { return nil }
        return { images in
            Task {
                for data in images {
                    _ = await onPasteData(data, PastedImageName.for(data))
                }
            }
        }
    }
}
#endif
