import AppKit
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The Inbox's list panel with "Not set up" open
/// (docs/design/mockups/inbox-not-set-up-line): at its default width, with a
/// note and a failed press, and at its narrowest.
@MainActor
enum InboxNotSetUpShotFixtures {
    private static var installs: [ModuleInstall] = []
    private static var paths: [String] = []
    private static let defaultsSuite = "InboxNotSetUpShotFixtures"

    static func cleanUp() {
        installs.forEach { $0.stop() }
        installs = []
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "inbox-not-set-up-open", prepare: { try await panel(width: 340) },
                       size: NSSize(width: 340, height: 560)),
            DesignShot(name: "inbox-not-set-up-notes", prepare: { try await panel(width: 340, notes: true) },
                       size: NSSize(width: 340, height: 560)),
            DesignShot(name: "inbox-not-set-up-narrow", prepare: { try await panel(width: 280) },
                       size: NSSize(width: 280, height: 560))
        ]
    }

    /// Morning brief, Idea finder and Track my threads are not set up.
    /// `notes`: Try brings a removed Digests back, and a Remove failed.
    static func app(notes: Bool = false) async throws -> AppState {
        let install = try await ModuleInstall.ready(
            // Either switch of Digests would bring a removed one back.
            off: Set(["briefing", "day-plan", "ideas"] + (notes ? ["slack-digests", "stream-digests"] : ["tracks"])),
            removed: notes ? [.digests] : [], connected: .init(slack: true, mail: true))
        installs.append(install)
        if notes {
            try await install.pool.write { db in
                try db.execute(sql: """
                    CREATE TRIGGER stays BEFORE INSERT ON module_state
                    BEGIN SELECT RAISE(ABORT, 'The database is busy. Try again.'); END
                    """)
            }
            _ = await install.app.modules.remove(.ideaFinder, withDependents: false)
            XCTAssertNotNil(install.app.modules.errors[.ideaFinder], "the failed press")
            XCTAssertNotNil(install.app.modules.tryNote(.trackMyThreads), "the note")
        }
        return install.app
    }

    private static func panel(width: CGFloat, notes: Bool = false) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        let tower = try FeedCaseTransport.serving(try InboxListFeeds.withFolded(rows: 3, total: 11), pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults,
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return AnyView(InboxListPanel(vm: vm, now: InboxListFeeds.now, showsNotSetUp: true)
            .frame(width: width)
            .panelSurface()
            .environment(try await app(notes: notes)))
    }
}
