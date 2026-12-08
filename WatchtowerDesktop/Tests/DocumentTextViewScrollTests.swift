import XCTest
import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// #179: commenting must keep the text where the owner scrolled it.
@MainActor
final class DocumentTextViewScrollTests: XCTestCase {
    private let markdown = (1...200).map { index in
        "Paragraph \(index) about the retry budget, the rollout plan, the error budget, "
            + "the on-call rotation and everything else a long document wraps over several lines."
    }
    .joined(separator: "\n\n")

    private func makeView(_ doc: RenderedDocument) -> (NSScrollView, NSTextView, DocumentTextView.Coordinator) {
        let parent = DocumentTextView(text: NSAttributedString(), contentID: "",
                                      selection: .constant(DocumentSelectionCarry.none)) { _ in }
        let coordinator = parent.makeCoordinator()
        let scroll = DocumentTextView.makeScrollView(horizontalInset: 16)
        scroll.frame = NSRect(x: 0, y: 0, width: 400, height: 300)
        let textView = scroll.documentView as! NSTextView // swiftlint:disable:this force_cast
        textView.delegate = coordinator
        coordinator.apply(attributed(doc), contentID: "a", to: textView)
        coordinator.observeGeometry(of: scroll)
        if let container = textView.textContainer { textView.layoutManager?.ensureLayout(for: container) }
        return (scroll, textView, coordinator)
    }

    private func attributed(_ doc: RenderedDocument, highlight: NSRange? = nil) -> NSAttributedString {
        DocumentAttributedString.make(doc, highlights: highlight.map { [1: $0] } ?? [:], activeThreadID: 1)
    }

    private func scrollTop(_ scroll: NSScrollView) -> CGFloat { scroll.contentView.bounds.minY }

    private func scrolled(_ scroll: NSScrollView, to y: CGFloat) {
        scroll.contentView.scroll(to: NSPoint(x: 0, y: y))
        scroll.reflectScrolledClipView(scroll.contentView)
    }

    func testTheViewIsTextKit1FromTheStart() throws {
        let textView = try XCTUnwrap(DocumentTextView.makeScrollView(horizontalInset: 16).documentView as? NSTextView)
        XCTAssertNil(textView.textLayoutManager, "a mid-session TextKit 2 → 1 switch re-lays the text out under the owner")
    }

    func testAHighlightChangeKeepsTheScrollPosition() {
        let doc = DocumentRendering.render(markdown)
        let (scroll, textView, coordinator) = makeView(doc)
        scrolled(scroll, to: 2000)
        let range = (doc.text as NSString).range(of: "Paragraph 120 about")
        coordinator.apply(attributed(doc, highlight: range), contentID: "a", to: textView)
        XCTAssertEqual(scrollTop(scroll), 2000, accuracy: 1)
    }

    func testSelectingTextKeepsTheScrollPosition() {
        let doc = DocumentRendering.render(markdown)
        let (scroll, textView, _) = makeView(doc)
        scrolled(scroll, to: 2000)
        textView.setSelectedRange((doc.text as NSString).range(of: "Paragraph 120 about"))
        _ = DocumentTextView.Coordinator.visibleSelectionRect(textView)
        XCTAssertEqual(scrollTop(scroll), 2000, accuracy: 1)
    }

    func testARerenderOfTheSameTextKeepsThePositionAndNewTextStartsAtTheTop() {
        let doc = DocumentRendering.render(markdown)
        let (scroll, textView, coordinator) = makeView(doc)
        scrolled(scroll, to: 2000)
        coordinator.apply(attributed(doc), contentID: "b", to: textView)
        XCTAssertEqual(scrollTop(scroll), 2000, accuracy: 1, "an unchanged file re-read under a new render id stays put")
        coordinator.apply(attributed(DocumentRendering.render("Another document.")), contentID: "c", to: textView)
        XCTAssertEqual(scrollTop(scroll), 0, accuracy: 1)
    }

    /// AppKit's own behaviour, pinned because the comment list opening
    /// beside the text depends on it.
    func testANarrowerViewKeepsTheTopLineInView() throws {
        let doc = DocumentRendering.render(markdown)
        let (scroll, textView, _) = makeView(doc)
        let layout = try XCTUnwrap(textView.layoutManager)
        let target = (doc.text as NSString).range(of: "Paragraph 120 about")
        let lineTop = layout.lineFragmentRect(forGlyphAt: layout.glyphIndexForCharacter(at: target.location), effectiveRange: nil)
            .minY + textView.textContainerOrigin.y
        scrolled(scroll, to: lineTop)
        XCTAssertEqual(ReadingAnchor.top(of: textView)?.character, target.location)

        scroll.frame.size.width = 240 // the comments panel opens beside the text
        let restored = expectation(description: "restored after the resize's layout")
        DispatchQueue.main.async { restored.fulfill() }
        wait(for: [restored], timeout: 2)
        let after = ReadingAnchor.top(of: textView)
        let paragraph = (doc.text as NSString).paragraphRange(for: target)
        XCTAssertTrue(after.map { NSLocationInRange($0.character, paragraph) } ?? false,
                      "top character \(String(describing: after)) left paragraph \(paragraph)")
        XCTAssertGreaterThan(scrollTop(scroll), lineTop, "re-wrapped text puts the same line further down")
    }

    func testANewInsetKeepsTheTopLineInView() throws {
        let doc = DocumentRendering.render(markdown)
        let (scroll, textView, _) = makeView(doc)
        let layout = try XCTUnwrap(textView.layoutManager)
        let target = (doc.text as NSString).range(of: "Paragraph 120 about")
        let lineTop = layout.lineFragmentRect(forGlyphAt: layout.glyphIndexForCharacter(at: target.location), effectiveRange: nil)
            .minY + textView.textContainerOrigin.y
        scrolled(scroll, to: lineTop)
        DocumentTextView.setInset(120, on: textView) // a wider pane centres a readable column
        XCTAssertEqual(ReadingAnchor.top(of: textView)?.character, target.location)
        XCTAssertGreaterThan(scrollTop(scroll), lineTop)
    }

    /// A text inside a scrolling page (a spec review chapter) never scrolls
    /// itself: no scroller, no bounce, the wheel goes to the page; the
    /// default view (Read the spec) is unchanged.
    func testFitsContentForwardsTheWheelToThePage() throws {
        let plain = DocumentTextView.makeScrollView(horizontalInset: 16)
        XCTAssertFalse(plain is DocumentTextView.PageScrollView)
        let scroll = DocumentTextView.makeScrollView(horizontalInset: 16, fitsContent: true)
        XCTAssertTrue(scroll is DocumentTextView.PageScrollView)
        XCTAssertFalse(scroll.hasVerticalScroller)
        XCTAssertEqual(scroll.verticalScrollElasticity, .none)
        let textView = try XCTUnwrap(scroll.documentView as? NSTextView)
        XCTAssertNil(textView.textLayoutManager, "TextKit 1, as the default")
        XCTAssertEqual(textView.minSize.height, 0, "the frame follows the text, not the view")
        let page = WheelRecorder(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        page.addSubview(scroll)
        let wheel = try XCTUnwrap(CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: -40, wheel2: 0, wheel3: 0))
        scroll.scrollWheel(with: try XCTUnwrap(NSEvent(cgEvent: wheel)))
        XCTAssertEqual(page.wheels, 1, "the page scrolls, not the text")
    }

    /// A `fitsContent` view as the chapter pane drives it: the coordinator
    /// observes its geometry, and every reported height lands in `heights`.
    @MainActor
    private final class Fitted {
        var heights: [CGFloat] = []
        let scroll: NSScrollView
        let coordinator: DocumentTextView.Coordinator

        init(_ text: NSAttributedString, width: CGFloat) throws {
            scroll = DocumentTextView.makeScrollView(horizontalInset: 16, fitsContent: true)
            coordinator = DocumentTextView(text: text, contentID: "a", selection: .constant(DocumentSelectionCarry.none),
                                           fitsContent: true, fittedHeight: nil) { _ in }.makeCoordinator()
            scroll.frame = NSRect(x: 0, y: 0, width: width, height: 95)
            let binding = Binding<CGFloat?>(get: { [weak self] in self?.heights.last }, set: { [weak self] in
                if let value = $0 { self?.heights.append(value) }
            })
            coordinator.parent = DocumentTextView(text: text, contentID: "a", selection: .constant(DocumentSelectionCarry.none),
                                                  fitsContent: true, fittedHeight: binding) { _ in }
            let textView = try XCTUnwrap(scroll.documentView as? NSTextView)
            coordinator.apply(text, contentID: "a", to: textView)
            coordinator.observeGeometry(of: scroll)
            coordinator.reportFittedHeight(textView)
        }
    }

    /// Hops past the coordinator's `DispatchQueue.main.async` report.
    private func settle() async {
        for _ in 0..<3 { await Task.yield() }
    }

    /// A short chapter reports its text's height, well under the box it
    /// starts in — not the view's frame.
    func testFittedHeightOfAShortChapterIsItsText() async throws {
        let fitted = try Fitted(attributed(DocumentRendering.render("One short line.")), width: 400)
        await settle()
        let height = try XCTUnwrap(fitted.heights.last)
        XCTAssertGreaterThan(height, 0)
        XCTAssertLessThan(height, 95, "the text's own height, not the starting box")
    }

    /// Widening the view re-wraps the text into fewer lines: the reported
    /// height shrinks with it (the frame alone would stay tall).
    func testFittedHeightShrinksWhenWidened() async throws {
        let paragraph = (1...12).map { "Sentence \($0) about the export button and its folder." }.joined(separator: " ")
        let fitted = try Fitted(attributed(DocumentRendering.render(paragraph)), width: 220)
        await settle()
        let narrow = try XCTUnwrap(fitted.heights.last)
        fitted.scroll.setFrameSize(NSSize(width: 900, height: narrow))
        await settle()
        let wide = try XCTUnwrap(fitted.heights.last)
        XCTAssertLessThan(wide, narrow)
        let textView = try XCTUnwrap(fitted.scroll.documentView as? NSTextView)
        let layout = try XCTUnwrap(textView.layoutManager)
        let container = try XCTUnwrap(textView.textContainer)
        XCTAssertEqual(wide, ceil(layout.usedRect(for: container).height + textView.textContainerInset.height * 2))
    }
}

/// A page that counts the wheel events reaching it.
private final class WheelRecorder: NSView {
    var wheels = 0
    override func scrollWheel(with event: NSEvent) { wheels += 1 }
}
