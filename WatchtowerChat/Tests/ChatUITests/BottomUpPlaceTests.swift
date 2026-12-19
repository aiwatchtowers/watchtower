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

    private func turn(_ seconds: TimeInterval = 0.02) { RunLoop.main.run(until: Date().addingTimeInterval(seconds)) }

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
}
#endif
