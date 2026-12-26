import AppKit
import XCTest
@testable import WatchtowerDesktop

/// What the pointer shows over a link in the terminal. SwiftTerm asks for the
/// view's pointer on each update, then for the hand if it is over a link.
@MainActor
final class TerminalLinkHoverTests: XCTestCase {
    /// The hand shows over a link a click opens. The answer is kept while the
    /// pointer stays on the link, so moving over it does not read the disk.
    func testTheHandShowsOverAFileOfTheFolderOnly() throws {
        let (view, folder) = try makeView()
        let file = folder.appendingPathComponent("a.go")
        try "x\n".write(to: file, atomically: true, encoding: .utf8)
        XCTAssertTrue(hover(view, "a.go:3"))
        try FileManager.default.removeItem(at: file)
        XCTAssertTrue(hover(view, "a.go:3"), "still on the link")
        XCTAssertFalse(hover(view, "/etc/hosts:1"))
        XCTAssertFalse(hover(view, "a.go:3"), "asked again after another link")
    }

    /// The agent names a file before it writes it.
    func testALinkIsAskedAgainOnceThePointerLeftIt() throws {
        let (view, folder) = try makeView()
        XCTAssertFalse(hover(view, "new.go:1"))
        try "x\n".write(to: folder.appendingPathComponent("new.go"), atomically: true, encoding: .utf8)
        _ = view.pointerCursor(modifiers: []) // over plain text
        XCTAssertTrue(hover(view, "new.go:1"))
    }

    private func hover(_ view: PalettedTerminalView, _ link: String) -> Bool {
        _ = view.pointerCursor(modifiers: [])
        return view.pointerShowsHand(overLink: link, isExplicit: false)
    }

    private func makeView() throws -> (PalettedTerminalView, URL) {
        let folder = FileManager.default.temporaryDirectory
            .appendingPathComponent("link-hover-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: folder) }
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        let path = folder.path
        view.setPathLinks(folder: { path }, open: { _ in })
        return (view, folder)
    }
}
