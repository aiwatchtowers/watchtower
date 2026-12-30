import ChatUI
import SwiftUI
import WatchtowerInterface

/// "This is how I understood you": the rules made of the owner's words, what
/// did not become one, and **Looks Right**, the only press here that saves
/// (spec 2026-12-30-inbox-setup-mac, C, D, I, K). In a low window the list
/// scrolls between the title and the buttons.
struct InboxSetupCheckView: View {
    let model: InboxSetupViewModel
    let place: InboxSetupViewModel.Place
    var onSaved: () -> Void = {}

    static let whatRulesDo = "On top comes first. Folded is kept under one line, without notifications. "
        + "Everything else stays as it is."
    static let noRules = "No rules. The Inbox shows everything as it is."
    static let unreadableRule = "This rule can't be read and does nothing"

    var body: some View {
        ViewThatFits(in: .vertical) {
            column { list }
            column { ScrollView { list } }
        }
        .accessibilityIdentifier("inbox.setup.check")
    }

    private func column(@ViewBuilder _ list: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text("This is how I understood you").inboxSetupTitle()
            Text(model.rules.isEmpty ? Self.noRules : Self.whatRulesDo)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let line = model.changedLine { InboxSetupNote(text: line) }
            list()
            ForEach(notes, id: \.self) { InboxSetupNote(text: $0) }
            HStack(spacing: Spacing.regular) {
                Button(model.saveError == nil ? "Looks Right" : "Try Again", action: looksRight)
                    .buttonStyle(.kitPrimary)
                    .disabled(!model.canLookRight)
                Button("Edit My Words") { model.editWords() }
                    .buttonStyle(.kitSecondary)
                    .disabled(model.isSaving)
            }
        }
    }

    /// Above the buttons.
    private var notes: [String] {
        [model.tooLongLine, model.tooManyLine, model.wordsChangedLine, model.saveError, model.unsavedLine].compactMap { $0 }
    }

    @ViewBuilder
    private var list: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            if !model.rules.isEmpty {
                Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: Spacing.cozy, verticalSpacing: Spacing.medium) {
                    // Two rules not saved yet have the same empty key.
                    ForEach(Array(model.rules.enumerated()), id: \.offset) { _, rule in
                        row(rule)
                    }
                }
                .padding(.horizontal, Spacing.large)
                .padding(.vertical, Spacing.medium)
                .card()
            }
            ForEach(Array(model.wishes.enumerated()), id: \.offset) { _, wish in
                Text(wish)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func row(_ rule: InboxRule) -> some View {
        GridRow {
            Text(rule.action == "fold" ? "Folded" : "On top").fontWeight(.semibold)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(rule.label)
                if rule.unreadable { Text(Self.unreadableRule) }
            }
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            Button("Remove") { model.remove(rule) }
                .buttonStyle(KitQuietButtonStyle(label: .secondary))
                .disabled(model.isSaving)
                .accessibilityLabel("Remove, \(rule.label)")
        }
    }

    private func looksRight() {
        ComposedText.commit()
        Task { await model.looksRight(in: place, onSaved: onSaved) }
    }
}

extension Text {
    /// The question or statement on top of a setup screen.
    func inboxSetupTitle() -> some View {
        font(.title2.weight(.semibold)).accessibilityAddTraits(.isHeader)
    }
}
