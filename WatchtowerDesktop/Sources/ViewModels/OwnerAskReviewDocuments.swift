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
    /// Most recent last.
    @ObservationIgnored private var order: [Int64] = []
    @ObservationIgnored private var rendering: Set<Int64> = []
    /// Located places per ask; `NSNotFound` marks one not in the text.
    @ObservationIgnored private var anchorRanges: [Int64: [CommentAnchor: NSRange]] = [:]
    @ObservationIgnored private var focusRanges: [Int64: [OwnerAskFocus: NSRange]] = [:]
    /// The spec review's chapters' ranges, per ask, for the chapters they
    /// were taken on (a re-run of the reviewer may cut new ones).
    @ObservationIgnored private var chapterRanges: [Int64: (chapters: [SpecReviewResult.Chapter], ranges: [String: NSRange])] = [:]
    @ObservationIgnored private var chapterContents: [Int64: [ChapterKey: SpecReviewChapterContent]] = [:]
    @ObservationIgnored private var chapterHeights: [Int64: [ChapterHeightKey: CGFloat]] = [:]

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
        guard let doc = rendered[askID] else { return nil }
        if let known = chapterRanges[askID], known.chapters == chapters { return known.ranges }
        let ranges = SpecReviewChapterText.ranges(of: chapters, in: doc, level: level)
        chapterRanges[askID] = (chapters, ranges)
        return ranges
    }

    /// A spec review chapter's text pane content: its word count, what the
    /// opened pane shows and, for a chapter the render cannot place, its
    /// own excerpt rendered. Taken once per rendered ask, chapter and
    /// range, so a keystroke in a margin comment redoes none of it; before
    /// the render only the word count, with `pane` nil.
    func chapterContent(askID: Int64, key: String, range: NSRange?, excerpt: Substring) -> SpecReviewChapterContent {
        let body = SpecReviewChapterText.body(of: excerpt, key: key)
        guard let doc = rendered[askID] else {
            return SpecReviewChapterContent(words: SpecReviewChapterText.wordCount(body), pane: nil, own: nil)
        }
        let cacheKey = ChapterKey(key: key, range: range, excerpt: String(excerpt))
        if let known = chapterContents[askID]?[cacheKey] { return known }
        let pane = SpecReviewChapterText.paneState(expanded: true, full: doc, range: range, key: key)
        let own = pane == .unplaced ? DocumentRendering.render(String(body)) : nil
        let content = SpecReviewChapterContent(words: SpecReviewChapterText.wordCount(body), pane: pane, own: own)
        chapterContents[askID, default: [:]][cacheKey] = content
        return content
    }

    /// The chapter text's laid-out height at a width, as its text view last
    /// reported it: a chapter opened again starts at its height.
    func chapterHeight(askID: Int64, key: String, range: NSRange?, width: CGFloat) -> CGFloat? {
        chapterHeights[askID]?[ChapterHeightKey(key: key, range: range, width: Int(width.rounded()))]
    }

    func setChapterHeight(_ height: CGFloat, askID: Int64, key: String, range: NSRange?, width: CGFloat) {
        chapterHeights[askID, default: [:]][ChapterHeightKey(key: key, range: range, width: Int(width.rounded()))] = height
    }

    private struct ChapterKey: Hashable {
        let key: String
        let range: NSRange?
        let excerpt: String
    }

    private struct ChapterHeightKey: Hashable {
        let key: String
        let range: NSRange?
        let width: Int
    }

    private func touch(_ id: Int64) {
        order.removeAll { $0 == id }
        order.append(id)
        while order.count > Self.limit {
            let evicted = order.removeFirst()
            rendered[evicted] = nil
            anchorRanges[evicted] = nil
            focusRanges[evicted] = nil
            chapterRanges[evicted] = nil
            chapterContents[evicted] = nil
            chapterHeights[evicted] = nil
        }
    }
}

/// What `OwnerAskReviewDocuments.chapterContent` holds for one chapter.
struct SpecReviewChapterContent {
    let words: Int
    /// The opened pane; nil until the snapshot is rendered.
    let pane: SpecReviewChapterText.PaneState?
    /// An unplaced chapter's excerpt (its heading line dropped), rendered.
    let own: RenderedDocument?
}
