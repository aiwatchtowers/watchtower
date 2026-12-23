#if os(macOS)
import AppKit
import SwiftUI
import XCTest
@testable import ChatUI

/// The bare modifier on a plain lazy feed, as the phone's Workchat and session chat use it (no bottom marker, no
/// follow logic of their own): a feed opened while it fitted its view ends at the bottom when its rows arrive.
///
/// The hold runs on a test clock (`BottomHoldSeam`): opened with a long window, so a loaded machine's layouts all
/// fall inside it, and ended by the test moving the clock past the deadline, never by the wall clock. The seam also
/// reports whether a hold and a bottom target are live, so a test measures the modifier, not whether AppKit drives
/// an animation in a window that is never on screen.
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
        /// A caller's jump to a row; animated as Watchman's setup card does it (`withAnimation { proxy.scrollTo }`).
        var jump: (row: Int, animated: Bool)?
    }

    /// Long enough that a loaded machine runs every layout of a test inside the hold.
    private static let longHold: TimeInterval = 600

    private struct Feed: View {
        let source: Source
        let seam: BottomHoldSeam
        var body: some View {
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 12) {
                        if source.placeholder { Text("Asking your Mac…") }
                        ForEach(source.ids, id: \.self) { id in
                            Text("Row \(id) " + String(repeating: "word ", count: (id % 9) * 8))
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                    .padding()
                    .bottomAlignedInScroll()
                }
                .bottomAnchoredScroll()
                .environment(\.bottomHoldSeam, seam)
                .onChange(of: source.jump?.row) { _, row in
                    guard let row else { return }
                    if source.jump?.animated == true {
                        withAnimation { proxy.scrollTo(row, anchor: .top) }
                    } else {
                        proxy.scrollTo(row, anchor: .top)
                    }
                }
            }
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

    /// Turns the run loop, laying out but changing nothing, until `done` or a generous timeout: the hold's end runs
    /// on a task the main actor resumes, which a loaded machine may run some turns later, and an offscreen window
    /// reports an animated jump's `.animating` phase only after ~2.5 s. The timeout only bounds a failing test; the
    /// hold itself never runs on the wall clock here.
    private func pump(_ hosted: Hosted, until done: () -> Bool) {
        let timeout = Date().addingTimeInterval(30)
        while !done(), Date() < timeout {
            hosted.view.layoutSubtreeIfNeeded()
            hosted.window.displayIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
    }

    private func open(_ source: Source, seam: BottomHoldSeam? = nil) throws -> Hosted {
        guard #available(macOS 15, *) else { throw XCTSkip("the anchor's roles are split from macOS 15") }
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 700), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: Feed(source: source, seam: seam ?? BottomHoldSeam(window: Self.longHold)))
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

    /// The phone's open: a placeholder that fits, then the whole record (300 rows) in one update. Red before #3118.
    func testFeedThatJumpsFromAPlaceholderToALongChatEndsAtBottom() throws {
        let source = Source()
        let hosted = try open(source)
        source.placeholder = false
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertGreaterThan(hosted.bottomOffset, 0)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1)
    }

    /// The fast open: a short tail first, then the full record that grows the content above it. Red on the modifier
    /// before #3118 (the tail, from the placeholder, stayed at the top).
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

    /// The hold is over (its deadline passed, its target dropped) before the full record arrives, growing above and
    /// below the tail: the feed still ends at its bottom, with no new hold. Here the size-change anchor alone carries
    /// the bottom (the test stays green without `followsGrowth(from:to:)`'s pull); it guards that an ended hold leaves
    /// nothing behind that keeps the record off its bottom.
    func testFullRecordAfterTheHoldEndedEndsAtBottom() throws {
        let source = Source()
        let seam = BottomHoldSeam(window: Self.longHold)
        let hosted = try open(source, seam: seam)
        source.placeholder = false
        source.ids = Array(261...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "tail")
        XCTAssertTrue(seam.held)
        seam.advance(by: Self.longHold + 1)
        pump(hosted) { !seam.held && !seam.targeted }
        XCTAssertFalse(seam.held)
        XCTAssertFalse(seam.targeted)
        source.ids = Array(1...330)
        pump(hosted)
        XCTAssertFalse(seam.held, "no new hold: the content overflowed already")
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "full")
    }

    /// A tail that only just fits, replaced by the full record (the kept copy replaced). Red before #3118.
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

    /// A view at rest is held when it grows past its view; one the reader is dragging, flicking or wheeling (or a
    /// caller's jump still animating) is not. Every phase but rest ends a hold: the modifier's own pull is unanimated.
    /// Pure only: a hosted view cannot fake a reader's drag phase, so the arm-at-rest gate has no view test.
    func testHoldArmsOnlyAtRestAndAnyMoveEndsIt() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("scroll phases from macOS 15") }
        XCTAssertTrue(BottomHold.arms(in: .idle))
        for phase in [ScrollPhase.tracking, .interacting, .decelerating, .animating] {
            XCTAssertFalse(BottomHold.arms(in: phase), "\(phase)")
            XCTAssertTrue(BottomHold.ends(at: phase), "\(phase)")
        }
        XCTAssertFalse(BottomHold.ends(at: .idle))
    }

    /// The fit shift is watched only at rest: a reader's gesture right after the overflow is never undone. Pure only,
    /// for the same reason as above (no drag phase in a hosted view).
    func testFitShiftIsWatchedOnlyAtRest() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("scroll phases from macOS 15") }
        XCTAssertTrue(FitShift.watches(in: .idle))
        for phase in [ScrollPhase.tracking, .interacting, .decelerating, .animating] {
            XCTAssertFalse(FitShift.watches(in: phase), "\(phase)")
        }
    }

    /// A scroll phase over content that still fits (a wheel, a jump with nowhere to go) keeps the waiting watch, so
    /// the next overflow at rest still has its fit offset; a phase after the overflow ends the running watch.
    func testFitWatchSurvivesAPhaseWhileFitting() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("scroll phases from macOS 15") }
        let waiting = FitShift.Watch(offset: -652)
        var watch: FitShift.Watch? = waiting
        for phase in [ScrollPhase.interacting, .animating, .idle] {
            watch = FitShift.watch(watch, enteringPhase: phase)
        }
        XCTAssertEqual(watch, waiting, "kept through the blip")
        XCTAssertTrue(FitShift.watches(in: .idle))
        XCTAssertTrue(FitShift.isSystemMove(fitOffset: try XCTUnwrap(watch).offset, wasAtBottom: true, by: -652),
                      "the overflow at rest is still corrected")
        let running = FitShift.Watch(offset: -652, until: Date())
        XCTAssertNil(FitShift.watch(running, enteringPhase: .tracking), "a gesture after the overflow ends it")
        XCTAssertEqual(FitShift.watch(running, enteringPhase: .idle), running)
    }

    /// A waiting watch survives a phase only while the content keeps fitting: overflowing during a gesture or a
    /// caller's jump drops it, so at rest after it no window runs and a row jump by the fit offset stays. At rest the
    /// overflow starts the window; a running watch keeps its own.
    func testOverflowDuringAPhaseLeavesNoWatch() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("scroll phases from macOS 15") }
        let now = Date()
        var watch: FitShift.Watch? = FitShift.Watch(offset: -652)
        watch = FitShift.watch(watch, enteringPhase: .interacting)
        watch = FitShift.watch(watch, overflowingIn: .interacting, now: now)
        watch = FitShift.watch(watch, enteringPhase: .idle)
        XCTAssertNil(watch, "no running watch at rest")
        XCTAssertEqual(FitShift.watch(FitShift.Watch(offset: -652), overflowingIn: .idle, now: now),
                       FitShift.Watch(offset: -652, until: now.addingTimeInterval(FitShift.window)))
        let running = FitShift.Watch(offset: -652, until: now)
        XCTAssertEqual(FitShift.watch(running, overflowingIn: .idle, now: now.addingTimeInterval(0.5)), running)
        XCTAssertNil(FitShift.watch(nil, overflowingIn: .idle, now: now))
    }

    /// A caller's animated jump to a row inside the hold wins: its `.animating` phase ends the hold and drops the
    /// bottom target, so nothing pulls the feed back down. Measured on the hold, not on the offset: a window never on
    /// screen may not advance the animation. Red without the scroll-phase wiring.
    func testAnimatedJumpEndsTheHold() throws {
        let source = Source()
        let seam = BottomHoldSeam(window: Self.longHold)
        let hosted = try open(source, seam: seam)
        source.placeholder = false
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "held at the bottom")
        XCTAssertTrue(seam.held)
        XCTAssertTrue(seam.targeted, "the target stays while the hold is live")
        source.jump = (10, true)
        pump(hosted) { !seam.held && !seam.targeted }
        XCTAssertFalse(seam.held, "the jump's phase ended the hold")
        XCTAssertFalse(seam.targeted)
    }

    /// The hold ends at its deadline by itself, before any further layout change or scroll, and leaves no bottom
    /// target: a reader who then scrolls up stays put while rows are appended, and a jump to a row is not snapped back
    /// by a later content change. Red without the scheduled end.
    func testHoldEndsAtItsDeadlineAndLeavesNoTarget() throws {
        let source = Source()
        let seam = BottomHoldSeam(window: Self.longHold)
        let hosted = try open(source, seam: seam)
        source.placeholder = false
        source.ids = Array(1...300)
        pump(hosted)
        XCTAssertEqual(hosted.offset, hosted.bottomOffset, accuracy: 1, "held at the bottom")
        XCTAssertTrue(seam.held)
        let landedAt = hosted.offset

        seam.advance(by: Self.longHold + 1)
        pump(hosted) { !seam.held && !seam.targeted }
        XCTAssertEqual(hosted.offset, landedAt, accuracy: 1, "nothing moved the view")
        XCTAssertFalse(seam.held, "the deadline ended the hold")
        XCTAssertFalse(seam.targeted, "and dropped its target")

        scroll(hosted, to: hosted.bottomOffset - 400)
        let readerAt = hosted.offset
        source.ids = Array(1...320)
        pump(hosted)
        XCTAssertEqual(hosted.offset, readerAt, accuracy: 1, "the reader stays")

        source.jump = (10, false)
        pump(hosted)
        let jumpedTo = hosted.offset
        XCTAssertLessThan(jumpedTo, hosted.bottomOffset / 2)
        source.ids = Array(1...330)
        pump(hosted)
        XCTAssertEqual(hosted.offset, jumpedTo, accuracy: 1, "the jump stays")
    }

    /// A reader who scrolled up in a long chat keeps their place when rows are appended below (an overflowing feed
    /// is never held: this guards the growth rule's "only from the bottom", not the hold).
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
