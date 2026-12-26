import Foundation

/// The matching rules of the search in recordings: what a word is, when two
/// words are the same, and which part of a text to show. They are the rules of
/// the `transcripts_prefix_fts` index, so a title and a transcript are found alike.
package enum RecordingSearch {
    /// A word as the index stores it: NFC, lower case, "ё" as "е", a final
    /// "ς" as "σ", Latin letters without their marks. "й" and "ї" stay different from "и" and "і".
    package static func fold(_ word: String) -> String {
        let lowered = word.precomposedStringWithCanonicalMapping.lowercased()
        guard !lowered.utf8.allSatisfy({ $0 < 0x80 }) else { return lowered }
        var folded = String.UnicodeScalarView()
        for scalar in lowered.unicodeScalars where !isDroppedMark(scalar) {
            switch scalar {
            case "ё": folded.append("е")
            case "ς": folded.append("σ")
            default: folded.append(withoutLatinMark(scalar))
            }
        }
        return String(folded)
    }

    /// The words of `text`, folded. Marks stay with the letter before them.
    package static func words(_ text: String) -> [String] {
        wordRanges(in: text).map { fold(String(text[$0])) }
    }

    /// Ranges in `text` of the words that begin with one of `words`.
    package static func matches(in text: String, words: [String]) -> [Range<String.Index>] {
        wordRanges(in: text).filter { begins(text[$0], withOneOf: words) }
    }

    /// About 80 characters around the first match on one line, cut at word edges,
    /// "…" where cut. nil when nothing matches.
    package static func place(in text: String, words: [String]) -> RecordingPlace.Excerpt? {
        guard let range = wordRanges(in: text).first(where: { begins(text[$0], withOneOf: words) }) else { return nil }
        // A text without spaces can be one very long word: the match is cut too.
        let match = text[range].prefix(excerptLength)
        let room = excerptLength - match.count
        let before = text[..<match.startIndex].suffix(room)
        let after = text[match.endIndex...].prefix(room)
        // A side that is short leaves its room to the other one.
        let lead = cutStart(before.suffix(max(room / 2, room - after.count)), of: text)
        let tail = cutEnd(after.prefix(max(room - room / 2, room - before.count)), of: text)

        let excerpt = lead + match + tail
        let start = excerpt.utf8.index(excerpt.startIndex, offsetBy: lead.utf8.count)
        let end = excerpt.utf8.index(start, offsetBy: match.utf8.count)
        return RecordingPlace.Excerpt(text: excerpt, match: start..<end)
    }

    /// True when each word begins a word of a field, or its transcript set holds `id`.
    package static func isMatch(
        id: Int64,
        haystack: RecordingHaystack,
        words: [String],
        transcriptIDs: [String: Set<Int64>]
    ) -> Bool {
        words.allSatisfy { word in
            transcriptIDs[word]?.contains(id) == true || haystack.words.contains { begins($0, with: word) }
        }
    }

    // MARK: - Words

    /// A word starts with a letter, a digit or a private-use scalar and runs on
    /// through marks. Read by scalar: a Character would keep a joiner inside a
    /// word, and the index splits there. Lazy, so `place` can stop at its match.
    private static func wordRanges(in text: String) -> UnfoldSequence<Range<String.Index>, String.Index> {
        let scalars = text.unicodeScalars
        return sequence(state: text.startIndex) { position in
            guard let start = scalars[position...].firstIndex(where: isLetterOrDigit) else { return nil }
            position = scalars[start...].firstIndex { !isLetterOrDigit($0) && !isMark($0) } ?? scalars.endIndex
            return start..<position
        }
    }

    private static func isLetterOrDigit(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .uppercaseLetter, .lowercaseLetter, .titlecaseLetter, .modifierLetter, .otherLetter,
             .decimalNumber, .letterNumber, .otherNumber, .privateUse: true
        default: false
        }
    }

    private static func isMark(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .nonspacingMark, .spacingMark, .enclosingMark: true
        default: false
        }
    }

    /// By bytes, as the index does: `hasPrefix` compares whole Characters, so
    /// "कित" would not begin "किताब".
    private static func begins(_ folded: String, with word: String) -> Bool {
        folded.utf8.starts(with: word.utf8)
    }

    private static func begins(_ word: Substring, withOneOf words: [String]) -> Bool {
        let folded = fold(String(word))
        return words.contains { begins(folded, with: $0) }
    }

    // MARK: - Folding

    /// The accents `unicode61 remove_diacritics 2` drops after any letter, such
    /// as the stress mark in "за́мок". (NFC has already joined "и" and its breve.)
    private static func isDroppedMark(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.value {
        case 0x300...0x304, 0x306...0x30C, 0x30F, 0x311, 0x31B, 0x323...0x328, 0x32D...0x32E, 0x330...0x331: true
        default: false
        }
    }

    /// "é" → "e"; a scalar that is not an accented a-z stays as it is.
    private static func withoutLatinMark(_ scalar: Unicode.Scalar) -> Unicode.Scalar {
        guard (0xC0...0x24F).contains(scalar.value) || (0x1E00...0x1EFF).contains(scalar.value),
              let base = String(scalar).decomposedStringWithCanonicalMapping.unicodeScalars.first,
              base.isASCII else { return scalar }
        return base
    }

    // MARK: - Excerpt

    private static let excerptLength = 80

    private static func isWordCharacter(_ character: Character) -> Bool {
        character.unicodeScalars.first.map(isLetterOrDigit) ?? false
    }

    /// The text before the match, without the word the cut went through.
    private static func cutStart(_ lead: Substring, of text: String) -> String {
        var lead = lead
        let previous = text[..<lead.startIndex].last
        if let previous, isWordCharacter(previous) { lead = lead.drop(while: isWordCharacter) }
        return (previous == nil ? "" : "…") + oneLine(lead.drop(while: \.isWhitespace))
    }

    /// The text after the match, without the word the cut went through.
    private static func cutEnd(_ tail: Substring, of text: String) -> String {
        var tail = tail
        let next = text[tail.endIndex...].first
        if let next, isWordCharacter(next) {
            while let last = tail.last, isWordCharacter(last) { tail.removeLast() }
        }
        while let last = tail.last, last.isWhitespace { tail.removeLast() }
        return oneLine(tail) + (next == nil ? "" : "…")
    }

    private static func oneLine(_ text: Substring) -> String {
        String(text.map { $0.isNewline ? " " : $0 })
    }
}

/// The words of one recording outside its transcript, folded once per refresh.
package struct RecordingHaystack: Equatable, Sendable {
    fileprivate let words: [String]

    package init(title: String, eventTitle: String?, notes: String?, people: [String]) {
        words = ([title, eventTitle, notes].compactMap { $0 } + people).flatMap(RecordingSearch.words)
    }
}

/// Where outside its title a recording matched, and the text to show for it.
package struct RecordingPlace: Equatable, Sendable {
    package enum Source: Sendable { case event, people, notes, transcript }

    package struct Excerpt: Equatable, Sendable {
        package let text: String
        /// The matched word in `text`.
        package let match: Range<String.Index>
    }

    package let source: Source
    package let excerpt: Excerpt

    package init(source: Source, excerpt: Excerpt) {
        self.source = source
        self.excerpt = excerpt
    }
}
