import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

extension TerminalView {
    /// A visible row's text without its trailing spaces.
    func rowText(_ row: Int) -> String? {
        visibleRowsText(row..<(row + 1)).first.map { text in
            String(text.reversed().drop { $0 == " " }.reversed())
        }
    }

    /// Every visible row's text (`rowText`).
    var rowTexts: [String] { (0..<terminalDimensions.rows).compactMap(rowText) }
}

/// Runs what is already queued on the main queue (FIFO), no waiting on time:
/// SwiftTerm hands a terminal's replies over on a later main-queue turn.
@MainActor
func drainMainQueueTurn() async {
    await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
}

/// A window a test can make key without activating the app.
final class AlwaysKeyWindow: NSWindow {
    override var isKeyWindow: Bool { true }
}

/// Stands in for SwiftTerm's own Metal surface, whose class is internal: a
/// view backed by a `CAMetalLayer`.
final class FakeMetalSurface: NSView {
    override init(frame: NSRect) {
        super.init(frame: frame)
        wantsLayer = true
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override func makeBackingLayer() -> CALayer { CAMetalLayer() }
}
