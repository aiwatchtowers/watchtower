@testable import ChatUI
import QuartzCore
import SwiftUI
import UIKit
import XCTest

/// The phone's Workchat open on a real UIScrollView (#3118): the feed shows a placeholder that fits, then the session's
/// chat arrives in one update and overflows; it must end at its bottom, not at the oldest message. Animations stay on,
/// as on a phone; the hold runs on a test clock with a long window, so a slow simulator's layouts all fall inside it.
@MainActor
final class BottomAnchoredScrollPhoneTests: XCTestCase {
    @Observable final class Source {
        var ids: [Int] = []
        /// A bar over the feed's top and a composer over its bottom, as safe area insets.
        var barHeight: CGFloat = 0
        var composerHeight: CGFloat = 0
        /// Where the rows were last laid out, in the window.
        @ObservationIgnored var frames: [Int: CGRect] = [:]
    }

    private struct Feed: View {
        let source: Source
        let seam: BottomHoldSeam
        var body: some View {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 12) {
                    if source.ids.isEmpty { Text("Asking your Mac…") }
                    ForEach(source.ids, id: \.self) { id in
                        Text("Row \(id) " + String(repeating: "word ", count: (id % 9) * 8))
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[id] = $0 }
                    }
                }
                .padding()
                .bottomAlignedInScroll()
            }
            .bottomAnchoredScroll()
            .safeAreaInset(edge: .top, spacing: 0) { Color.clear.frame(height: source.barHeight) }
            .safeAreaInset(edge: .bottom, spacing: 0) { Color.clear.frame(height: source.composerHeight) }
            .environment(\.bottomHoldSeam, seam)
        }
    }

    private func scrollView(in view: UIView) -> UIScrollView? {
        if let scroll = view as? UIScrollView { return scroll }
        for sub in view.subviews { if let found = scrollView(in: sub) { return found } }
        return nil
    }

    private func turn(_ times: Int = 60) {
        for _ in 0..<times {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
    }

    private func distanceFromBottom(_ scroll: UIScrollView) -> CGFloat {
        let bottom = scroll.contentSize.height + scroll.adjustedContentInset.bottom - scroll.bounds.height
        return bottom - scroll.contentOffset.y
    }

    /// A feed on screen in a window of its own, closed by the test's teardown.
    private func open(_ source: Source, _ seam: BottomHoldSeam) throws -> UIScrollView {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        window.rootViewController = UIHostingController(rootView: Feed(source: source, seam: seam))
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
        }
        turn()
        return try XCTUnwrap(scrollView(in: window))
    }

    /// A chat shorter than the screen sits at the bottom of what its bar and composer leave visible, with nothing to
    /// scroll (#3234).
    func testAShortChatSitsAtTheBottomWithNothingToScroll() throws {
        for (bar, composer) in [(0, 0), (0, 90), (60, 0), (60, 90)] as [(CGFloat, CGFloat)] {
            let name = "bar \(bar), composer \(composer)"
            let source = Source()
            source.barHeight = bar
            source.composerHeight = composer
            let scroll = try open(source, BottomHoldSeam(window: 600))
            source.ids = [1, 2, 3]
            turn()
            let insets = scroll.adjustedContentInset
            XCTAssertGreaterThanOrEqual(insets.top, bar, "\(name): the bar insets the feed")
            XCTAssertGreaterThanOrEqual(insets.bottom, composer, "\(name): the composer insets the feed")
            let visible = scroll.convert(scroll.bounds, to: nil).inset(by: insets)
            XCTAssertEqual(source.frames.count, 3, name)
            let gap = visible.maxY - (source.frames[3]?.maxY ?? 0)
            XCTAssertGreaterThanOrEqual(gap, 0, "\(name): above the composer")
            XCTAssertLessThan(gap, 40, "\(name): at the bottom, the column's padding below")
            XCTAssertLessThanOrEqual(scroll.contentSize.height, visible.height + 0.5, "\(name): nothing to scroll")
            XCTAssertEqual(scroll.contentOffset.y, -insets.top, accuracy: 1, "\(name): at rest")
        }
    }

    func testFeedThatJumpsFromAPlaceholderToALongChatEndsAtBottom() throws {
        let source = Source()
        let seam = BottomHoldSeam(window: 600)
        let scroll = try open(source, seam)
        source.ids = Array(1...300)
        turn()
        XCTAssertGreaterThan(scroll.contentSize.height, scroll.bounds.height)
        if #available(iOS 18, *) {
            XCTAssertTrue(seam.held, "the hold put it at the bottom")
        }
        XCTAssertEqual(distanceFromBottom(scroll), 0, accuracy: 1, "offset \(scroll.contentOffset.y) of \(scroll.contentSize.height)")
    }
}
