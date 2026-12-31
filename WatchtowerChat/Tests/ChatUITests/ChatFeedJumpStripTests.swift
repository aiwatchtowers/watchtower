#if os(macOS)
import AppKit
import SwiftUI
import XCTest
@testable import ChatUI

/// The way down as a strip of its own under the feed (`ChatUIStyle.jumpButtonInStrip`, the iPhone's Watchman chat),
/// and as the overlay every other chat has.
@MainActor
final class ChatFeedJumpStripTests: HostedFeedTestCase {
    private struct StripStyle: ChatUIStyle {
        var jumpButtonInStrip: Bool { true }
        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { AnyView(Button(title, action: action)) }
        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { AnyView(Button(title, action: action)) }
        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { AnyView(content()) }
        func chip(_ title: String) -> AnyView { AnyView(Text(title)) }
    }

    private func openStrip() throws -> Hosted {
        let source = Source(), frames = Frames()
        source.messages = Self.messages(1...60)
        return try host(Feed(source: source, follow: .anchored, frames: frames).environment(\.chatUIStyle, StripStyle()),
                        source: source, frames: frames)
    }

    func testStripTakesItsOwnSpaceOnlyAboveTheEnd() throws {
        setScreenReader(true)
        defer { setScreenReader(false) }
        let feed = try openStrip()
        let whole = feed.scroll.frame.height
        XCTAssertNil(try jumpButton(in: feed), "at the end")
        scroll(feed, up: 600)
        settle()
        let button = try XCTUnwrap(try jumpButton(in: feed), "above the end")
        XCTAssertEqual(feed.scroll.frame.height, whole - ChatFollowingScroll.jumpStripHeight, accuracy: 0.5,
                       "the strip's space is its own")
        let feedBottom = feed.window.convertToScreen(feed.scroll.convert(feed.scroll.bounds, to: nil)).minY
        let frame = try XCTUnwrap(button.accessibilityFrame?())
        XCTAssertLessThanOrEqual(frame.maxY, feedBottom + 0.5, "the button stands under the feed, over none of it")
        XCTAssertGreaterThan(frame.midX, feed.window.frame.midX, "at the right")
        XCTAssertGreaterThan(feed.fromEnd, 100, "the strip took nobody to the end")

        XCTAssertEqual(button.accessibilityPerformPress?(), true)
        // On a machine with no display the animation never runs, and the jump is made once its time is over.
        for _ in 0..<20 where feed.fromEnd > 1 { settle() }
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertNil(try jumpButton(in: feed), "back at the end")
        XCTAssertEqual(feed.scroll.frame.height, whole, accuracy: 0.5, "the feed has its space back")
    }

    func testDefaultStyleKeepsTheOverlay() throws {
        XCTAssertFalse(PlainChatUIStyle().jumpButtonInStrip)
        setScreenReader(true)
        defer { setScreenReader(false) }
        let feed = try open(.anchored, messages: Self.messages(1...60))
        let whole = feed.scroll.frame.height
        scroll(feed, up: 600)
        settle()
        XCTAssertNotNil(try jumpButton(in: feed))
        XCTAssertEqual(feed.scroll.frame.height, whole, accuracy: 0.5, "the overlay takes no space")
    }
}
#endif
