#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A trackpad gesture in a following chat feed on the Mac: what arrives meanwhile does not take the feed away from it.
/// Skipped while the display sleeps or the screen is locked (`ScreenTestGate`). Awake at the start, the display is kept
/// from idling to sleep until the test ends; put to sleep or locked by hand in the middle, the test fails.
@MainActor
final class BottomUpGestureTests: XCTestCase {
    @Observable
    final class Source {
        var ids = Array(Int64(1)...100)
        var jumps = 0
    }

    private struct Feed: View {
        let source: Source

        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 1)
            follow.anchorsBottom = true
            context.follow = follow
            context.jumpToEnd = source.jumps
            context.systemRow = { message in AnyView(Color.gray.frame(height: 30 + CGFloat(message.id % 7) * 25)) }
            return ChatFeedView(messages: source.ids.map { ChatUIFixtures.message($0, role: "system", text: "row") },
                                context: context, reader: .none)
        }
    }

    private enum Phase: Int64 {
        case began = 1, changed = 2, ended = 4
    }

    private var window: NSWindow!
    private var scroll: NSScrollView!
    private var awake: NSObjectProtocol?
    private let source = Source()

    override func setUpWithError() throws {
        try ScreenTestGate.skipIfAsleepOrLocked()
        awake = ProcessInfo.processInfo.beginActivity(options: .idleDisplaySleepDisabled,
                                                      reason: "scroll gesture test")
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 480), styleMask: [.titled],
                          backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: Feed(source: source))
        turn(30)
        scroll = try XCTUnwrap(window.contentView.flatMap(scrollView))
    }

    override func tearDownWithError() throws {
        window?.close()
        window = nil
        scroll = nil
        if let awake { ProcessInfo.processInfo.endActivity(awake) }
        awake = nil
    }

    private var offset: CGFloat { scroll.contentView.bounds.origin.y }

    private func scrollView(in view: NSView) -> NSScrollView? {
        (view as? NSScrollView) ?? view.subviews.lazy.compactMap(scrollView).first
    }

    private func turn(_ times: Int = 1) {
        for _ in 0..<times {
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
    }

    private func gesture(_ delta: Int32, _ phase: Phase) throws {
        guard CGSessionCopyCurrentDictionary() != nil else { throw XCTSkip("a wheel event needs a login session") }
        let event = try XCTUnwrap(CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: delta,
                                          wheel2: 0, wheel3: 0))
        event.setIntegerValueField(.scrollWheelEventIsContinuous, value: 1)
        event.setIntegerValueField(.scrollWheelEventScrollPhase, value: phase.rawValue)
        scroll.scrollWheel(with: try XCTUnwrap(NSEvent(cgEvent: event)))
    }

    func testANewRowLeavesTheRubberBandToTheGesture() throws {
        try gesture(-20, .began)
        for _ in 0..<8 { try gesture(-30, .changed); turn() }
        let pulled = offset
        XCTAssertLessThan(pulled, -5, "the gesture pulls the feed past its newest end")
        source.ids.append(101)
        turn(3)
        XCTAssertLessThanOrEqual(offset, pulled + 1, "the new row took the feed from the gesture")
        try gesture(0, .ended)
        turn(80)
        XCTAssertEqual(offset, 0, accuracy: 1, "let go, the feed rests at its newest end")
    }

    /// Back near the newest end the feed follows again: the row that came is shown once the gesture is over.
    func testAFollowingFeedGoesToTheNewRowOnceLetGo() throws {
        try gesture(4, .began)
        for _ in 0..<10 { try gesture(10, .changed); turn() }
        for _ in 0..<40 where offset > 30 { try gesture(-10, .changed); turn() }
        XCTAssertLessThanOrEqual(offset, 30)
        XCTAssertGreaterThan(offset, 1)
        source.ids.append(101)
        turn(3)
        XCTAssertGreaterThan(offset, 1, "the new row took the feed from the gesture")
        try gesture(0, .ended)
        turn(80)
        XCTAssertEqual(offset, 0, accuracy: 1)
    }

    /// The row came while the feed still followed. Who scrolled away later in the same gesture stays there.
    func testAReaderWhoLeftTheEndInTheGestureIsNotTakenBack() throws {
        try gesture(-20, .began)
        for _ in 0..<4 { try gesture(-30, .changed); turn() }
        XCTAssertLessThan(offset, 0)
        source.ids.append(101)
        turn(3)
        for _ in 0..<20 { try gesture(80, .changed); turn() }
        XCTAssertGreaterThan(offset, 300)
        try gesture(0, .ended)
        turn(80)
        XCTAssertGreaterThan(offset, 300)
    }

    /// The reader's own act (here the host's jump to the end) is no move of the feed's own: it does not wait.
    func testTheReadersJumpDoesNotWaitForTheGesture() throws {
        try gesture(4, .began)
        for _ in 0..<20 { try gesture(80, .changed); turn() }
        XCTAssertGreaterThan(offset, 300)
        source.jumps += 1
        turn(3)
        XCTAssertEqual(offset, 0, accuracy: 1, "the jump waited for the gesture")
        try gesture(0, .ended)
        turn(10)
    }
}
#endif
