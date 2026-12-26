import SwiftUI
import ChatUI

/// The ask's comments that could not be stored, above the drawer's buttons whatever page or state the review is in:
/// they stop the answer, so they sit next to it. The words live in the app (`SpecReviewMarkWrites`); the cards show
/// the stored marks. A long list scrolls in its own box, as the questions do.
struct SpecReviewFailedComments: View {
    let model: SpecReviewModel
    /// As `SpecReviewQuestionsPanel.drawerHeight`.
    var drawerHeight: CGFloat = 0

    var body: some View {
        let keys = model.failedCommentKeys
        if !keys.isEmpty {
            NotSavedList(count: keys.count, drawerHeight: drawerHeight) {
                ForEach(keys, id: \.self) { comment($0) }
            } footer: {
                EmptyView()
            }
            .disabled(model.isAnswering)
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

/// The same comments once the ask is closed (withdrawn, or answered elsewhere): nothing can send them, and this may be
/// their only copy, so the words stay to be copied until the owner removes them.
struct SpecReviewUnsentComments: View {
    let writes: SpecReviewMarkWrites
    let askID: Int64
    var drawerHeight: CGFloat = 0

    var body: some View {
        let keys = writes.failedKeys(askID: askID)
        if !keys.isEmpty {
            NotSavedList(count: keys.count, drawerHeight: drawerHeight) {
                ForEach(keys, id: \.self) { key in
                    if let comment = writes.comment(askID: askID, key: key) {
                        VStack(alignment: .leading, spacing: Spacing.small) {
                            if !comment.about.isEmpty { Text(comment.about).font(.callout.weight(.medium)) }
                            Text(comment.text).font(.callout).textSelection(.enabled)
                        }
                        .fixedSize(horizontal: false, vertical: true)
                    }
                }
            } footer: {
                HStack(spacing: Spacing.regular) {
                    Text("This ask is closed, so these comments were not sent. Copy them if you need them.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("Remove") { writes.discardFailed(askID: askID) }
                        .buttonStyle(.kitQuiet)
                        .help("Take these comments off the list")
                }
            }
            Divider()
        }
    }
}

/// The header and the comments, which scroll in a box of their own height up to the drawer's share.
private struct NotSavedList<Comments: View, Footer: View>: View {
    let count: Int
    let drawerHeight: CGFloat
    @ViewBuilder let comments: Comments
    @ViewBuilder let footer: Footer
    @State private var listHeight: CGFloat = 0

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            SectionHeader(title: "Comments not saved", systemImage: "exclamationmark.bubble", count: count)
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.medium) { comments }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { listHeight = $0 })
            }
            .frame(height: min(listHeight, SpecReviewPresentation.questionsCardCap(drawerHeight: drawerHeight)))
            footer
        }
        .controlSize(.small)
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }
}
