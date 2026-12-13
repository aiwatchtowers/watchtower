import AppKit
import SwiftUI
import WatchtowerCore

/// The recovery phrase's text field: an `NSTextField` with every system text
/// service off, so the phrase is not completed, predicted, spell-checked,
/// replaced, detected, offered to Writing Tools or AutoFill, or kept in the
/// undo stack (spec §5.8: the phrase is written nowhere but the screen).
/// Monospace; the binding's setter regroups it as it is typed.
struct RecoveryPhraseField: NSViewRepresentable {
    @Binding var text: String
    let isEnabled: Bool
    let onSubmit: () -> Void

    func makeNSView(context: Context) -> RecoveryPhraseTextField {
        let field = RecoveryPhraseTextField()
        field.delegate = context.coordinator
        field.target = context.coordinator
        field.action = #selector(Coordinator.submit)
        field.setAccessibilityLabel(DatabaseKeyCopy.recoverySheetTitle)
        return field
    }

    func updateNSView(_ field: RecoveryPhraseTextField, context: Context) {
        context.coordinator.parent = self
        if field.stringValue != text { field.stringValue = text }
        field.isEnabled = isEnabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(parent: self) }

    @MainActor
    final class Coordinator: NSObject, NSTextFieldDelegate {
        var parent: RecoveryPhraseField

        init(parent: RecoveryPhraseField) { self.parent = parent }

        func controlTextDidBeginEditing(_ notification: Notification) {
            (notification.object as? RecoveryPhraseTextField)?.quietFieldEditor()
        }

        func controlTextDidChange(_ notification: Notification) {
            guard let field = notification.object as? NSTextField else { return }
            parent.text = field.stringValue
            // The model regroups; show its text at once, caret at the end.
            if field.stringValue != parent.text { field.stringValue = parent.text }
        }

        @objc func submit() { parent.onSubmit() }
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
        contentType = nil   // never a contact, password or one-time code: no AutoFill
        if #available(macOS 15.2, *) { allowsWritingTools = false }
    }

    override func becomeFirstResponder() -> Bool {
        let became = super.becomeFirstResponder()
        if became { quietFieldEditor() }
        return became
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
