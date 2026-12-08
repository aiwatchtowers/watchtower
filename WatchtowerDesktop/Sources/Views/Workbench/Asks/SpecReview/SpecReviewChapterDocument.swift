import AppKit
import SwiftUI
import WatchtowerCore

/// A chapter's text on the Read by chapter step (spec 2026-12-08 §1),
/// folded under "Section text · N words": its range of the ask's one full
/// render (`asks.reviewDocuments`, the **Read the spec** render), drawn with
/// `ReviewTypography` and selectable for margin comments. A comment is the
/// ask's draft comment, anchored on the whole snapshot, so **Read the spec**
/// shows it at its passage and the answer sends it once; every comment
/// whose passage reaches into the chapter shows beside it. A closed ask
/// shows its stored comments read-only. A chapter whose heading the render
/// lacks shows its own excerpt rendered, read-only.
struct SpecReviewChapterDocument: View {
    @Environment(\.openURL) private var openURL
    let asks: OwnerAsksViewModel
    let ask: OwnerAsk
    let chapter: SpecReviewChapterVM
    /// The chapter's range of the full render; nil until it is rendered or
    /// when its heading is not in it.
    let range: NSRange?

    @State private var expanded = false
    @State private var selection = DocumentSelectionCarry.none
    @State private var composerText = ""
    @State private var rects: [NSRange: CGRect] = [:]
    @State private var extent: CGRect?
    @State private var activeComment: String?
    @State private var width: CGFloat = 0
    /// The text's laid-out height for the width it was measured at.
    @State private var measured: (width: CGFloat, height: CGFloat)?

    static let commentHint = "Select text to comment"
    static let noText = "No text in this section"
    static let rendering = "Rendering the chapter…"
    /// The text box before its height is measured: the loading box's.
    private static let unmeasuredHeight = ListLayout.textColumn / 2

    /// Comments are added only while the ask is open and unanswered.
    static func isEditable(_ ask: OwnerAsk) -> Bool {
        ask.answer == nil && ask.status == .open
    }

    private var editable: Bool { Self.isEditable(ask) && !asks.isAnswering(ask.id) }

    private var words: Int { SpecReviewChapterText.wordCount(Self.body(of: chapter.excerpt)) }

    var body: some View {
        let words = words
        VStack(alignment: .leading, spacing: Spacing.small) {
            Button {
                expanded.toggle()
            } label: {
                HStack(spacing: Spacing.compact) {
                    Image(systemName: expanded ? "chevron.down" : "chevron.right")
                        .font(.caption2.weight(.semibold))
                        .frame(width: IconSize.chevron)
                    Text(SpecReviewChapterText.folded(wordCount: words)).font(.caption.weight(.medium))
                }
                .foregroundStyle(.secondary)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(expanded ? "Fold the section text" : "Show the section text")
            if editable, words > 0, range != nil {
                Label(Self.commentHint, systemImage: "text.bubble")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .padding(.leading, IconSize.chevron + Spacing.compact)
            }
            pane(SpecReviewChapterText.paneState(expanded: expanded, full: asks.reviewDocuments.rendered[ask.id], range: range))
        }
        .task(id: ask.id) { await asks.reviewDocuments.renderSnapshot(ask) }
    }

    @ViewBuilder
    private func pane(_ state: SpecReviewChapterText.PaneState) -> some View {
        switch state {
        case .folded:
            EmptyView()
        case .loading:
            HStack(spacing: Spacing.compact) {
                ProgressView().controlSize(.small)
                Text(Self.rendering).font(.caption).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, minHeight: Self.unmeasuredHeight)
            .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
        case .empty:
            noTextBox
        case .unplaced:
            let own = DocumentRendering.render(String(chapter.excerpt))
            if own.text.allSatisfy(\.isWhitespace) {
                noTextBox
            } else {
                document(own, range: nil)
            }
        case let .text(slice, range):
            document(slice, range: range)
        }
    }

    private var noTextBox: some View {
        Text(Self.noText)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Spacing.medium)
            .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }

    /// A closed ask's stored comments; else the draft's.
    private var comments: [(anchor: CommentAnchor, body: String, id: String, draftID: UUID?)] {
        if let answer = ask.answer {
            return answer.comments.enumerated().map { index, comment in
                (OwnerAskReviewText.anchor(of: comment), comment.body, "answer-\(index)", nil)
            }
        }
        let editable = editable
        return asks.drafts.askDraft(for: ask.id).comments.map { ($0.anchor, $0.body, $0.id.uuidString, editable ? $0.id : nil) }
    }

    /// `doc` is the chapter's slice of the full render at `range`; with no
    /// range it is the excerpt's own render, read-only, without comments.
    private func document(_ doc: RenderedDocument, range: NSRange?) -> some View {
        let askID = ask.id
        // Only comments whose passage reaches into this chapter, at their
        // place in the slice.
        let placed: [(comment: OwnerAskMarginComment, local: NSRange)] = range.map { range in
            comments.compactMap { item in
                guard let place = asks.reviewDocuments.range(of: item.anchor, askID: askID),
                      let local = SpecReviewChapterText.highlight(place, chapter: range) else { return nil }
                return (OwnerAskMarginComment(id: item.id, draftID: item.draftID, anchor: item.anchor, body: item.body, placed: true),
                        local)
            }
        } ?? []
        let ranges = placed.map(\.local)
        let text = DocumentAttributedString.make(doc, highlights: [:], activeThreadID: nil, typography: ReviewTypography.style,
                                                 clickableLinks: true)
        let marginWidth = OwnerAskMarginLayout.width(total: width, comments: placed.count)
        let textWidth = max(width - marginWidth, 0)
        let inset = ReviewTypography.horizontalInset(forWidth: textWidth)
        let height = measured?.width == textWidth ? measured?.height : nil
        return HStack(spacing: 0) {
            CommentableDocumentText(
                text: text,
                contentID: "spec-review-chapter/\(askID)/\(chapter.key)/\(range.map { "\($0.location)" } ?? "own")",
                selection: $selection,
                composerText: $composerText,
                horizontalInset: inset,
                trackedRanges: ranges,
                trackedRects: $rects,
                textExtent: $extent,
                highlightRanges: ranges,
                onComment: commentHandler(range),
                onOpenLink: { openURL($0) },
                onClick: { location in
                    // A click on a highlight picks its comment.
                    guard let index = ranges.firstIndex(where: { NSLocationInRange(location, $0) }) else { return }
                    activeComment = placed[index].comment.id
                }
            )
            .frame(width: textWidth)
            if marginWidth > 0 {
                OwnerAskMarginComments(
                    comments: placed.map(\.comment),
                    rects: ranges.map { rects[$0] },
                    textExtent: extent,
                    active: $activeComment,
                    setBody: setBody,
                    remove: remove
                )
                .frame(width: marginWidth)
            }
        }
        .frame(maxWidth: .infinity)
        // The whole chapter, laid out at its height: the step scrolls, not the text.
        .frame(height: height ?? Self.unmeasuredHeight)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
        .clipShape(RoundedRectangle(cornerRadius: Radius.row))
        .onGeometryChange(for: CGFloat.self, of: { $0.size.width }, action: { width = $0 })
        .onChange(of: MeasureKey(width: textWidth, inset: inset, text: ObjectIdentifier(text)), initial: true) { _, key in
            guard key.width > 0 else { return }
            measured = (key.width, Self.height(of: text, width: key.width, inset: key.inset))
        }
    }

    /// Commenting, while the ask takes comments and the chapter is placed in
    /// the full render; the new comment becomes the active one.
    private func commentHandler(_ range: NSRange?) -> ((String, NSRange) async -> Bool)? {
        guard editable, let range else { return nil }
        let askID = ask.id
        return { body, selection in
            guard let full = asks.reviewDocuments.rendered[askID],
                  Self.addComment(body, selection: selection, chapter: range, full: full, askID: askID, asks: asks) else { return false }
            activeComment = asks.drafts.askDraft(for: askID).comments.last?.id.uuidString
            return true
        }
    }

    private struct MeasureKey: Equatable {
        let width: CGFloat
        let inset: CGFloat
        let text: ObjectIdentifier
    }

    /// The text's height in a `DocumentTextView` `width` wide with
    /// `inset` on each side: laid out off screen on the same TextKit 1
    /// stack, plus the view's vertical insets.
    private static func height(of text: NSAttributedString, width: CGFloat, inset: CGFloat) -> CGFloat {
        let scroll = DocumentTextView.makeScrollView(horizontalInset: inset)
        guard let textView = scroll.documentView as? NSTextView, let layout = textView.layoutManager,
              let container = textView.textContainer else { return unmeasuredHeight }
        textView.frame.size.width = width
        container.containerSize = NSSize(width: max(width - inset * 2, 1), height: .greatestFiniteMagnitude)
        textView.textStorage?.setAttributedString(text)
        layout.ensureLayout(for: container)
        return ceil(layout.usedRect(for: container).height + textView.textContainerInset.height * 2)
    }

    /// The excerpt without its heading line: the heading is the pane's title.
    private static func body(of excerpt: Substring) -> Substring {
        guard excerpt.hasPrefix("#") else { return excerpt }
        return excerpt.firstIndex(of: "\n").map { excerpt[$0...] } ?? ""
    }

    /// Saves a comment on `selection` of a chapter's slice into the ask's
    /// draft, anchored on the full render as **Read the spec** anchors it.
    @discardableResult
    static func addComment(
        _ body: String,
        selection: NSRange,
        chapter range: NSRange,
        full: RenderedDocument,
        askID: Int64,
        asks: OwnerAsksViewModel
    ) -> Bool {
        guard let anchor = SpecReviewChapterText.anchor(selection: selection, chapter: range, in: full) else { return false }
        let comment = OwnerAskCommentDraft(anchor: anchor, body: body)
        guard asks.editDraft(askID, { $0.comments.append(comment) }) else { return false }
        let place = NSRange(location: selection.location + range.location, length: selection.length)
        asks.reviewDocuments.remember(anchor, at: place, askID: askID)
        return true
    }

    private func setBody(_ id: UUID, _ body: String) {
        asks.editDraft(ask.id) { draft in
            guard let index = draft.comments.firstIndex(where: { $0.id == id }) else { return }
            draft.comments[index].body = body
        }
    }

    private func remove(_ id: UUID) {
        asks.editDraft(ask.id) { $0.comments.removeAll { $0.id == id } }
    }
}
