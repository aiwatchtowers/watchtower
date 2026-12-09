import SwiftUI
import WatchtowerCore

/// Spec review, step 2 (spec §7): the document's chapters on the left —
/// heading, a badge per kind of finding, ✓ once Viewed — and the current
/// chapter on the right: its text folded, the finding cards, the
/// chapter's checklist, then **Viewed**. A chapter without findings is
/// marked Viewed from its row in one click. A finished author loop shows
/// the chapters to read only: no marks, no Viewed.
struct SpecReviewChaptersView: View {
    let model: SpecReviewModel

    var body: some View {
        let chapters = model.chapters
        HSplitView {
            list(chapters)
                .frame(minWidth: PaneWidth.sideListMin, idealWidth: PaneWidth.sideListIdeal, maxWidth: PaneWidth.sideListIdeal)
            detail(chapters.first { $0.key == model.chapterKey } ?? chapters.first)
                .frame(minWidth: PaneWidth.detailMin, maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func list(_ chapters: [SpecReviewChapterVM]) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                if chapters.isEmpty {
                    Text("No chapters").foregroundStyle(.secondary).padding(Spacing.regular)
                }
                ForEach(chapters) { row($0) }
            }
            .padding(Spacing.compact)
        }
    }

    private func row(_ chapter: SpecReviewChapterVM) -> some View {
        let current = chapter.key == model.chapterKey
        let empty = chapter.findings.isEmpty && chapter.checks.isEmpty
        return HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Image(systemName: chapter.viewed ? "checkmark.circle.fill" : empty ? "checkmark" : "circle")
                .foregroundStyle(chapter.viewed ? Tone.success : Color.secondary)
                .accessibilityLabel(chapter.viewed ? "Viewed" : empty ? "No findings" : "Not viewed")
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(chapter.heading.isEmpty ? "Untitled" : chapter.heading)
                    .font(.callout)
                    .fontWeight(current ? .semibold : .regular)
                    .lineLimit(2)
                let badges = SpecReviewPresentation.chapterBadges(chapter)
                if !badges.isEmpty {
                    HStack(spacing: Spacing.small) {
                        ForEach(badges, id: \.badge) { Chip(text: "\($0.count) \($0.badge.title)", color: $0.badge.tint.color) }
                    }
                }
            }
            Spacer(minLength: Spacing.small)
            if empty, !chapter.viewed, !model.isLoop {
                Button("Viewed") { Task { await model.mark(chapter.key, .viewed) } }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .help("Nothing found here: mark it Viewed")
            }
        }
        .kitRow(isSelected: current)
        .contentShape(Rectangle())
        .onTapGesture { model.chapterKey = chapter.key }
        .accessibilityAddTraits(.isButton)
    }

    /// Each chapter's range of the ask's full render, taken once per
    /// rendered ask; empty until the render is done.
    private var chapterRanges: [String: NSRange] {
        guard let chapters = model.row?.result?.chapters else { return [:] }
        let level = SpecReviewChapterText.chapterLevel(docType: model.ask.docType)
        return model.asks.reviewDocuments.chapterRanges(chapters, askID: model.ask.id, level: level) ?? [:]
    }

    @ViewBuilder
    private func detail(_ chapter: SpecReviewChapterVM?) -> some View {
        if let chapter {
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.medium) {
                    let heading = Text(chapter.heading.isEmpty ? "Untitled" : chapter.heading).font(.headline)
                    // Other holds findings outside every chapter: no text,
                    // no heading in the document, so no Discuss.
                    if chapter.key == SpecReviewChapterVM.otherKey {
                        heading
                    } else {
                        SpecReviewPartDiscussHeader(
                            key: chapter.threadKey,
                            placeholder: "Ask about this chapter",
                            help: "Ask the assistant about this chapter's text"
                        ) { heading }
                        SpecReviewChapterDocument(asks: model.asks, ask: model.ask, chapter: chapter, range: chapterRanges[chapter.key])
                    }
                    if chapter.findings.isEmpty {
                        Text("The reviewer found nothing to raise in this chapter.")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                    }
                    ForEach(chapter.findings, id: \.key) { SpecReviewFindingCard(model: model, finding: $0) }
                    if !chapter.checks.isEmpty {
                        SectionHeader(title: "Checklist", systemImage: "checklist", count: chapter.checks.count)
                            .padding(.top, Spacing.small)
                        ForEach(SpecReviewPresentation.sortedBySeverity(chapter.checks, \.severity), id: \.key) {
                            SpecReviewCheckCard(model: model, check: $0)
                        }
                    }
                    if !model.isLoop {
                        HStack {
                            viewedButton(chapter)
                            Spacer()
                        }
                        .padding(.top, Spacing.small)
                    }
                    SpecReviewNextStepButton(model: model)
                }
                .padding(Spacing.large)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            // A re-run can give the same key to other text (chapters shift):
            // the pane's state (scroll, fitted height, drafts) starts over.
            .id(SpecReviewChapterText.paneIdentity(key: chapter.key, start: chapter.start, end: chapter.end))
        } else {
            Text("No chapters").foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func viewedButton(_ chapter: SpecReviewChapterVM) -> some View {
        Button {
            Task {
                if chapter.viewed { await model.unmark(chapter.key) } else { await model.mark(chapter.key, .viewed) }
            }
        } label: {
            Label("Viewed", systemImage: chapter.viewed ? "checkmark.circle.fill" : "circle")
        }
        .buttonStyle(.kitSecondary)
        .controlSize(.small)
        .help(chapter.viewed ? "Viewed — click to unmark" : "Mark this chapter Viewed")
    }
}

/// One lens question: the answer, the reviewer's note, and the buttons its
/// kind offers (spec 2026-11-08 §2) — a concern's are a finding's, an
/// answered check's **Discuss** and **Checked**; one the reviewer found not
/// applicable has none.
struct SpecReviewCheckCard: View {
    let model: SpecReviewModel
    let check: SpecReviewResult.Check
    @State private var thread = SpecReviewThreadVisibility.auto
    @Environment(\.specReviewThreads) private var threads

    var body: some View {
        let badge = SpecReviewPresentation.checkBadge(answer: check.answer)
        VStack(alignment: .leading, spacing: Spacing.small) {
            FlowLayout(spacing: Spacing.small) { SpecReviewChips(severity: check.severity, kind: badge) }
            Text(check.question).font(.callout).fixedSize(horizontal: false, vertical: true)
            if !check.note.isEmpty {
                Text(check.note).font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            // A finished loop marks its concerns only (Fix and Discuss).
            if let kind = SpecReviewPresentation.checkCardKind(answer: check.answer), !model.isLoop || kind == .actionable {
                SpecReviewMarkControls(
                    model: model,
                    key: check.key,
                    kind: kind,
                    commentOnly: model.isLoop,
                    onDiscuss: threads == nil ? nil : { thread = .discussed }
                )
                SpecReviewCardThreadSection(key: check.key, visibility: $thread, placeholder: "Ask about this check")
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }
}
