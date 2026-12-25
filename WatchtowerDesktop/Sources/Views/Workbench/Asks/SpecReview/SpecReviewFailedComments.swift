import SwiftUI
import ChatUI

/// The ask's comments that could not be stored, above the drawer's buttons whatever page or state the review is in:
/// they stop the answer, so they sit next to it. The words live in the app (`SpecReviewMarkWrites`); the cards show
/// the stored marks. A long list scrolls in its own box, as the questions do.
struct SpecReviewFailedComments: View {
    let model: SpecReviewModel
    /// As `SpecReviewQuestionsPanel.drawerHeight`.
    var drawerHeight: CGFloat = 0
    @State private var listHeight: CGFloat = 0

    var body: some View {
        let keys = model.failedCommentKeys
        if !keys.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SectionHeader(title: "Comments not saved", systemImage: "exclamationmark.bubble", count: keys.count)
                ScrollView {
                    VStack(alignment: .leading, spacing: Spacing.medium) { ForEach(keys, id: \.self) { comment($0) } }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { listHeight = $0 })
                }
                .frame(height: min(listHeight, SpecReviewPresentation.questionsCardCap(drawerHeight: drawerHeight)))
            }
            .controlSize(.small)
            .disabled(model.isAnswering)
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
            Divider()
        }
    }

    private func comment(_ key: String) -> some View {
        let words = model.failedComment(key)?.text ?? ""
        let about = model.findingText(key)
        let submit = { save(key) }
        return VStack(alignment: .leading, spacing: Spacing.small) {
            if !about.isEmpty { Text(about).font(.callout.weight(.medium)).fixedSize(horizontal: false, vertical: true) }
            CommentTextEditor(
                text: Binding(get: { model.failedComment(key)?.text ?? "" }, set: { model.editFailedComment(key, text: $0) }),
                placeholder: "Your comment for the author",
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: submit
            )
            if let error = model.failedComment(key)?.error {
                Text(error).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
            }
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel") { model.discardFailedComment(key) }.buttonStyle(.kitQuiet)
                Button("Save", action: submit)
                    .buttonStyle(.kitSecondary)
                    .disabled(words.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .help("Shortcut: ⌘↩")
            }
        }
    }

    private func save(_ key: String) {
        ComposedText.commit()
        let words = (model.failedComment(key)?.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !words.isEmpty else { return }
        model.saveComment(key, body: words)
    }
}
