import ChatWire
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The field's chips over the surface's plain draft (#2833 §4.2–§4.4): the field writes the expanded text, an outside
/// write re-derives the display, and the field never writes the binding back from one.
@MainActor
final class ComposerFieldStateTests: XCTestCase {
    /// A pasted log of `lines` lines, each tagged so two logs never share text.
    private func log(_ lines: Int, tag: String = "a") -> String {
        (1...lines).map { "\(tag) log line \($0)" }.joined(separator: "\n")
    }

    /// A field with `text` pasted into an empty draft; returns the chip's label.
    private func pasted(_ text: String, into state: inout ComposerFieldState) -> String {
        guard case .chip(let label) = state.paste(text: text, inlinePastes: false) else {
            XCTFail("a long paste is a chip")
            return ""
        }
        return label
    }

    // MARK: - Edits and outside writes

    func testEditedWritesExpandedText() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        XCTAssertEqual(label, "[Pasted text #1 +20 lines]")
        XCTAssertEqual(state.edited(display: "see " + label), "see " + log(20))
        XCTAssertEqual(state.lastWritten, "see " + log(20))
        XCTAssertEqual(state.display, "see " + label)
    }

    func testShortPasteIsPlain() {
        var state = ComposerFieldState(bound: "")
        XCTAssertEqual(state.paste(text: "hello", inlinePastes: false), .plain)
        XCTAssertTrue(state.chips.payloads.isEmpty)
    }

    func testWorkchatLongPasteIsLeftToItsToken() {
        var state = ComposerFieldState(bound: "")
        XCTAssertEqual(state.paste(text: log(20), inlinePastes: true), .plain)
        XCTAssertTrue(state.chips.payloads.isEmpty)
    }

    func testLinkPasteIsALinkChip() {
        var state = ComposerFieldState(bound: "")
        let url = "https://example.com/acme/widgets/pull/1169/files?tab=diff"
        XCTAssertEqual(state.paste(text: url, inlinePastes: false), .chip("[Link #1: example.com › pull/1169]"))
        XCTAssertEqual(state.edited(display: "[Link #1: example.com › pull/1169] ok"), url + " ok")
    }

    func testExternalClearKeepsPayloads() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: label)
        XCTAssertEqual(state.external(bound: ""), .replace(""))
        XCTAssertEqual(state.display, "")
        XCTAssertEqual(state.chips.payloads[1], .text(log(20)), "a send or a switch to an empty draft keeps the chip")
        XCTAssertEqual(pasted(log(30, tag: "b"), into: &state), "[Pasted text #2 +30 lines]", "numbers stay unique")
    }

    func testSwitchToAnEmptyDraftAndBackBringsTheChipBack() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let first = state.edited(display: "see " + label)
        XCTAssertEqual(state.external(bound: ""), .replace(""))
        XCTAssertEqual(state.external(bound: first), .replace("see " + label))
    }

    func testLabelTypedAfterASendStaysText() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: label)
        _ = state.external(bound: "")
        XCTAssertEqual(state.edited(display: label), label, "a dormant chip never expands a typed label")
        XCTAssertEqual(state.expandedText(), label)
        XCTAssertNil(state.liveRange(of: 1))
    }

    func testLinkPasteWithAZeroWidthSpaceKeepsThePastedText() {
        let url = "https://example.com/acme/widgets/pull/1169/files?tab=diff"
        for text in ["\u{200B}" + url, url + "\u{200B}", "\u{200B} " + url + " \u{200B}"] {
            var state = ComposerFieldState(bound: "")
            guard case .chip(let insert) = state.paste(text: text, inlinePastes: false) else {
                return XCTFail("a long link with zero-width edges is a chip")
            }
            XCTAssertEqual(state.chips.payloads[1], .link(url), "the stored address has no U+200B")
            XCTAssertEqual(state.edited(display: insert), text)
        }
    }

    func testPasteSkipsANumberWhoseLabelIsTypedInTheDraft() {
        let typed = "[Pasted text #1 +20 lines]"
        var state = ComposerFieldState(bound: typed)
        let label = pasted(log(20), into: &state)
        XCTAssertEqual(label, "[Pasted text #2 +20 lines]")
        let expanded = state.edited(display: typed + " " + label)
        XCTAssertEqual(expanded, typed + " " + log(20), "the paste lands once and the typed text stays")
    }

    func testLinkPasteKeepsTheWhitespaceAroundTheURL() {
        var state = ComposerFieldState(bound: "")
        let url = "https://example.com/acme/widgets/pull/1169/files?tab=diff"
        let pasted = "  " + url + " \n"
        guard case .chip(let insert) = state.paste(text: pasted, inlinePastes: false) else {
            return XCTFail("a long link is a chip")
        }
        XCTAssertEqual(insert, "  [Link #1: example.com › pull/1169] \n")
        XCTAssertEqual(state.chips.payloads[1], .link(url))
        XCTAssertEqual(state.edited(display: insert), pasted)
    }

    func testRemainderKeepsChipsOfTextTypedMeanwhile() {
        var state = ComposerFieldState(bound: "")
        let first = pasted(log(20, tag: "x"), into: &state)
        let second = pasted(log(30, tag: "y"), into: &state)
        _ = state.edited(display: "A \(first) B \(second)")
        XCTAssertEqual(state.external(bound: " B " + log(30, tag: "y")), .replace(" B \(second)"))
        XCTAssertEqual(state.display, " B \(second)")
        XCTAssertEqual(state.expandedText(), " B " + log(30, tag: "y"))
    }

    func testChipAtEndSurvivesRemainderTrim() {
        var state = ComposerFieldState(bound: "")
        let insertion = pasted(log(20) + "\n\n", into: &state)
        XCTAssertTrue(insertion.hasSuffix("]\n\n"), "the paste's line breaks follow the label as text")
        let label = String(insertion.dropLast(2))
        let expanded = state.edited(display: "see " + label)
        XCTAssertEqual(state.chipText(1), log(20), "the payload's trailing line breaks are not stored")
        XCTAssertFalse(expanded.hasSuffix("\n"), "the payload's trailing line breaks are not stored")
        XCTAssertEqual(state.expandedText(), "see " + log(20))
        let sent = expanded.trimmingCharacters(in: .whitespacesAndNewlines)
        XCTAssertEqual(sent, expanded, "the model's trim takes nothing off the chip")
        XCTAssertEqual(ChatComposerModel.remainder(of: expanded, after: sent), "")
    }

    /// A long paste ending in a line break, into the middle of a draft: the model gets exactly the pasted text, the
    /// break included (the payload drops it, the field keeps it after the label).
    func testLongPasteKeepsItsTrailingLineBreaks() {
        var state = ComposerFieldState(bound: "tail")
        let pastedText = log(20) + "\n"
        let insertion = pasted(pastedText, into: &state)
        XCTAssertEqual(state.edited(display: insertion + "tail"), pastedText + "tail")
        var two = ComposerFieldState(bound: "head tail")
        let breaks = pasted(log(20, tag: "b") + "\n\n", into: &two)
        XCTAssertEqual(two.edited(display: "head " + breaks + "tail"), "head " + log(20, tag: "b") + "\n\ntail")
    }

    /// Copy and Cut of a display range (the phone's): each whole live chip in it as its payload, a label cut in part
    /// as text; nil when it holds no whole chip (the platform's own copy then).
    func testExpandedTextOfARangeExpandsWholeChipsOnly() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: "see " + label + " end")
        let length = (label as NSString).length
        XCTAssertEqual(state.expandedText(of: NSRange(location: 0, length: 4 + length + 4)), "see " + log(20) + " end")
        XCTAssertEqual(state.expandedText(of: NSRange(location: 4, length: length)), log(20))
        XCTAssertNil(state.expandedText(of: NSRange(location: 5, length: 6)), "part of a label is text")
        XCTAssertNil(state.expandedText(of: NSRange(location: 0, length: 3)))
    }

    func testAppendKeepsUndo() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let written = state.edited(display: "see " + label)
        let chips = state.chips
        XCTAssertEqual(state.external(bound: written + " dictated"), .append(" dictated"))
        XCTAssertEqual(state.chips, chips)
        XCTAssertEqual(state.display, "see \(label) dictated")
    }

    func testAppendSpellingALabelIsAReplace() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let written = state.edited(display: label)
        guard case .replace = state.external(bound: written + " " + label) else {
            return XCTFail("a tail that spells a live label would double it: the display is rebuilt")
        }
        XCTAssertEqual(state.expandedText(), written + " " + label)
    }

    func testRefusedSendKeepsChips() async {
        let client = FakeChatClient()
        let conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        defer { conversation.stop() }
        let composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        composer.draft = state.edited(display: "see " + label)
        client.respond { _ in .refused(code: "invalid", message: "No.") }
        await composer.send()
        XCTAssertEqual(composer.draft, "see " + log(20), "the model keeps the draft")
        XCTAssertEqual(state.external(bound: composer.draft), .none)
        XCTAssertEqual(state.display, "see " + label)
    }

    func testFreshFieldWithoutKeyShowsRawBoundText() {
        let state = ComposerFieldState(bound: log(20))
        XCTAssertEqual(state.display, log(20))
        XCTAssertEqual(state.expandedText(), log(20))
    }

    func testDuplicatePastesKeepBothChips() {
        var state = ComposerFieldState(bound: "")
        let first = pasted(log(20), into: &state)
        let second = pasted(log(20), into: &state)
        XCTAssertNotEqual(first, second)
        let expanded = state.edited(display: "\(first) and \(second)")
        XCTAssertEqual(expanded, log(20) + " and " + log(20))
        XCTAssertEqual(state.external(bound: "x" + expanded), .replace("x\(first) and \(second)"))
        XCTAssertEqual(state.chips.liveNumbers(in: state.display), [1, 2])
    }

    func testUndoBringsChipBack() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: "see " + label)
        XCTAssertEqual(state.edited(display: "see "), "see ")
        XCTAssertEqual(state.edited(display: "see " + label), "see " + log(20), "the payload was kept")
        XCTAssertTrue(state.expandedText().contains(log(20)))
    }

    func testNoPingPong() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let written = state.edited(display: label)
        XCTAssertEqual(state.external(bound: written), .none, "the field's own write comes back as nothing to do")
        XCTAssertEqual(state.lastWritten, written)
        let outside = "from the model"
        XCTAssertEqual(state.external(bound: outside), .replace(outside))
        XCTAssertEqual(state.expandedText(), outside, "the display mirrors the outside write; nothing to write back")
        XCTAssertEqual(state.external(bound: outside), .none, "the same value again is nothing to do")
    }

    // MARK: - Offsets

    func testPickerGetsBoundTextAndOffset() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let display = label + " @ab"
        _ = state.edited(display: display)
        let caret = display.utf16.count
        XCTAssertEqual(state.boundOffset(forDisplay: caret), log(20).utf16.count + 4)
        XCTAssertEqual(state.displayOffset(forBound: log(20).utf16.count + 4), caret)
    }

    func testOffsetsBeforeInsideAndAfterAChip() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: "ab" + label + "cd")
        let labelLength = label.utf16.count
        let payloadLength = log(20).utf16.count
        XCTAssertEqual(state.boundOffset(forDisplay: 1), 1)
        XCTAssertEqual(state.boundOffset(forDisplay: 2), 2, "a caret before the label stays put")
        XCTAssertEqual(state.boundOffset(forDisplay: 5), 2 + payloadLength, "inside the label → the chip's end")
        XCTAssertEqual(state.boundOffset(forDisplay: 2 + labelLength + 1), 2 + payloadLength + 1)
        XCTAssertEqual(state.displayOffset(forBound: 7), 2 + labelLength, "inside the payload → the label's end")
        XCTAssertEqual(state.displayOffset(forBound: 2 + payloadLength + 2), 2 + labelLength + 2)
    }

    // MARK: - Chip actions

    func testChipTextAndLiveRange() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: "see " + label)
        XCTAssertEqual(state.chipText(1), log(20))
        XCTAssertEqual(state.liveRange(of: 1), NSRange(location: 4, length: label.utf16.count))
        _ = state.edited(display: "see ")
        XCTAssertNil(state.chipText(1))
        XCTAssertNil(state.liveRange(of: 1))
    }

    func testExpandThenUndoKeepsTheTextAndBringsTheChipBack() throws {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: "see " + label)
        let before = state.display
        let expanded = state.expandedText()
        let forgotten = try XCTUnwrap(state.expandChip(1))
        XCTAssertEqual(state.display, "see " + log(20))
        XCTAssertEqual(state.expandedText(), expanded)
        XCTAssertNil(state.liveRange(of: 1))
        state.undoExpand(display: before, forgotten: forgotten)
        XCTAssertEqual(state.display, before)
        XCTAssertEqual(state.expandedText(), expanded)
        XCTAssertNotNil(state.liveRange(of: 1), "the chip is live again")
        XCTAssertNil(state.expandChip(7), "no live chip 7")
    }

    // MARK: - Over the limit

    func testOverLimitChipIsTheLargestLiveTextChip() {
        var state = ComposerFieldState(bound: "")
        let small = pasted(String(repeating: "s", count: 3_000), into: &state)
        let big = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars), into: &state)
        _ = state.edited(display: small)
        XCTAssertNil(state.overLimitChip, "within the limit")
        _ = state.edited(display: small + big)
        XCTAssertEqual(state.overLimitChip, 2)
    }

    /// The host's verdict (the composed message: quotes and all, as Send checks it) decides the offer: a chip whose
    /// field text fits is offered once the host says the message is over; a field over by itself is offered either way.
    func testHostOverLimitDecidesTheAttachOffer() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars - 10), into: &state)
        _ = state.edited(display: label)
        XCTAssertNil(state.overLimitChip, "the field text alone fits")
        XCTAssertNil(state.overLimitChip(hostOverLimit: false), "the host says it fits and so does the field")
        XCTAssertEqual(state.overLimitChip(hostOverLimit: true), 1, "the composed message is over")
        let second = pasted(String(repeating: "c", count: 3_000), into: &state)
        _ = state.edited(display: label + second)
        XCTAssertEqual(state.overLimitChip, 1)
        XCTAssertEqual(state.overLimitChip(hostOverLimit: false), 1, "the field's own text is over")
    }

    /// A chip that fits alone, in a message the host says is over: the link attaches it and its label leaves.
    func testOverLimitAttachFollowsTheHostVerdict() async {
        var initial = ComposerFieldState(bound: "")
        let label = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars - 10), into: &initial)
        var bound = initial.edited(display: "see " + label)
        var state = initial
        let stateBinding = Binding(get: { state }, set: { state = $0 })
        let boundBinding = Binding(get: { bound }, set: { bound = $0 })
        var attached = 0
        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding, hostOverLimit: false) { _, _ in
            attached += 1
            return true
        }
        XCTAssertEqual(attached, 0, "the host says it fits: nothing to attach")
        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding, hostOverLimit: true) { _, _ in
            attached += 1
            return true
        }
        XCTAssertEqual(attached, 1)
        XCTAssertEqual(bound, "see ", "the model gets the text without the attached payload")
    }

    /// The AI chat hands the field its Send verdict: a draft that fits plus a quote that does not is over.
    func testComposerViewPassesTheComposedMessageVerdict() {
        let conversation = ChatConversationModel(client: FakeChatClient(), conversationID: 7, clock: ManualClock())
        defer { conversation.stop() }
        let model = ChatComposerModel(conversation: conversation)
        model.draft = String(repeating: "b", count: ChatLimits.maxTextScalars - 10)
        let field = ChatComposerFieldConfig(placeholder: "Message")
        XCTAssertEqual(ChatComposerView.fieldConfig(field, model: model).overLimit, false)
        model.quotes = [ChatQuoteDraft(quote: String(repeating: "q", count: 100), comment: "")]
        XCTAssertFalse(model.fits)
        XCTAssertEqual(ChatComposerView.fieldConfig(field, model: model).overLimit, true)
    }

    func testOverLimitAttachRemovesChipOnlyWhenTaken() async {
        var initial = ComposerFieldState(bound: "")
        let label = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars + 1), into: &initial)
        var bound = initial.edited(display: "see " + label)
        var state = initial
        let stateBinding = Binding(get: { state }, set: { state = $0 })
        let boundBinding = Binding(get: { bound }, set: { bound = $0 })
        var attached: [(Data, String)] = []

        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding) { data, name in
            attached.append((data, name))
            return false
        }
        XCTAssertEqual(attached.count, 1)
        XCTAssertEqual(attached.first?.1, PasteClassifier.pastedTextName)
        XCTAssertEqual(attached.first.flatMap { String(bytes: $0.0, encoding: .utf8) }, state.chipText(1))
        XCTAssertEqual(state.display, "see " + label, "refused: the chip stays")

        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding) { _, _ in true }
        XCTAssertEqual(state.display, "see ")
        XCTAssertEqual(bound, "see ", "the label leaves through the field's own write")
        XCTAssertEqual(state.lastWritten, "see ")
    }

    func testOverLimitAttachKeepsALabelEditedAwayMeanwhile() async {
        var initial = ComposerFieldState(bound: "")
        let label = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars + 1), into: &initial)
        var bound = initial.edited(display: label)
        var state = initial
        let stateBinding = Binding(get: { state }, set: { state = $0 })
        let boundBinding = Binding(get: { bound }, set: { bound = $0 })
        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding) { _, _ in
            bound = stateBinding.wrappedValue.edited(display: "typed over it")
            return true
        }
        XCTAssertEqual(state.display, "typed over it")
        XCTAssertEqual(bound, "typed over it")
    }

    func testOverLimitAttachKeepsABindingChangeMadeDuringTheAwait() async {
        var initial = ComposerFieldState(bound: "")
        let label = pasted(String(repeating: "b", count: ChatLimits.maxTextScalars + 1), into: &initial)
        var bound = initial.edited(display: "see " + label)
        var state = initial
        let stateBinding = Binding(get: { state }, set: { state = $0 })
        let boundBinding = Binding(get: { bound }, set: { bound = $0 })
        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding) { _, _ in
            bound += " and dictated"
            return true
        }
        XCTAssertEqual(bound, "see  and dictated", "the outside change survives; the label still leaves")
        XCTAssertEqual(state.display, "see  and dictated")
        XCTAssertEqual(state.lastWritten, bound)
    }

    func testOverLimitAttachAcrossADraftSwitchLeavesTheNewDraftAlone() async {
        let cache = ComposerChipsCache()
        var initial = ComposerFieldState.initial(bound: "", key: "a", cache: cache)
        let payload = String(repeating: "b", count: ChatLimits.maxTextScalars + 1)
        let label = pasted(payload, into: &initial)
        var bound = initial.edited(display: "see " + label)
        var state = initial
        let stateBinding = Binding(get: { state }, set: { state = $0 })
        let boundBinding = Binding(get: { bound }, set: { bound = $0 })
        // B, the draft switched to meanwhile, holds the same text under its own chip #1.
        var other = ComposerChips()
        _ = other.add(.text(payload))
        cache.store(other, for: "b")
        await ChatComposerField.attachOverLimit(state: stateBinding, bound: boundBinding) { _, _ in
            bound = "draft b: " + payload
            state.follow(key: "b", bound: bound, cache: cache)
            return true
        }
        XCTAssertEqual(bound, "draft b: " + payload, "the attach never edits B")
        XCTAssertEqual(state.key, "b")
        XCTAssertEqual(state.display, "draft b: " + label)
    }

    // MARK: - Picker

    func testPickerIgnoresATriggerInsideAChipPayload() {
        var state = ComposerFieldState(bound: "")
        let payload = log(20) + "\nping @alice"
        let label = pasted(payload, into: &state)
        let bound = state.edited(display: label)
        let cursor = state.boundOffset(forDisplay: label.utf16.count)
        XCTAssertEqual(cursor, bound.utf16.count)
        XCTAssertNotNil(MentionTokenizer.activeMention(text: bound, cursor: cursor), "the raw text has a trigger")
        XCTAssertTrue(state.pickerBlocked(cursor: cursor), "Enter still sends")
        let text = state.pickerText(cursor: cursor)
        XCTAssertEqual(text.utf16.count, bound.utf16.count)
        XCTAssertNil(MentionTokenizer.activeMention(text: text, cursor: cursor), "no picker opens")
    }

    func testPickerSeesATriggerTypedAfterAChip() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20) + "\nping @alice", into: &state)
        let bound = state.edited(display: label + " @bo")
        let cursor = bound.utf16.count
        XCTAssertFalse(state.pickerBlocked(cursor: cursor))
        XCTAssertEqual(state.pickerText(cursor: cursor), bound, "the picker scans the real text")
        XCTAssertEqual(MentionTokenizer.activeMention(text: bound, cursor: cursor)?.query, "bo")
    }

    func testPickerOpensRightAfterAChipEndingInWhitespace() {
        for end in [" ", "\t"] {
            var state = ComposerFieldState(bound: "")
            let label = pasted(log(20) + "\nlast" + end, into: &state)
            let bound = state.edited(display: label + "@alice")
            let cursor = bound.utf16.count
            XCTAssertFalse(state.pickerBlocked(cursor: cursor))
            XCTAssertEqual(MentionTokenizer.activeMention(text: state.pickerText(cursor: cursor), cursor: cursor)?.query,
                           "alice")
        }
    }

    func testPickerSeesAMentionTypedRightBeforeALinkChip() {
        var state = ComposerFieldState(bound: "")
        let label = pasted("https://example.com/acme/widgets/pull/1169/files?tab=diff", into: &state)
        let bound = state.edited(display: "@bob" + label)
        let cursor = state.boundOffset(forDisplay: 4)
        XCTAssertEqual(cursor, 4)
        XCTAssertFalse(state.pickerBlocked(cursor: cursor))
        XCTAssertEqual(state.pickerText(cursor: cursor), bound)
        XCTAssertEqual(MentionTokenizer.activeMention(text: bound, cursor: cursor)?.query, "bob")
    }

    // MARK: - Cache

    func testCacheSaveUsesTheKeyItsChipsBelongTo() {
        let cache = ComposerChipsCache()
        var state = ComposerFieldState.initial(bound: "", key: "a", cache: cache)
        let label = pasted(log(20), into: &state)
        _ = state.edited(display: label)
        let snapshotA = state.cacheEntry
        state.follow(key: "b", bound: "the other draft", cache: cache)
        cache.save(snapshotA)
        cache.save(state.cacheEntry)
        XCTAssertEqual(cache.chips(for: "a"), snapshotA.chips)
        XCTAssertNil(cache.chips(for: "b"), "A's chips never land under B's key")
    }

    func testKeyChangeReseedsFromTheNewKeysCache() {
        let cache = ComposerChipsCache()
        var state = ComposerFieldState.initial(bound: "", key: "a", cache: cache)
        let label = pasted(log(20), into: &state)
        let first = state.edited(display: "see " + label)
        cache.store(state.chips, for: "a")

        state.follow(key: "b", bound: first, cache: cache)
        XCTAssertEqual(state.key, "b")
        XCTAssertTrue(state.chips.payloads.isEmpty, "a's payloads never cross to b")
        XCTAssertEqual(state.display, first)

        state.follow(key: "a", bound: first, cache: cache)
        XCTAssertEqual(state.display, "see " + label)
        let same = state
        state.follow(key: "a", bound: "ignored", cache: cache)
        XCTAssertEqual(state, same, "the same key keeps the field as it is")
    }

    func testNilKeyNeverReadsCache() {
        let cache = ComposerChipsCache()
        var chips = ComposerChips()
        _ = chips.add(.text(log(20)))
        cache.store(chips, for: "k")
        let state = ComposerFieldState.initial(bound: log(20), key: nil, cache: cache)
        XCTAssertEqual(state.display, log(20))
    }

    func testInitialReadsCacheSynchronously() {
        let cache = ComposerChipsCache()
        var chips = ComposerChips()
        let label = chips.add(.text(log(20)))
        cache.store(chips, for: "k")
        let state = ComposerFieldState.initial(bound: "see " + log(20), key: "k", cache: cache)
        XCTAssertEqual(state.display, "see " + label)
        XCTAssertEqual(state.lastWritten, "see " + log(20))
    }

    func testRebuiltFieldRestoresChipsFromCache() throws {
        let cache = ComposerChipsCache()
        var field = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &field)
        let expanded = field.edited(display: "see " + label)
        cache.store(field.chips, for: "k")
        let rebuilt = ComposerFieldState(bound: expanded, chips: try XCTUnwrap(cache.chips(for: "k")))
        XCTAssertEqual(rebuilt.display, "see " + label)
    }

    func testConversationSwitchKeepsOtherDraftsChips() {
        var state = ComposerFieldState(bound: "")
        let label = pasted(log(20), into: &state)
        let first = state.edited(display: "see " + label)
        XCTAssertEqual(state.external(bound: "the other draft"), .replace("the other draft"))
        XCTAssertEqual(state.external(bound: first), .replace("see " + label), "the label returns")
    }
}
