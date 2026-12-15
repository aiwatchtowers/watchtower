#if os(macOS)
import AppKit
import SwiftUI
import XCTest
@testable import ChatUI

/// The bare modifier on a plain lazy feed, as the phone's Workchat and session chat use it (no bottom marker, no
/// follow logic of their own): a feed opened while it fitted its view ends at the bottom when its rows arrive.
@MainActor
final class BottomAnchoredScrollTests: XCTestCase {
    private var windows: [NSWindow] = []

    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        super.tearDown()
    }

    @Observable final class Source {
        var ids: [Int] = []
        var placeholder = true
    }

    private struct Feed: View {
        let source: Source
        var body: some View {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 12) {
                    if source.placeholder { Text("Asking your Mac…") }
                    ForEach(source.ids, id: \.self) { id in
                        Text("Row \(id) " + String(repeating: "word ", count: (id % 9) * 8))
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                .padding()
            }
            .bottomAnchoredScroll()
        }
    }

    private struct Hosted {
        let window: NSWindow
        let view: NSView
        let scroll: NSScrollView
        var clip: NSClipView { scroll.contentView }
        var bottomOffset: CGFloat { max(0, (scroll.documentView?.frame.height ?? 0) - clip.bounds.height) }
        var offset: CGFloat { clip.bounds.origin.y }
    }

    private func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        for sub in view.subviews { if let found = scrollView(in: sub) { return found } }
        return nil
    }

    private func pump(_ hosted: Hosted, times: Int = 60) {
        for _ in 0..<times {
            hosted.view.layoutSubtreeIfNeeded()
            hosted.window.displayIfNeeded()
            RunLoop.main.run(until: Date())
        }
    }

    private func open(_ source: Source) throws -> Hosted {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 700), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: Feed(source: source))
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        windows.append(window)
        for _ in 0..<60 {
            hosting.layoutSubtreeIfNeeded()
            window.displayIfNeeded()
            RunLoop.main.run(until: Date())
        }
        return Hosted(window: window, view: hosting, scroll: try XCTUnwrap(scrollView(in: hosting)))
    }

    private func scroll(_ hosted: Hosted, to y: CGFloat) {
        hosted.clip.scroll(to: NSPoint(x: 0, y: min(max(0, y), hosted.bottomOffset)))
        hosted.scroll.reflectScrolledClipView(hosted.clip)
        pump(hosted, times: 5)
    }

    /// The phone's open: a placeholder that fits, then the whole record (300 rows) in one update.
    func testFeedThatJumpsFromAPlaceholderToALongChatEndsAtBottom() throws {
        let source = Source()
        let hosted = try open(source)
        source.placeholder = false
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertGreaterThan(hosted.bottomOffset, 0)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1)
    }

    /// The fast open: a short tail first, then the full record that grows the content above it.
    func testTailThenFullRecordEndsAtBottom() throws {
        let source = Source()
        let hosted = try open(source)
        source.placeholder = false
        source.ids = Array(261...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "tail")
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "full")
    }

    /// A tail that only just fits, replaced by the full record (the kept copy replaced).
    func testShortTailReplacedByAFullRecordEndsAtBottom() throws {
        let source = Source()
        source.placeholder = false
        source.ids = [1, 2]
        let hosted = try open(source)
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1)
    }

    private func metrics(_ content: CGFloat, _ offset: CGFloat) -> BottomScrollMetrics {
        BottomScrollMetrics(content: content, offset: offset, bottomOffset: content - 700)
    }

    /// Growth while overflowing is followed only from the bottom and only when the view did not move; growing past
    /// the view is the hold's, not this rule's.
    func testFollowsGrowthDecision() {
        let atBottom = metrics(2_000, 1_300)
        XCTAssertTrue(BottomScrollMetrics.followsGrowth(from: atBottom, to: metrics(18_000, 1_300)), "tail to the full record")
        XCTAssertFalse(BottomScrollMetrics.followsGrowth(from: atBottom, to: metrics(18_000, 900)), "a jump in the same update")
        XCTAssertFalse(BottomScrollMetrics.followsGrowth(from: atBottom, to: metrics(1_900, 1_300)), "shrank")
        XCTAssertFalse(BottomScrollMetrics.followsGrowth(from: metrics(2_000, 900), to: metrics(18_000, 900)), "a reader above the bottom")
        XCTAssertFalse(BottomScrollMetrics.followsGrowth(from: metrics(100, -600), to: metrics(18_000, 0)), "grew past the view")
    }

    /// While held the feed is pulled whenever it is off its bottom (the system's move back, a lazy row resizing),
    /// left alone at the bottom, and let go after the window or when it fits again.
    func testHoldSteps() {
        let now = Date()
        let until = now.addingTimeInterval(BottomHold.window)
        XCTAssertEqual(BottomHold.step(metrics(4_860, 3_508), now: now, until: until), .pull, "short of the new bottom")
        XCTAssertEqual(BottomHold.step(metrics(6_987, -652), now: now, until: until), .pull, "moved back by the fit offset")
        XCTAssertEqual(BottomHold.step(metrics(6_987, 6_287), now: now, until: until), .stay)
        XCTAssertEqual(BottomHold.step(metrics(6_987, 0), now: until.addingTimeInterval(0.01), until: until), .release, "over")
        XCTAssertEqual(BottomHold.step(metrics(300, -400), now: now, until: until), .release, "fits again")
    }

    /// The reader's own input ends the hold; the modifier's programmatic scroll does not.
    func testReaderInputEndsTheHold() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("scroll phases from macOS 15") }
        XCTAssertTrue(BottomHold.readerMoves(.tracking))
        XCTAssertTrue(BottomHold.readerMoves(.interacting))
        XCTAssertTrue(BottomHold.readerMoves(.decelerating))
        XCTAssertFalse(BottomHold.readerMoves(.animating))
        XCTAssertFalse(BottomHold.readerMoves(.idle))
    }

    /// A reader who scrolled up in a long chat keeps their place when the full record grows it upward.
    func testReaderWhoScrolledUpIsNotPulledDown() throws {
        let source = Source()
        source.placeholder = false
        source.ids = Array(201...300)
        let hosted = try open(source)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1)
        scroll(hosted, to: hosted.bottomOffset - 400)
        XCTAssertLessThan(hosted.offset, hosted.bottomOffset - 300)
        source.ids = Array(201...320)
        pump(hosted)
        XCTAssertLessThan(hosted.offset, hosted.bottomOffset - 300)
    }
}
#endif
