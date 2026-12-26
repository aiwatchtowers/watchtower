import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

/// Board #364: an ask's Return hint goes with the owner's next input, so
/// only keystrokes and pastes count — never the app's own paste of the
/// answer line, nor the terminal's replies (a focus report as the terminal
/// takes the keyboard, a device-attributes answer).
@MainActor
final class TerminalOwnerInputTests: XCTestCase {
    func testOnlyTheOwnersInputIsReported() async throws {
        let session = HostedTerminalSession(client: SessionHostClient(
            socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { _ in FakeSessionHostTransport() }
        ))
        let terminal = try XCTUnwrap(session.view as? PalettedTerminalView)
        var reported = 0
        var bytes: [[UInt8]] = []
        let window = AlwaysKeyWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 500),
                                     styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        defer { window.close() }
        window.contentView?.addSubview(terminal)
        let toHost = terminal.hostInput
        var replies: [UInt8] = []
        terminal.hostInput = { sent, owner in
            if !owner { replies.append(contentsOf: sent) }
            toHost?(sent, owner)
        }
        session.onOwnerInput = {
            reported += 1
            bytes.append($0)
        }

        session.sendInput(Array("\u{1B}[200~Ask #1 answered\u{1B}[201~".utf8))
        terminal.feed(byteArray: Array("\u{1B}[?1004h".utf8)[...])
        XCTAssertTrue(window.makeFirstResponder(terminal))
        terminal.feed(byteArray: Array("\u{1B}[c".utf8)[...])
        await drainMainQueueTurn()
        let sent = String(bytes: replies, encoding: .utf8) ?? ""
        XCTAssertTrue(sent.contains("\u{1B}[I"), "the focus report was sent: \(sent.debugDescription)")
        XCTAssertTrue(sent.contains("\u{1B}[?"), "the device-attributes answer was sent: \(sent.debugDescription)")
        XCTAssertEqual(reported, 0, "the app's paste and the terminal's replies are not the owner's")

        terminal.send(txt: "\r")
        XCTAssertEqual(reported, 1, "a keystroke is")
        XCTAssertEqual(bytes, [[0x0D]], "with its bytes (board #379: a Return ends the owner's draft)")

        session.onOwnerInput = nil
        terminal.send(txt: "x")
        XCTAssertEqual(reported, 1)
    }
}
