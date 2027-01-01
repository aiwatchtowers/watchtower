#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The Mac's text view in the shared composer field (unified chat spec §6.1, D10): Enter sends, Shift+Enter a new
/// line, Esc and ↑ in an empty field go to their closures, ⌘V of an image, a PDF or Finder files is attached, and the
/// `@`/`/` picker gets its keys first. It grows with its text up to `maxHeight`.
struct ChatComposerTextInput: View {
    @Binding var text: String
    @Binding var height: CGFloat
    let placeholder: String
    var maxHeight: CGFloat
    var onEscape: (() -> Void)?
    var onArrowUpWhenEmpty: (() -> Void)?
    var onPasteData: ((Data, String) async -> Bool)?
    var onAttachFiles: (([URL]) -> Void)?
    var onInlinePaste: ((InlinePaste) async -> String?)?
    var onInlinePasteDropped: ((String) -> Void)?
    var livePastes: [Int: PasteKind] = [:]
    var onCursorChange: ((String, Int) -> Void)?
    var onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)?
    var onOptionArrowDown: (() -> Bool)?
    var autoFocus: Bool
    var focusRequest: UUID?
    /// Each new value pastes the clipboard into the field (the paperclip's "Paste …" item, #2201 §4).
    var pasteRequest: UUID?
    /// The field's chips (#2833): nil keeps the text view without them.
    var chips: ComposerChipWiring?
    let onSubmit: () -> Void
    /// Hands the scroll view to the mic's strip; a view's own state, so it lives as long as the field.
    @State var micStripLink = DictationMicStripLink()

    /// The placeholder sits over the text view's first glyph (its line padding plus a point).
    private static let placeholderLeading: CGFloat = 5

    var body: some View {
        ZStack(alignment: .topLeading) {
            EditorPlaceholder(placeholder, isEmpty: text.isEmpty)
                .foregroundStyle(.placeholder)
                .padding(.leading, Self.placeholderLeading)
                .padding(.top, Spacing.small)
            ExpandingTextInput(
                text: $text,
                height: $height,
                maxHeight: maxHeight,
                onEscape: onEscape,
                onArrowUpWhenEmpty: onArrowUpWhenEmpty,
                onPasteData: onPasteData,
                onAttachFiles: onAttachFiles,
                onInlinePaste: onInlinePaste,
                onInlinePasteDropped: onInlinePasteDropped,
                livePastes: livePastes,
                onCursorChange: onCursorChange,
                onPickerKey: onPickerKey,
                onOptionArrowDown: onOptionArrowDown,
                autoFocus: autoFocus,
                focusRequest: focusRequest,
                pasteRequest: pasteRequest,
                onSubmit: onSubmit
            )
            .chips(chips)
            .micStrip(micStripLink)
            .frame(height: height)
        }
        // The room the app's dictation mic stands in (`PastingTextView.dictationMicRoom`), inside the field's
        // background: the text never reaches it.
        .padding(.trailing, DictationMicMetrics.room)
        .overlay(alignment: .trailing) {
            ComposerMicStrip(link: micStripLink).frame(width: DictationMicMetrics.room)
        }
        .accessibilityIdentifier("chat.composer.field")
    }
}

/// The composer's scroll view, for the strip beside it.
final class DictationMicStripLink {
    weak var scroll: NSScrollView?
}

private struct ComposerMicStrip: NSViewRepresentable {
    let link: DictationMicStripLink

    func makeNSView(context: Context) -> DictationMicStrip {
        DictationMicStrip { [link] in link.scroll }
    }

    func updateNSView(_ strip: DictationMicStrip, context: Context) {}
}

/// What the field hands the Mac text view for its chips (#2833 §4.5); the phone's view takes `ComposerFieldWiring`.
struct ComposerChipWiring {
    var state: Binding<ComposerFieldState>
    /// The Workchat's text tokens' texts, for their popover.
    var livePasteTexts: [Int: String] = [:]
    /// Over the limit: attach text chip N as a file. nil: the field takes no files.
    var onAttachChip: ((Int) -> Void)?
    /// The Workchat only: ⌘Z of a token's Remove or Expand gives its text back (`ChatComposerFieldConfig.restorePaste`).
    var onRestorePaste: ((Int, String) -> Void)?
    /// The last edit made outside the text view that ⌘Z should undo.
    var outsideEdit: ComposerOutsideEdit?
    /// `ChatComposerFieldConfig.overLimit`: also offers the popover's Attach as file.
    var hostOverLimit = false
}

// MARK: - Auto-expanding native text input
// Enter sends, Shift+Enter inserts a newline.

public struct ExpandingTextInput: NSViewRepresentable {
    @Binding var text: String
    @Binding var height: CGFloat
    var maxHeight: CGFloat = 120
    var onEscape: (() -> Void)?
    var onArrowUpWhenEmpty: (() -> Void)?
    /// A user-initiated paste that `PasteClassifier` turns into an
    /// attachment is consumed here instead of inserted as text. nil → paste
    /// always inserts text, unchanged from before Task 21.
    var onPasteData: ((Data, String) async -> Bool)?
    /// Files copied in Finder (the drop/paperclip path).
    var onAttachFiles: (([URL]) -> Void)?
    /// Set: a pasted image or long text goes in as the token it returns (#2065 §6, `ComposerPasteRoute`).
    var onInlinePaste: ((InlinePaste) async -> String?)?
    var onInlinePasteDropped: ((String) -> Void)?
    /// The kind of each token number with a payload: one Backspace removes such a token whole.
    var livePastes: [Int: PasteKind] = [:]
    /// The @/ pickers' input (Task 25/26): full text + caret on every change.
    var onCursorChange: ((String, Int) -> Void)?
    /// Offered Up/Down/Enter/Tab/Esc first while a picker may be open.
    var onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)?
    /// ⌥↓ (the Workchat steps list): true = handled; false or nil = the stock key.
    var onOptionArrowDown: (() -> Bool)?
    /// Makes the text view first responder once it is in its window.
    var autoFocus = false
    /// Each new value makes the text view first responder, caret at the end.
    var focusRequest: UUID?
    /// Each new value makes the text view first responder and pastes into it, as ⌘V would.
    var pasteRequest: UUID?
    var onSubmit: () -> Void
    var chips: ComposerChipWiring?
    var micStripLink: DictationMicStripLink?

    private let minHeight: CGFloat = 20

    public init(
        text: Binding<String>,
        height: Binding<CGFloat>,
        maxHeight: CGFloat = 120,
        onEscape: (() -> Void)? = nil,
        onArrowUpWhenEmpty: (() -> Void)? = nil,
        onPasteData: ((Data, String) async -> Bool)? = nil,
        onAttachFiles: (([URL]) -> Void)? = nil,
        onInlinePaste: ((InlinePaste) async -> String?)? = nil,
        onInlinePasteDropped: ((String) -> Void)? = nil,
        livePastes: [Int: PasteKind] = [:],
        onCursorChange: ((String, Int) -> Void)? = nil,
        onPickerKey: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)? = nil,
        onOptionArrowDown: (() -> Bool)? = nil,
        autoFocus: Bool = false,
        focusRequest: UUID? = nil,
        pasteRequest: UUID? = nil,
        onSubmit: @escaping () -> Void
    ) {
        _text = text
        _height = height
        self.maxHeight = maxHeight
        self.onEscape = onEscape
        self.onArrowUpWhenEmpty = onArrowUpWhenEmpty
        self.onPasteData = onPasteData
        self.onAttachFiles = onAttachFiles
        self.onInlinePaste = onInlinePaste
        self.onInlinePasteDropped = onInlinePasteDropped
        self.livePastes = livePastes
        self.onCursorChange = onCursorChange
        self.onPickerKey = onPickerKey
        self.onOptionArrowDown = onOptionArrowDown
        self.autoFocus = autoFocus
        self.focusRequest = focusRequest
        self.pasteRequest = pasteRequest
        self.onSubmit = onSubmit
    }

    /// The same text view over the field's chips.
    func chips(_ wiring: ComposerChipWiring?) -> Self {
        var copy = self
        copy.chips = wiring
        return copy
    }

    func micStrip(_ link: DictationMicStripLink) -> Self {
        var copy = self
        copy.micStripLink = link
        return copy
    }

    public func makeNSView(context: Context) -> NSScrollView {
        let scrollView = NSScrollView()
        let textView = PastingTextView(frame: .zero)
        textView.minSize = NSSize(width: 0, height: 0)
        textView.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        textView.isVerticallyResizable = true
        textView.isHorizontallyResizable = false
        textView.autoresizingMask = [.width]
        textView.textContainer?.widthTracksTextView = true
        textView.textContainer?.containerSize = NSSize(width: 0, height: CGFloat.greatestFiniteMagnitude)

        textView.delegate = context.coordinator
        textView.font = .systemFont(ofSize: NSFont.systemFontSize)
        textView.isRichText = false
        textView.isAutomaticQuoteSubstitutionEnabled = false
        textView.isAutomaticDashSubstitutionEnabled = false
        textView.isAutomaticTextReplacementEnabled = false
        textView.allowsUndo = true
        textView.textContainerInset = NSSize(width: 0, height: 2)
        textView.textContainer?.lineFragmentPadding = 4
        textView.drawsBackground = false
        textView.onPasteData = onPasteData
        textView.onAttachFiles = onAttachFiles
        textView.onInlinePaste = onInlinePaste
        textView.onInlinePasteDropped = onInlinePasteDropped
        textView.livePastes = livePastes
        textView.onOptionArrowDown = onOptionArrowDown
        textView.takesKeyboard = context.environment.isEnabled
        wireChips(textView, context: context)

        scrollView.documentView = textView
        micStripLink?.scroll = scrollView
        scrollView.hasVerticalScroller = true
        scrollView.autohidesScrollers = true
        scrollView.drawsBackground = false
        scrollView.borderType = .noBorder

        textView.postsFrameChangedNotifications = true
        NotificationCenter.default.addObserver(
            context.coordinator,
            selector: #selector(Coordinator.frameDidChange(_:)),
            name: NSView.frameDidChangeNotification,
            object: textView
        )

        if autoFocus { Self.focus(textView) }
        return scrollView
    }

    /// Next run-loop turn (the view is in its window by then): first
    /// responder, caret at the end; nothing in a disabled field.
    private static func focus(_ textView: NSTextView) {
        DispatchQueue.main.async { [weak textView] in
            guard let textView, let window = textView.window, textView.acceptsFirstResponder else { return }
            window.makeFirstResponder(textView)
            textView.setSelectedRange(NSRange(location: textView.string.utf16.count, length: 0))
            textView.scrollRangeToVisible(textView.selectedRange())
        }
    }

    public func updateNSView(_ scrollView: NSScrollView, context: Context) {
        context.coordinator.parent = self
        guard let textView = scrollView.documentView as? PastingTextView else { return }
        textView.onPasteData = onPasteData
        textView.onAttachFiles = onAttachFiles
        textView.onInlinePaste = onInlinePaste
        textView.onInlinePasteDropped = onInlinePasteDropped
        textView.livePastes = livePastes
        textView.onOptionArrowDown = onOptionArrowDown
        textView.takesKeyboard = context.environment.isEnabled
        wireChips(textView, context: context)
        let replaces = context.coordinator.sync.replaces(textView, with: text)
        let outside = chips?.outsideEdit
        if let outside, outside.reset, outside.id != context.coordinator.outsideEdit {
            // Another draft took the field: its text as it is, nothing to undo back into the last one, and no popover
            // of the last one's chips.
            textView.leaveDraft()
            if textView.string != text { textView.string = text }
            textView.clearUndoStack()
            context.coordinator.fitAndShowCaret(textView)
        } else if textView.string != text {
            if let outside, outside.id != context.coordinator.outsideEdit {
                // The field already holds this text: the delegate's write back is skipped.
                context.coordinator.applyingOutside = true
                textView.endComposition()
                textView.applyOutside(text, wake: outside.wake)
                context.coordinator.applyingOutside = false
                context.coordinator.fitAndShowCaret(textView)
            } else if replaces {
                textView.string = text
                context.coordinator.fitAndShowCaret(textView)
            } else {
                // A phrase still being composed: nothing went in, so the owner's scroll stays.
                context.coordinator.fit(textView, showingCaret: false)
            }
        }
        if maxHeight != context.coordinator.fittedMaxHeight {
            context.coordinator.fittedMaxHeight = maxHeight
            context.coordinator.fit(textView, showingCaret: Coordinator.caretIsVisible(in: textView))
        }
        if focusRequest != context.coordinator.focusRequest {
            context.coordinator.focusRequest = focusRequest
            if focusRequest != nil { Self.focus(textView) }
        }
        context.coordinator.outsideEdit = outside?.id
        Self.takePasteRequest(pasteRequest, seen: &context.coordinator.pasteRequest, into: textView)
    }

    private func wireChips(_ textView: PastingTextView, context: Context) {
        textView.fieldState = chips?.state
        textView.livePasteTexts = chips?.livePasteTexts ?? [:]
        textView.onAttachChip = chips?.onAttachChip
        textView.hostOverLimit = chips?.hostOverLimit ?? false
        textView.onRestorePaste = chips?.onRestorePaste
        textView.openURL = context.environment.openURL
        textView.chipStyle = context.environment.chatUIStyle
    }

    /// A `pasteRequest` other than the last one `seen` pastes into `textView` on the next turn; true when it does.
    @discardableResult
    static func takePasteRequest(_ request: UUID?, seen: inout UUID?, into textView: NSTextView) -> Bool {
        guard request != seen else { return false }
        seen = request
        guard request != nil else { return false }
        paste(into: textView)
        return true
    }

    /// Next run-loop turn (out of the view update the request came in): first responder, then the paste.
    private static func paste(into textView: NSTextView) {
        DispatchQueue.main.async { [weak textView] in
            guard let textView, textView.acceptsFirstResponder else { return }
            textView.window?.makeFirstResponder(textView)
            textView.paste(nil)
        }
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    public final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: ExpandingTextInput
        var sync = BoundTextSync()
        /// The last `focusRequest` seen: only one made after the field
        /// appeared moves the keyboard.
        var focusRequest: UUID?
        /// The last `pasteRequest` seen: only a new one pastes.
        var pasteRequest: UUID?
        /// The last outside edit applied (`ComposerChipWiring.outsideEdit`).
        var outsideEdit: UUID?
        /// The last `maxHeight` seen: another one fits the field again without an edit (the pane was resized).
        var fittedMaxHeight: CGFloat
        /// An outside edit is being applied: its text is the binding's already.
        var applyingOutside = false
        /// Shift held for the Return being handled; tests set it.
        var shiftDown: () -> Bool = { NSApp.currentEvent?.modifierFlags.contains(.shift) == true }

        init(_ parent: ExpandingTextInput) {
            self.parent = parent
            fittedMaxHeight = parent.maxHeight
            focusRequest = parent.focusRequest
            pasteRequest = parent.pasteRequest
            outsideEdit = parent.chips?.outsideEdit?.id
        }

        deinit {
            NotificationCenter.default.removeObserver(self)
        }

        public func textDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView else { return }
            if !applyingOutside {
                sync.wrote(textView.string)
                parent.text = textView.string
            }
            recalculateHeight(textView)
            showCaret(textView)
        }

        /// The @/ pickers' input. Guarded against IME composition (`hasMarkedText`)
        /// so an in-progress Chinese/Japanese/Korean candidate never opens or
        /// updates a picker — the caret/selection AppKit reports mid-composition
        /// is the composition's own, not a finished `@`/`/` trigger.
        public func textViewDidChangeSelection(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView, !textView.hasMarkedText() else { return }
            parent.onCursorChange?(textView.string, textView.selectedRange().location)
        }

        /// Up/Down/Enter/Tab/Esc while a picker may be open (Task 25/26).
        private static func pickerKey(for selector: Selector) -> ComposerPickerKey? {
            switch selector {
            case #selector(NSResponder.moveUp(_:)): return .up
            case #selector(NSResponder.moveDown(_:)): return .down
            case #selector(NSResponder.insertNewline(_:)), #selector(NSResponder.insertTab(_:)): return .accept
            case #selector(NSResponder.cancelOperation(_:)): return .dismiss
            default: return nil
            }
        }

        private func apply(_ edit: ComposerEdit, to textView: NSTextView) {
            textView.string = edit.text
            sync.wrote(edit.text)
            textView.setSelectedRange(NSRange(location: edit.cursor, length: 0))
            parent.text = edit.text
            recalculateHeight(textView)
            showCaret(textView)
            parent.onCursorChange?(edit.text, edit.cursor)
        }

        public func textView(_ textView: NSTextView, doCommandBy sel: Selector) -> Bool {
            // A command selector fired mid-IME-composition would confirm or
            // discard the composition out from under the input method —
            // never intercept one (controller note: IME must not trigger the
            // picker or send).
            guard !textView.hasMarkedText() else { return false }
            // A disabled field sends and edits nothing.
            if let pasting = textView as? PastingTextView, !pasting.takesKeyboard { return true }
            if let handler = parent.onPickerKey, let key = Self.pickerKey(for: sel) {
                let result = handler(key, textView.string, textView.selectedRange().location)
                if let edit = result.edit { apply(edit, to: textView) }
                if result.consumed { return true }
            }
            if let pasting = textView as? PastingTextView, let list = listEdit(for: sel, in: textView) {
                pasting.breakUndoCoalescing()
                pasting.applyUndoably(list.text, selection: list.selection)
                return true
            }
            if sel == #selector(NSResponder.insertNewline(_:)) {
                if shiftDown() {
                    textView.insertNewlineIgnoringFieldEditor(nil)
                    return true
                }
                // Plain Enter → send
                parent.onSubmit()
                return true
            }
            if sel == #selector(NSResponder.cancelOperation(_:)), let onEscape = parent.onEscape {
                onEscape()
                return true
            }
            if sel == #selector(NSResponder.moveUp(_:)), textView.string.isEmpty, let up = parent.onArrowUpWhenEmpty {
                up()
                return true
            }
            return false
        }

        /// ⇧Return on a list line continues the list; Tab and ⇧Tab on one indent and outdent it (§4.4). nil: the
        /// key's stock behaviour.
        private func listEdit(for sel: Selector, in textView: NSTextView) -> ComposerTextEdit? {
            let text = textView.string
            let selection = textView.selectedRange()
            switch sel {
            case #selector(NSResponder.insertNewline(_:)) where shiftDown():
                return ComposerLists.newline(text: text, selection: selection)
            case #selector(NSResponder.insertTab(_:)):
                return ComposerLists.indent(text: text, selection: selection)
            case #selector(NSResponder.insertBacktab(_:)):
                return ComposerLists.outdent(text: text, selection: selection)
            default:
                return nil
            }
        }

        /// After a text that was not typed (a kept draft, an added tail): AppKit scrolls to the caret only for typing.
        func fitAndShowCaret(_ textView: NSTextView) {
            fit(textView, showingCaret: true)
        }

        /// The height goes first, on the next run-loop turn; the caret on the one after, when the field has that height.
        func fit(_ textView: NSTextView, showingCaret: Bool) {
            DispatchQueue.main.async { [weak self, weak textView] in
                guard let self, let textView else { return }
                self.recalculateHeight(textView)
                if showingCaret { self.showCaret(textView) }
            }
        }

        /// On the next run-loop turn: an edit's caret is set and the field has its new height by then. AppKit does it
        /// for typing only, not for an edit of the text storage (a list's next item, a paste's token, an undo).
        private func showCaret(_ textView: NSTextView) {
            DispatchQueue.main.async { [weak textView] in
                guard let textView else { return }
                textView.scrollRangeToVisible(textView.selectedRange())
            }
        }

        /// Whether the line with the caret shows (a long draft the owner scrolled away from does not).
        static func caretIsVisible(in textView: NSTextView) -> Bool {
            guard let layout = textView.layoutManager, let container = textView.textContainer else { return false }
            layout.ensureLayout(for: container)
            let caret = textView.selectedRange().location
            let line = caret >= textView.string.utf16.count && layout.extraLineFragmentRect.height > 0 || layout.numberOfGlyphs == 0
                ? layout.extraLineFragmentRect
                : layout.lineFragmentRect(
                    forGlyphAt: min(layout.glyphIndexForCharacter(at: caret), layout.numberOfGlyphs - 1), effectiveRange: nil)
            return textView.visibleRect.contains(NSPoint(x: textView.visibleRect.minX, y: line.midY + textView.textContainerOrigin.y))
        }

        func recalculateHeight(_ textView: NSTextView) {
            guard let layoutManager = textView.layoutManager,
                  let textContainer = textView.textContainer else { return }
            layoutManager.ensureLayout(for: textContainer)
            let usedRect = layoutManager.usedRect(for: textContainer)
            let inset = textView.textContainerInset
            let newHeight = usedRect.height + inset.height * 2
            let clamped = min(max(newHeight, parent.minHeight), parent.maxHeight)
            if abs(parent.height - clamped) > 0.5 {
                parent.height = clamped
            }
        }

        @objc func frameDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView else { return }
            recalculateHeight(textView)
        }
    }
}
#endif
