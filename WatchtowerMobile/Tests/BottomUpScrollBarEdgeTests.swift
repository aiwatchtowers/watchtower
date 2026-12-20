import ChatUI
import ChatWire
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// A chat taller than the screen, under the navigation bar, as it is drawn. From iOS 26 on the system blurs a scroll
/// view's edge under the bar; on the flipped feed (`BottomUpScroll`) that blur covered every message.
@MainActor
final class BottomUpScrollBarEdgeTests: XCTestCase {
    private static let text = "The quick brown fox jumps over the lazy dog. The quick brown fox jumps over the lazy dog."

    private struct Screen<Feed: View>: View {
        let feed: Feed
        var body: some View {
            TabView {
                NavigationStack {
                    feed
                        .navigationTitle("Title")
                        .navigationBarTitleDisplayMode(.inline)
                        .safeAreaInset(edge: .bottom, spacing: 0) { PhoneSurface.page.frame(height: 80) }
                }
                .tabItem { Label("Chats", systemImage: "hammer") }
            }
        }
    }

    func testALongChatIsDrawnSharp() async throws {
        let messages = (1...30).map {
            ChatFeed.Message(id: $0, role: $0.isMultiple(of: 2) ? "user" : "assistant", text: Self.text, status: "complete", createdAt: Date())
        }
        var context = ChatFeedContext()
        context.follow = ChatFeedFollow(conversationID: 1, liveMessageID: nil)
        try await assertSharp("chat", ChatFeedView(messages: messages, context: context))
    }

    func testALongWorkchatIsDrawnSharp() async throws {
        try await assertSharp("workchat", BubbleFeed {
            ForEach(0..<40) { _ in Text(Self.text).bottomUpItem() }
        })
    }

    private func assertSharp(_ name: String, _ feed: some View) async throws {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        for style in [UIUserInterfaceStyle.light, .dark] {
            let window = UIWindow(windowScene: scene)
            window.frame = scene.screen.bounds
            window.overrideUserInterfaceStyle = style
            window.rootViewController = UIHostingController(rootView: Screen(feed: feed))
            window.makeKeyAndVisible()
            defer {
                window.isHidden = true
                window.rootViewController = nil
            }
            try await Task.sleep(for: .milliseconds(600))
            let scroll = try XCTUnwrap(ScreenshotHost.tallScrollView(in: window), name)
            let bar = try XCTUnwrap(navigationBar(in: window), name)
            for place in ["newest", "back", "oldest"] {
                let label = "\(name), \(style == .dark ? "dark" : "light"), \(place)"
                let end = scroll.contentSize.height - scroll.bounds.height
                XCTAssertGreaterThan(end, 400, label)
                if place != "newest" { scroll.contentOffset.y = place == "back" ? 400 : end }
                try await Task.sleep(for: .milliseconds(400))
                let shot = try Shot(window)
                let feedArea = bar.convert(bar.bounds, to: window).maxY..<(scroll.convert(scroll.bounds, to: window).maxY)
                let third = (feedArea.upperBound - feedArea.lowerBound) / 3
                // Text at full contrast in the top, the middle and the bottom of what the bars leave visible.
                for part in 0..<3 {
                    let top = feedArea.lowerBound + CGFloat(part) * third
                    XCTAssertGreaterThan(shot.contrast(x: 0..<window.bounds.width, y: top..<top + third), 0.8, "\(label), part \(part)")
                }
                // No message shows through beside the status bar and the title.
                XCTAssertLessThan(shot.contrast(x: 0..<100, y: 0..<feedArea.lowerBound - 2), 0.1, "\(label), under the bar")
            }
        }
    }

    private func navigationBar(in view: UIView) -> UINavigationBar? {
        if let bar = view as? UINavigationBar { return bar }
        for sub in view.subviews { if let bar = navigationBar(in: sub) { return bar } }
        return nil
    }

    /// The window in grey levels.
    private struct Shot {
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
            width = drawn.width
            height = drawn.height
            scale = image.scale
            var pixels = [UInt8](repeating: 0, count: width * height)
            let context = try XCTUnwrap(CGContext(
                data: &pixels, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width,
                space: CGColorSpaceCreateDeviceGray(), bitmapInfo: CGImageAlphaInfo.none.rawValue
            ))
            context.draw(drawn, in: CGRect(x: 0, y: 0, width: width, height: height))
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
