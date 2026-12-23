import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// The recovery phrase's text field: an `NSTextField` with every system text
/// service off, so the phrase is not completed, predicted, spell-checked,
/// replaced, detected, offered to Writing Tools, or kept in the undo stack
/// (spec §5.8: the phrase is written nowhere but the screen). Monospace; the
/// binding's setter regroups it as it is typed. Only Return submits: the
/// field has no action, so ending editing (Tab, a click away) never unlocks.
struct RecoveryPhraseField: NSViewRepresentable {
    @Binding var text: String
    let isEnabled: Bool
    var onFocusChange: (Bool) -> Void = { _ in }
    let onSubmit: () -> Void

    func makeNSView(context: Context) -> RecoveryPhraseTextField {
        let field = RecoveryPhraseTextField()
        field.delegate = context.coordinator
        field.onBecomeFirstResponder = { [weak coordinator = context.coordinator] in
            coordinator?.parent.onFocusChange(true)
        }
        field.setAccessibilityLabel(DatabaseKeyCopy.recoverySheetTitle)
        return field
    }

    func updateNSView(_ field: RecoveryPhraseTextField, context: Context) {
        context.coordinator.parent = self
        if field.stringValue != text { field.stringValue = text }
        field.isEnabled = isEnabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(parent: self) }

    /// The sheet went away: the field and the window's field editor drop
    /// their copy of the phrase now, not when the window is freed.
    static func dismantleNSView(_ field: RecoveryPhraseTextField, coordinator: Coordinator) {
        field.wipe()
    }

    @MainActor
    final class Coordinator: NSObject, NSTextFieldDelegate {
        var parent: RecoveryPhraseField

        init(parent: RecoveryPhraseField) { self.parent = parent }

        func controlTextDidBeginEditing(_ notification: Notification) {
            (notification.object as? RecoveryPhraseTextField)?.quietFieldEditor()
        }

        func controlTextDidEndEditing(_ notification: Notification) {
            parent.onFocusChange(false)
        }

        /// The model regroups the text; the field shows it at once, with the
        /// caret after the same number of characters (separators aside) as
        /// before, so a typo fixed mid-phrase keeps its place.
        func controlTextDidChange(_ notification: Notification) {
            guard let field = notification.object as? NSTextField else { return }
            let raw = field.stringValue
            let caret = (field.currentEditor() as? NSTextView)?.selectedRange().location ?? raw.utf16.count
            let before = RecoveryPhrase.significantCount(in: raw, before: caret)
            parent.text = raw
            let grouped = parent.text
            guard raw != grouped else { return }
            field.stringValue = grouped
            let place = RecoveryPhrase.offset(in: grouped, afterSignificant: before)
            (field.currentEditor() as? NSTextView)?.setSelectedRange(NSRange(location: place, length: 0))
        }

        /// Return submits; every other command (Tab, Escape, arrows) takes
        /// AppKit's own path.
        func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
            guard commandSelector == #selector(NSResponder.insertNewline(_:)) else { return false }
            parent.onSubmit()
            return true
        }
    }
}

/// The field itself, configured at init and again on its field editor each
/// time editing starts. It edits with its own field editor
/// (`RecoveryPhraseFieldEditor`, handed out by its cell), never the window's
/// shared one, so Copy and Cut cannot put the phrase on the pasteboard. Its
/// text is a secret shown in clear, so macOS dictation is never offered in it.
final class RecoveryPhraseTextField: NSTextField, DictationExcluded {
    /// Tells the kit well to draw its focus edge.
    var onBecomeFirstResponder: (() -> Void)?

    /// The editor this field edits with; the cell returns it.
    let phraseEditor: RecoveryPhraseFieldEditor = {
        let editor = RecoveryPhraseFieldEditor()
        editor.isFieldEditor = true
        RecoveryPhraseTextField.quiet(editor)
        return editor
    }()

    override static var cellClass: AnyClass? {
        get { RecoveryPhraseFieldCell.self }
        set { super.cellClass = newValue }
    }

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        configure()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    private func configure() {
        font = .monospacedSystemFont(ofSize: NSFont.systemFontSize, weight: .regular)
        // No AppKit chrome: `RecoveryPhraseWell` draws the kit well around it.
        isBezeled = false
        isBordered = false
        drawsBackground = false
        focusRingType = .none
        usesSingleLineMode = true
        cell?.wraps = false
        cell?.isScrollable = true
        isAutomaticTextCompletionEnabled = false
        if #available(macOS 15.2, *) { allowsWritingTools = false }
    }

    override func becomeFirstResponder() -> Bool {
        let became = super.becomeFirstResponder()
        if became {
            quietFieldEditor()
            onBecomeFirstResponder?()
        }
        return became
    }

    /// Empties the field and the field editor editing it.
    func wipe() {
        (currentEditor() as? NSTextView)?.string = ""
        stringValue = ""
    }

    /// Turns every text service off on the field editor now editing this
    /// field.
    func quietFieldEditor() {
        guard let editor = currentEditor() as? NSTextView else { return }
        Self.quiet(editor)
    }

    static func quiet(_ editor: NSTextView) {
        editor.isContinuousSpellCheckingEnabled = false
        editor.isGrammarCheckingEnabled = false
        editor.isAutomaticSpellingCorrectionEnabled = false
        editor.isAutomaticQuoteSubstitutionEnabled = false
        editor.isAutomaticDashSubstitutionEnabled = false
        editor.isAutomaticTextReplacementEnabled = false
        editor.isAutomaticDataDetectionEnabled = false
        editor.isAutomaticLinkDetectionEnabled = false
        editor.isAutomaticTextCompletionEnabled = false
        editor.inlinePredictionType = .no
        editor.allowsUndo = false
        if #available(macOS 15.0, *) { editor.writingToolsBehavior = .none }
    }
}

/// The phrase field's cell: it edits with the field's own
/// `RecoveryPhraseFieldEditor` instead of the window's shared field editor.
final class RecoveryPhraseFieldCell: NSTextFieldCell {
    override func fieldEditor(for controlView: NSView) -> NSTextView? {
        (controlView as? RecoveryPhraseTextField)?.phraseEditor ?? super.fieldEditor(for: controlView)
    }
}

/// The phrase field's editor. The phrase never leaves it for a pasteboard
/// (spec §5.8: the phrase on the pasteboard is only the Prepare sheet's
/// concealed, this-Mac-only, cleared Copy): Copy and Cut do nothing and are
/// greyed in the Edit and context menus (⌘C/⌘X go through the same
/// validation), and a drag or a Services request gets no text. Paste works.
final class RecoveryPhraseFieldEditor: NSTextView {
    /// The actions that would write the selection to the general pasteboard.
    static let blockedActions: Set<Selector> = [#selector(copy(_:)), #selector(cut(_:))]

    override func copy(_ sender: Any?) {}

    override func cut(_ sender: Any?) {}

    override func validateUserInterfaceItem(_ item: any NSValidatedUserInterfaceItem) -> Bool {
        if let action = item.action, Self.blockedActions.contains(action) { return false }
        return super.validateUserInterfaceItem(item)
    }

    override func validateMenuItem(_ menuItem: NSMenuItem) -> Bool {
        if let action = menuItem.action, Self.blockedActions.contains(action) { return false }
        return super.validateMenuItem(menuItem)
    }

    override var writablePasteboardTypes: [NSPasteboard.PasteboardType] { [] }

    override func writeSelection(to pboard: NSPasteboard, types: [NSPasteboard.PasteboardType]) -> Bool { false }

    override func writeSelection(to pboard: NSPasteboard, type: NSPasteboard.PasteboardType) -> Bool { false }

    override func validRequestor(
        forSendType sendType: NSPasteboard.PasteboardType?, returnType: NSPasteboard.PasteboardType?
    ) -> Any? {
        sendType == nil ? super.validRequestor(forSendType: sendType, returnType: returnType) : nil
    }
}

/// The phrase field in the kit's field well (`KitFieldStyle`'s recipe): a
/// text-coloured fill with a hairline edge that turns accent while the field
/// has focus.
struct RecoveryPhraseWell: View {
    @Binding var text: String
    let isEnabled: Bool
    let onSubmit: () -> Void

    @State private var isFocused = false

    var body: some View {
        let well = RoundedRectangle(cornerRadius: Radius.control, style: .continuous)
        RecoveryPhraseField(text: $text, isEnabled: isEnabled, onFocusChange: { isFocused = $0 }, onSubmit: onSubmit)
            .padding(.horizontal, Spacing.compact)
            .padding(.vertical, Spacing.small)
            .background(well.fill(Color(nsColor: .textBackgroundColor)))
            .overlay {
                if isFocused {
                    well.strokeBorder(Color.accentColor, lineWidth: Stroke.selection)
                } else {
                    well.strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline)
                }
            }
            .animation(Motion.toggle, value: isFocused)
    }
}
