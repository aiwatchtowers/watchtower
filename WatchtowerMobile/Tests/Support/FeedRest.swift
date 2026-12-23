@testable import ChatUI
import UIKit
import XCTest

/// The hosted feeds of a phone test at rest: no feed has work due on time alone (`FeedWorkDue`: a landing, a check, a
/// relayout or a rest it scheduled) and no scroll view in the scene's shown windows has moved for three turns. A step
/// taken before that starts inside the feed's own work, which a busy runner lets come later than a quiet Mac does: a
/// fixed wait held only on the latter (#3441).
///
/// `floor` keeps the margin the fixed wait gave what tells no due work (a replica's observation on its way, SwiftUI's
/// own updates). At `wall` it gives up and fails the test: a feed that keeps scheduling work or moving never rests.
@MainActor
struct FeedRest {
    /// Also how long `turnUntil` waits for a condition of the test's own.
    static let wall: TimeInterval = 20

    private let start = Date()
    private let floor: TimeInterval
    private var look: [CGRect]
    private var still = 0

    init(floor: TimeInterval) {
        self.floor = floor
        look = Self.look()
    }

    /// Called after each turn of the caller's run loop; true once the feeds rest, or once the wall is passed (failed).
    mutating func isOver(file: StaticString = #filePath, line: UInt = #line) -> Bool {
        let now = Self.look()
        still = now == look ? still + 1 : 0
        look = now
        let elapsed = Date().timeIntervalSince(start)
        let isDue = Self.feedHasWorkDue
        if still >= 3, !isDue, elapsed >= floor { return true }
        guard elapsed >= Self.wall else { return false }
        let why = isDue ? "a feed still has work due" : "a feed still moves"
        XCTFail("the feeds did not rest in \(Int(Self.wall)) s: \(why)", file: file, line: line)
        return true
    }

    /// Only a debug build of ChatUI tells; the tests build one.
    private static var feedHasWorkDue: Bool {
        #if DEBUG
        FeedWorkDue.any
        #else
        false
        #endif
    }

    /// Every scroll view's offset and content size, in the scene's shown windows.
    private static func look() -> [CGRect] {
        var rects: [CGRect] = []
        func walk(_ view: UIView) {
            if let scroll = view as? UIScrollView {
                rects.append(CGRect(origin: scroll.contentOffset, size: scroll.contentSize))
            }
            view.subviews.forEach(walk)
        }
        let windows = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.flatMap(\.windows)
        windows.filter { !$0.isHidden }.forEach(walk)
        return rects
    }
}
