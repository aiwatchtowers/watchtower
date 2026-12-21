#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The wheel and the page keys in a chat feed (#3251): the scroll view is flipped, the reader's directions are not.
/// The scroll view's offset is the distance up from the newest end.
@MainActor
final class BottomUpScrollInputTests: XCTestCase {
    private var window: NSWindow!
    private var scroll: NSScrollView!

    /// Not `async`: that one runs on the main queue, and a feed's layout pass, which ends there, would stay open.
    override func setUpWithError() throws {
        let messages = (1...Int64(80)).map { id in
            ChatUIFixtures.message(id, role: id.isMultiple(of: 2) ? "user" : "assistant",
                                   text: "Answer \(id)\n\n" + String(repeating: "word ", count: 150))
        }
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 600, height: 600), styleMask: [.titled],
                          backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: ChatFeedView(messages: messages, context: ChatFeedContext(), reader: .none))
        settle()
        scroll = try XCTUnwrap(views(NSScrollView.self).first)
        put(at: 1000)
    }

    override func tearDownWithError() throws {
        window.close()
        window = nil
        scroll = nil
    }

    private var distance: CGFloat { scroll.contentView.bounds.origin.y }

    private func settle() {
        for _ in 0..<30 {
            window.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
    }

    private func put(at distance: CGFloat) {
        scroll.contentView.scroll(to: NSPoint(x: 0, y: distance))
        scroll.reflectScrolledClipView(scroll.contentView)
        settle()
    }

    private func views<V: NSView>(_ type: V.Type) -> [V] {
        func all(_ view: NSView) -> [V] { (view as? V).map { [$0] } ?? view.subviews.flatMap(all) }
        return window.contentView.map(all) ?? []
    }

    /// The text of a message has the keys after a click in it, and hands the page keys to the scroll view.
    private func press(_ character: Int, keyCode: UInt16) throws {
        let text = String(try XCTUnwrap(UnicodeScalar(character)))
        window.sendEvent(try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [.function], timestamp: 0,
            windowNumber: window.windowNumber, context: nil, characters: text, charactersIgnoringModifiers: text,
            isARepeat: false, keyCode: keyCode)))
        settle()
    }

    func testTheWheelTurnedUpShowsOlderMessages() throws {
        guard let session = CGSessionCopyCurrentDictionary() as? [String: Any] else {
            throw XCTSkip("a wheel event needs a login session")
        }
        // The key is there only while the screen is locked.
        guard session["CGSSessionScreenIsLocked"] as? Bool != true else {
            throw XCTSkip("the screen is locked: a wheel event moves nothing then")
        }
        let wheel = try XCTUnwrap(CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: 50,
                                          wheel2: 0, wheel3: 0))
        scroll.scrollWheel(with: try XCTUnwrap(NSEvent(cgEvent: wheel)))
        settle()
        XCTAssertEqual(distance, 1050, accuracy: 1)
    }

    func testThePageKeysMoveTheWayTheySay() throws {
        let text = try XCTUnwrap(views(NSTextView.self).first { !$0.visibleRect.isEmpty })
        XCTAssertTrue(window.makeFirstResponder(text))
        try press(NSPageUpFunctionKey, keyCode: 116)
        XCTAssertGreaterThan(distance, 1200, "Page Up goes to older messages")
        put(at: 1000)
        XCTAssertTrue(window.makeFirstResponder(text))
        try press(NSPageDownFunctionKey, keyCode: 121)
        XCTAssertLessThan(distance, 800, "Page Down goes to newer messages")
    }
}
#endif
