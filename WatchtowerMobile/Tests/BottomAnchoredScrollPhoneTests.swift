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
                    }
                }
                .padding()
                .bottomAlignedInScroll()
            }
            .bottomAnchoredScroll()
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

    func testFeedThatJumpsFromAPlaceholderToALongChatEndsAtBottom() throws {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        let source = Source()
        let seam = BottomHoldSeam(window: 600)
        window.rootViewController = UIHostingController(rootView: Feed(source: source, seam: seam))
        window.makeKeyAndVisible()
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }
        turn()
        let scroll = try XCTUnwrap(scrollView(in: window))

        source.ids = Array(1...300)
        turn()
        XCTAssertGreaterThan(scroll.contentSize.height, scroll.bounds.height)
        if #available(iOS 18, *) {
            XCTAssertTrue(seam.held, "the hold put it at the bottom")
        }
        XCTAssertEqual(distanceFromBottom(scroll), 0, accuracy: 1, "offset \(scroll.contentOffset.y) of \(scroll.contentSize.height)")
    }
}
