import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop

/// `WorkchatFocusProbe` behind one half of a hosted window: the keyboard
/// moving into that half reports, into the other half does not (spec
/// 2026-11-27 rules 3 and 6: a Workchat with the keyboard is the focused
/// session).
@MainActor
final class WorkchatFocusProbeTests: XCTestCase {
    private final class Counter {
        var count = 0
    }

    private struct Root: View {
        let counter: Counter
        @State private var left = ""
        @State private var right = ""

        var body: some View {
            HStack(spacing: 0) {
                TextField("left", text: $left)
                    .frame(width: 200, height: 100)
                    .background(WorkchatFocusProbe { counter.count += 1 })
                TextField("right", text: $right)
                    .frame(width: 200, height: 100)
            }
        }
    }

    private func spin() {
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
    }

    private func fields(in view: NSView) -> [NSTextField] {
        let own = (view as? NSTextField).map { [$0] } ?? []
        return own + view.subviews.flatMap { fields(in: $0) }
    }

    func testTheKeyboardInsideThePaneReportsAndOutsideDoesNot() throws {
        let counter = Counter()
        let host = NSHostingView(rootView: Root(counter: counter))
        host.frame = NSRect(x: 0, y: 0, width: 400, height: 100)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        spin()
        defer { window.close() }
        let found = fields(in: host).sorted { $0.convert($0.bounds, to: nil).minX < $1.convert($1.bounds, to: nil).minX }
        XCTAssertEqual(found.count, 2)
        let (left, right) = try (XCTUnwrap(found.first), XCTUnwrap(found.last))

        XCTAssertTrue(window.makeFirstResponder(right))
        spin()
        XCTAssertEqual(counter.count, 0, "the keyboard beside the pane")

        XCTAssertTrue(window.makeFirstResponder(left))
        spin()
        XCTAssertGreaterThan(counter.count, 0, "the keyboard in the pane")

        let reported = counter.count
        XCTAssertTrue(window.makeFirstResponder(right))
        window.makeFirstResponder(nil)
        spin()
        XCTAssertEqual(counter.count, reported, "leaving the pane reports nothing")
    }
}
