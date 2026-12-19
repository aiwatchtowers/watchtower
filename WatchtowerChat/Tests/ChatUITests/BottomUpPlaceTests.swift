#if os(macOS)
import AppKit
import XCTest
@testable import ChatUI

/// `BottomUpPlace` over a plain scroll view: what a hosted feed does not bring about on demand (#3251).
@MainActor
final class BottomUpPlaceTests: XCTestCase {
    private final class Document: NSView {
        override var isFlipped: Bool { true }
    }

    private final class Content: NSView {
        var onLayout: (() -> Void)?
        override func layout() {
            super.layout()
            onLayout?()
            onLayout = nil
        }
    }

    private final class Item {}

    private let item = Item()
    private var id: ObjectIdentifier { ObjectIdentifier(item) }
    private var window: NSWindow?

    override func tearDown() {
        window?.close()
        window = nil
        super.tearDown()
    }

    /// A reader 480 pt from the newest end, with one item on screen.
    private func open() -> (BottomUpPlace, Content) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        self.window = window
        let content = Content(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        window.contentView = content
        let scroll = NSScrollView(frame: content.bounds)
        scroll.documentView = Document(frame: NSRect(x: 0, y: 0, width: 100, height: 3_000))
        content.addSubview(scroll)
        let place = BottomUpPlace()
        place.scroll = scroll
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 480))
        place.itemAppeared(id, frame: frame(500))
        return (place, content)
    }

    private func frame(_ y: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: 50) }

    /// Runs the main queue for `seconds`, and at least through what is on it now and what that puts there.
    private func turn(_ seconds: TimeInterval = 0.02) {
        let end = Date().addingTimeInterval(seconds)
        var rounds = 0
        func next() { DispatchQueue.main.async { rounds += 1; if rounds < 3 { next() } } }
        next()
        while rounds < 3 || Date() < end { RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005)) }
    }

    /// An animated jump goes on for some turns: growth in that time does not hold the feed back.
    func testGrowthDuringAnAnimatedJumpDoesNotMoveTheFeed() {
        let (place, _) = open()
        place.willJump(lasting: 0.3)
        turn()
        place.itemMoved(id, to: frame(520))
        turn()
        XCTAssertEqual(place.offset, 480)
        turn(0.4)
        place.itemMoved(id, to: frame(560))
        turn()
        XCTAssertEqual(place.offset, 520, "the jump is over")
    }

    /// Runs `work` whenever the feed gets to `offset`.
    private func when(_ place: BottomUpPlace, isAt offset: CGFloat, _ work: @escaping @MainActor () -> Void) throws {
        let clip = try XCTUnwrap(place.scroll?.contentView)
        let observer = NotificationCenter.default.addObserver(
            forName: NSView.boundsDidChangeNotification, object: clip, queue: nil
        ) { _ in
            MainActor.assumeIsolated { if clip.bounds.origin.y == offset { work() } }
        }
        addTeardownBlock { NotificationCenter.default.removeObserver(observer) }
    }

    /// Reports the item at `y` once the feed is laid out from its newest end.
    private func layOutFromTheEnd(_ place: BottomUpPlace, itemAt y: CGFloat) throws {
        try when(place, isAt: 0) { place.itemMoved(self.id, to: self.frame(y)) }
    }

    /// An item before the content's start cannot be reached. One that comes while a jump goes on waits for its end.
    func testAnItemBeforeTheStartIsPutRightOnceTheJumpIsOver() throws {
        let (place, _) = open()
        try layOutFromTheEnd(place, itemAt: 620)
        let early = Item()
        place.willJump(lasting: 0.2)
        place.itemAppeared(ObjectIdentifier(early), frame: frame(-120))
        turn()
        XCTAssertEqual(place.offset, 480, "still jumping")
        turn(0.4)
        XCTAssertEqual(place.offset, 600)
    }

    /// In the same turn the item on screen grew: both moves count once.
    func testAnItemBeforeTheStartIsPutRightAfterTheOpenPass() throws {
        let (place, _) = open()
        try layOutFromTheEnd(place, itemAt: 640)
        let early = Item()
        place.itemAppeared(ObjectIdentifier(early), frame: frame(-120))
        place.itemMoved(id, to: frame(520))
        turn()
        XCTAssertEqual(place.offset, 620)
        XCTAssertEqual(place.shifted, 140)
    }

    /// A second jump is not cut short by the first one's end.
    func testALaterJumpOutlastsTheFirst() {
        let (place, _) = open()
        place.willJump()
        place.willJump(lasting: 0.3)
        turn()
        place.itemMoved(id, to: frame(600))
        turn()
        XCTAssertEqual(place.offset, 480)
    }

    /// The layout that ends a pass may bring the next change with it.
    func testGrowthInTheLayoutThatEndsAPassMovesTheFeedToo() {
        let (place, content) = open()
        place.itemMoved(id, to: frame(600))
        XCTAssertEqual(place.offset, 580)
        content.onLayout = { [id, frame] in place.itemMoved(id, to: frame(650)) }
        content.needsLayout = true
        turn()
        XCTAssertEqual(place.offset, 630)
        XCTAssertEqual(place.shifted, 150)
    }

    /// A jump that comes out of the layout that ends a pass is not taken back.
    func testAJumpInTheLayoutThatEndsAPassStands() throws {
        let (place, content) = open()
        place.itemMoved(id, to: frame(600))
        var jumped = false
        // The layout one point away from the place.
        try when(place, isAt: 581) {
            content.onLayout = {
                jumped = true
                place.willJump(lasting: 0.3)
                place.scroll?.contentView.scroll(to: .zero)
            }
            content.needsLayout = true
        }
        turn()
        XCTAssertTrue(jumped)
        XCTAssertEqual(place.offset, 0)
        place.itemMoved(id, to: frame(700))
        turn()
        XCTAssertEqual(place.offset, 0, "still jumping")
    }

    /// The lazy stack moves the offset for a row put into it, with no item's frame changed.
    func testAMoveByTheLazyStackForRowsThatChangePlacesIsPutRight() {
        let (place, _) = open()
        place.rowsWillChangePlaces()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        XCTAssertEqual(place.offset, 480)
        turn()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        XCTAssertEqual(place.offset, 566, "the next scroll is the reader's")
    }

    /// SwiftUI laid its rows out for the offset that was put right: it has to see the real one.
    func testAMoveThatIsPutRightIsShownToTheLayout() throws {
        let (place, content) = open()
        var laidOutAt: CGFloat?
        try when(place, isAt: 481) {
            content.onLayout = { laidOutAt = place.offset }
            content.needsLayout = true
        }
        place.rowsWillChangePlaces()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        turn()
        XCTAssertEqual(laidOutAt, 481)
        XCTAssertEqual(place.offset, 480)
        XCTAssertEqual(place.shifted, 0)
    }
}
#endif
