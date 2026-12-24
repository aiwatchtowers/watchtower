import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// Home's Create Recovery Phrase… reaching the Database section (Task 15b):
/// a request opens the Prepare sheet once and is cleared; on a `dev` or
/// plaintext workspace (no Prepare) it is cleared and opens nothing.
@MainActor
final class DatabaseSettingsSectionTests: XCTestCase {
    private struct UnusedCLI: RecoveryCLI {
        func create() async throws -> RecoveryCreateAnswer { throw RecoveryCLIError.launch("not in this test") }
        func forget() async throws -> RecoveryForgetAnswer { throw RecoveryCLIError.launch("not in this test") }
        func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
            throw RecoveryCLIError.launch("not in this test")
        }
    }

    private struct UnusedPasteboard: ConcealedPasteboard {
        func write(_ string: String) -> Int { 0 }
        var changeCount: Int { 0 }
        func clear() {}
    }

    private func makeCenter() -> DatabaseRecoveryCenter {
        DatabaseRecoveryCenter(cli: UnusedCLI(), pasteboard: UnusedPasteboard()) { _ in }
    }

    private static func model(_ kind: DatabaseKeyStatus.Kind, _ recovery: RecoveryFileState = .absent)
        -> DatabaseSettingsModel {
        DatabaseSettingsModel(status: DatabaseKeyStatus(kind: kind), recovery: recovery)
    }

    func testRequestOpensTheSheetOnceAndClears() {
        let center = makeCenter()
        center.requestPrepare(true)
        center.answerPrepareRequest(Self.model(.mac))
        XCTAssertEqual(center.state, .intro(replacing: false))
        XCTAssertFalse(center.prepareRequested)
        center.close()
        center.answerPrepareRequest(Self.model(.mac))
        XCTAssertEqual(center.state, .closed, "answered once")
    }

    func testRequestWithARecoveryFileOffersReplace() {
        let center = makeCenter()
        center.requestPrepare(true)
        center.answerPrepareRequest(Self.model(.mac, .corrupt))
        XCTAssertEqual(center.state, .intro(replacing: true))
    }

    func testRequestWithoutPrepareClearsAndOpensNothing() {
        for model in [Self.model(.dev), Self.model(.plaintext),
                      DatabaseSettingsModel(status: DatabaseKeyStatus(kind: .mac, failure: .locked), recovery: .absent)] {
            let center = makeCenter()
            center.requestPrepare(true)
            center.answerPrepareRequest(model)
            XCTAssertEqual(center.state, .closed, "\(model.statusLine)")
            XCTAssertFalse(center.prepareRequested)
        }
        let center = makeCenter()
        center.requestPrepare(true)
        center.answerPrepareRequest(nil)
        XCTAssertFalse(center.prepareRequested, "an unreadable workspace clears it too")
        XCTAssertEqual(center.state, .closed)
    }

    func testNoRequestOpensNothing() {
        let center = makeCenter()
        center.answerPrepareRequest(Self.model(.mac))
        XCTAssertEqual(center.state, .closed)
    }

    /// The live section answers a request made before it appeared (Settings
    /// opened by Home's button): hosted in a grouped Form in a window never
    /// ordered in, as System hosts it.
    func testHostedSectionAnswersAPendingRequest() {
        let center = makeCenter()
        center.requestPrepare(true)
        let section = DatabaseSettingsSection(center: center) { Self.model(.mac) }
        let host = NSHostingView(rootView: Form { section }.formStyle(.grouped).frame(width: 520))
        host.frame = NSRect(x: 0, y: 0, width: 520, height: 400)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer {
            center.close()
            window.close()
        }
        for _ in 0..<200 where center.prepareRequested {
            host.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        XCTAssertFalse(center.prepareRequested, "answered")
        XCTAssertEqual(center.state, .intro(replacing: false), "the Prepare sheet opens")
    }
}
