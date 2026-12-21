import Foundation
import Observation
import WatchtowerCore

/// Review asks' snapshots rendered for the review body, once per ask: a
/// snapshot never changes (an edit is a new ask), and one may be 2 MiB, so
/// it is rendered off the main actor and kept, and the places in it (margin
/// comment anchors, focus items) are located once each — never per body
/// pass, where a keystroke in a margin comment would repeat them. Owned by
/// `OwnerAsksViewModel`; a few recent asks are kept.
@MainActor
@Observable
final class OwnerAskReviewDocuments {
    static let limit = 4

    /// Ask id → its rendered snapshot.
    private(set) var rendered: [Int64: RenderedDocument] = [:]
    /// Ask id → the snapshot `rendered` was drawn from (chapters are placed
    /// by their source lines).
    @ObservationIgnored private var sources: [Int64: String] = [:]
    /// Most recent last.
    @ObservationIgnored private var order: [Int64] = []
    @ObservationIgnored private var rendering: Set<Int64> = []
    /// Located places per ask; `NSNotFound` marks one not in the text.
    @ObservationIgnored private var anchorRanges: [Int64: [CommentAnchor: NSRange]] = [:]
    @ObservationIgnored private var focusRanges: [Int64: [OwnerAskFocus: NSRange]] = [:]
    /// The spec review's chapters' ranges, per ask, for the chapters they
    /// were taken on (a re-run of the reviewer may cut new ones).
    @ObservationIgnored private var chapterRanges: [Int64: (chapters: [SpecReviewResult.Chapter], ranges: [String: NSRange])] = [:]
    @ObservationIgnored private var chapterWords: [Int64: [ExcerptKey: Int]] = [:]
    @ObservationIgnored private var chapterPanes: [Int64: [ChapterKey: SpecReviewChapterText.PaneState]] = [:]
    /// Unplaced chapters' own excerpts, rendered once opened.
    private var excerptRenders: [Int64: [ExcerptKey: RenderedDocument]] = [:]
    @ObservationIgnored private var renderingExcerpts: Set<ExcerptFlight> = []
    /// Renders an unplaced chapter's excerpt off the main actor; tests hold
    /// it open to order concurrent renders.
    @ObservationIgnored var renderMarkdown: (String) async -> RenderedDocument = { markdown in
        await Task.detached(priority: .userInitiated) { DocumentRendering.render(markdown) }.value
    }
    /// Per chapter, its height at the last width it was laid out at only:
    /// a live resize replaces it instead of keeping one per width.
    @ObservationIgnored private var chapterHeights: [Int64: [ChapterHeightKey: (width: Int, height: CGFloat)]] = [:]

    /// Renders `ask`'s snapshot unless it already is (or is being).
    func renderSnapshot(_ ask: OwnerAsk) async {
        let id = ask.id
        if rendered[id] != nil {
            touch(id)
            return
        }
        guard !rendering.contains(id) else { return }
        rendering.insert(id)
        defer { rendering.remove(id) }
        let snapshot = ask.docSnapshot
        let doc = await Task.detached(priority: .userInitiated) { DocumentRendering.render(snapshot) }.value
        rendered[id] = doc
        sources[id] = snapshot
        touch(id)
    }

    func range(of anchor: CommentAnchor, askID: Int64) -> NSRange? {
        guard let doc = rendered[askID] else { return nil }
        if let known = anchorRanges[askID]?[anchor] { return known.location == NSNotFound ? nil : known }
        let found = OwnerAskReviewText.range(of: anchor, in: doc)
        anchorRanges[askID, default: [:]][anchor] = found ?? NSRange(location: NSNotFound, length: 0)
        return found
    }

    /// A comment just made on `range` needs no search.
    func remember(_ anchor: CommentAnchor, at range: NSRange, askID: Int64) {
        anchorRanges[askID, default: [:]][anchor] = range
    }

    func range(of focus: OwnerAskFocus, askID: Int64) -> NSRange? {
        guard let doc = rendered[askID] else { return nil }
        if let known = focusRanges[askID]?[focus] { return known.location == NSNotFound ? nil : known }
        let found = OwnerAskReviewText.range(of: focus, in: doc)
        focusRanges[askID, default: [:]][focus] = found ?? NSRange(location: NSNotFound, length: 0)
        return found
    }

    /// Each spec review chapter's range of the ask's rendered snapshot
    /// (`SpecReviewChapterText.ranges`), taken once per rendered ask; nil
    /// until the snapshot is rendered.
    func chapterRanges(_ chapters: [SpecReviewResult.Chapter], askID: Int64, level: Int = 2) -> [String: NSRange]? {
        guard let doc = rendered[askID], let source = sources[askID] else { return nil }
        if let known = chapterRanges[askID], known.chapters == chapters { return known.ranges }
        let ranges = SpecReviewChapterText.ranges(of: chapters, source: source, in: doc, level: level)
        chapterRanges[askID] = (chapters, ranges)
        return ranges
    }

    /// A spec review chapter's text pane content: its word count and what
    /// the opened pane shows. Taken once per ask, chapter (its key and the
    /// reviewer's byte range) and rendered range, so a keystroke in a
    /// margin comment redoes none of it; before the render `pane` is nil.
    /// An unplaced chapter's excerpt is rendered apart, only once opened
    /// (`renderExcerpt`).
    func chapterContent(askID: Int64, chapter: SpecReviewChapterVM, range: NSRange?) -> SpecReviewChapterContent {
        let excerptKey = ExcerptKey(key: chapter.key, start: chapter.start, end: chapter.end)
        let words: Int
        if let known = chapterWords[askID]?[excerptKey] {
            words = known
        } else {
            words = SpecReviewChapterText.wordCount(SpecReviewChapterText.body(of: chapter.excerpt, key: chapter.key))
            chapterWords[askID, default: [:]][excerptKey] = words
        }
        guard let doc = rendered[askID] else { return SpecReviewChapterContent(words: words, pane: nil) }
        let cacheKey = ChapterKey(excerpt: excerptKey, range: range)
        if let known = chapterPanes[askID]?[cacheKey] { return SpecReviewChapterContent(words: words, pane: known) }
        let pane = SpecReviewChapterText.paneState(expanded: true, full: doc, range: range, key: chapter.key)
        chapterPanes[askID, default: [:]][cacheKey] = pane
        return SpecReviewChapterContent(words: words, pane: pane)
    }

    /// An unplaced chapter's own excerpt (its heading line dropped),
    /// rendered by `renderExcerpt`; nil until then.
    func excerptRender(askID: Int64, chapter: SpecReviewChapterVM) -> RenderedDocument? {
        excerptRenders[askID]?[ExcerptKey(key: chapter.key, start: chapter.start, end: chapter.end)]
    }

    /// Renders an unplaced chapter's excerpt off the main actor, as the
    /// snapshot is, unless it already is (or is being). Kept only while
    /// its ask's snapshot still is: an ask evicted meanwhile keeps nothing.
    func renderExcerpt(askID: Int64, chapter: SpecReviewChapterVM) async {
        let key = ExcerptKey(key: chapter.key, start: chapter.start, end: chapter.end)
        let flight = ExcerptFlight(askID: askID, excerpt: key)
        guard excerptRenders[askID]?[key] == nil, !renderingExcerpts.contains(flight) else { return }
        renderingExcerpts.insert(flight)
        defer { renderingExcerpts.remove(flight) }
        let body = String(SpecReviewChapterText.body(of: chapter.excerpt, key: chapter.key))
        let doc = await renderMarkdown(body)
        guard rendered[askID] != nil else { return }
        excerptRenders[askID, default: [:]][key] = doc
    }

    private struct ExcerptFlight: Hashable {
        let askID: Int64
        let excerpt: ExcerptKey
    }

    /// The chapter text's laid-out height at a width, as its text view last
    /// reported it: a chapter opened again starts at its height.
    func chapterHeight(askID: Int64, key: String, range: NSRange?, width: CGFloat) -> CGFloat? {
        guard let known = chapterHeights[askID]?[ChapterHeightKey(key: key, range: range)],
              known.width == Int(width.rounded()) else { return nil }
        return known.height
    }

    func setChapterHeight(_ height: CGFloat, askID: Int64, key: String, range: NSRange?, width: CGFloat) {
        chapterHeights[askID, default: [:]][ChapterHeightKey(key: key, range: range)] = (Int(width.rounded()), height)
    }

    /// A chapter as the reviewer cut it: its key and byte range.
    private struct ExcerptKey: Hashable {
        let key: String
        let start: Int
        let end: Int
    }

    private struct ChapterKey: Hashable {
        let excerpt: ExcerptKey
        let range: NSRange?
    }

    private struct ChapterHeightKey: Hashable {
        let key: String
        let range: NSRange?
    }

    private func touch(_ id: Int64) {
        order.removeAll { $0 == id }
        order.append(id)
        while order.count > Self.limit {
            let evicted = order.removeFirst()
            rendered[evicted] = nil
            sources[evicted] = nil
            anchorRanges[evicted] = nil
            focusRanges[evicted] = nil
            chapterRanges[evicted] = nil
            chapterWords[evicted] = nil
            chapterPanes[evicted] = nil
            excerptRenders[evicted] = nil
            chapterHeights[evicted] = nil
        }
    }
}

/// What `OwnerAskReviewDocuments.chapterContent` holds for one chapter.
struct SpecReviewChapterContent {
    let words: Int
    /// The opened pane; nil until the snapshot is rendered.
    let pane: SpecReviewChapterText.PaneState?
}
