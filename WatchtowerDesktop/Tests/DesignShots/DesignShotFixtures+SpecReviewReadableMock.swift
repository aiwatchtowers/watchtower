import AppKit
import ChatUI
import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// The readable spec review screen (board #2685), design only: the chapter
/// text rendered as Markdown with comments where the owner reads, finding
/// cards that state a finding once, step names that say where they go, and
/// Discuss on a chapter and on the whole document. Static sample data; only
/// views that draw static data (chips, the Discuss thread) come from the app,
/// and no production view or model is changed.
struct SpecReviewReadableMock {
    enum Screen: Equatable {
        /// Read by chapter: the chapter's text open, rendered, over its card.
        case chapterRendered
        /// A saved margin comment on a passage, and a fresh selection
        /// offering Comment.
        case chapterComment
        /// The chapter's text opened while the renderer still works.
        case chapterRendering
        /// A chapter with no text under its heading.
        case chapterEmpty
        /// The short cards in a narrow detail pane.
        case cards
        /// The same chapter in a finished loop: Fix and Discuss only, As
        /// agreed without Fix, "Back to Answer →".
        case cardsLoop
        /// The plain flow's step picker on Summary, "Next: Read by chapter →".
        case stepsPlain
        /// The loop's step picker on Answer, the first step of a loop.
        case stepsLoop
        /// Discuss on a chapter: its thread under the heading.
        case chapterThread
        /// Discuss the document on Summary.
        case documentThread
        /// The synthetic Other chapter (findings outside any chapter): its
        /// cards and no Section text.
        case other
    }

    enum Step: Hashable { case summary, chapters, answer }

    var screen: Screen

    var isLoop: Bool { screen == .cardsLoop || screen == .stepsLoop }

    var step: Step {
        switch screen {
        case .stepsPlain, .documentThread: .summary
        case .stepsLoop: .answer
        default: .chapters
        }
    }

    // MARK: - Copy

    static let docName = "acme-export-button.md"
    static let commentHint = "Select text to comment"
    static let noText = "No text in this section"
    static let rendering = "Rendering the chapter…"
    static let chapterPlaceholder = "Ask about this chapter"
    static let documentPlaceholder = "Ask about the document"
    static let discussDocument = "Discuss the document"

    /// The picker's segments in the flow's order (spec §3).
    static func steps(loop: Bool) -> [(step: Step, title: String)] {
        loop
            ? [(.answer, "1 Answer"), (.summary, "2 Summary"), (.chapters, "3 Read by chapter")]
            : [(.summary, "1 Summary"), (.chapters, "2 Read by chapter"), (.answer, "3 Answer")]
    }

    /// The bottom button of a step; nil where the flow ends.
    static func next(_ step: Step, loop: Bool) -> String? {
        switch (step, loop) {
        case (.summary, _): "Next: Read by chapter →"
        case (.chapters, false): "Next: Answer →"
        case (.chapters, true): "Back to Answer →"
        case (.answer, _): nil
        }
    }

    // MARK: - Sample document

    struct Chapter {
        let heading: String
        var viewed = false
        /// Badge counts, as the chapter row shows them.
        var badges: [(title: String, tint: Color)] = []
    }

    static let chapters: [Chapter] = [
        Chapter(heading: "Intro", viewed: true),
        Chapter(heading: "Goal", viewed: true),
        Chapter(heading: "Decisions", viewed: true),
        Chapter(heading: exportHeading, badges: [("1 Minor", Tone.status("gray")), ("1 Decided alone", Tone.status("gray"))]),
        Chapter(heading: fileHeading, badges: [
            ("1 Major", Tone.warning), ("1 Differs", Tone.status("gray")), ("2 As agreed", Tone.success)
        ]),
        Chapter(heading: "3. Out of scope"),
        // The synthetic chapter for findings outside any chapter.
        Chapter(heading: otherHeading, badges: [("1 Missing", Tone.status("gray")), ("1 Blind spot", Tone.status("gray"))])
    ]

    static let exportHeading = "1. The export button"
    static let fileHeading = "2. The file"
    static let otherHeading = "Other"

    /// The chapter text as Markdown, block by block.
    enum Block {
        case heading(String)
        case paragraph(String)
        case bullets([String])
    }

    /// Chapter 1's text, open on the chapter shots.
    static let exportChapter: [Block] = [
        .heading("1.1 Where it sits"),
        .paragraph("**Target:** the toolbar of the **Orders** list. The button reads `Export` and opens the save panel; "
            + "the owner picks the folder."),
        .bullets([
            "The button is greyed out while the list is empty.",
            "`⌘E` runs it too, from anywhere in the Orders window.",
            "It exports the orders the list shows, filters applied."
        ]),
        .heading("1.2 While it runs"),
        .paragraph("A large list shows a progress bar in the toolbar; **Cancel** stops it and removes the partial file.")
    ]

    /// Chapter 2's text, folded on the card shots: the anchors of its
    /// findings are in it.
    static let fileChapter: [Block] = [
        .heading("2.1 The format"),
        .bullets([
            "The file is **CSV**, one row per order.",
            "Its name is `orders-<date>.csv`, the date of the export.",
            "Nothing is sent to `example.com`: the file stays on the Mac."
        ]),
        .paragraph("Columns follow the list's order; hidden columns are left out.")
    ]

    /// The fold label's word count.
    static func words(_ blocks: [Block]) -> Int {
        blocks.reduce(0) { count, block in
            let text = switch block {
            case let .heading(text), let .paragraph(text): text
            case let .bullets(items): items.joined(separator: " ")
            }
            return count + text.split(whereSeparator: \.isWhitespace).count
        }
    }

    static let commentedPassage = "the owner picks the folder"
    static let selectedPassage = "removes the partial file"
    static let comment = "Which folder by default: Downloads, or the last one used?"

    // MARK: - Sample findings

    struct Quote {
        let label: String
        let text: String
    }

    struct Finding {
        let severity: (title: String, tint: Color)?
        let kind: String
        let title: String
        var quotes: [Quote] = []
        /// The reviewer's note, shown only when it says more than an id.
        var note: String?
        var evidence: String?
        var buttons: [String] = []
    }

    /// A Differs card: the decision's words and the document's, both kept
    /// (that is the point of the card); its note was only "D4.", so it
    /// became the label "Decisions · D4".
    static let differs = Finding(
        severity: ("Minor", Tone.status("gray")),
        kind: "Differs",
        title: "The export writes CSV only; the decision allows XLSX too",
        quotes: [
            Quote(label: "Decisions · D4", text: "Export writes CSV and XLSX; the owner picks the format in the save panel."),
            Quote(label: "The document says · \(fileHeading)", text: "The file is **CSV**, one row per order.")
        ],
        buttons: ["Fix", "Skip", "Discuss", "Not useful"]
    )

    /// Chapter 1's own finding: its quote is in chapter 1's text.
    static let decidedAlone = Finding(
        severity: ("Minor", Tone.status("gray")),
        kind: "Decided alone",
        title: "The ⌘E shortcut was added without a decision",
        quotes: [
            Quote(label: "The document says · \(exportHeading)", text: "`⌘E` runs it too, from anywhere in the Orders window.")
        ],
        note: "The decisions name only the toolbar button. ⌘E already edits an order in the detail pane, so the two clash there.",
        buttons: ["Fix", "Skip", "Discuss", "Not useful"]
    )

    /// Other: a decision no chapter covers, and a gap in no chapter.
    static let missing = Finding(
        severity: ("Minor", Tone.status("gray")),
        kind: "Missing",
        title: "Decision D5, a sound when a long export ends, is in no chapter",
        quotes: [Quote(label: "Decisions · D5", text: "A short sound when an export of more than a minute finishes.")],
        buttons: ["Fix", "Skip", "Discuss", "Not useful"]
    )
    static let otherBlindSpot = Finding(
        severity: ("Major", Tone.warning),
        kind: "Blind spot",
        title: "The document never says who may export: every user, or admins only",
        note: "Orders hold customer addresses; an export by any user takes them off the app with no trace.",
        buttons: ["Fix", "Skip", "Discuss", "Not useful"]
    )

    /// The owner's screenshot case: a long Russian title in a narrow pane.
    static let blindSpot = Finding(
        severity: ("Major", Tone.warning),
        kind: "Blind spot",
        title: "Имя файла строится из локальной даты, и при часовом поясе UTC−5 заказы последнего часа "
            + "попадут в завтрашний файл",
        quotes: [
            Quote(label: "The document says · \(fileHeading)", text: "Its name is `orders-<date>.csv`, the date of the export.")
        ],
        note: "Дата в имени берётся из часов Mac, а заказы хранятся в UTC. Брать дату в UTC, как уже делает "
            + "`OrdersQuery`, и добавить на это тест.",
        evidence: "Sources/Orders/OrdersExport.swift:42",
        buttons: ["Fix", "Skip", "Discuss", "Not useful"]
    )

    struct Agreed {
        let title: String
        let quote: Quote
    }

    static let agreedFolded = Agreed(
        title: "One row per order, no totals row",
        quote: Quote(label: "Decisions · D3", text: "One row per order; totals stay in the app.")
    )
    static let agreedOpen = Agreed(
        title: "Nothing leaves the Mac: no upload to example.com",
        quote: Quote(label: "Decisions · D6", text: "The export stays local; nothing is uploaded.")
    )

    // MARK: - Sample summary and answer

    static let brief = "An **Export** button on the Orders list of the acme app writes the shown orders to a file "
        + "on the Mac, for the owner's bookkeeping; nothing is uploaded."
    static let theses: [(group: String, icon: String, items: [String])] = [
        ("Goal", "target", ["Orders leave the app as a file in two clicks"]),
        ("Decisions", "checkmark.seal", ["CSV and XLSX, picked in the save panel", "The file stays on the Mac"]),
        ("Risk", "exclamationmark.triangle", ["A large list blocks the window while it writes"])
    ]

    static let ownerQuestion = "Where does the save panel open the first time: Downloads, or the last folder?"
    static let chapterReply = "The chapter does not say. **1.1** says the button opens the save panel and the owner "
        + "picks the folder, nothing about where the panel starts. macOS opens it in the folder the app used last, "
        + "and in Documents the very first time; if you expect Downloads, the chapter should say so."
    static let documentQuestion = "Does the document cover what happens when the disk is full?"
    static let documentReply = "No. **2. The file** says what is written and where, and **1.2 While it runs** "
        + "covers Cancel, but no chapter says what the owner sees when the write fails. I propose it as a finding."
    static let documentProposal = SpecReviewProposedFinding(
        kind: "blind_spot", severity: .major, title: "No chapter says what the owner sees when the disk is full",
        text: "The write can fail half-way; nothing says whether the partial file is removed or what the error reads.",
        quote: .init(source: "thread", text: "what happens when the disk is full"),
        anchor: nil
    )
}

@MainActor
enum SpecReviewReadableMockShotFixtures {
    static let shots: [DesignShot] = [
        shot("chapter-rendered", .chapterRendered),
        shot("chapter-comment", .chapterComment),
        shot("chapter-rendering", .chapterRendering, height: 560),
        shot("chapter-empty", .chapterEmpty, height: 560),
        shot("cards", .cards, width: 720, height: 1040),
        shot("cards-loop", .cardsLoop, height: 860),
        shot("steps-plain", .stepsPlain),
        shot("steps-loop", .stepsLoop, height: 600),
        shot("chapter-thread", .chapterThread, height: 760),
        shot("document-thread", .documentThread, height: 860),
        shot("other", .other)
    ]

    private static func shot(
        _ name: String,
        _ screen: SpecReviewReadableMock.Screen,
        width: CGFloat = 900,
        height: CGFloat = 700
    ) -> DesignShot {
        DesignShot(name: "spec-review-readable-\(name)", size: NSSize(width: width, height: height)) {
            AnyView(SpecReviewReadableMockShot(mock: SpecReviewReadableMock(screen: screen)))
        }
    }
}

/// The review drawer: its header, the step picker on both flows, then the
/// step.
@MainActor
struct SpecReviewReadableMockShot: View {
    typealias Mock = SpecReviewReadableMock
    let mock: Mock

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
            picker
                .padding(.horizontal, Spacing.medium)
                .padding(.bottom, Spacing.regular)
            Divider()
            switch mock.step {
            case .summary: summary
            case .chapters: chapters
            case .answer: answer
            }
        }
        .font(.callout)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .detailBackground()
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Spec review · \(Mock.docName)").font(.headline).lineLimit(1).truncationMode(.middle)
                Text(mock.isLoop ? "Round 2 · the author answered" : "Reviewer finished")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .layoutPriority(-1)
            Spacer(minLength: Spacing.regular)
            if !mock.isLoop {
                Button("Re-run reviewer") {}.buttonStyle(.kitQuiet).controlSize(.small).fixedSize()
            }
            Button("Read the spec") {}.buttonStyle(.kitSecondary).controlSize(.small).fixedSize()
        }
    }

    private var picker: some View {
        HStack(spacing: Spacing.cozy) {
            KitSegmentedPicker(
                title: "Step",
                selection: .constant(mock.step),
                segments: Mock.steps(loop: mock.isLoop).map { KitSegment(value: $0.step, title: $0.title) }
            )
            Text(mock.isLoop ? "1 dispute · 2 fixed" : "3/6 chapters viewed · 4 not marked")
                .font(.caption.monospacedDigit())
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
    }

    private func nextButton(_ step: Mock.Step) -> some View {
        HStack {
            Spacer()
            if let title = Mock.next(step, loop: mock.isLoop) {
                Button(title) {}.buttonStyle(.kitSecondary).controlSize(.small)
            }
        }
    }

    // MARK: - Summary

    private var summary: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                HStack(alignment: .firstTextBaseline) {
                    SectionHeader(title: "In short", systemImage: "text.alignleft")
                    Spacer(minLength: Spacing.regular)
                    Button {} label: {
                        Label(Mock.discussDocument, systemImage: "bubble.left.and.bubble.right")
                    }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .help("Ask the assistant about the whole document")
                }
                if mock.screen == .documentThread {
                    thread(question: Mock.documentQuestion, reply: Mock.documentReply,
                           proposal: Mock.documentProposal, placeholder: Mock.documentPlaceholder)
                }
                Text(MarkdownView.inlineLabel(Mock.brief)).fixedSize(horizontal: false, vertical: true)
                ForEach(Mock.theses, id: \.group) { group in
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        Label(group.group, systemImage: group.icon)
                            .font(.caption.weight(.semibold))
                            .foregroundStyle(.secondary)
                        ForEach(group.items, id: \.self) { item in
                            HStack(spacing: Spacing.compact) {
                                Image(systemName: "chevron.right").font(.caption2).foregroundStyle(.tertiary)
                                Text(item)
                            }
                            .padding(.vertical, Spacing.tight)
                        }
                    }
                }
                nextButton(.summary).padding(.top, Spacing.small)
            }
            .padding(Spacing.large)
            .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    // MARK: - Answer (the loop's first step)

    private var answer: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                SectionHeader(title: "Disputes", systemImage: "arrow.left.arrow.right", count: 1)
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    HStack(spacing: Spacing.small) {
                        Chip(text: "Major", color: Tone.warning)
                        Chip(text: "Blind spot · disputed", color: Tone.status("gray"))
                    }
                    Text("The file name uses the local date; orders are stored in UTC")
                        .font(.callout.weight(.semibold))
                    SpecReviewQuote(label: "Author", quote: "The local date is what the owner expects to see in Finder.",
                                    quoted: false)
                    FlowLayout(spacing: Spacing.regular) {
                        Button("Reviewer is right") {}.buttonStyle(.kitSecondary)
                        Button("Author is right") {}.buttonStyle(.kitSecondary)
                        Button("Discuss") {}.buttonStyle(.kitSecondary)
                    }
                    .controlSize(.small)
                }
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity, alignment: .leading)
                .card()
                SectionHeader(title: "What you marked", systemImage: "checklist", count: 3)
                VStack(alignment: .leading, spacing: Spacing.small) {
                    markedRow("wrench.and.screwdriver.fill", "Fix", "The export writes CSV only; the decision allows XLSX too")
                    markedRow("text.bubble.fill", "Comment", Mock.comment)
                    markedRow("checkmark.circle.fill", "Fixed by the author", "Cancel removes the partial file")
                }
                Text("A note for the author (optional)")
                    .foregroundStyle(.tertiary)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(Spacing.regular)
                    .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.control))
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    Button("Request changes") {}.buttonStyle(.kitSecondary)
                    Button("Approve") {}.buttonStyle(.kitPrimary)
                }
                .controlSize(.small)
            }
            .padding(Spacing.large)
            .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func markedRow(_ icon: String, _ mark: String, _ text: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Image(systemName: icon).foregroundStyle(.secondary)
            Text(mark).font(.caption.weight(.semibold))
            Text(text).lineLimit(1)
        }
    }

    // MARK: - Read by chapter

    private var currentHeading: String {
        switch mock.screen {
        case .chapterEmpty: Mock.chapters[5].heading
        case .cards, .cardsLoop: Mock.fileHeading
        case .other: Mock.otherHeading
        default: Mock.exportHeading
        }
    }

    private var chapters: some View {
        HStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    ForEach(Mock.chapters, id: \.heading) { chapterRow($0) }
                }
                .padding(Spacing.compact)
            }
            .frame(width: PaneWidth.sideListIdeal)
            Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline)
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.medium) {
                    chapterHead
                    if mock.screen == .chapterThread {
                        thread(question: Mock.ownerQuestion, reply: Mock.chapterReply,
                               placeholder: Mock.chapterPlaceholder)
                    }
                    // Other is no part of the document: no text to fold.
                    if mock.screen != .other { chapterText }
                    chapterFindings
                    if !mock.isLoop {
                        Button {} label: { Label("Viewed", systemImage: "circle") }
                            .buttonStyle(.kitSecondary)
                            .controlSize(.small)
                            .padding(.top, Spacing.small)
                    }
                    nextButton(.chapters)
                }
                .padding(Spacing.large)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private func chapterRow(_ chapter: Mock.Chapter) -> some View {
        let current = chapter.heading == currentHeading
        return HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Image(systemName: chapter.viewed ? "checkmark.circle.fill" : "circle")
                .foregroundStyle(chapter.viewed ? Tone.success : Color.secondary)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(chapter.heading).fontWeight(current ? .semibold : .regular).lineLimit(2)
                if !chapter.badges.isEmpty {
                    FlowLayout(spacing: Spacing.small) {
                        ForEach(chapter.badges, id: \.title) { Chip(text: $0.title, color: $0.tint) }
                    }
                }
            }
            Spacer(minLength: 0)
        }
        .kitRow(isSelected: current)
    }

    /// The heading with its own Discuss (spec §4). Other has no heading in
    /// the document, so no chapter thread: its cards keep their own Discuss.
    private var chapterHead: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(currentHeading).font(.headline)
                if mock.screen == .other {
                    Text("Findings that belong to no chapter").font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Spacing.regular)
            if mock.screen != .other {
                Button {} label: { Label("Discuss", systemImage: "bubble.left.and.bubble.right") }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .help("Ask the assistant about this chapter")
            }
        }
    }

    /// The fold: the heading and a word count, never a raw line; the hint
    /// under it while the chapter has text.
    private var chapterText: some View {
        let open = mock.screen != .cards && mock.screen != .cardsLoop && mock.screen != .chapterThread
        let empty = mock.screen == .chapterEmpty
        return VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.compact) {
                Image(systemName: open ? "chevron.down" : "chevron.right")
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: IconSize.chevron)
                Text(empty ? "Section text" : "Section text · \(Mock.words(chapterBlocks)) words")
                    .font(.caption.weight(.medium))
                    .foregroundStyle(.secondary)
            }
            // A loop's round-2 ask is open too: comments are still taken.
            if !empty {
                Label(Mock.commentHint, systemImage: "text.bubble")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .padding(.leading, IconSize.chevron + Spacing.compact)
            }
            if open {
                switch mock.screen {
                case .chapterRendering:
                    HStack(spacing: Spacing.compact) {
                        ProgressView().controlSize(.small)
                        Text(Mock.rendering).font(.caption).foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, minHeight: ListLayout.textColumn / 2)
                    .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
                case .chapterEmpty:
                    Text(Mock.noText)
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Spacing.medium)
                        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
                case .chapterComment:
                    HStack(alignment: .top, spacing: 0) {
                        renderedChapter(comments: true)
                        marginComment
                    }
                    .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
                default:
                    renderedChapter(comments: false)
                        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
                }
            }
        }
    }

    private var chapterBlocks: [Mock.Block] {
        currentHeading == Mock.fileHeading ? Mock.fileChapter : Mock.exportChapter
    }

    // MARK: - The rendered chapter

    private func renderedChapter(comments: Bool) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            ForEach(Array(Mock.exportChapter.enumerated()), id: \.offset) { _, block in
                switch block {
                case let .heading(text):
                    Text(text).font(.title3.weight(.semibold)).padding(.top, Spacing.small)
                case let .paragraph(text):
                    Text(inline(text, comments: comments))
                        .lineSpacing(Spacing.small)
                        .fixedSize(horizontal: false, vertical: true)
                        .overlay(alignment: .bottomTrailing) {
                            if comments, text.contains(Mock.selectedPassage) { commentButton }
                        }
                case let .bullets(items):
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        ForEach(items, id: \.self) { item in
                            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                                Text("•").foregroundStyle(.secondary)
                                Text(inline(item, comments: false)).fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                    .padding(.leading, Spacing.small)
                }
            }
        }
        .font(.body)
        .textSelection(.enabled)
        .padding(Spacing.large)
        // Room for the floating Comment button under the fresh selection.
        .padding(.bottom, comments ? Spacing.wide : 0)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// Inline Markdown (bold, code spans) with, on the comment screen, the
    /// commented passage tinted and the fresh selection in the accent.
    private func inline(_ text: String, comments: Bool) -> AttributedString {
        var string = (try? AttributedString(
            markdown: text,
            options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        )) ?? AttributedString(text)
        for run in string.runs where run.inlinePresentationIntent?.contains(.code) == true {
            string[run.range].font = .body.monospaced()
            string[run.range].backgroundColor = Fill.card
        }
        guard comments else { return string }
        if let range = string.range(of: Mock.commentedPassage) {
            string[range].backgroundColor = Tone.warning.opacity(ChipTint.fillOpacity * 2)
        }
        if let range = string.range(of: Mock.selectedPassage) {
            string[range].backgroundColor = Fill.on
        }
        return string
    }

    /// The floating Comment button beside a fresh selection, as under
    /// Read the spec.
    private var commentButton: some View {
        Button {} label: { Label("Comment", systemImage: "text.bubble") }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
            .background(Surface.detail, in: RoundedRectangle(cornerRadius: Radius.control))
            .offset(y: Spacing.wide + Spacing.small)
    }

    /// The saved comment in the margin, beside its passage.
    private var marginComment: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text("“\(Mock.commentedPassage)”")
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(2)
            Text(Mock.comment).fixedSize(horizontal: false, vertical: true)
            HStack {
                Spacer()
                Button("Remove") {}.buttonStyle(.kitQuiet).font(.caption)
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(selected: true)
        .padding(Spacing.regular)
        .padding(.top, Spacing.wide)
        .frame(width: PaneWidth.sideListIdeal)
        .overlay(alignment: .leading) { Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline) }
    }

    // MARK: - Cards

    @ViewBuilder
    private var chapterFindings: some View {
        switch mock.screen {
        case .chapterRendered, .chapterComment, .chapterThread, .chapterRendering:
            FindingCardMock(finding: Mock.decidedAlone)
        case .chapterEmpty:
            Text("The reviewer found nothing to raise in this chapter.").foregroundStyle(.secondary)
        case .cards:
            FindingCardMock(finding: Mock.blindSpot)
            FindingCardMock(finding: Mock.differs)
            AgreedRowMock(agreed: Mock.agreedFolded, open: false)
            AgreedRowMock(agreed: Mock.agreedOpen, open: true)
        case .cardsLoop:
            FindingCardMock(finding: loopCard(Mock.blindSpot))
            FindingCardMock(finding: loopCard(Mock.differs))
            AgreedRowMock(agreed: Mock.agreedFolded, open: false)
            AgreedRowMock(agreed: Mock.agreedOpen, open: false)
        case .other:
            FindingCardMock(finding: Mock.otherBlindSpot)
            FindingCardMock(finding: Mock.missing)
        case .stepsPlain, .stepsLoop, .documentThread:
            EmptyView()
        }
    }

    /// A finished loop gives Fix and Discuss only (spec 2026-10-28 §4).
    private func loopCard(_ finding: Mock.Finding) -> Mock.Finding {
        var card = finding
        card.buttons = ["Fix", "Discuss"]
        return card
    }

    // MARK: - Discuss threads

    /// The app's own thread view on static rows; a proposal shows its
    /// **Add to review** under the assistant's offer.
    private func thread(
        question: String,
        reply: String,
        proposal: SpecReviewProposedFinding? = nil,
        placeholder: String
    ) -> some View {
        var entries: [SpecReviewThreadEntry] = [.owner(id: "q", text: question), .assistant(id: "a", text: reply)]
        if let proposal { entries.append(.finding(id: "f", proposal)) }
        return SpecReviewThreadView(
            content: SpecReviewThreadContent(entries: entries, isOpen: true),
            placeholder: placeholder,
            onSend: { _ in true },
            onAddToReview: { _ in },
            onHide: {}
        )
    }
}

/// A finding card that says it once (spec §2): the chips on their own line,
/// the title the card's full width, one quote (two only on Differs), the
/// note only when it says more than an id, the buttons in one flow row.
@MainActor
private struct FindingCardMock: View {
    let finding: SpecReviewReadableMock.Finding

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.small) {
                if let severity = finding.severity { Chip(text: severity.title, color: severity.tint) }
                Chip(text: finding.kind, color: Tone.status("gray"))
            }
            Text(finding.title)
                .font(.callout.weight(.semibold))
                .fixedSize(horizontal: false, vertical: true)
            ForEach(finding.quotes, id: \.label) { SpecReviewQuote(label: $0.label, quote: $0.text) }
            if let note = finding.note {
                SpecReviewQuote(label: "Reviewer", quote: note, quoted: false)
            }
            if let evidence = finding.evidence {
                Text(evidence).font(.caption.monospaced()).foregroundStyle(.secondary)
            }
            FlowLayout(spacing: Spacing.regular) {
                ForEach(finding.buttons, id: \.self) { Button($0) {}.buttonStyle(.kitSecondary) }
            }
            .controlSize(.small)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}

/// An As agreed finding as one row: the chip, the text, Discuss and Not
/// useful, and a disclosure for its quote. Never Fix.
@MainActor
private struct AgreedRowMock: View {
    let agreed: SpecReviewReadableMock.Agreed
    let open: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Image(systemName: open ? "chevron.down" : "chevron.right")
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: IconSize.chevron)
                Chip(text: "As agreed", color: Tone.success)
                Text(agreed.title).lineLimit(2).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.small)
                Button("Discuss") {}.buttonStyle(.kitQuiet).fixedSize()
                Button("Not useful") {}.buttonStyle(.kitQuiet).fixedSize()
            }
            .controlSize(.small)
            if open {
                SpecReviewQuote(label: agreed.quote.label, quote: agreed.quote.text)
                    .padding(.leading, IconSize.chevron + Spacing.compact)
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
    }
}
