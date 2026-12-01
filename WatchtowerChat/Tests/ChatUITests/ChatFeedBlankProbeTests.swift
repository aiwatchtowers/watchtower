import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// #2543: the probe that logs a chat feed showing none of its rows.
final class ChatFeedBlankProbeTests: XCTestCase {
    private let viewport = CGRect(x: 0, y: 100, width: 400, height: 300)

    func testNoLaidOutRowIsBlank() {
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, rows: []))
    }

    func testRowsAboveOrBelowTheViewportAreBlank() {
        let above = CGRect(x: 0, y: -900, width: 400, height: 500)
        let below = CGRect(x: 0, y: 500, width: 400, height: 200)
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, rows: [above, below]))
    }

    func testASliverOfARowIsStillBlank() {
        let sliver = CGRect(x: 0, y: 398, width: 400, height: 200)
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, rows: [sliver]))
    }

    func testARowOnScreenIsNotBlank() {
        let onScreen = CGRect(x: 0, y: 350, width: 400, height: 200)
        XCTAssertFalse(ChatFeedBlankProbe.isBlank(viewport: viewport, rows: [onScreen]))
    }

    func testTheLineNamesWhereTheRowsSit() {
        let report = ChatFeedBlankProbe.Report(
            event: .switched, messageCount: 80, follows: true, viewport: viewport,
            rows: [CGRect(x: 0, y: -900, width: 400, height: 500), CGRect(x: 0, y: -400, width: 400, height: 300)]
        )
        XCTAssertEqual(report.line, "event=switched blank=true follows=true messages=80 rows=2 viewport=100…400x400 "
            + "laidOut=-900…-100")
    }
}

#if os(macOS)
import AppKit

/// The probe wired into a real feed: it checks on open and on a switch and finds the rows a feed shows.
@MainActor
final class ChatFeedBlankProbeWiringTests: XCTestCase {
    final class Feed: ObservableObject {
        @Published var messages: [ChatFeed.Message] = []
        @Published var conversationID: Int64 = 7
    }

    struct Harness: View {
        @ObservedObject var feed: Feed
        let follows: Bool
        let sink: (ChatFeedBlankProbe.Report) -> Void

        var body: some View {
            var context = ChatFeedContext()
            if follows {
                var follow = ChatFeedFollow(conversationID: feed.conversationID)
                follow.anchorsBottom = true
                context.follow = follow
            }
            return ChatFeedView(messages: feed.messages, context: context)
                .environment(\.chatFeedBlankHooks, ChatFeedBlankHooks(delay: .zero, sink: sink))
                .frame(width: 520, height: 420)
        }
    }

    private static func messages(_ count: Int, from first: Int64 = 1) -> [ChatFeed.Message] {
        (0..<Int64(count)).map { offset in
            let id = first + offset
            let text = "## Answer \(id)\n\n" + String(repeating: "A paragraph with **bold** text and more words.\n\n",
                                                      count: Int(id % 5) + 2)
            return ChatUIFixtures.message(id, role: id.isMultiple(of: 2) ? "user" : "assistant", text: text)
        }
    }

    /// Lets the window run its own display cycles (no forced layout), as the app does, until `done` holds; the
    /// limit only ends a broken run.
    private func spin(until done: () -> Bool) {
        let limit = Date().addingTimeInterval(10)
        while !done(), Date() < limit {
            RunLoop.main.run(until: Date().addingTimeInterval(0.02))
        }
    }

    func testTheProbeFindsTheRowsOfAFeedOnOpenAndOnASwitch() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            let feed = Feed()
            feed.messages = Self.messages(60)
            let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 520, height: 420), styleMask: [.titled],
                                  backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: Harness(feed: feed, follows: follows) { reports.append($0) })
            window.orderFrontRegardless()
            spin { reports.count == 1 }
            feed.conversationID = 8
            feed.messages = Self.messages(40, from: 1000)
            spin { reports.count == 2 }
            window.close()

            XCTAssertEqual(reports.first?.event, .appear, "follows=\(follows)")
            XCTAssertEqual(reports.last?.event, .switched, "follows=\(follows) \(reports.map(\.line))")
            for report in reports {
                XCTAssertGreaterThan(report.rows.count, 0, report.line)
                XCTAssertFalse(report.isBlank, report.line)
            }
        }
    }

    func testAnEmptyFeedIsNotChecked() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 520, height: 420), styleMask: [.titled],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: Harness(feed: Feed(), follows: true) { reports.append($0) })
        window.orderFrontRegardless()
        // The probe waits no time here: a check it made would have run within these display cycles.
        var cycles = 0
        spin { cycles += 1; return cycles > 10 }
        window.close()
        XCTAssertEqual(reports, [])
    }
}
#endif
