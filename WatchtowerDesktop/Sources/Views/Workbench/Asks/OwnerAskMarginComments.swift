import SwiftUI
import WatchtowerCore
import ChatUI

/// One margin comment of a review: a draft's (editable while the ask is)
/// or a closed ask's stored one.
struct OwnerAskMarginComment: Identifiable, Equatable {
    let id: String
    /// The draft comment it edits; nil shows it read-only.
    let draftID: UUID?
    let anchor: CommentAnchor
    let body: String
    /// Its passage was found in the snapshot.
    let placed: Bool
}

/// The review body's margin (spec 2026-10-03 Part 8): each comment beside
/// its passage's line, collisions pushed down (`OwnerAskMarginLayout`),
/// following the text as it scrolls; cards past the end of the text are
/// stacked up so each stays reachable, and cards taller than the whole
/// text are listed in a scroll view of their own.
struct OwnerAskMarginComments: View {
    let comments: [OwnerAskMarginComment]
    /// Each comment's passage box in the text's visible area, one per
    /// comment; nil until the text view has measured it (it measures only
    /// text already laid out), or when the passage is not in the text.
    let rects: [CGRect?]
    /// The whole text's box in the same coordinates.
    let textExtent: CGRect?
    @Binding var active: String?
    let setBody: (UUID, String) -> Void
    let remove: (UUID) -> Void
    /// The cards' "N / P" hint: off where N / P do not step (chapter pages).
    var stepHint = true
    @State private var heights: [String: CGFloat] = [:]

    private static let estimatedHeight: CGFloat = 64

    var body: some View {
        // A found passage not measured yet lies in text not laid out, past
        // what is on screen: its card waits; a passage not found follows
        // the rest.
        let shown = comments.indices.filter { index in
            !comments[index].placed || (index < rects.count && rects[index] != nil)
        }
        let items = shown.map { index in
            OwnerAskMarginLayout.Item(anchorY: index < rects.count ? rects[index]?.minY : nil,
                                      height: heights[comments[index].id] ?? Self.estimatedHeight)
        }
        Group {
            if let tops = OwnerAskMarginLayout.place(items, start: textExtent?.minY, end: textExtent?.maxY) {
                ZStack(alignment: .topLeading) {
                    ForEach(Array(zip(shown.map { comments[$0] }, tops)), id: \.0.id) { comment, top in
                        measured(comment).offset(y: top)
                    }
                }
                .padding(.horizontal, 8)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .clipped()
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: OwnerAskMarginLayout.spacing) {
                        ForEach(comments) { measured($0) }
                    }
                    .padding(8)
                }
            }
        }
        .background(Color.secondary.opacity(0.04))
        .overlay(alignment: .leading) { Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline) }
    }

    private func measured(_ comment: OwnerAskMarginComment) -> some View {
        OwnerAskMarginCommentCard(comment: comment, active: $active, setBody: setBody, remove: remove, stepHint: stepHint)
            .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { heights[comment.id] = $0 })
    }
}

/// One margin comment's card: its passage, then the draft's editor (with
/// Remove) or a stored comment rendered as Markdown. Also listed on its own
/// under a spec review chapter that has no text.
struct OwnerAskMarginCommentCard: View {
    let comment: OwnerAskMarginComment
    @Binding var active: String?
    let setBody: (UUID, String) -> Void
    let remove: (UUID) -> Void
    /// The "N / P" hint on the passage: only where N / P move between
    /// comments (the review body); off elsewhere.
    var stepHint = true

    var body: some View {
        let isActive = comment.id == active
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(comment.anchor.quote)
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(2)
                .help(stepHint ? "N / P: next / previous comment, with no field focused" : "")
            if let draftID = comment.draftID {
                // Labelled: which closure parameter it is reads at a glance.
                // swiftlint:disable trailing_closure
                CommentTextEditor(text: Binding(get: { comment.body }, set: { setBody(draftID, $0) }), placeholder: "Comment",
                                  minHeight: CommentTextEditor.formMinHeight, maxHeight: CommentTextEditor.formMaxHeight,
                                  leavesOnSubmit: true, onFocus: { [commentID = comment.id] in active = commentID })
                // swiftlint:enable trailing_closure
                HStack {
                    Spacer()
                    Button("Remove") { remove(draftID) }
                        .buttonStyle(.borderless)
                        .font(.caption)
                }
            } else {
                MarkdownView(text: comment.body, lineBreaks: true)
            }
            if !comment.placed {
                Text("Passage not found").font(.caption2).foregroundStyle(.orange)
            }
        }
        .padding(8)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 8).fill(Color(nsColor: .controlBackgroundColor)))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .strokeBorder(isActive ? Color.accentColor : Color(nsColor: .separatorColor), lineWidth: isActive ? 1.5 : 1)
        )
        .simultaneousGesture(TapGesture().onEnded { active = comment.id })
    }
}
