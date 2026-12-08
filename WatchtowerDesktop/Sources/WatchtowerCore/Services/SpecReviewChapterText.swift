import Foundation

/// A chapter's text on the spec review's Read by chapter step (spec
/// 2026-12-08 §1): a range of the ask's one full render — the one **Read the
/// spec** shows — so a selection, a comment's anchor and its highlight all
/// live in full-document coordinates and a comment made in a chapter is the
/// comment **Read the spec** shows. Pure.
package enum SpecReviewChapterText {
    /// What the chapter's text pane shows.
    package enum PaneState: Equatable {
        case folded
        /// The full snapshot is still being rendered.
        case loading
        /// Only the chapter's heading line, or nothing.
        case empty
        /// `slice` is `range` of the full render.
        case text(slice: RenderedDocument, range: NSRange)
        /// The chapter's heading is not in the render: its raw excerpt is
        /// shown rendered on its own, read-only.
        case unplaced
    }

    /// The fold's label; the heading is the pane's title above it.
    package static func folded(wordCount: Int) -> String {
        wordCount > 0 ? "Section text · \(wordCount) words" : "Section text"
    }

    /// Whitespace-separated words; Markdown markers (`#`, list bullets and
    /// numbers, fences, rules, table pipes) are not words.
    package static func wordCount(_ excerpt: Substring) -> Int {
        excerpt.split(whereSeparator: \.isWhitespace).count { token in
            guard token.contains(where: { $0.isLetter || $0.isNumber }) else { return false }
            if token.hasPrefix("```") || token.hasPrefix("~~~") { return false }
            return !isOrderedMarker(token)
        }
    }

    private static func isOrderedMarker(_ token: Substring) -> Bool {
        guard let last = token.last, last == "." || last == ")" else { return false }
        let digits = token.dropLast()
        return !digits.isEmpty && digits.allSatisfy(\.isASCII) && digits.allSatisfy(\.isNumber)
    }

    /// The rendered heading level Go cuts chapters at: `## ` in a spec,
    /// `### Task N:` in a plan (`ask.docType`).
    package static func chapterLevel(docType: String) -> Int {
        docType == "plan" ? 3 : 2
    }

    /// Chapter key → its range in `full`, the render of `source`. Each
    /// chapter (the Intro excepted) is placed by where Go cut it — the
    /// source line its `start` byte is on — at the top-level heading the
    /// render drew from that line, never by its title: a quoted `> ## Tests`
    /// or a deeper subheading of the same title is not a chapter, and a
    /// heading that renders unlike Go's text (trailing `#`s, links) still
    /// matches. A chapter runs to where the next one starts in the render:
    /// its heading, or — the next one unplaced — the first top-level block
    /// on or after its line, so its text never joins the previous chapter.
    /// The Intro runs from 0. A chapter whose line drew no heading at
    /// `level` is left out (its pane shows its own excerpt).
    package static func ranges(
        of chapters: [SpecReviewResult.Chapter], source: String, in full: RenderedDocument, level: Int = 2
    ) -> [String: NSRange] {
        let lines = sourceLines(at: chapters.map(\.start), in: source)
        let length = full.text.utf16.count
        let headingAt = Set(full.headings.filter { $0.level == level }.map(\.offset))
        let blockAt = Dictionary(full.blockStarts.map { ($0.line, $0.offset) }) { first, _ in first }
        func begins(_ line: Int) -> Int { full.blockStarts.first { $0.line >= line }?.offset ?? length }
        var out: [String: NSRange] = [:]
        for (index, chapter) in chapters.enumerated() {
            let start: Int
            if chapter.key == introKey {
                start = 0
            } else {
                guard let offset = blockAt[lines[index]], headingAt.contains(offset) else { continue }
                start = offset
            }
            let end = index + 1 < chapters.count ? begins(lines[index + 1]) : length
            out[chapter.key] = NSRange(location: start, length: max(0, end - start))
        }
        return out
    }

    /// The chapter pane's view identity: its key and the reviewer's byte
    /// range, so a re-run that moves a key to other text starts the pane over.
    package static func paneIdentity(key: String, start: Int, end: Int) -> String {
        "\(key)@\(start)-\(end)"
    }

    /// The 1-based source line each UTF-8 byte offset is on (Go's chapter
    /// starts).
    private static func sourceLines(at offsets: [Int], in source: String) -> [Int] {
        // Byte offset of each line's first byte; line n starts at lineStarts[n - 1].
        var lineStarts = [0]
        for (index, byte) in source.utf8.enumerated() where byte == UInt8(ascii: "\n") {
            lineStarts.append(index + 1)
        }
        return offsets.map { offset in
            // The last line starting at or before `offset`.
            var low = 0
            var high = lineStarts.count
            while low < high {
                let mid = (low + high) / 2
                if lineStarts[mid] <= offset { low = mid + 1 } else { high = mid }
            }
            return max(1, low)
        }
    }

    /// Go's key of the text before the first chapter heading; it has no
    /// heading of its own.
    package static let introKey = "ch:0"

    /// The chapter's text without its own heading line, which the pane's
    /// title already shows; the Intro has none and keeps everything (a
    /// document's `# Title` included).
    package static func bodyRange(of range: NSRange, key: String, in full: RenderedDocument) -> NSRange {
        guard key != introKey, full.headings.contains(where: { $0.offset == range.location }) else { return range }
        let text = full.text as NSString
        var start = range.location
        let end = NSMaxRange(range)
        while start < end, !isNewline(text.character(at: start)) { start += 1 }
        while start < end, isNewline(text.character(at: start)) { start += 1 }
        return NSRange(location: start, length: end - start)
    }

    private static func isNewline(_ unit: unichar) -> Bool {
        Unicode.Scalar(unit).map { Character($0).isNewline } ?? false
    }

    /// A raw excerpt without its own heading line (see `bodyRange`).
    package static func body(of excerpt: Substring, key: String) -> Substring {
        guard key != introKey, excerpt.hasPrefix("#") else { return excerpt }
        guard let line = excerpt.firstIndex(where: \.isNewline) else { return "" }
        return excerpt[line...].drop(while: \.isNewline)
    }

    /// `range` of `full` as a document of its own: runs clipped to it and
    /// headings inside it, both shifted to start at 0.
    package static func slice(_ full: RenderedDocument, _ range: NSRange) -> RenderedDocument {
        let text = (full.text as NSString).substring(with: range)
        let runs = full.runs.compactMap { run -> DocumentStyleRun? in
            let clipped = NSIntersectionRange(NSRange(location: run.location, length: run.length), range)
            guard clipped.length > 0 else { return nil }
            return DocumentStyleRun(location: clipped.location - range.location, length: clipped.length, style: run.style)
        }
        let headings = full.headings.filter { NSLocationInRange($0.offset, range) }.map {
            DocumentHeading(offset: $0.offset - range.location, level: $0.level, title: $0.title)
        }
        return RenderedDocument(text: text, headings: headings, runs: runs)
    }

    /// `key` is the chapter's: every chapter but the Intro drops its own
    /// heading line (`bodyRange`), and `.text`'s range is the rest.
    package static func paneState(expanded: Bool, full: RenderedDocument?, range: NSRange?, key: String = "") -> PaneState {
        guard expanded else { return .folded }
        guard let full else { return .loading }
        guard let range, NSMaxRange(range) <= full.text.utf16.count else { return .unplaced }
        let body = bodyRange(of: range, key: key, in: full)
        let slice = slice(full, body)
        return slice.text.allSatisfy(\.isWhitespace) ? .empty : .text(slice: slice, range: body)
    }

    /// A selection in a chapter's slice, anchored on the full render as
    /// **Read the spec** anchors it.
    package static func anchor(selection: NSRange, chapter range: NSRange, in full: RenderedDocument) -> CommentAnchor? {
        OwnerAskReviewText.anchor(selection: NSRange(location: selection.location + range.location, length: selection.length), in: full)
    }

    /// Where a margin comment shows in a chapter's pane, in the shown
    /// slice's offsets: `track` is what its card is laid beside, `highlight`
    /// the tinted part (nil when the comment covers only the heading line,
    /// which the pane does not repeat).
    package struct MarginPlace: Equatable {
        package let track: NSRange
        package let highlight: NSRange?
    }

    /// A comment at `place` (full render) belongs to a chapter when it
    /// reaches into the chapter's whole range — its heading included — so
    /// one on the title stays with its chapter; its card then sits at the
    /// top of `shown`, the part the pane shows. nil outside the chapter.
    package static func marginPlace(_ place: NSRange, chapter: NSRange, shown: NSRange) -> MarginPlace? {
        guard belongs(place, to: chapter) else { return nil }
        if let tinted = highlight(place, chapter: shown) { return MarginPlace(track: tinted, highlight: tinted) }
        guard shown.length > 0 else { return nil }
        return MarginPlace(track: NSRange(location: 0, length: 1), highlight: nil)
    }

    /// A comment at `place` belongs to the chapter whose whole range —
    /// heading included — it reaches into; an empty chapter (its heading
    /// only) still lists it beside "No text in this section".
    package static func belongs(_ place: NSRange, to chapter: NSRange) -> Bool {
        NSIntersectionRange(place, chapter).length > 0
    }

    /// Past this many UTF-16 units the chapter's shown text scrolls inside a
    /// fixed box, as **Read the spec** does, instead of being laid out
    /// whole on the main actor to fit the page.
    package static let fitLimit = 100_000

    /// Whether the pane lays the shown text out whole to fit the page.
    package static func fitsPage(_ shown: RenderedDocument) -> Bool {
        shown.text.utf16.count <= fitLimit
    }

    /// A comment's place in the full render as a range of the chapter's
    /// slice: the part inside the chapter, nil when none is.
    package static func highlight(_ place: NSRange, chapter range: NSRange) -> NSRange? {
        let inside = NSIntersectionRange(place, range)
        guard inside.length > 0 else { return nil }
        return NSRange(location: inside.location - range.location, length: inside.length)
    }
}
