@testable import ChatUI
import UIKit

/// The hosted feeds of a phone test at rest: no feed has work due on time alone (`FeedWorkDue`: a landing, a check, a
/// relayout or a rest it scheduled) and no scroll view in the scene's shown windows has moved for three turns. A step
/// taken before that starts inside the feed's own work, which a busy runner lets come later than a quiet Mac does: a
/// fixed wait held only on the latter (#3441).
///
/// `floor` keeps the margin the fixed wait gave what tells no due work (a replica's observation on its way, SwiftUI's
/// own updates). There is no wall-clock cap: a feed that never rests hangs the test until xcodebuild's per-test
/// allowance (`MOBILE_TEST_LIMIT`) fails it by name.
@MainActor
struct FeedRest {
    private let start = Date()
    private let floor: TimeInterval
    private var look: [CGRect]
    private var still = 0

    init(floor: TimeInterval) {
        self.floor = floor
        look = Self.look()
    }

    /// Called after each turn of the caller's run loop; true once the feeds rest.
    mutating func isOver() -> Bool {
        let now = Self.look()
        still = now == look ? still + 1 : 0
        look = now
        return still >= 3 && !Self.feedHasWorkDue && Date().timeIntervalSince(start) >= floor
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
