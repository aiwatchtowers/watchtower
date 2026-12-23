import ChatWire
import Foundation
import WatchtowerChatText

/// One composer field's chips over its surface's plain draft (#2833 §4.2, D7). The platform text view holds `display`
/// (chip labels in place of their payloads) and its undo stack; this mirrors it. The surface's binding holds the
/// expanded text and is the source of truth (§4.3): the field writes it only from a user edit (`edited`), and an
/// outside write (`external`) re-derives the display from it, never writing back.
public struct ComposerFieldState: Equatable {
    /// The text the field shows: the draft with each live chip's label in place of its payload.
    public var display: String
    public var chips: ComposerChips
    /// The bound text `display` stands for: the last value the field wrote into the binding or took from it. A
    /// binding change equal to it is the field's own write coming back (or a repeat), so nothing to do.
    public private(set) var lastWritten: String
    /// The cache key these chips belong to (D8): the field stores them under it and re-seeds when it changes.
    public private(set) var key: String?

    /// A field over `bound`. With `chips` (a cache entry, D8) their payloads found in `bound` show as labels again;
    /// without, the display is `bound` as it is.
    public init(bound: String, chips: ComposerChips = .init()) {
        var chips = chips
        display = chips.payloads.isEmpty ? bound : chips.retokenize(bound)
        self.chips = chips
        lastWritten = bound
    }

    /// The field over `bound` as it first shows: with `key`, the chips `cache` keeps for it, read synchronously so
    /// the first frame already shows them; without, the raw text.
    @MainActor
    public static func initial(bound: String, key: String?, cache: ComposerChipsCache) -> Self {
        var state = key.flatMap { cache.chips(for: $0) }.map { Self(bound: bound, chips: $0) } ?? Self(bound: bound)
        state.key = key
        return state
    }

    /// The chips with the key they belong to, as one value: the cache stores from this snapshot, so a key change
    /// and a chip change in one update never put one draft's chips under another's key.
    public struct CacheEntry: Equatable {
        public let key: String?
        public let chips: ComposerChips
    }

    public var cacheEntry: CacheEntry {
        CacheEntry(key: key, chips: chips)
    }

    /// The field's key changed while its view stayed (a surface reusing one field for another draft): start over
    /// from `key`'s cached chips, so one draft's payloads never show or get stored under another's key.
    @MainActor
    public mutating func follow(key: String?, bound: String, cache: ComposerChipsCache) {
        guard key != self.key else { return }
        self = .initial(bound: bound, key: key, cache: cache)
    }

    // MARK: - Edits

    /// The text view changed `display` (typing, a paste, undo, a chip action): returns the expanded text for the
    /// binding.
    public mutating func edited(display: String) -> String {
        self.display = display
        lastWritten = chips.expand(display)
        return lastWritten
    }

    public enum PasteResult: Equatable {
        /// Insert the pasted text as it is.
        case plain
        /// Insert this: the stored chip's label, with a link's surrounding whitespace and a text's trailing line
        /// breaks (the payload drops them) kept around it as text, so the expanded paste is the pasted text.
        case chip(String)
    }

    /// A paste or text drop (D10): a long text or a long link becomes a chip whose label the caller inserts; the
    /// Workchat's long text (`inlinePastes`) is its own token, so plain here.
    public mutating func paste(text: String, inlinePastes: Bool) -> PasteResult {
        switch ComposerPasteRoute.route(isImage: false, text: text, inlinePastes: inlinePastes) {
        case .fieldChip: .chip(chips.add(.text(text), avoiding: display) + String(text.reversed().prefix { $0.isNewline }.reversed()))
        case .linkChip: .chip(linkChip(text))
        case .plain, .token, .chip: .plain
        }
    }

    /// A pasted link as its label, the whitespace around the URL (the route's own split) left as text so the
    /// expanded paste is unchanged.
    private mutating func linkChip(_ text: String) -> String {
        guard let parts = ComposerPasteRoute.linkParts(text) else { return text }
        return String(parts.leading) + chips.add(.link(String(parts.url)), avoiding: display) + String(parts.trailing)
    }

    public enum ExternalResult: Equatable {
        /// The binding holds what the display stands for.
        case none
        /// Insert this at the end of the text view (text added from outside): its undo stack stays (D12).
        case append(String)
        /// Set the text view's whole string to this.
        case replace(String)
    }

    /// The binding changed to `bound`. The display follows it: empty clears the display and makes the payloads
    /// dormant (a send or a switch to an empty draft: a label typed afterwards stays text, while switching back to a
    /// draft holding a payload's text brings its chip back); an appended tail that spells
    /// no chip is appended; anything else is re-derived with `retokenize`, chips surviving where their exact text is
    /// still there. Never asks for a binding write, so the field and an outside writer cannot ping-pong.
    public mutating func external(bound: String) -> ExternalResult {
        guard bound != lastWritten else { return .none }
        defer { lastWritten = bound }
        if bound.isEmpty {
            chips.sleep()
            display = ""
            return .replace("")
        }
        if bound.hasPrefix(lastWritten) {
            let tail = String(bound.dropFirst(lastWritten.count))
            let appended = display + tail
            var probe = chips
            if probe.retokenize(tail) == tail, chips.expand(appended) == bound,
               chips.liveNumbers(in: appended) == chips.liveNumbers(in: display) {
                display = appended
                return .append(tail)
            }
        }
        display = chips.retokenize(bound)
        return .replace(display)
    }

    /// "Expand to text" on live chip `number` (D2): the display with its payload in place of the label; nil when it
    /// is not live. Returns the chips this forgot, for `undoExpand`. The text view applies the new display and
    /// reports it through `edited`; the expanded text does not change.
    public mutating func expandChip(_ number: Int) -> [ComposerChipEntry]? {
        guard let result = chips.expandChip(number, in: display) else { return nil }
        display = result.display
        return result.forgotten
    }

    /// Undo of `expandChip`, as one step: the old display back and the chips it forgot restored.
    public mutating func undoExpand(display: String, forgotten: [ComposerChipEntry]) {
        chips.restore(forgotten)
        self.display = display
    }

    // MARK: - Reading

    public func expandedText() -> String {
        chips.expand(display)
    }

    /// The payload of live chip `number`; nil when it is not live.
    public func chipText(_ number: Int) -> String? {
        guard liveRange(of: number) != nil else { return nil }
        return chips.payloads[number]?.payload
    }

    /// Where live chip `number`'s label sits in `display` (UTF-16); nil when it is not live.
    public func liveRange(of number: Int) -> NSRange? {
        live.first { $0.number == number }?.range
    }

    /// The largest live text chip while the expanded text is past `ChatLimits` (G4): the one the attach link turns
    /// into a file. nil within the limit.
    public var overLimitChip: Int? { overLimitChip(hostOverLimit: false) }

    /// `overLimitChip` under the host's verdict on the message it sends (`ChatComposerFieldConfig.overLimit`: the
    /// quotes and all, as Send checks it), or the field's own text past the limit.
    public func overLimitChip(hostOverLimit: Bool) -> Int? {
        guard hostOverLimit || !ChatLimits.textFits(expandedText()) else { return nil }
        return live.compactMap { item -> (number: Int, length: Int)? in
            guard case .text(let text)? = chips.payloads[item.number] else { return nil }
            return (item.number, ChatLimits.textLength(text))
        }
        .max { $0.length != $1.length ? $0.length < $1.length : $0.number > $1.number }?
        .number
    }

    // MARK: - Picker

    /// The expanded text for the `@`/`/` picker at bound `cursor`: the real text, except that a trigger reaching
    /// into a chip's payload has its trigger character masked (same UTF-16 length, so offsets hold), so no picker
    /// opens inside a payload. Never written anywhere.
    public func pickerText(cursor: Int) -> String {
        var units = Array(expandedText().utf16)
        let mask = UInt16(UInt8(ascii: "x"))
        while let trigger = blockedTrigger(in: String(decoding: units, as: UTF16.self), cursor: cursor) {
            units[trigger.start] = mask
        }
        return String(decoding: units, as: UTF16.self)
    }

    /// True when the picker trigger before bound `cursor` reaches into a chip's payload: the key is not the
    /// picker's (Enter sends).
    public func pickerBlocked(cursor: Int) -> Bool {
        blockedTrigger(in: expandedText(), cursor: cursor) != nil
    }

    /// The trigger before `cursor` in `text` when the range it replaces overlaps a chip's payload.
    private func blockedTrigger(in text: String, cursor: Int) -> ComposerTrigger? {
        guard let trigger = MentionTokenizer.activeSkill(text: text, cursor: cursor)
            ?? MentionTokenizer.activeMention(text: text, cursor: cursor) else { return nil }
        return payloadRanges.contains { $0.location < cursor && NSMaxRange($0) > trigger.start } ? trigger : nil
    }

    /// Display range `range` with each whole live chip in it as its payload: what Copy and Cut put on the
    /// pasteboard. nil when it holds no whole chip.
    public func expandedText(of range: NSRange) -> String? {
        let inside = live.filter { NSIntersectionRange($0.range, range).length == $0.range.length && $0.range.length > 0 }
        guard !inside.isEmpty, NSMaxRange(range) <= (display as NSString).length else { return nil }
        let result = NSMutableString(string: (display as NSString).substring(with: range))
        for item in inside.reversed() {
            guard let payload = chips.payloads[item.number]?.payload else { continue }
            result.replaceCharacters(in: NSRange(location: item.range.location - range.location, length: item.range.length),
                                     with: payload)
        }
        return result as String
    }

    /// Each live chip's payload range in the expanded text (UTF-16).
    private var payloadRanges: [NSRange] {
        var shift = 0
        return live.map { item in
            defer { shift += item.payloadLength - item.range.length }
            return NSRange(location: item.range.location + shift, length: item.payloadLength)
        }
    }

    // MARK: - Offsets (UTF-16)

    /// The bound offset of a display caret: shifted by each live chip before it; a caret inside a label maps to the
    /// chip's end.
    public func boundOffset(forDisplay offset: Int) -> Int {
        var shift = 0
        for item in live {
            guard offset > item.range.location else { break }
            if offset < NSMaxRange(item.range) { return item.range.location + shift + item.payloadLength }
            shift += item.payloadLength - item.range.length
        }
        return offset + shift
    }

    /// The display offset of a bound caret: a caret inside a payload maps to its label's end.
    public func displayOffset(forBound offset: Int) -> Int {
        var shift = 0
        for item in live {
            let start = item.range.location + shift
            guard offset > start else { break }
            if offset < start + item.payloadLength { return NSMaxRange(item.range) }
            shift += item.payloadLength - item.range.length
        }
        return offset - shift
    }

    /// The live chips in display order: number, label range and payload length (UTF-16).
    private var live: [(number: Int, range: NSRange, payloadLength: Int)] {
        let numbers = Dictionary(chips.labels.map { ($1, $0) }, uniquingKeysWith: min)
        let text = display as NSString
        return chips.liveRanges(in: display).compactMap { range in
            guard let number = numbers[text.substring(with: range)],
                  let payload = chips.payloads[number]?.payload else { return nil }
            return (number, range, payload.utf16.count)
        }
    }
}
