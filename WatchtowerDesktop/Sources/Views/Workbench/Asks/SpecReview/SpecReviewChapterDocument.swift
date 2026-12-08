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
    /// The text view's own laid-out height (`DocumentTextView.fittedHeight`).
    @State private var fitted: CGFloat?

    static let commentHint = "Select text to comment"
    static let noText = "No text in this section"
    static let rendering = "Rendering the chapter…"
    /// The text box before its height is known: the loading box's.
    private static let unmeasuredHeight = ListLayout.textColumn / 2
    /// The box a text past `SpecReviewChapterText.fitLimit` scrolls in.
    private static let scrollingHeight = ListLayout.textColumn * 3

    /// Comments are added only while the ask is open and unanswered.
    static func isEditable(_ ask: OwnerAsk) -> Bool {
        ask.answer == nil && ask.status == .open
    }

    /// The hint under the fold: whenever the ask takes comments and the
    /// chapter has words, before the render too; hidden once the chapter is
    /// known to be empty or unplaced (no Comment there).
    static func showsHint(editable: Bool, words: Int, pane: SpecReviewChapterText.PaneState?) -> Bool {
        guard editable, words > 0 else { return false }
        return pane != .empty && pane != .unplaced
    }

    private var editable: Bool { Self.isEditable(ask) && !asks.isAnswering(ask.id) }

    var body: some View {
        let content = asks.reviewDocuments.chapterContent(askID: ask.id, chapter: chapter, range: range)
        let words = content.words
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
            if Self.showsHint(editable: editable, words: words, pane: content.pane) {
                Label(Self.commentHint, systemImage: "text.bubble")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .padding(.leading, IconSize.chevron + Spacing.compact)
            }
            if expanded {
                pane(content.pane ?? .loading)
            }
        }
        .task(id: ask.id) { await asks.reviewDocuments.renderSnapshot(ask) }
    }

    @ViewBuilder
    private func pane(_ state: SpecReviewChapterText.PaneState) -> some View {
        switch state {
        case .folded:
            EmptyView()
        case .loading:
            renderingBox
        case .empty:
            VStack(alignment: .leading, spacing: Spacing.small) {
                noTextBox
                // Comments on a heading-only chapter (its title) stay with it.
                ForEach(emptyChapterComments, id: \.id) { emptyChapterComment($0) }
            }
        case .unplaced:
            // Its own excerpt, rendered off the main actor once opened.
            if let own = asks.reviewDocuments.excerptRender(askID: ask.id, chapter: chapter) {
                if own.text.allSatisfy(\.isWhitespace) {
                    noTextBox
                } else {
                    document(own, range: nil)
                }
            } else {
                renderingBox
                    .task(id: chapter.key) { await asks.reviewDocuments.renderExcerpt(askID: ask.id, chapter: chapter) }
            }
        case let .text(slice, range):
            document(slice, range: range)
        }
    }

    private var renderingBox: some View {
        HStack(spacing: Spacing.compact) {
            ProgressView().controlSize(.small)
            Text(Self.rendering).font(.caption).foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, minHeight: Self.unmeasuredHeight)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }

    private var noTextBox: some View {
        Text(Self.noText)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Spacing.medium)
            .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }

    /// The comments of a chapter with no text under its heading: those
    /// reaching into its range (`SpecReviewChapterText.belongs`).
    private var emptyChapterComments: [(anchor: CommentAnchor, body: String, id: String, draftID: UUID?)] {
        guard let range else { return [] }
        return comments.filter { item in
            asks.reviewDocuments.range(of: item.anchor, askID: ask.id).map { SpecReviewChapterText.belongs($0, to: range) } ?? false
        }
    }

    private func emptyChapterComment(_ item: (anchor: CommentAnchor, body: String, id: String, draftID: UUID?)) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(item.anchor.quote).font(.caption).foregroundStyle(.secondary).lineLimit(2)
            if let draftID = item.draftID {
                CommentTextEditor(text: Binding(get: { item.body }, set: { setBody(draftID, $0) }), placeholder: "Comment",
                                  minHeight: CommentTextEditor.formMinHeight, maxHeight: CommentTextEditor.formMaxHeight,
                                  leavesOnSubmit: true)
                HStack {
                    Spacer()
                    Button("Remove") { remove(draftID) }
                        .buttonStyle(.kitQuiet)
                        .controlSize(.small)
                }
            } else {
                Text(item.body).font(.callout).fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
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

    /// `doc` is the shown part of the chapter: the full render at `range`
    /// (the chapter without its heading line); with no range it is the
    /// excerpt's own render, read-only, without comments.
    private func document(_ doc: RenderedDocument, range: NSRange?) -> some View {
        let askID = ask.id
        // Comments reaching into the whole chapter — its heading included —
        // at their place in the shown slice.
        let placed: [(comment: OwnerAskMarginComment, place: SpecReviewChapterText.MarginPlace)]
        if let range, let chapterRange = self.range {
            placed = comments.compactMap { item in
                guard let place = asks.reviewDocuments.range(of: item.anchor, askID: askID),
                      let margin = SpecReviewChapterText.marginPlace(place, chapter: chapterRange, shown: range) else { return nil }
                return (OwnerAskMarginComment(id: item.id, draftID: item.draftID, anchor: item.anchor, body: item.body, placed: true),
                        margin)
            }
        } else {
            placed = []
        }
        let ranges = placed.map(\.place.track)
        let tinted = placed.compactMap(\.place.highlight)
        let text = DocumentAttributedString.make(doc, highlights: [:], activeThreadID: nil, typography: ReviewTypography.style,
                                                 clickableLinks: true)
        let marginWidth = OwnerAskMarginLayout.width(total: width, comments: placed.count)
        let textWidth = max(width - marginWidth, 0)
        let inset = ReviewTypography.horizontalInset(forWidth: textWidth)
        let documents = asks.reviewDocuments
        let key = chapter.key
        let fits = SpecReviewChapterText.fitsPage(doc)
        let height = fits ? fitted ?? documents.chapterHeight(askID: askID, key: key, range: range, width: textWidth) : Self.scrollingHeight
        let fittedHeight = Binding<CGFloat?>(
            get: { fitted },
            set: { value in
                fitted = value
                if let value { documents.setChapterHeight(value, askID: askID, key: key, range: range, width: textWidth) }
            }
        )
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
                highlightRanges: tinted,
                fitsContent: fits,
                fittedHeight: fits ? fittedHeight : nil,
                onComment: commentHandler(range),
                onOpenLink: { openURL($0) },
                onClick: { location in
                    // A click on a highlight picks its comment.
                    guard let index = placed.firstIndex(where: { $0.place.highlight.map { NSLocationInRange(location, $0) } ?? false })
                    else { return }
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
        // A chapter-sized text at the height its text view laid it out at
        // (the step scrolls, not the text); a huge one scrolls in a fixed box.
        .frame(height: height ?? Self.unmeasuredHeight)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
        .clipShape(RoundedRectangle(cornerRadius: Radius.row))
        .onGeometryChange(for: CGFloat.self, of: { $0.size.width }, action: { width = $0 })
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
