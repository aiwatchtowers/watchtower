import ChatUI
import ChatWire
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// Feeds taller than the screen as they are drawn between the bars. From iOS 26 on the system blurs a scroll view's edges
/// under the bars; on the flipped feed (`BottomUpScroll`) that blur covered every message.
@MainActor
final class BottomUpScrollBarEdgeTests: XCTestCase {
    private static let text = "The quick brown fox jumps over the lazy dog. The quick brown fox jumps over the lazy dog."
    /// Taller than any gap between two lines of text in these feeds, so each band has a whole line in it.
    private static let band: CGFloat = 80
    private static let composerHeight: CGFloat = 80
    /// The composer with the keyboard under it: with the tab bar they are taller than what they leave of the feed.
    /// A part of the screen's height, so that holds on any iPhone.
    private static let keyboardHeight = UIScreen.main.bounds.height * 0.4

    /// A feed in a tab's navigation stack, as the chat screens put it.
    private struct Screen<Feed: View>: View {
        let feed: Feed
        /// A title over the feed, outside it: the feed then has no bar over its top (its top inset is 0).
        let header: Bool
        /// The height of what hangs on the feed's bottom, 0 for nothing.
        let composer: CGFloat
        /// What the bars leave of the feed, in the window.
        let visible: (CGRect) -> Void

        var body: some View {
            TabView {
                NavigationStack {
                    VStack(alignment: .leading, spacing: 0) {
                        if header { Text("Session").font(.title2).padding() }
                        feed.onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { visible($0) }
                    }
                    .background(PhoneSurface.page)
                    .navigationTitle("Title")
                    .navigationBarTitleDisplayMode(.inline)
                    .safeAreaInset(edge: .bottom, spacing: 0) {
                        if composer > 0 { PhoneSurface.page.frame(height: composer) }
                    }
                }
                .tabItem { Label("Chats", systemImage: "hammer") }
            }
        }
    }

    private var rows: some View {
        BubbleFeed(readingPlace: nil, isInSight: true, reader: .none, rows: [], onPlaceReached: {}, items: {
            ForEach(0..<40) { _ in Text(Self.text).bottomUpItem() }
        })
    }

    private var chat: some View {
        let messages = (1...30).map {
            ChatFeed.Message(id: $0, role: $0.isMultiple(of: 2) ? "user" : "assistant", text: Self.text, status: "complete", createdAt: Date())
        }
        var context = ChatFeedContext()
        context.follow = ChatFeedFollow(conversationID: 1, liveMessageID: nil)
        return ChatFeedView(messages: messages, context: context, reader: .none)
    }

    func testALongChatIsDrawnSharp() async throws {
        try await assertSharp("chat", chat, header: false, composer: Self.composerHeight)
    }

    /// The page's colour under the keyboard once moved up over the newest messages by what the feed was short of.
    func testALongChatOverTheKeyboardIsDrawnSharp() async throws {
        try await assertSharp("chat over the keyboard", chat, header: false, composer: Self.keyboardHeight)
    }

    func testALongWorkchatOverTheKeyboardIsDrawnSharp() async throws {
        try await assertSharp("workchat over the keyboard", rows, header: true, composer: Self.keyboardHeight)
    }

    func testALongSubagentChatIsDrawnSharp() async throws {
        try await assertSharp("subagent", rows, header: false, composer: 0)
    }

    func testALongWorkchatIsDrawnSharp() async throws {
        try await assertSharp("workchat", rows, header: true, composer: Self.composerHeight)
    }

    func testALongWorkchatWithoutAComposerIsDrawnSharp() async throws {
        try await assertSharp("workchat without a composer", rows, header: true, composer: 0)
    }

    private func assertSharp(_ name: String, _ feed: some View, header: Bool, composer: CGFloat) async throws {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        for style in [UIUserInterfaceStyle.light, .dark] {
            var visible = CGRect.zero
            let window = UIWindow(windowScene: scene)
            window.frame = scene.screen.bounds
            window.overrideUserInterfaceStyle = style
            window.rootViewController = UIHostingController(
                rootView: Screen(feed: feed, header: header, composer: composer) { visible = $0 }
            )
            window.makeKeyAndVisible()
            defer {
                window.isHidden = true
                window.rootViewController = nil
            }
            for place in ["newest", "back", "oldest"] {
                let label = "\(name), \(style == .dark ? "dark" : "light"), \(place)"
                let shot = try await settled(window, at: place, label)
                if composer == Self.keyboardHeight {
                    XCTAssertGreaterThan(window.bounds.maxY - visible.maxY, visible.height, label)
                    XCTAssertGreaterThan(visible.height, 2 * Self.band, label)
                } else {
                    XCTAssertGreaterThan(visible.height, 4 * Self.band, label)
                }
                try assertSharp(shot, visible, window, label)
            }
        }
    }

    private func assertSharp(_ shot: Shot, _ visible: CGRect, _ window: UIWindow, _ label: String) throws {
        let width = 0..<window.bounds.width
        let bar = try XCTUnwrap(view(UINavigationBar.self, in: window), label)
        let barEnd = bar.convert(bar.bounds, to: window).maxY
        XCTAssertGreaterThanOrEqual(visible.minY, barEnd - 1, label)
        // Text at full contrast all the way, the first band right under what is over the feed, the last right above what is
        // under it.
        let count = Int((visible.height / Self.band).rounded(.up))
        let step = (visible.height - Self.band) / CGFloat(count - 1)
        for index in 0..<count {
            let top = visible.minY + CGFloat(index) * step
            XCTAssertGreaterThan(shot.contrast(x: width, y: top..<top + Self.band), 0.8, "\(label), band \(index) of \(count)")
        }
        // No message shows beside the title, nor below the tab bar.
        XCTAssertLessThan(shot.contrast(x: 0..<100, y: 0..<barEnd - 2), 0.1, "\(label), under the bar")
        let end = window.bounds.maxY
        XCTAssertLessThan(shot.contrast(x: width, y: end - 18..<end), 0.1, "\(label), under the tab bar")
    }

    /// The window once the feed has come to rest at `place`.
    private func settled(_ window: UIWindow, at place: String, _ label: String) async throws -> Shot {
        var shot = try await atRest(window, label)
        guard place != "newest" else { return shot }
        let scroll = try XCTUnwrap(ScreenshotHost.tallScrollView(in: window), label)
        XCTAssertGreaterThan(scroll.contentSize.height - scroll.bounds.height, 900, label)
        if place == "back" {
            scroll.contentOffset.y = 400
            return try await atRest(window, label)
        }
        // Rows measured on the way to the end move it, so it is set again after the first settle.
        for _ in 0..<2 {
            scroll.contentOffset.y = scroll.contentSize.height - scroll.bounds.height
            shot = try await atRest(window, label)
        }
        XCTAssertEqual(scroll.contentOffset.y, scroll.contentSize.height - scroll.bounds.height, accuracy: 1, label)
        return shot
    }

    /// Draws the window until its feed's size, its offset and the picture stay the same for five draws running. The limit
    /// is a number of draws, not a time: a stalled machine draws fewer of them and says nothing about the feed.
    private func atRest(_ window: UIWindow, _ label: String) async throws -> Shot {
        var last: (size: CGSize, offset: CGFloat, shot: Shot)?
        var same = 0
        for _ in 0..<100 {
            try await Task.sleep(for: .milliseconds(40))
            guard let scroll = ScreenshotHost.tallScrollView(in: window) else { continue }
            let now = (size: scroll.contentSize, offset: scroll.contentOffset.y, shot: try Shot(window))
            same = last.map { $0 == now } == true ? same + 1 : 0
            if same == 5 { return now.shot }
            last = now
        }
        XCTFail("\(label): the feed did not come to rest")
        return try XCTUnwrap(last, label).shot
    }

    private func view<Found: UIView>(_ type: Found.Type, in root: UIView) -> Found? {
        if let found = root as? Found { return found }
        for sub in root.subviews { if let found = view(type, in: sub) { return found } }
        return nil
    }

    /// The window in grey levels.
    private struct Shot: Equatable {
        let width: Int
        let height: Int
        let scale: CGFloat
        let pixels: [UInt8]

        @MainActor
        init(_ window: UIWindow) throws {
            let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
                _ = window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
            }
            let drawn = try XCTUnwrap(image.cgImage)
            let (width, height) = (drawn.width, drawn.height)
            var pixels = [UInt8](repeating: 0, count: width * height)
            try pixels.withUnsafeMutableBytes { bytes in
                let context = try XCTUnwrap(CGContext(
                    data: bytes.baseAddress, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width,
                    space: CGColorSpaceCreateDeviceGray(), bitmapInfo: CGImageAlphaInfo.none.rawValue
                ))
                context.draw(drawn, in: CGRect(x: 0, y: 0, width: width, height: height))
            }
            self.width = width
            self.height = height
            scale = image.scale
            self.pixels = pixels
        }

        /// The lightest pixel of an area less its darkest, 0...1.
        func contrast(x: Range<CGFloat>, y: Range<CGFloat>) -> Double {
            var (low, high) = (UInt8.max, UInt8.min)
            for row in Int(y.lowerBound * scale)..<min(height, Int(y.upperBound * scale)) {
                for pixel in pixels[(row * width + Int(x.lowerBound * scale))..<(row * width + Int(x.upperBound * scale))] {
                    low = min(low, pixel)
                    high = max(high, pixel)
                }
            }
            return Double(Int(high) - Int(low)) / 255
        }
    }
}
