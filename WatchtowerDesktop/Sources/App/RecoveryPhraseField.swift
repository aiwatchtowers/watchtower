import AppKit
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
    let onSubmit: () -> Void

    func makeNSView(context: Context) -> RecoveryPhraseTextField {
        let field = RecoveryPhraseTextField()
        field.delegate = context.coordinator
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
/// time editing starts (the window's shared editor keeps no per-field
/// settings).
final class RecoveryPhraseTextField: NSTextField {
    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        configure()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    private func configure() {
        font = .monospacedSystemFont(ofSize: NSFont.systemFontSize, weight: .regular)
        isBezeled = true
        bezelStyle = .roundedBezel
        usesSingleLineMode = true
        cell?.wraps = false
        cell?.isScrollable = true
        isAutomaticTextCompletionEnabled = false
        if #available(macOS 15.2, *) { allowsWritingTools = false }
    }

    override func becomeFirstResponder() -> Bool {
        let became = super.becomeFirstResponder()
        if became { quietFieldEditor() }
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
