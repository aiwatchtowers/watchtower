#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import WatchtowerDesign

/// Monospaced editor for a connector call's input; Approve stays disabled while the text is not a JSON object
/// (`ConnectorCallProposal.approval`).
struct ConnectorInputEditor: View {
    @Binding var text: String
    /// The draft the text is (`ApprovalTextEditor`).
    let draftKey: String
    let approval: ConnectorCallProposal.Approval?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ApprovalTextEditor(text: $text, draftKey: draftKey,
                               font: .monospacedSystemFont(ofSize: NSFont.smallSystemFontSize, weight: .regular),
                               isProse: false)
                .frame(minHeight: 80, maxHeight: 260)
                .padding(Spacing.small)
                .background(ApprovalEditorChrome.background, in: RoundedRectangle(cornerRadius: Radius.control))
                .overlay(RoundedRectangle(cornerRadius: Radius.control).stroke(ApprovalEditorChrome.stroke))
                .accessibilityIdentifier("agentAction.connectorEditor")
            ConnectorInputNote(approval: approval)
        }
    }
}

/// The approval card's editor chrome on the Mac: the text background, the workspace pick as radio rows, link buttons.
enum ApprovalEditorChrome {
    static var background: Color { Color(nsColor: .textBackgroundColor) }
    static var stroke: Color { Color.secondary.opacity(strokeOpacity) }
    private static let strokeOpacity = 0.3
}

extension View {
    func slackWorkspacePickerStyle() -> some View { pickerStyle(.radioGroup) }
    func approvalLinkStyle() -> some View { buttonStyle(.link) }
}

/// The approval card's plain-text editor. SwiftUI's `TextEditor` cannot take its place: inside a button's action
/// `ComposedText.commit()` does not reach its binding, so Approve would send the text without the phrase still being
/// composed.
struct ApprovalTextEditor: NSViewRepresentable {
    @Binding var text: String
    /// The row and args the text belongs to (`AgentActionCard.draftKey`): a phrase still being composed never moves to
    /// another draft, even one with the same text.
    let draftKey: String
    let font: NSFont
    /// False turns every macOS substitution off: a smart quote would break the JSON (Approve disabled for no visible
    /// reason) and a smart dash inside a string would silently change what is sent. True keeps the system's settings.
    let isProse: Bool

    func makeNSView(context: Context) -> NSScrollView {
        let scrollView = NSTextView.scrollableTextView()
        guard let textView = scrollView.documentView as? NSTextView else { return scrollView }
        textView.delegate = context.coordinator
        textView.font = font
        textView.isRichText = false
        if !isProse {
            textView.isAutomaticQuoteSubstitutionEnabled = false
            textView.isAutomaticDashSubstitutionEnabled = false
            textView.isAutomaticTextReplacementEnabled = false
            textView.isAutomaticSpellingCorrectionEnabled = false
        }
        textView.allowsUndo = true
        textView.drawsBackground = false
        textView.string = text
        scrollView.hasVerticalScroller = true
        scrollView.autohidesScrollers = true
        scrollView.drawsBackground = false
        return scrollView
    }

    func updateNSView(_ scrollView: NSScrollView, context: Context) {
        context.coordinator.parent = self
        guard let textView = scrollView.documentView as? NSTextView else { return }
        textView.isEditable = context.environment.isEnabled
        if context.coordinator.sync.replaces(textView, with: text, draft: draftKey) { textView.string = text }
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: ApprovalTextEditor
        var sync = BoundTextSync()

        init(_ parent: ApprovalTextEditor) { self.parent = parent }

        func textDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView else { return }
            sync.wrote(textView.string)
            parent.text = textView.string
        }
    }
}
#endif
