import AppKit
import XCTest
@testable import WatchtowerDesktop

/// What the pointer shows over a link in the terminal.
@MainActor
final class TerminalLinkHoverTests: XCTestCase {
    /// The hand shows over a link a click opens. The answer is kept while the
    /// pointer stays on the link, so moving over it does not read the disk.
    func testTheHandShowsOverAFileOfTheFolderOnly() throws {
        let folder = FileManager.default.temporaryDirectory
            .appendingPathComponent("link-hover-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = folder.appendingPathComponent("a.go")
        try "x\n".write(to: file, atomically: true, encoding: .utf8)
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        let path = folder.path
        view.setPathLinks(folder: { path }, open: { _ in })
        XCTAssertTrue(view.pointerShowsHand(overLink: "a.go:3", isExplicit: false))
        try FileManager.default.removeItem(at: file)
        XCTAssertTrue(view.pointerShowsHand(overLink: "a.go:3", isExplicit: false), "still on the link")
        XCTAssertFalse(view.pointerShowsHand(overLink: "/etc/hosts:1", isExplicit: false))
        XCTAssertFalse(view.pointerShowsHand(overLink: "a.go:3", isExplicit: false), "asked again after another link")
    }
}
