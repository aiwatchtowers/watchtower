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

/// A chip as stored: its number, payload and label. `ComposerChips.expandChip` hands back the ones it forgets so the
/// field's undo can `restore` them.
public struct ComposerChipEntry: Equatable, Sendable {
    public let number: Int
    public let chip: ComposerChip
    public let label: String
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
    /// Payloads kept after the draft was cleared from outside (a send, a switch to an empty draft): their labels
    /// are not live, so a label typed later stays text. Only `retokenize` finding the payload's text wakes one.
    public private(set) var dormant: Set<Int> = []

    public init() {}

    /// Stores `chip` under the next number whose label does not already occur in `display` (a label typed or
    /// pasted as text would make both copies dead) and returns its label. A text payload loses its trailing line
    /// breaks, so a label at the end of a draft survives the model's whitespace trim.
    public mutating func add(_ chip: ComposerChip, avoiding display: String = "") -> String {
        var stored = chip
        if case .text(let text) = chip {
            var trimmed = text
            while let last = trimmed.last, last.isNewline { trimmed.removeLast() }
            stored = .text(trimmed)
        }
        var label: String
        repeat {
            lastNumber += 1
            switch stored {
            case .text(let text): label = PasteTokens.textLabel(lastNumber, lines: PasteTokens.lineCount(text))
            case .link(let url): label = "[Link #\(lastNumber): \(LinkLabel.make(url) ?? LinkLabel.unbracketed(url))]"
            }
        } while display.contains(label)
        payloads[lastNumber] = stored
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

    /// "Expand to text" on live chip `number` (D2), nil when it is not live. `expand` of the new display is
    /// `expand(display)`: when the payload spells another live chip's label, that chip would lose its liveness (two
    /// copies), so it is expanded too and forgotten; a stored chip whose label the edit makes live is forgotten. The
    /// expanded chip stays stored (D11) unless its own payload spells its label once.
    ///
    /// T2 contract: apply `display` through the text view and register ONE undo step that puts the old display back
    /// and calls `restore(forgotten)`, so ⌘Z brings the forgotten chips back with their labels (D11). Redo runs
    /// `expandChip` again on the restored display.
    public mutating func expandChip(_ number: Int, in display: String)
        -> (display: String, forgotten: [ComposerChipEntry])? {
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
            var forgotten: [ComposerChipEntry] = []
            for dropped in after.subtracting(kept).union(opened.subtracting([number])).sorted() {
                if let chip = payloads[dropped], let label = labels[dropped] {
                    forgotten.append(ComposerChipEntry(number: dropped, chip: chip, label: label))
                }
                payloads[dropped] = nil
                labels[dropped] = nil
            }
            return (result as String, forgotten)
        }
    }

    /// Every stored payload not dormant, by number: what `restore` brings back after `sleep` (the Mac's ⌘Z after a
    /// send). Not only the live ones: a chip removed before the send comes back live with its own later ⌘Z.
    public var awakeEntries: [ComposerChipEntry] {
        payloads.keys.sorted().compactMap { number in
            guard !dormant.contains(number), let chip = payloads[number], let label = labels[number] else { return nil }
            return ComposerChipEntry(number: number, chip: chip, label: label)
        }
    }

    /// Puts entries `expandChip` forgot back under their own numbers and labels (its undo step).
    public mutating func restore(_ entries: [ComposerChipEntry]) {
        for entry in entries {
            payloads[entry.number] = entry.chip
            labels[entry.number] = entry.label
            dormant.remove(entry.number)
        }
    }

    /// The display for an expanded text the field did not write (§4.3). Overlapping matches resolve as `claims` says:
    /// a paste that holds an older chip's payload is restored whole, and on a partial overlap the earlier match wins;
    /// payloads with identical text (UTF-16, as the search) form a group whose k-th member takes the group's k-th
    /// occurrence in `bound`. A group is chipped only when its occurrences are unambiguous: no more occurrences than
    /// members (a text held more often than it was pasted stays text); with fewer, the first members take them. A
    /// payload whose label then still shows in the plain text around the chips is dropped and the match is redone:
    /// that label is typed text, and kept it would either expand into the payload or, chipped too, stop both copies
    /// expanding (a label inside another chip's payload is hidden by that chip and does not count). A payload left
    /// without an occurrence stays stored but not shown. `expand` of the result is `bound`.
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
                dormant.remove(number)
            }
            claimed = claims(in: source)
        }
        let woken = Set(claimed.map(\.label))
        dormant = dormant.filter { labels[$0].map { !woken.contains($0) } ?? false }
        let result = NSMutableString(string: bound)
        for item in claimed.sorted(by: { $0.range.location > $1.range.location }) {
            result.replaceCharacters(in: item.range, with: item.label)
        }
        return result as String
    }

    /// The ranges of `source` that `retokenize` turns into labels, with those labels. Every occurrence of every
    /// payload is a candidate; going by start (the longer first at one start), a candidate is kept unless it overlaps
    /// a kept one. So a longer payload beats only the matches inside it, and on a partial overlap the earlier match
    /// wins. When groups are left with more kept occurrences than members, the one with the largest surplus (then
    /// the lowest number) is text and the pass is redone without it, so the others are judged again.
    private func claims(in source: NSString) -> [(range: NSRange, label: String)] {
        let numbers = payloads.keys.sorted()
        var groups: [(text: String, members: [Int])] = []
        var grouped = Set<Int>()
        for number in numbers where !grouped.contains(number) {
            guard let text = payloads[number]?.payload else { continue }
            let members = numbers.filter { payloads[$0]?.payload.utf16.elementsEqual(text.utf16) == true }
            grouped.formUnion(members)
            if !text.isEmpty { groups.append((text, members)) }
        }
        var excluded = Set<Int>()
        while true {
            var candidates: [(range: NSRange, group: Int)] = []
            for (index, group) in groups.enumerated() where !excluded.contains(index) {
                candidates += Self.ranges(of: group.text, in: source).map { ($0, index) }
            }
            candidates.sort {
                $0.range.location != $1.range.location
                    ? $0.range.location < $1.range.location : $0.range.length > $1.range.length
            }
            var kept: [(range: NSRange, group: Int)] = []
            var end = 0
            for candidate in candidates where candidate.range.location >= end {
                kept.append(candidate)
                end = NSMaxRange(candidate.range)
            }
            let surplus = { (index: Int) in kept.filter { $0.group == index }.count - groups[index].members.count }
            let crowded = groups.indices.filter { !excluded.contains($0) && surplus($0) > 0 }
                .min { surplus($0) != surplus($1) ? surplus($0) > surplus($1) : $0 < $1 }
            guard let crowded else {
                return groups.indices.flatMap { index in
                    zip(groups[index].members, kept.filter { $0.group == index }).compactMap { member, item in
                        labels[member].map { (item.range, $0) }
                    }
                }
            }
            excluded.insert(crowded)
        }
    }

    /// Drops every payload (the binding was cleared from outside). `lastNumber` stays: numbers are never reused
    /// while the field lives.
    public mutating func reset() {
        payloads = [:]
        labels = [:]
        dormant = []
    }

    /// Makes every stored payload dormant (the binding was cleared from outside): kept for `retokenize`, never
    /// expanding a label typed afterwards.
    public mutating func sleep() {
        dormant = Set(payloads.keys)
    }

    private func live(in display: String) -> [(number: Int, range: NSRange)] {
        let text = display as NSString
        return labels.compactMap { number, label -> (number: Int, range: NSRange)? in
            guard !dormant.contains(number) else { return nil }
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
