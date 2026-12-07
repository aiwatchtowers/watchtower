#if os(macOS)
import AppKit
import ChatWire
import WatchtowerChatText
import WatchtowerDesign
import XCTest
@testable import ChatUI

/// Spec 2026-11-24-workchat-polish §2 and 2026-11-26-chat-text-highlights: the agent's text in a highlighting feed gets
/// its refs, hashes, resolved paths, commands, dates and times and `PR #N` / `ask #N` phrases in their `SyntaxTint` —
/// the foreground only, never in a link or in inline code that is not one whole span — and only there.
@MainActor
final class AgentTextHighlightTests: XCTestCase {
    private let markdown = """
    Round 3 of #2188 is ready (67a59755a). Run `make test` or `foo bar`, see [#12](https://example.com) \
    and internal/a.go or docs/missing.md
    """

    private func runText(_ text: String) -> NSAttributedString {
        let segments = MarkdownRunBuilder.segments(MarkdownDocument.parse(text))
        guard case let .textRun(run) = segments.first else {
            XCTFail("one text run expected")
            return NSAttributedString()
        }
        return MarkdownRunText.attributed(run, links: InlineLinkContext(codeLinks: false, navScreens: []))
    }

    private func attributes(of needle: String, in text: NSAttributedString) -> [NSAttributedString.Key: Any] {
        let range = (text.string as NSString).range(of: needle)
        XCTAssertNotEqual(range.location, NSNotFound, needle)
        guard range.location != NSNotFound else { return [:] }
        var effective = NSRange()
        let attributes = text.attributes(at: range.location, effectiveRange: &effective)
        if attributes[.agentHighlight] != nil {
            XCTAssertEqual(effective, range, "the span covers exactly \(needle)")
        }
        return attributes
    }

    private func kind(of needle: String, in text: NSAttributedString) -> AgentTextHighlights.Kind? {
        (attributes(of: needle, in: text)[.agentHighlight] as? AgentTextHighlightBox)?.span.kind
    }

    func testSpansGetTheirTintAndNothingElse() {
        let base = runText(markdown)
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { $0 == "internal/a.go" }
        XCTAssertEqual(kind(of: "#2188", in: text), .ref(2188))
        XCTAssertEqual(kind(of: "67a59755a", in: text), .hash)
        XCTAssertEqual(kind(of: "make test", in: text), .command)
        XCTAssertEqual(kind(of: "internal/a.go", in: text), .path)
        XCTAssertNil(kind(of: "foo bar", in: text), "inline code that is no command stays plain")
        XCTAssertNil(kind(of: "#12", in: text), "a link is never highlighted")
        XCTAssertNil(kind(of: "docs/missing.md", in: text), "a path that does not resolve stays plain")

        let tints: [(String, NSColor)] = [
            ("#2188", NSColor(SyntaxTint.ref)), ("67a59755a", NSColor(SyntaxTint.hash)),
            ("make test", NSColor(SyntaxTint.command)), ("internal/a.go", NSColor(SyntaxTint.path))
        ]
        for (needle, tint) in tints {
            let attributes = attributes(of: needle, in: text)
            XCTAssertEqual(attributes[.foregroundColor] as? NSColor, tint, needle)
            // D3: no weight, no background, no underline at rest; hashes and paths in the base font's monospaced
            // design (mock 04), refs and commands in the base font (a command is inline code, already monospaced).
            let baseFont = self.attributes(of: needle, in: base)[.font] as? NSFont
            let monospaced = needle == "67a59755a" || needle == "internal/a.go"
            XCTAssertEqual(attributes[.font] as? NSFont,
                           monospaced ? baseFont.map(AgentTextHighlightRender.monospaced) : baseFont, needle)
            if monospaced, let font = attributes[.font] as? NSFont {
                XCTAssertTrue(font.fontDescriptor.symbolicTraits.contains(.monoSpace), needle)
                XCTAssertEqual(font.pointSize, baseFont?.pointSize, needle)
            }
            XCTAssertNil(attributes[.backgroundColor], needle)
            XCTAssertNil(attributes[.underlineStyle], needle)
        }
    }

    func testNothingToColourKeepsTheRunText() {
        let base = runText("Nothing to see here, `foo bar` and docs/missing.md.")
        XCTAssertTrue(AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false } === base)
    }

    func testTheColouredTextIsMemoisedPerResolvedPaths() {
        let base = runText(markdown)
        let first = AgentTextHighlightRender.highlighted(base, clickable: true) { $0 == "internal/a.go" }
        XCTAssertTrue(AgentTextHighlightRender.highlighted(base, clickable: true) { $0 == "internal/a.go" } === first)
        let both = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in true }
        XCTAssertFalse(both === first)
        XCTAssertEqual(kind(of: "docs/missing.md", in: both), .path)
    }

    private func context(role: String, highlighting: AgentTextHighlighting?) -> ChatPartContext {
        ChatPartContext(message: ChatFeed.Message(id: 1, role: role, text: "#1", createdAt: .distantPast),
                        agentTextHighlighting: highlighting)
    }

    /// A path candidate that does not resolve leaves the ref inside it coloured; one that resolves takes it.
    func testARefInsideAnUnresolvedPathKeepsItsColour() {
        let base = runText("Round 3 of #2201/T2 is ready")
        let unresolved = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertEqual(kind(of: "#2201", in: unresolved), .ref(2201))
        let resolved = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in true }
        XCTAssertEqual(kind(of: "2201/T2", in: resolved), .path)
    }

    private func color(of needle: String, in text: NSAttributedString) -> NSColor? {
        attributes(of: needle, in: text)[.foregroundColor] as? NSColor
    }

    /// Spec 2026-11-26 §1: inline code that is one whole span takes that kind's tint and click.
    func testInlineCodeHashGetsItsTintAndClick() {
        let base = runText("Landed as `4d434597` today")
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertNotNil(base.attribute(.markdownInlineCode, at: (base.string as NSString).range(of: "4d434597").location,
                                       effectiveRange: nil))
        XCTAssertEqual(color(of: "4d434597", in: text), NSColor(SyntaxTint.hash))
        XCTAssertEqual(kind(of: "4d434597", in: text), .hash)
    }

    /// D1: a date and an `ask #N` are coloured and carry no click; the `#990` is the phrase's, not a ref.
    func testColourOnlyKindsCarryNoClick() {
        let base = runText("since 2026-11-16, ask #990")
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertEqual(color(of: "2026-11-16", in: text), NSColor(SyntaxTint.time))
        XCTAssertEqual(color(of: "ask #990", in: text), NSColor(SyntaxTint.ref))
        XCTAssertNil(attributes(of: "2026-11-16", in: text)[.agentHighlight])
        XCTAssertNil(attributes(of: "ask #990", in: text)[.agentHighlight])
        XCTAssertNil(attributes(of: "#990", in: text)[.agentHighlight])
        XCTAssertEqual(AgentTextHighlightRender.scan(base).map(\.span.kind), [.time, .ask(990)])
    }

    func testMultiTokenInlineCodeStaysPlain() {
        let base = runText("Set `marking_started: \"2026-11-16\"` first")
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in true }
        XCTAssertTrue(text === base, "no span: the run text is unchanged")
        XCTAssertEqual(color(of: "2026-11-16", in: text), color(of: "2026-11-16", in: base))
    }

    func testADateInsideAResolvingPathTakesThePathColour() {
        let base = runText("Wrote logs/2026-11-16.txt now")
        let path = (base.string as NSString).range(of: "logs/2026-11-16.txt")
        let resolved = AgentTextHighlightRender.highlighted(base, clickable: true) { $0 == "logs/2026-11-16.txt" }
        var effective = NSRange()
        let pathColor = resolved.attribute(.foregroundColor, at: path.location, effectiveRange: &effective) as? NSColor
        XCTAssertEqual(pathColor, NSColor(SyntaxTint.path))
        XCTAssertEqual(effective, path, "the whole path, the date inside it too, takes the path colour")
        resolved.enumerateAttribute(.foregroundColor, in: NSRange(location: 0, length: resolved.length)) { value, _, _ in
            XCTAssertNotEqual(value as? NSColor, NSColor(SyntaxTint.time))
        }

        let unresolved = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        let date = (base.string as NSString).range(of: "2026-11-16")
        let dateColor = unresolved.attribute(.foregroundColor, at: date.location, effectiveRange: &effective) as? NSColor
        XCTAssertEqual(dateColor, NSColor(SyntaxTint.time))
        XCTAssertEqual(effective, date, "only the date is coloured")
    }

    func testOnlyACompletedPlainSingleClickFires() {
        let span = NSRange(location: 4, length: 5)
        XCTAssertTrue(HighlightClick.fires(clickCount: 1, modifiers: [], selectionLength: 0, down: span, up: span))
        XCTAssertTrue(HighlightClick.fires(clickCount: 1, modifiers: [.capsLock], selectionLength: 0, down: span, up: span))
        XCTAssertFalse(HighlightClick.fires(clickCount: 1, modifiers: [], selectionLength: 3, down: span, up: span),
                       "a drag selected text")
        XCTAssertFalse(HighlightClick.fires(clickCount: 1, modifiers: [], selectionLength: 0, down: span, up: nil),
                       "released off the span")
        XCTAssertFalse(HighlightClick.fires(clickCount: 1, modifiers: [], selectionLength: 0, down: span,
                                            up: NSRange(location: 20, length: 3)), "released on another span")
        XCTAssertFalse(HighlightClick.fires(clickCount: 2, modifiers: [], selectionLength: 0, down: span, up: span))
        XCTAssertFalse(HighlightClick.fires(clickCount: 3, modifiers: [], selectionLength: 0, down: span, up: span))
        for modifier: NSEvent.ModifierFlags in [.shift, .control, .command, .option] {
            XCTAssertFalse(HighlightClick.fires(clickCount: 1, modifiers: modifier, selectionLength: 0, down: span, up: span))
        }
    }

    private func textView(
        _ text: String? = nil, onHighlight: ((AgentTextHighlights.Span) -> Void)?
    ) -> (MarkdownRunTextView, [DispatchWorkItem]) {
        let view = MarkdownRunTextView.make()
        view.onHighlight = onHighlight
        view.show(AgentTextHighlightRender.highlighted(runText(text ?? markdown), clickable: true) {
            $0 == "internal/a.go"
        })
        return (view, [])
    }

    /// A single click runs after the double-click interval; the second click of a double click drops it.
    func testASecondClickDropsTheWaitingSingleClick() throws {
        var opened: [String] = []
        var scheduled: [DispatchWorkItem] = []
        let (view, _) = textView { opened.append($0.text) }
        view.scheduleClick = { scheduled.append($0) }
        let span = AgentTextHighlights.spans(inPlain: "#2188")[0]

        view.clickBegan(clickCount: 1)
        view.clickEnded(span)
        view.clickBegan(clickCount: 2) // the second click of a double click
        try XCTUnwrap(scheduled.first).perform()
        XCTAssertEqual(opened, [], "a double click never opens")

        view.clickBegan(clickCount: 1)
        view.clickEnded(span)
        view.clickBegan(clickCount: 1) // a new single click elsewhere leaves the first to run
        try XCTUnwrap(scheduled.last).perform()
        XCTAssertEqual(opened, ["#2188"])
    }

    /// Click A, then click B: A's action runs and leaves B's slot alone, so a double click on B still drops B
    /// (review round 3).
    func testAnEarlierClickLeavesALaterClicksSlot() throws {
        var opened: [String] = []
        var scheduled: [DispatchWorkItem] = []
        let (view, _) = textView { opened.append($0.text) }
        view.scheduleClick = { scheduled.append($0) }
        let spanA = AgentTextHighlights.spans(inPlain: "#2188")[0]
        let spanB = AgentTextHighlights.spans(inPlain: "#2189")[0]
        view.clickBegan(clickCount: 1)
        view.clickEnded(spanA)
        view.clickBegan(clickCount: 1)
        view.clickEnded(spanB)
        scheduled[0].perform()
        XCTAssertEqual(opened, ["#2188"])
        view.clickBegan(clickCount: 2) // the second click on B
        scheduled[1].perform()
        XCTAssertEqual(opened, ["#2188"], "the double click on B opens nothing")
    }

    func testWithoutAnActionTheSpansAreInert() throws {
        var scheduled: [DispatchWorkItem] = []
        let (view, _) = textView(onHighlight: nil)
        view.scheduleClick = { scheduled.append($0) }
        view.clickEnded(AgentTextHighlights.spans(inPlain: "#2188")[0])
        XCTAssertEqual(scheduled.count, 0)
        XCTAssertEqual(view.accessibilityCustomActions()?.count ?? 0, 0)
    }

    func testVoiceOverGetsAnActionPerSpan() throws {
        var opened: [String] = []
        let (view, _) = textView { opened.append($0.text) }
        let actions = try XCTUnwrap(view.accessibilityCustomActions())
        XCTAssertEqual(actions.map(\.name), ["Show #2188 on the board", "Copy 67a59755a", "Copy make test",
                                             "Open internal/a.go"])
        _ = actions[3].handler?()
        XCTAssertEqual(opened, ["internal/a.go"])
    }

    /// The hover underline is drawn, never stored: a copy of the text carries none.
    func testTheHoverUnderlineStaysOutOfTheText() throws {
        let (view, _) = textView { _ in }
        let storage = try XCTUnwrap(view.textStorage)
        let range = (storage.string as NSString).range(of: "#2188")
        view.setHoveredHighlight(range)
        XCTAssertNil(storage.attribute(.underlineStyle, at: range.location, effectiveRange: nil))
        view.setHoveredHighlight(nil)
    }

    func testOnlyTheAgentsTextInAHighlightingFeed() {
        XCTAssertNotNil(MessageHighlighting(context(role: "assistant", highlighting: AgentTextHighlighting())))
        XCTAssertNil(MessageHighlighting(context(role: "assistant", highlighting: nil)))
        XCTAssertNil(MessageHighlighting(context(role: "user", highlighting: AgentTextHighlighting())))
        XCTAssertNil(ChatFeedContext().agentTextHighlighting, "the AI chat and the phone stay plain by default")
    }

    func testAFeedPassesItsHighlightingToThePartContext() {
        var opened: [AgentTextHighlights.Span] = []
        var feed = ChatFeedContext()
        feed.agentTextHighlighting = AgentTextHighlighting(
            resolvesPath: { path, messageID in path == "a/b.go" && messageID == 1 },
            openHighlight: { span, messageID in
                XCTAssertEqual(messageID, 1)
                opened.append(span)
            })
        let message = ChatFeed.Message(id: 1, role: "assistant", text: "", createdAt: .distantPast)
        let rows = ChatFeedRows(messages: [message], context: feed)
        let highlighting = MessageHighlighting(rows.partContext(message))
        XCTAssertEqual(highlighting?.resolvesPath("a/b.go"), true)
        XCTAssertEqual(highlighting?.resolvesPath("c.go"), false)
        let span = AgentTextHighlights.spans(inPlain: "#7")[0]
        highlighting?.open?(span)
        XCTAssertEqual(opened, [span])
    }

    /// Spec 2026-11-26 "Opt-in": a chat that opts in with the empty value gets the colours, no paths and no clicks.
    func testAnEmptyValueColoursWithoutPathsOrClicks() throws {
        let highlighting = try XCTUnwrap(MessageHighlighting(context(role: "assistant",
                                                                     highlighting: AgentTextHighlighting())))
        XCTAssertNil(highlighting.open)
        let text = highlighting.highlighted(runText(markdown))
        XCTAssertEqual(color(of: "67a59755a", in: text), NSColor(SyntaxTint.hash))
        XCTAssertNotEqual(color(of: "internal/a.go", in: text), NSColor(SyntaxTint.path))
        text.enumerateAttribute(.agentHighlight, in: NSRange(location: 0, length: text.length)) { value, _, _ in
            XCTAssertNil(value, "no span carries a click")
        }
    }

    /// C3: a ref in inline code takes the ref tint and a click, as in plain text.
    func testInlineCodeRefGetsItsTintAndClick() {
        let text = AgentTextHighlightRender.highlighted(runText("Merged `#2188` today"), clickable: true) { _ in false }
        XCTAssertEqual(color(of: "#2188", in: text), NSColor(SyntaxTint.ref))
        XCTAssertEqual(kind(of: "#2188", in: text), .ref(2188))
    }

    /// C3: a path in inline code is coloured only when it resolves.
    func testInlineCodePathIsColouredOnlyWhenItResolves() {
        let base = runText("Edited `internal/a.go` now")
        let resolved = AgentTextHighlightRender.highlighted(base, clickable: true) { $0 == "internal/a.go" }
        XCTAssertEqual(color(of: "internal/a.go", in: resolved), NSColor(SyntaxTint.path))
        XCTAssertEqual(kind(of: "internal/a.go", in: resolved), .path)
        let unresolved = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertNotEqual(color(of: "internal/a.go", in: unresolved), NSColor(SyntaxTint.path))
        XCTAssertNil(kind(of: "internal/a.go", in: unresolved))
    }

    /// A hash in inline code keeps the code's own font: no second monospace pass.
    func testAHashInInlineCodeKeepsTheCodesFont() {
        let base = runText("Landed as `4d434597` today")
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertEqual(attributes(of: "4d434597", in: text)[.font] as? NSFont,
                       attributes(of: "4d434597", in: base)[.font] as? NSFont)
        XCTAssertEqual(color(of: "4d434597", in: text), NSColor(SyntaxTint.hash))
    }

    /// Final review A1: a ref in inline code right after `PR` / `ask` is that phrase: the PR/ask colour, no click.
    func testARefInCodeAfterAPhraseWordIsThePhrase() {
        let base = runText("Merged PR `#1124`, answered in ask `#990`, task `#12`")
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        for needle in ["#1124", "#990"] {
            XCTAssertNil(attributes(of: needle, in: text)[.agentHighlight], needle)
            XCTAssertEqual(color(of: needle, in: text), NSColor(SyntaxTint.ref), needle)
        }
        XCTAssertEqual(kind(of: "#12", in: text), .ref(12), "after another word the code ref still opens")
        XCTAssertEqual(AgentTextHighlightRender.scan(base).map(\.span.kind), [.pullRequest(1124), .ask(990), .ref(12)])
    }

    /// A link whose text ends in `PR` / `ask` before a code ref is the phrase too: ``[PR](url) `#7` `` does not open
    /// target #7. A link with other text leaves the code ref opening.
    func testARefInCodeAfterAPhraseLinkIsThePhrase() {
        let base = runText(
            "See [PR](https://example.com/pull/7) `#7`, the [ask](https://example.com/a) `#9` and [docs](https://example.com) `#5`"
        )
        XCTAssertEqual(AgentTextHighlightRender.scan(base).map(\.span.kind), [.pullRequest(7), .ask(9), .ref(5)])
        let text = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        XCTAssertNil(attributes(of: "#7", in: text)[.agentHighlight])
        XCTAssertEqual(kind(of: "#5", in: text), .ref(5))
    }

    /// Code text before code counts as a phrase word too; a long run before the phrase word does not hide it.
    func testARefInCodeAfterPhraseCodeOrALongRunIsThePhrase() {
        let long = String(repeating: "a long sentence before it, ", count: 4)
        let base = runText("see `PR` `#12`, then `#13` `#14`; \(long)ask `#15`")
        XCTAssertEqual(AgentTextHighlightRender.scan(base).map(\.span.kind), [.pullRequest(12), .ref(13), .ref(14), .ask(15)])
    }

    /// The text read before inline code is bounded and cut on whole characters; a phrase word far back does not count.
    func testTheTextBeforeCodeIsBounded() {
        let string = ("PR " + String(repeating: "👍", count: 40) + " ") as NSString
        let before = AgentTextHighlightRender.textBefore(string.length, in: string)
        XCTAssertLessThanOrEqual((before as NSString).length, AgentTextHighlightRender.phraseLookback)
        let marks = ("x" + String(repeating: "\u{0301}", count: 500) + " ") as NSString
        XCTAssertEqual(AgentTextHighlightRender.textBefore(marks.length, in: marks), " ", "a long character cut is left out")
        XCTAssertFalse(before.contains("PR"))
        XCTAssertEqual(before.unicodeScalars.filter { $0.properties.isEmoji }.count, before.count - 1, "no half emoji")
        XCTAssertEqual(AgentTextHighlightRender.textBefore(0, in: string), "")
    }

    /// Final review A4: `clickable` is part of the memo key — the same run rendered clickable and not differs.
    func testClickableIsPartOfTheMemoKey() {
        let base = runText("Merged #4242 today")
        let clickable = AgentTextHighlightRender.highlighted(base, clickable: true) { _ in false }
        let inert = AgentTextHighlightRender.highlighted(base, clickable: false) { _ in false }
        XCTAssertNotNil(attributes(of: "#4242", in: clickable)[.agentHighlight])
        XCTAssertNil(attributes(of: "#4242", in: inert)[.agentHighlight])
        XCTAssertFalse(clickable.isEqual(to: inert))

        let other = runText("Merged #4343 today")
        let inertFirst = AgentTextHighlightRender.highlighted(other, clickable: false) { _ in false }
        let clickableSecond = AgentTextHighlightRender.highlighted(other, clickable: true) { _ in false }
        XCTAssertNil(attributes(of: "#4343", in: inertFirst)[.agentHighlight])
        XCTAssertNotNil(attributes(of: "#4343", in: clickableSecond)[.agentHighlight])
    }

    /// Final review A4: VoiceOver offers an action for the spans that open only, never a date or an `ask #N`.
    func testVoiceOverSkipsColourOnlySpans() throws {
        let (view, _) = textView("Fixed #12 on 2026-11-16, ask #990") { _ in }
        let actions = try XCTUnwrap(view.accessibilityCustomActions())
        XCTAssertEqual(actions.map(\.name), ["Show #12 on the board"])
    }
}
#endif
