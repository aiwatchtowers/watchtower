import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

/// Board #564: output printed in a workbench terminal cannot read the
/// owner's clipboard through OSC 52; OSC 52 write and the terminal's other
/// delegate calls still go through. A spy stands in for the view, so no
/// test touches the real pasteboard.
@MainActor
final class TerminalClipboardReadGuardTests: XCTestCase {
    /// Records every `TerminalViewDelegate` call; its clipboard holds text,
    /// so an unguarded OSC 52 query would be answered.
    private final class SpyDelegate: TerminalViewDelegate {
        var calls: [String] = []
        var copied: [Data] = []
        var sent: [UInt8] = []

        func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) { calls.append("sizeChanged") }
        func setTerminalTitle(source: TerminalView, title: String) { calls.append("setTerminalTitle") }
        func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {
            calls.append("hostCurrentDirectoryUpdate")
        }
        func send(source: TerminalView, data: ArraySlice<UInt8>) {
            calls.append("send")
            sent.append(contentsOf: data)
        }
        func scrolled(source: TerminalView, position: Double) { calls.append("scrolled") }
        func requestOpenLink(source: TerminalView, request: TerminalLinkRequest) { calls.append("requestOpenLink") }
        func bell(source: TerminalView) { calls.append("bell") }
        func bell(source: TerminalView, style: BellStyle) { calls.append("bell style") }
        func programStatusChanged(source: TerminalView, records: [TerminalProgramStatus]) { calls.append("programStatusChanged") }
        func selectionFinished(source: TerminalView) { calls.append("selectionFinished") }
        func progressReport(source: TerminalView, report: Terminal.ProgressReport) { calls.append("progressReport") }
        func notification(source: TerminalView, title: String, body: String) { calls.append("notification") }
        func kittyClipboardCapabilities(source: TerminalView) -> KittyClipboardCapabilities {
            calls.append("kittyClipboardCapabilities")
            return [.standardRead, .standardWrite]
        }
        func kittyClipboardAvailableMimeTypes(source: TerminalView, location: KittyClipboardLocation) -> [String]? {
            calls.append("kittyClipboardAvailableMimeTypes")
            return ["text/plain"]
        }
        func clipboardCopy(source: TerminalView, content: Data) {
            calls.append("clipboardCopy")
            copied.append(content)
        }
        func clipboardRead(source: TerminalView) -> Data? {
            calls.append("clipboardRead")
            return Data("owner-secret".utf8)
        }
        func iTermContent(source: TerminalView, content: ArraySlice<UInt8>) { calls.append("iTermContent") }
        func rangeChanged(source: TerminalView, startY: Int, endY: Int) { calls.append("rangeChanged") }
    }

    private func makeTerminal() -> PalettedTerminalView {
        PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
    }

    /// The pin: the app's terminal view routes its delegate calls through the guard.
    func testTerminalViewInstallsTheGuard() throws {
        let terminal = makeTerminal()
        XCTAssertTrue(try XCTUnwrap(terminal.terminalDelegate) is TerminalClipboardReadGuard)
    }

    /// SwiftTerm 1.99.6's requirements: all reach the view but the clipboard
    /// reads — `clipboardRead` answers nil, and the kitty clipboard protocol
    /// (OSC 5522) is off, its reads included.
    func testForwardsEveryRequirementExceptClipboardRead() {
        let terminal = makeTerminal()
        let spy = SpyDelegate()
        let guardDelegate = TerminalClipboardReadGuard(view: spy)
        guardDelegate.sizeChanged(source: terminal, newCols: 80, newRows: 24)
        guardDelegate.setTerminalTitle(source: terminal, title: "t")
        guardDelegate.hostCurrentDirectoryUpdate(source: terminal, directory: "/tmp")
        guardDelegate.send(source: terminal, data: [0x61][...])
        guardDelegate.scrolled(source: terminal, position: 0.5)
        guardDelegate.requestOpenLink(source: terminal, request: TerminalLinkRequest(
            link: "https://example.com", params: [:], isExplicit: true
        ))
        guardDelegate.bell(source: terminal)
        guardDelegate.clipboardCopy(source: terminal, content: Data("x".utf8))
        guardDelegate.iTermContent(source: terminal, content: [][...])
        guardDelegate.rangeChanged(source: terminal, startY: 0, endY: 1)
        guardDelegate.programStatusChanged(source: terminal, records: [])
        guardDelegate.selectionFinished(source: terminal)
        guardDelegate.notification(source: terminal, title: "t", body: "b")
        guardDelegate.bell(source: terminal, style: .sound)
        guardDelegate.progressReport(source: terminal, report: .init(state: .set, progress: 5))
        XCTAssertNil(guardDelegate.clipboardRead(source: terminal))
        XCTAssertEqual(spy.calls, [
            "sizeChanged", "setTerminalTitle", "hostCurrentDirectoryUpdate", "send", "scrolled",
            "requestOpenLink", "bell", "clipboardCopy", "iTermContent", "rangeChanged",
            "programStatusChanged", "selectionFinished", "notification", "bell style", "progressReport"
        ])
    }

    /// The kitty clipboard protocol (OSC 5522) is refused at every step. `nil`
    /// or `.unsupported` would not refuse: SwiftTerm then goes to the platform
    /// pasteboard itself.
    func testTheKittyClipboardIsRefused() {
        let terminal = makeTerminal()
        let spy = SpyDelegate()
        let guardDelegate = TerminalClipboardReadGuard(view: spy)
        XCTAssertTrue(guardDelegate.kittyClipboardCapabilities(source: terminal).isEmpty)
        for location in [KittyClipboardLocation.standard, .primary] {
            XCTAssertEqual(guardDelegate.kittyClipboardAvailableMimeTypes(source: terminal, location: location), [])
            XCTAssertEqual(
                guardDelegate.kittyClipboardRead(source: terminal, location: location, mimeType: "text/plain"), .denied
            )
            let permission = guardDelegate.kittyClipboardRequestPermission(source: terminal, request: .init(
                direction: .read, location: location, name: "x", mimeTypes: ["text/plain"], canRememberPassword: true
            ))
            guard case .deny = permission else { return XCTFail("\(permission)") }
            XCTAssertEqual(guardDelegate.kittyClipboardWrite(
                source: terminal, location: location, content: .init(representations: [])
            ), .denied)
        }
        XCTAssertEqual(spy.calls, [])
    }

    /// Through a real terminal: an OSC 52 query (`ESC ] 52 ; c ; ? BEL`) gets
    /// no reply although the clipboard behind the guard holds text, and an
    /// OSC 52 write still reaches `clipboardCopy`.
    func testOSC52QueryIsNotAnsweredAndWriteStillCopies() async {
        let terminal = makeTerminal()
        let spy = SpyDelegate()
        let guardDelegate = TerminalClipboardReadGuard(view: spy)
        terminal.terminalDelegate = guardDelegate

        terminal.feed(byteArray: Array("\u{1B}]52;c;?\u{07}".utf8)[...])
        await drainMainQueueTurn()
        XCTAssertFalse(spy.calls.contains("clipboardRead"))
        XCTAssertTrue(spy.sent.isEmpty, "no OSC 52 reply reaches the pty")

        let payload = Data("copied text".utf8).base64EncodedString()
        terminal.feed(byteArray: Array("\u{1B}]52;c;\(payload)\u{07}".utf8)[...])
        await drainMainQueueTurn()
        XCTAssertEqual(spy.copied, [Data("copied text".utf8)])
    }

    /// Other terminal replies still reach the process: a device-attributes
    /// query (`ESC [ c`) is answered through the guard.
    func testOtherRepliesStillReachTheProcess() async {
        let terminal = makeTerminal()
        var sent: [UInt8] = []
        terminal.hostInput = { bytes, _ in sent.append(contentsOf: bytes) }
        terminal.feed(byteArray: Array("\u{1B}[c".utf8)[...])
        await drainMainQueueTurn()
        XCTAssertTrue((String(bytes: sent, encoding: .utf8) ?? "").hasPrefix("\u{1B}[?"), "DA reply forwarded")
    }
}
