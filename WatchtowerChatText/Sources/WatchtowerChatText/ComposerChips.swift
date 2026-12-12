import Foundation

/// What a composer chip stands for (#2833 §4.1): a long pasted text or a pasted link.
public enum ComposerChip: Equatable, Sendable {
    case text(String)
    case link(String)

    /// The text the chip's label expands to.
    public var payload: String {
        switch self {
        case .text(let text): text
        case .link(let url): url
        }
    }
}

/// The chips of one composer field (#2833 §4.1): each pasted payload under a numbered label in the display text
/// (`[Pasted text #N +L lines]`, `[Link #N: example.com › pull/1169]`). A chip is live only while its exact label
/// occurs exactly once in the display; a typed lookalike or a copied second label is plain text (the `PasteTokens`
/// rule). Payloads stay stored when their label leaves the text, so an undo that brings the label back brings the
/// chip back (D11); numbers are never given out twice.
public struct ComposerChips: Equatable, Sendable {
    public private(set) var payloads: [Int: ComposerChip] = [:]
    public private(set) var labels: [Int: String] = [:]
    public private(set) var lastNumber = 0

    public init() {}

    /// Stores `chip` under the next number and returns its label. A text payload loses its trailing line breaks, so
    /// a label at the end of a draft survives the model's whitespace trim.
    public mutating func add(_ chip: ComposerChip) -> String {
        lastNumber += 1
        let label: String
        switch chip {
        case .text(let text):
            var trimmed = text
            while let last = trimmed.last, last.isNewline { trimmed.removeLast() }
            payloads[lastNumber] = .text(trimmed)
            label = PasteTokens.textLabel(lastNumber, lines: PasteTokens.lineCount(trimmed))
        case .link(let url):
            payloads[lastNumber] = chip
            label = "[Link #\(lastNumber): \(LinkLabel.make(url) ?? LinkLabel.unbracketed(url))]"
        }
        labels[lastNumber] = label
        return label
    }

    /// The numbers whose label occurs exactly once in `display`.
    public func liveNumbers(in display: String) -> Set<Int> {
        Set(live(in: display).map(\.number))
    }

    /// The UTF-16 ranges of the live labels in `display`, in text order.
    public func liveRanges(in display: String) -> [NSRange] {
        live(in: display).map(\.range)
    }

    /// The range one Backspace at `utf16Offset` (an empty selection) removes when a live label ends there: the whole
    /// label. nil → an ordinary Backspace.
    public func deletionRange(backwardFrom utf16Offset: Int, in display: String) -> NSRange? {
        live(in: display).first { NSMaxRange($0.range) == utf16Offset }?.range
    }

    /// `display` with each live label replaced by its payload; everything else untouched.
    public func expand(_ display: String) -> String {
        let result = NSMutableString(string: display)
        for chip in live(in: display).reversed() {
            guard let payload = payloads[chip.number]?.payload else { continue }
            result.replaceCharacters(in: chip.range, with: payload)
        }
        return result as String
    }

    /// The display after "Expand to text" on live chip `number`, nil when it is not live. `expand` of the result is
    /// `expand(display)`: when the payload spells another live chip's label, that chip would lose its liveness (two
    /// copies), so it is expanded too and forgotten; a stored chip whose label the edit makes live is forgotten.
    /// The expanded chip stays stored (D11) unless its own payload spells its label once.
    public mutating func expandChip(_ number: Int, in display: String) -> String? {
        let before = live(in: display)
        guard before.contains(where: { $0.number == number }), payloads[number] != nil else { return nil }
        var opened: Set<Int> = [number]
        while true {
            let result = NSMutableString(string: display)
            for chip in before.reversed() where opened.contains(chip.number) {
                guard let payload = payloads[chip.number]?.payload else { continue }
                result.replaceCharacters(in: chip.range, with: payload)
            }
            let after = liveNumbers(in: result as String)
            let lost = before.map(\.number).filter { !opened.contains($0) && !after.contains($0) }
            if !lost.isEmpty {
                opened.formUnion(lost)
                continue
            }
            let kept = Set(before.map(\.number)).subtracting(opened)
            for dropped in after.subtracting(kept).union(opened.subtracting([number])) {
                payloads[dropped] = nil
                labels[dropped] = nil
            }
            return result as String
        }
    }

    /// The display for an expanded text the field did not write (§4.3). Payloads go longest first (then by number), so
    /// a paste that holds an older chip's payload is restored whole instead of losing to the nested one; payloads with
    /// identical text (UTF-16, as the search) form a group whose k-th member takes the group's k-th occurrence in
    /// `bound`. A group is chipped only when its occurrences are unambiguous: no more occurrences than members (a
    /// text held more often than it was pasted stays text); with fewer, the first members take them. A payload whose
    /// label then still shows in the plain text around the chips is dropped and the match is redone: that label is
    /// typed text, and kept it would either expand into the payload or, chipped too, stop both copies expanding (a
    /// label inside another chip's payload is hidden by that chip and does not count). A payload left without an
    /// occurrence stays stored but not shown. `expand` of the result is `bound`.
    public mutating func retokenize(_ bound: String) -> String {
        let source = bound as NSString
        var claimed = claims(in: source)
        while true {
            let shown = labels.filter { _, label in
                Self.ranges(of: label, in: source).contains { range in
                    !claimed.contains { NSIntersectionRange($0.range, range).length > 0 }
                }
            }
            if shown.isEmpty { break }
            for number in shown.keys {
                payloads[number] = nil
                labels[number] = nil
            }
            claimed = claims(in: source)
        }
        let result = NSMutableString(string: bound)
        for item in claimed.sorted(by: { $0.range.location > $1.range.location }) {
            result.replaceCharacters(in: item.range, with: item.label)
        }
        return result as String
    }

    /// The ranges of `source` that `retokenize` turns into labels, with those labels.
    private func claims(in source: NSString) -> [(range: NSRange, label: String)] {
        let numbers = payloads.keys.sorted()
        let length = { (number: Int) in payloads[number]?.payload.utf16.count ?? 0 }
        let order = numbers.sorted { length($0) != length($1) ? length($0) > length($1) : $0 < $1 }
        var claimed: [(range: NSRange, label: String)] = []
        var grouped = Set<Int>()
        for number in order where !grouped.contains(number) {
            guard let text = payloads[number]?.payload else { continue }
            let group = numbers.filter { payloads[$0]?.payload.utf16.elementsEqual(text.utf16) == true }
            grouped.formUnion(group)
            guard !text.isEmpty else { continue }
            let free = Self.ranges(of: text, in: source).filter { range in
                !claimed.contains { NSIntersectionRange($0.range, range).length > 0 }
            }
            guard free.count <= group.count else { continue }
            for (member, range) in zip(group, free) {
                guard let label = labels[member] else { continue }
                claimed.append((range, label))
            }
        }
        return claimed
    }

    /// Drops every payload (the binding was cleared from outside). `lastNumber` stays: numbers are never reused
    /// while the field lives.
    public mutating func reset() {
        payloads = [:]
        labels = [:]
    }

    private func live(in display: String) -> [(number: Int, range: NSRange)] {
        let text = display as NSString
        return labels.compactMap { number, label -> (number: Int, range: NSRange)? in
            let found = Self.ranges(of: label, in: text)
            return found.count == 1 ? (number, found[0]) : nil
        }
        .sorted { $0.range.location < $1.range.location }
    }

    /// Every non-overlapping occurrence of `needle` in `text`, as UTF-16 ranges.
    private static func ranges(of needle: String, in text: NSString) -> [NSRange] {
        var found: [NSRange] = []
        var searchStart = 0
        while searchStart < text.length {
            let range = text.range(of: needle, options: .literal,
                                   range: NSRange(location: searchStart, length: text.length - searchStart))
            guard range.location != NSNotFound, range.length > 0 else { break }
            found.append(range)
            searchStart = NSMaxRange(range)
        }
        return found
    }
}

/// A link chip's short name (#2833 §4.1, ask #2379): the host without `www.`, then ` › ` and the path tail — the
/// last segment, or a number with the segment before it (`pull/1169`, also for `…/pull/1169/files`). Query and
/// fragment are ignored; `[` and `]` are dropped; the whole name is capped at 40 characters with `…`.
public enum LinkLabel {
    private static let maxLength = 40

    /// nil → not an `http`/`https` address with a host; the paste stays plain text.
    public static func make(_ url: String) -> String? {
        guard let components = URLComponents(string: url),
              let scheme = components.scheme?.lowercased(), ["http", "https"].contains(scheme),
              var host = components.host?.lowercased(), !host.isEmpty else { return nil }
        if host.hasPrefix("www.") { host.removeFirst(4) }
        let label = unbracketed(tail(of: components.path).map { "\(host) › \($0)" } ?? host)
        guard label.count > maxLength else { return label }
        return String(label.prefix(maxLength - 1)) + "…"
    }

    /// `text` without `[` and `]`: a decoded path (`%5B…%5D`) must not spell another chip's label inside this one.
    /// Filtered by scalar: a bracket inside a grapheme cluster (`[` + U+FE0F, U+0600 + `[`) goes too.
    static func unbracketed(_ text: String) -> String {
        String(String.UnicodeScalarView(text.unicodeScalars.filter { $0 != "[" && $0 != "]" }))
    }

    /// The last path segment, or — when one of the last two is a number after a word — that word and number.
    private static func tail(of path: String) -> String? {
        let segments = path.split(separator: "/").map(String.init)
        let numbered = segments.indices.reversed().prefix(2).first { index in
            index > 0 && isNumber(segments[index]) && !isNumber(segments[index - 1])
        }
        if let numbered { return "\(segments[numbered - 1])/\(segments[numbered])" }
        return segments.last
    }

    private static func isNumber(_ segment: String) -> Bool {
        !segment.isEmpty && segment.allSatisfy(\.isASCII) && segment.allSatisfy(\.isNumber)
    }
}
