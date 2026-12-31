@testable import ChatUI
import UIKit
import XCTest

/// The hosted feeds of a phone test at rest: no feed has work due on time alone (`FeedWorkDue`: a landing, a check, a
/// relayout or a rest it scheduled) and no scroll view in the scene's shown windows has moved for three turns. A step
/// taken before that starts inside the feed's own work, which a busy runner lets come later than a quiet Mac does: a
/// fixed wait held only on the latter (#3441).
///
/// `floor`: at least so much of the feeds' time goes by, for what tells no due work (a replica's observation on its way,
/// SwiftUI's own updates). Neither it nor the due work is sat out: once nothing has moved for `quietFrames` frames of the
/// screen, the feeds' time is moved on (`FeedTime.skip`), a little a turn. Those frames are real, since SwiftUI may land
/// a jump again some layouts later and the landing must not be over before that. After `frameLimit` frames it gives up
/// and fails the test. That is no time either: a stalled machine draws fewer frames.
@MainActor
struct FeedRest {
    private static let quietFrames = 10
    private static let frameLimit = 600

    private let end: Date
    private let frames = FrameCount()
    private var look: [CGRect]
    private var still = 0
    /// The frame the feeds last moved in.
    private var moved = 0

    init(floor: TimeInterval) {
        end = FeedTime.now.addingTimeInterval(floor)
        look = Self.look()
    }

    /// Called after each turn of the caller's run loop; true once the feeds rest.
    mutating func isOver(file: StaticString = #filePath, line: UInt = #line) -> Bool {
        let now = Self.look()
        if now == look { still += 1 } else { (still, moved) = (0, frames.count) }
        look = now
        let waits = Self.feedHasWorkDue || FeedTime.now < end
        if still >= 3, !waits { return true }
        guard frames.count < Self.frameLimit else {
            let why = waits ? "a feed still has work due" : "a feed still moves"
            XCTFail("no rest after \(frames.count) frames: \(why)", file: file, line: line)
            return true
        }
        if waits, still >= 3, frames.count - moved >= Self.quietFrames { FeedTime.skip(0.05) }
        return false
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

/// The frames the screen has drawn since it was made.
@MainActor
private final class FrameCount {
    private(set) var count = 0

    init() {
        let link = CADisplayLink(target: Tick(self), selector: #selector(Tick.tick))
        link.add(to: .main, forMode: .common)
    }

    /// A display link holds its target: this one stops the link once the count is gone.
    private final class Tick: NSObject {
        weak var owner: FrameCount?
        init(_ owner: FrameCount) { self.owner = owner }

        @MainActor @objc func tick(_ link: CADisplayLink) {
            guard let owner else { return link.invalidate() }
            owner.count += 1
        }
    }
}
