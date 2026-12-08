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

    /// Chapter key → its range in `full`. Chapters are matched in Go's
    /// order, each (the Intro excepted) to the next rendered heading after
    /// the previous match whose title is the chapter's heading as the
    /// Markdown renders it (code and emphasis markers gone), whitespace
    /// collapsed; so two "Tests" chapters get their own text. A chapter
    /// runs to the next matched chapter's start, or the end; the Intro from
    /// 0 to the first match. A chapter with no match is left out.
    package static func ranges(of chapters: [SpecReviewResult.Chapter], in full: RenderedDocument) -> [String: NSRange] {
        var starts: [(key: String, start: Int)] = []
        var next = 0
        var intro: String?
        for chapter in chapters {
            if chapter.key == introKey {
                intro = chapter.key
                continue
            }
            let wanted = renderedTitle(chapter.heading)
            guard !wanted.isEmpty,
                  let index = full.headings[next...].firstIndex(where: { collapsed($0.title) == wanted }) else { continue }
            starts.append((chapter.key, full.headings[index].offset))
            next = index + 1
        }
        let length = full.text.utf16.count
        var out: [String: NSRange] = [:]
        if let intro {
            out[intro] = NSRange(location: 0, length: starts.first?.start ?? length)
        }
        for (index, item) in starts.enumerated() {
            let end = index + 1 < starts.count ? starts[index + 1].start : length
            out[item.key] = NSRange(location: item.start, length: end - item.start)
        }
        return out
    }

    /// Go's key of the text before the first chapter heading.
    private static let introKey = "ch:0"

    private static func renderedTitle(_ heading: String) -> String {
        let title = DocumentRendering.render("# " + heading).headings.first?.title ?? heading
        return collapsed(title)
    }

    private static func collapsed(_ value: String) -> String {
        value.split(whereSeparator: \.isWhitespace).joined(separator: " ")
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

    package static func paneState(expanded: Bool, full: RenderedDocument?, range: NSRange?) -> PaneState {
        guard expanded else { return .folded }
        guard let full else { return .loading }
        guard let range else { return .unplaced }
        guard NSMaxRange(range) <= full.text.utf16.count else { return .unplaced }
        let slice = slice(full, range)
        var body = slice.text[...]
        if let heading = slice.headings.first, heading.offset == 0, let line = body.firstIndex(of: "\n") {
            body = body[line...]
        } else if slice.headings.first?.offset == 0 {
            body = ""
        }
        return body.allSatisfy(\.isWhitespace) ? .empty : .text(slice: slice, range: range)
    }

    /// A selection in a chapter's slice, anchored on the full render as
    /// **Read the spec** anchors it.
    package static func anchor(selection: NSRange, chapter range: NSRange, in full: RenderedDocument) -> CommentAnchor? {
        OwnerAskReviewText.anchor(selection: NSRange(location: selection.location + range.location, length: selection.length), in: full)
    }

    /// A comment's place in the full render as a range of the chapter's
    /// slice: the part inside the chapter, nil when none is.
    package static func highlight(_ place: NSRange, chapter range: NSRange) -> NSRange? {
        let inside = NSIntersectionRange(place, range)
        guard inside.length > 0 else { return nil }
        return NSRange(location: inside.location - range.location, length: inside.length)
    }
}
