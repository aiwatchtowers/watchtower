#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

extension NSAttributedString.Key {
    /// Inline code in a run (`MarkdownRunText.appendInlines`): highlighting reads it as one whole token
    /// (`AgentTextHighlights.codeSpan(inCode:)`).
    static let markdownInlineCode = NSAttributedString.Key("watchtower.markdownInlineCode")
    /// A highlighted span of the agent's text that a click opens (`AgentTextHighlightBox`); colour-only kinds
    /// (`Kind.opens` false) never carry it.
    static let agentHighlight = NSAttributedString.Key("watchtower.agentHighlight")
}

/// A highlighted span as an attribute value, equal by the span (so a rebuilt run's text equals the shown one).
final class AgentTextHighlightBox: NSObject {
    let span: AgentTextHighlights.Span

    init(_ span: AgentTextHighlights.Span) {
        self.span = span
    }

    override func isEqual(_ object: Any?) -> Bool {
        (object as? AgentTextHighlightBox)?.span == span
    }

    override var hash: Int { span.text.hashValue }
}

/// A finished run of the agent's text with its refs, hashes, paths, commands, dates and times and `PR #N` / `ask #N`
/// phrases, and any other inline code, in their `SyntaxTint` (spec 2026-11-24-workchat-polish §2, D3; spec 2026-11-26-chat-text-highlights): the
/// foreground colour — no background, no weight; hashes and paths in plain text also in the monospaced design of their
/// own font, as mock 04 draws them (#2201 T8). Only the kinds that open (`Kind.opens`) carry the click attribute; the
/// others are colour only. Plain text is scanned with `AgentTextHighlights.spans(inPlain:)`, inline code as one whole
/// token with `codeSpan(inCode:)`, links never (code blocks are not in a run). A path keeps its colour only when
/// `resolvesPath` says it is a file of the session's folders. Memoised: the scan per run, the coloured text per run and
/// set of resolved paths.
@MainActor
enum AgentTextHighlightRender {
    struct Found {
        let range: NSRange
        let span: AgentTextHighlights.Span
    }

    private struct Key: Hashable {
        let text: NSAttributedString
        let resolvedPaths: Set<String>
        let clickable: Bool
    }

    private static let scans = MarkdownMemo<NSAttributedString, [Found]>(totalCostLimit: 1 << 16)
    private static let memo = MarkdownMemo<Key, NSAttributedString>(totalCostLimit: 4 << 20)

    /// `clickable` false (a feed with no span action) leaves the click attribute off every span: colour only. Not the
    /// only guard: `MarkdownRunTextView` also ignores clicks while its `onHighlight` is nil.
    static func highlighted(
        _ text: NSAttributedString, clickable: Bool, resolvesPath: (String) -> Bool
    ) -> NSAttributedString {
        let found = scans.value(for: text, cost: { max($0.count, 1) }, build: { scan(text) })
        var resolved = Set<String>()
        for item in found where item.span.kind == .path && !resolved.contains(item.span.text) {
            if resolvesPath(item.span.text) { resolved.insert(item.span.text) }
        }
        let key = Key(text: text, resolvedPaths: resolved, clickable: clickable)
        return memo.value(for: key, cost: { $0.length }, build: {
            let kept = kept(found, resolved: resolved)
            return kept.isEmpty ? text : apply(kept, to: text, clickable: clickable)
        })
    }

    /// The paths that resolve, and the other spans outside them: a candidate that does not resolve leaves a ref
    /// inside it coloured (`#2201/T2`). One ordered pass over both lists (`found` is in text order).
    static func kept(_ found: [Found], resolved: Set<String>) -> [Found] {
        let paths = found.filter { $0.span.kind == .path && resolved.contains($0.span.text) }
            .sorted { $0.range.location < $1.range.location }
        var next = 0
        var out = paths
        for item in found.sorted(by: { $0.range.location < $1.range.location }) where item.span.kind != .path {
            while next < paths.count, NSMaxRange(paths[next].range) <= item.range.location { next += 1 }
            let overlaps = next < paths.count && paths[next].range.location < NSMaxRange(item.range)
            if !overlaps { out.append(item) }
        }
        return out.sorted { $0.range.location < $1.range.location }
    }

    /// What VoiceOver offers for a span, as the Workchat acts on it; nil for a colour-only kind (nothing to act on,
    /// VoiceOver reads it as the plain text it is).
    static func accessibilityName(_ span: AgentTextHighlights.Span) -> String? {
        switch span.kind {
        case .ref: "Show \(span.text) on the board"
        case .hash, .command: "Copy \(span.text)"
        case .path: "Open \(span.text)"
        case .time, .pullRequest, .ask, .code: nil
        }
    }

    static func color(_ kind: AgentTextHighlights.Kind) -> NSColor {
        switch kind {
        case .ref: NSColor(SyntaxTint.ref)
        case .hash: NSColor(SyntaxTint.hash)
        case .path: NSColor(SyntaxTint.path)
        case .command: NSColor(SyntaxTint.command)
        case .time: NSColor(SyntaxTint.time)
        case .pullRequest, .ask: NSColor(SyntaxTint.ref)
        case .code: NSColor(SyntaxTint.code)
        }
    }

    /// Every candidate span of the run, links left out. Inline code reads the plain stretch right before it, so
    /// ``PR `#1124` `` is the phrase, not a ref (`codeSpan(inCode:after:)`).
    static func scan(_ text: NSAttributedString) -> [Found] {
        let string = text.string as NSString
        let all = stretches(text)
        return all.indices.flatMap { index -> [Found] in
            let (range, isCode) = all[index]
            let piece = string.substring(with: range)
            let spans: [AgentTextHighlights.Span]
            if isCode {
                let before = index > 0 ? all[index - 1] : nil
                let plainBefore = before.flatMap { !$0.isCode && NSMaxRange($0.range) == range.location ? $0 : nil }
                    .map { string.substring(with: $0.range) } ?? ""
                spans = codeSpans(piece, after: plainBefore)
            } else {
                spans = AgentTextHighlights.spans(inPlain: piece)
            }
            return spans.map { span in
                let local = NSRange(span.range, in: piece)
                return Found(range: NSRange(location: range.location + local.location, length: local.length), span: span)
            }
        }
    }

    /// Inline code's span; a path candidate also as plain `code` over the whole trimmed code, quotes included as for
    /// any other code, which `kept` drops when the path resolves (it overlaps the path) and keeps otherwise, so code
    /// that is no file of the session is still coloured.
    private static func codeSpans(_ piece: String, after plainBefore: String) -> [AgentTextHighlights.Span] {
        guard let span = AgentTextHighlights.codeSpan(inCode: piece, after: plainBefore) else { return [] }
        guard span.kind == .path,
              let first = piece.firstIndex(where: { !$0.isWhitespace }),
              let last = piece.lastIndex(where: { !$0.isWhitespace }) else { return [span] }
        let whole = first..<piece.index(after: last)
        return [span, AgentTextHighlights.Span(range: whole, kind: .code, text: String(piece[whole]))]
    }

    /// The run's plain and inline-code stretches, links left out. Neighbouring plain pieces join (a word in italics
    /// inside a path); each inline code stays its own.
    private static func stretches(_ text: NSAttributedString) -> [(range: NSRange, isCode: Bool)] {
        var out: [(range: NSRange, isCode: Bool)] = []
        text.enumerateAttributes(in: NSRange(location: 0, length: text.length)) { attributes, range, _ in
            guard attributes[.link] == nil else { return }
            let isCode = attributes[.markdownInlineCode] != nil
            if !isCode, let last = out.last, !last.isCode, NSMaxRange(last.range) == range.location {
                out[out.count - 1].range.length += range.length
            } else {
                out.append((range, isCode))
            }
        }
        return out
    }

    private static func apply(_ found: [Found], to text: NSAttributedString, clickable: Bool) -> NSAttributedString {
        let out = NSMutableAttributedString(attributedString: text)
        for item in found {
            out.addAttribute(.foregroundColor, value: color(item.span.kind), range: item.range)
            if clickable, item.span.kind.opens {
                out.addAttribute(.agentHighlight, value: AgentTextHighlightBox(item.span), range: item.range)
            }
            // Inline code already has its monospaced font.
            let isCode = text.attribute(.markdownInlineCode, at: item.range.location, effectiveRange: nil) != nil
            if !isCode, item.span.kind == .hash || item.span.kind == .path { monospace(item.range, in: out) }
        }
        return out
    }

    /// Each font in `range` in its monospaced design, size, weight and italic kept.
    private static func monospace(_ range: NSRange, in text: NSMutableAttributedString) {
        text.enumerateAttribute(.font, in: range) { value, piece, _ in
            guard let font = value as? NSFont else { return }
            text.addAttribute(.font, value: monospaced(font), range: piece)
        }
    }

    static func monospaced(_ font: NSFont) -> NSFont {
        font.fontDescriptor.withDesign(.monospaced).flatMap { NSFont(descriptor: $0, size: font.pointSize) } ?? font
    }
}

extension MessageHighlighting {
    /// A run of this message's text coloured (`AgentTextHighlightRender`): its paths through the feed's resolver, its
    /// spans clickable only when the feed acts on them.
    @MainActor
    func highlighted(_ text: NSAttributedString) -> NSAttributedString {
        AgentTextHighlightRender.highlighted(text, clickable: open != nil, resolvesPath: resolvesPath)
    }
}

/// When a click on a highlighted span runs its action (review round 1): a plain single click — no modifier, no
/// double or triple click, nothing selected — that went up on the span it went down on. Anything else is AppKit's:
/// a drag selects, a double click selects the word, a control-click opens the menu.
enum HighlightClick {
    static func fires(
        clickCount: Int, modifiers: NSEvent.ModifierFlags, selectionLength: Int, down: NSRange, up: NSRange?
    ) -> Bool {
        let held = modifiers.intersection(.deviceIndependentFlagsMask).subtracting([.capsLock, .numericPad, .function])
        return clickCount == 1 && held.isEmpty && selectionLength == 0 && up == down
    }
}
#endif
