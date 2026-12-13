import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The live Settings → System → Database section, hosted as System hosts it
/// (a grouped `Form`) in a window that is never ordered in: its read starts
/// on its own and its lines appear. Guards the regression where the
/// section's `.task` sat on an empty `Group` and never ran.
@MainActor
final class DatabaseSettingsSectionViewTests: XCTestCase {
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

    /// Counts the loader's runs.
    private final class Loads {
        var count = 0
    }

    private static let model = DatabaseSettingsModel(
        status: DatabaseKeyStatus(kind: .mac, createdAt: "2026-12-01T09:00:00Z"),
        recovery: .ready(createdAt: "2026-12-14T10:00:00Z"),
        locale: Locale(identifier: "en_US"), timeZone: .gmt)

    /// The section in a grouped Form, laid out in a window never ordered in.
    private final class Hosted {
        let host: NSHostingView<AnyView>
        let window: NSWindow

        init(_ section: DatabaseSettingsSection) {
            host = NSHostingView(rootView: AnyView(Form { section }.formStyle(.grouped).frame(width: 520)))
            host.frame = NSRect(x: 0, y: 0, width: 520, height: 400)
            window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = host
        }

        /// Lays out and turns the run loop until `done`, at most `turns`
        /// times (a count, not a clock).
        func spin(turns: Int = 200, until done: () -> Bool) -> Bool {
            for _ in 0..<turns {
                host.layoutSubtreeIfNeeded()
                RunLoop.main.run(until: Date().addingTimeInterval(0.01))
                if done() { return true }
            }
            return done()
        }

        /// The Form's content height.
        var contentHeight: CGFloat {
            host.layoutSubtreeIfNeeded()
            return Self.documentView(in: host)?.frame.height ?? 0
        }

        private static func documentView(in view: NSView) -> NSView? {
            if let scroll = view as? NSScrollView { return scroll.documentView }
            return view.subviews.lazy.compactMap { documentView(in: $0) }.first
        }
    }

    func testSectionLoadsAndShowsItsLines() throws {
        let center = DatabaseRecoveryCenter(cli: UnusedCLI(), pasteboard: UnusedPasteboard()) { _ in }

        // A read that never answers: the section shows its spinner row only.
        let pendingLoads = Loads()
        let pending = Hosted(DatabaseSettingsSection(center: center) {
            pendingLoads.count += 1
            try? await Task.sleep(for: .seconds(3600))
            return nil
        })
        defer { pending.window.close() }
        XCTAssertTrue(pending.spin { pendingLoads.count >= 1 }, "the read starts by itself")
        let spinnerHeight = pending.contentHeight

        // A read that answers: the status, recovery and button rows appear.
        let loads = Loads()
        let loaded = Hosted(DatabaseSettingsSection(center: center) {
            loads.count += 1
            return Self.model
        })
        defer { loaded.window.close() }
        let grew = loaded.spin { loads.count >= 1 && loaded.contentHeight > spinnerHeight + 40 }
        XCTAssertEqual(loads.count, 1, "the section's read started by itself, once")
        XCTAssertTrue(grew, "the lines appeared: \(loaded.contentHeight) vs the spinner's \(spinnerHeight)")
    }
}
