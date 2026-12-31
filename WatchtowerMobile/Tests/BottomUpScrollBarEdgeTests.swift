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
        guard place != "newest" else { return try await atRest(window, label) }
        try await feedAtRest(window, label)
        let scroll = try XCTUnwrap(ScreenshotHost.tallScrollView(in: window), label)
        XCTAssertGreaterThan(scroll.contentSize.height - scroll.bounds.height, 900, label)
        if place == "back" {
            scroll.contentOffset.y = 400
            return try await atRest(window, label)
        }
        // Rows measured on the way to the end move it, so it is set again after the first settle.
        scroll.contentOffset.y = scroll.contentSize.height - scroll.bounds.height
        try await feedAtRest(window, label)
        scroll.contentOffset.y = scroll.contentSize.height - scroll.bounds.height
        let shot = try await atRest(window, label)
        XCTAssertEqual(scroll.contentOffset.y, scroll.contentSize.height - scroll.bounds.height, accuracy: 1, label)
        return shot
    }

    /// What the window shows at rest.
    private func atRest(_ window: UIWindow, _ label: String) async throws -> Shot {
        try await unchanged(window, label) { try Shot(window) }
    }

    /// The feed at rest, its rows measured, for a step no picture is asserted after: none is taken.
    private func feedAtRest(_ window: UIWindow, _ label: String) async throws {
        _ = try await unchanged(window, label) { 0 }
    }

    /// Waits for the feed's own landing (`FeedRest`), then until its size, its offset and what `look` makes of it stay the
    /// same for five looks running, 40 ms of real time or more between them. Both limits are a number of turns or looks,
    /// not a time: a stalled machine takes fewer of them and says nothing about the feed.
    private func unchanged<Look: Equatable>(
        _ window: UIWindow, _ label: String, _ look: () throws -> Look
    ) async throws -> Look {
        var rest = FeedRest(floor: 0)
        var isLanded = false
        for _ in 0..<Self.landingTurns where !isLanded {
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
            await Task.yield()
            isLanded = rest.isOver()
        }
        guard isLanded else {
            XCTFail("\(label): the feed did not come to rest")
            return try look()
        }
        var last: (size: CGSize, offset: CGFloat, look: Look)?
        var same = 0
        for _ in 0..<100 {
            try await Task.sleep(for: .milliseconds(40))
            guard let scroll = ScreenshotHost.tallScrollView(in: window) else { continue }
            let now = (size: scroll.contentSize, offset: scroll.contentOffset.y, look: try look())
            same = last.map { $0 == now } == true ? same + 1 : 0
            if same == 5 { return now.look }
            last = now
        }
        XCTFail("\(label): the feed did not come to rest")
        return try XCTUnwrap(last, label).look
    }

    /// Far past a landing with its second scroll, at 10 ms a turn.
    private static let landingTurns = 500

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
            let scale = window.screen.scale
            let (width, height) = (Int(window.bounds.width * scale), Int(window.bounds.height * scale))
            var pixels = [UInt8](repeating: 0, count: width * height)
            try pixels.withUnsafeMutableBytes { bytes in
                let context = try XCTUnwrap(CGContext(
                    data: bytes.baseAddress, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width,
                    space: CGColorSpaceCreateDeviceGray(), bitmapInfo: CGImageAlphaInfo.none.rawValue
                ))
                // Straight into grey: through an image the colours of every pixel were converted twice, most of a draw's time.
                context.translateBy(x: 0, y: CGFloat(height))
                context.scaleBy(x: scale, y: -scale)
                UIGraphicsPushContext(context)
                defer { UIGraphicsPopContext() }
                XCTAssertTrue(window.drawHierarchy(in: window.bounds, afterScreenUpdates: true), "the window is drawn")
            }
            self.width = width
            self.height = height
            self.scale = scale
            self.pixels = pixels
        }

        /// As the made one compares, at memory speed: a debug build compares the pixels of an array one by one.
        static func == (one: Self, other: Self) -> Bool {
            guard (one.width, one.height, one.scale) == (other.width, other.height, other.scale) else { return false }
            return one.pixels.withUnsafeBytes { ones in
                other.pixels.withUnsafeBytes { others in
                    guard ones.count == others.count, let mine = ones.baseAddress, let theirs = others.baseAddress else { return false }
                    return memcmp(mine, theirs, ones.count) == 0
                }
            }
        }

        /// The lightest pixel of an area less its darkest, 0...1.
        func contrast(x: Range<CGFloat>, y: Range<CGFloat>) -> Double {
            var (low, high) = (UInt8.max, UInt8.min)
            pixels.withUnsafeBufferPointer { pixels in
                for row in Int(y.lowerBound * scale)..<min(height, Int(y.upperBound * scale)) {
                    for index in (row * width + Int(x.lowerBound * scale))..<(row * width + Int(x.upperBound * scale)) {
                        let pixel = pixels[index]
                        if pixel < low { low = pixel }
                        if pixel > high { high = pixel }
                    }
                }
            }
            return Double(Int(high) - Int(low)) / 255
        }
    }
}
