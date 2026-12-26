import XCTest
@testable import WatchtowerChatText

/// The composer's chips (#2833 §4.1): numbered labels in the display text, payloads kept by the field, a chip live
/// only while its exact label occurs once, and `retokenize` turning an expanded text back into labels.
final class ComposerChipsTests: XCTestCase {
    private func log(_ lines: Int) -> String {
        (1...lines).map { "line \($0)" }.joined(separator: "\n")
    }

    private let url = "https://example.com/acme/watchtower/pull/1169/files"

    func testAddNumbersNeverReused() {
        var c = ComposerChips()
        XCTAssertEqual(c.add(.text(log(20))), "[Pasted text #1 +20 lines]")
        _ = c.add(.link(url))
        XCTAssertEqual(c.labels[2], "[Link #2: example.com › pull/1169]")
        XCTAssertEqual(c.add(.text("x\n")).hasPrefix("[Pasted text #3"), true)
        XCTAssertEqual(c.lastNumber, 3)
    }

    func testTrailingNewlinesStripped() {
        var c = ComposerChips()
        XCTAssertEqual(c.add(.text("a\nb\n\n")), "[Pasted text #1 +2 lines]")
        XCTAssertEqual(c.payloads[1], .text("a\nb"))
        _ = c.add(.text("c\r\n"))
        XCTAssertEqual(c.payloads[2], .text("c"))
    }

    func testPayloadOfEachKind() {
        XCTAssertEqual(ComposerChip.text("a").payload, "a")
        XCTAssertEqual(ComposerChip.link(url).payload, url)
    }

    func testExpandReplacesOnlyLiveLabels() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        let typed = "[Pasted text #9 +3 lines]"
        XCTAssertEqual(c.expand("hi \(label) there \(typed)"), "hi \(log(15)) there \(typed)")
    }

    func testDoubledLabelIsNoChip() {
        var c = ComposerChips()
        let label = c.add(.link(url))
        let display = "\(label) and \(label)"
        XCTAssertEqual(c.liveNumbers(in: display), [])
        XCTAssertEqual(c.liveRanges(in: display), [])
        XCTAssertEqual(c.expand(display), display)
        XCTAssertEqual(c.payloads[1], .link(url))
    }

    func testRemovingTheCopyRestoresTheChip() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        XCTAssertEqual(c.liveNumbers(in: "\(label) \(label)"), [])
        XCTAssertEqual(c.liveNumbers(in: "\(label) "), [1])
    }

    func testLiveRangesAreUTF16AndInOrder() {
        var c = ComposerChips()
        let first = c.add(.text(log(15)))
        let second = c.add(.link(url))
        let display = "Привет 👋 \(second) и \(first)"
        let ns = display as NSString
        XCTAssertEqual(c.liveRanges(in: display), [ns.range(of: second), ns.range(of: first)])
        XCTAssertEqual(c.liveNumbers(in: display), [1, 2])
        XCTAssertEqual(c.expand(display), "Привет 👋 \(url) и \(log(15))")
    }

    func testDeletionRangeAtLabelEnd() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        let display = "👋 \(label) tail"
        let range = (display as NSString).range(of: label)
        XCTAssertEqual(c.deletionRange(backwardFrom: NSMaxRange(range), in: display), range)
        XCTAssertNil(c.deletionRange(backwardFrom: NSMaxRange(range) - 1, in: display))
        XCTAssertNil(c.deletionRange(backwardFrom: (display as NSString).length, in: display))
        XCTAssertNil(c.deletionRange(backwardFrom: NSMaxRange(range), in: display + label), "a doubled label is text")
    }

    func testRetokenizeAbsentPayloadStaysStored() {
        var c = ComposerChips()
        _ = c.add(.text(log(15)))
        XCTAssertEqual(c.retokenize("plain"), "plain")
        XCTAssertEqual(c.payloads.count, 1)
    }

    func testRetokenizeReplacesEachPayloadByItsLabel() {
        var c = ComposerChips()
        let text = c.add(.text(log(15)))
        let link = c.add(.link(url))
        XCTAssertEqual(c.retokenize("see \(url) and 👋 \(log(15))"), "see \(link) and 👋 \(text)")
    }

    func testRetokenizeDuplicatePayloadsInOrder() {
        var c = ComposerChips()
        let first = c.add(.text(log(15)))
        let second = c.add(.text(log(15)))
        XCTAssertEqual(c.retokenize("\(log(15))\n\(log(15))"), "\(first)\n\(second)")
    }

    func testRetokenizeTextHeldMoreOftenThanPastedStaysText() {
        var c = ComposerChips()
        _ = c.add(.link(url))
        XCTAssertEqual(c.retokenize("\(url) \(url)"), "\(url) \(url)")
    }

    func testRetokenizeFewerOccurrencesThanEqualPayloads() {
        var c = ComposerChips()
        let first = c.add(.text(log(15)))
        _ = c.add(.text(log(15)))
        XCTAssertEqual(c.retokenize("a \(log(15))"), "a \(first)")
    }

    func testRetokenizePrefixRemoved() {
        var c = ComposerChips()
        _ = c.add(.text(log(15)))
        let second = c.add(.link(url))
        XCTAssertEqual(c.retokenize("\(url) tail"), "\(second) tail")
        XCTAssertEqual(c.payloads.count, 2)
    }

    func testRetokenizeAppendedText() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        XCTAssertEqual(c.retokenize("\(log(15)) and more"), "\(label) and more")
    }

    func testRetokenizeNeverChipsAPayloadWhoseLabelIsTyped() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        var other = c
        let both = "\(log(15)) and \(label)"
        let display = c.retokenize(both)
        XCTAssertEqual(display, both)
        XCTAssertEqual(c.expand(display), both)
        XCTAssertTrue(c.payloads.isEmpty, "the payload behind a typed label is dropped")
        let labelOnly = "see \(label)"
        let shown = other.retokenize(labelOnly)
        XCTAssertEqual(other.expand(shown), labelOnly, "a typed label is no chip")
    }

    func testRetokenizeKeepsAChipWhoseLabelIsInsideAnotherPayload() {
        var c = ComposerChips()
        let first = c.add(.text(log(20)))
        let second = c.add(.text(log(15) + "\n" + first))
        let display = "\(first) \(second)"
        let bound = c.expand(display)
        XCTAssertEqual(c.retokenize(bound), display)
        XCTAssertEqual(Set(c.payloads.keys), [1, 2])
        XCTAssertEqual(c.expand(display), bound)
    }

    func testLinkLabelDropsBracketsInsideGraphemeClusters() throws {
        var c = ComposerChips()
        let text = c.add(.text(log(20)))
        let path = "\u{0600}[Pasted[ text #1 +20 lines]\u{FE0F}"
        let encoded = try XCTUnwrap(path.addingPercentEncoding(withAllowedCharacters: .alphanumerics))
        let url = "https://example.com/" + encoded
        let link = c.add(.link(url))
        XCTAssertFalse(link.dropFirst().unicodeScalars.dropLast().contains { $0 == "[" || $0 == "]" }, link)
        let display = "\(text) \(link)"
        XCTAssertEqual(c.liveNumbers(in: display), [1, 2])
        XCTAssertEqual(c.expand(display), "\(log(20)) \(url)")
    }

    func testRetokenizeGroupsPayloadsByExactText() {
        var c = ComposerChips()
        let composed = "caf\u{E9} " + log(15)
        let decomposed = "cafe\u{301} " + log(15)
        let first = c.add(.text(composed))
        let second = c.add(.text(decomposed))
        let bound = "\(composed)\n\(decomposed)"
        let display = c.retokenize(bound)
        XCTAssertEqual(display, "\(first)\n\(second)")
        XCTAssertEqual(c.expand(display), bound)
    }

    func testLinkLabelCannotHoldAnotherChipsLabel() {
        var c = ComposerChips()
        let text = c.add(.text(log(20)))
        XCTAssertEqual(text, "[Pasted text #1 +20 lines]")
        let link = c.add(.link("https://example.com/%5BPasted%20text%20%231%20+20%20lines%5D"))
        XCTAssertFalse(link.dropFirst().dropLast().contains { $0 == "[" || $0 == "]" }, link)
        let display = "\(text) \(link)"
        XCTAssertEqual(c.liveNumbers(in: display), [1, 2])
        XCTAssertEqual(c.expand(display), "\(log(20)) https://example.com/%5BPasted%20text%20%231%20+20%20lines%5D")
    }

    func testExpandChipKeepsTheExpandedTextWhenItsPayloadHoldsALiveLabel() throws {
        var c = ComposerChips()
        let first = c.add(.text(log(20)))
        let second = c.add(.text(log(15) + "\n" + first))
        let display = "\(first) \(second)"
        let bound = c.expand(display)
        let expanded = try XCTUnwrap(c.expandChip(2, in: display)).display
        XCTAssertEqual(c.expand(expanded), bound, "expanding a chip never changes the expanded text")
        XCTAssertEqual(c.liveNumbers(in: expanded), [])
    }

    func testExpandChipNeverRevivesAStoredLabelItsPayloadHolds() throws {
        var c = ComposerChips()
        let gone = c.add(.text(log(20)))
        let holder = c.add(.text(log(15) + "\n" + gone))
        let display = "see \(holder)"
        let bound = c.expand(display)
        let expanded = try XCTUnwrap(c.expandChip(2, in: display)).display
        XCTAssertEqual(c.expand(expanded), bound)
        XCTAssertNil(c.payloads[1], "a stored chip whose label the expansion spells is forgotten")
        XCTAssertNotNil(c.payloads[2], "the expanded chip stays stored for undo (D11)")
    }

    func testExpandChipOfAPlainChip() throws {
        var c = ComposerChips()
        let label = c.add(.link(url))
        XCTAssertEqual(c.expandChip(1, in: "x \(label) y")?.display, "x \(url) y")
        XCTAssertEqual(c.expandChip(1, in: "x \(label) y")?.forgotten, [])
        XCTAssertNil(c.expandChip(1, in: "x \(label) \(label)"), "a dead chip has nothing to expand")
        XCTAssertNil(c.expandChip(7, in: "x"))
    }

    func testExpandChipUndoBringsTheForgottenChipBack() throws {
        var c = ComposerChips()
        let first = c.add(.text(log(20)))
        let second = c.add(.text(log(15) + "\n" + first))
        let display = "\(first) \(second)"
        let bound = c.expand(display)
        let step = try XCTUnwrap(c.expandChip(2, in: display))
        XCTAssertEqual(step.forgotten.map(\.number), [1])
        c.restore(step.forgotten)
        XCTAssertEqual(c.liveNumbers(in: display), [1, 2], "the undo step brings chip 1 back (D11)")
        XCTAssertEqual(c.expand(display), bound)
    }

    private func lines(_ range: ClosedRange<Int>) -> String {
        range.map { "line \($0)" }.joined(separator: "\n")
    }

    func testRetokenizePartialOverlapKeepsTheEarlierMatch() {
        var c = ComposerChips()
        let first = c.add(.text(lines(1...30)))
        let second = c.add(.text(lines(31...60)))
        _ = c.add(.text(lines(6...55)))
        let bound = "\(lines(1...30))\n\(lines(31...60))"
        let display = c.retokenize(bound)
        XCTAssertEqual(display, "\(first)\n\(second)", "a longer payload beats only the matches inside it")
        XCTAssertEqual(c.expand(display), bound)
    }

    func testRetokenizeExcludesOneAmbiguousGroupAtATime() {
        var c = ComposerChips()
        let a = lines(1...15)
        _ = c.add(.text(a))
        let second = c.add(.text(lines(21...40)))
        let third = c.add(.text(lines(6...40)))
        let bound = "\(lines(1...40))\n\(a)\n\(a)\n\(lines(21...40))"
        let display = c.retokenize(bound)
        XCTAssertEqual(display, "\(lines(1...5))\n\(third)\n\(a)\n\(a)\n\(second)",
                       "only A is held too often; B is judged again once C hides its embedded copy")
        XCTAssertEqual(c.expand(display), bound)
    }

    func testRetokenizeRestoresAPasteHoldingAnOlderChipsPayload() {
        var c = ComposerChips()
        let link = c.add(.link(url))
        let log1 = log(15) + "\nfetched " + url
        let log2 = log(16) + "\nnote " + link
        let first = c.add(.text(log1))
        let second = c.add(.text(log2))
        let bound = "\(log1)\n\(log2)"
        let display = c.retokenize(bound)
        XCTAssertEqual(display, "\(first)\n\(second)", "the outer paste wins over a payload nested in it")
        XCTAssertEqual(c.expand(display), bound)
    }

    func testResetDropsPayloadsButNeverReusesNumbers() {
        var c = ComposerChips()
        _ = c.add(.text(log(15)))
        c.reset()
        XCTAssertTrue(c.payloads.isEmpty)
        XCTAssertTrue(c.labels.isEmpty)
        XCTAssertEqual(c.add(.link(url)), "[Link #2: example.com › pull/1169]")
    }

    func testSleepKeepsPayloadsDormantUntilRetokenizeFindsThem() {
        var c = ComposerChips()
        let label = c.add(.text(log(15)))
        c.sleep()
        XCTAssertEqual(c.dormant, [1])
        XCTAssertEqual(c.expand(label), label, "a typed label of a dormant chip stays text")
        XCTAssertTrue(c.liveNumbers(in: label).isEmpty)
        XCTAssertEqual(c.retokenize("see " + log(15)), "see " + label, "its text brings the chip back")
        XCTAssertTrue(c.dormant.isEmpty)
        XCTAssertEqual(c.expand("see " + label), "see " + log(15))
    }

    /// What ⌘Z after a send wakes: every payload not dormant, live or not (a removed chip's own ⌘Z comes later).
    func testAwakeEntriesHoldEveryPayloadNotDormant() {
        var c = ComposerChips()
        let first = c.add(.text(log(15)))
        let second = c.add(.link(url))
        XCTAssertEqual(c.awakeEntries.map(\.number), [1, 2], "the second is not in any display, still awake")
        XCTAssertEqual(c.awakeEntries.map(\.label), [first, second])
        XCTAssertEqual(c.awakeEntries.map(\.chip), [.text(log(15)), .link(url)])
        let woken = c.awakeEntries
        c.sleep()
        XCTAssertTrue(c.awakeEntries.isEmpty)
        c.restore(woken)
        XCTAssertEqual(c.liveNumbers(in: first + " " + second), [1, 2])
    }

    func testAddAvoidsALabelAlreadyInTheDisplay() {
        var c = ComposerChips()
        let typed = PasteTokens.textLabel(1, lines: 15)
        XCTAssertEqual(c.add(.text(log(15)), avoiding: typed), PasteTokens.textLabel(2, lines: 15))
    }
}
