import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox card pane (Inbox redesign Task 10, mockup §1, §2, §7): an
/// approval with its status bar (Go's case `desktop_rows_action_kinds`, its
/// records seeded), the brief's Today and History, and a gone card with the
/// list hidden (`InboxListFeeds`, built from Go's golden feed, at its fixed
/// moment). Sample data only.
@MainActor
enum InboxCardPaneShotFixtures {
    private static var paths: [String] = []
    private static let defaultsSuite = "InboxCardPaneShotFixtures"

    static func cleanUp() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    enum Frame: String, CaseIterable {
        case approval, briefToday = "brief-today", briefHistory = "brief-history", goneListHidden = "gone-list-hidden"
    }

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: "inbox-card-\(frame.rawValue)", prepare: { try await view(frame) },
                       size: NSSize(width: 1180, height: 640))
        }
    }

    private static func view(_ frame: Frame) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        let feed = try InboxListFeeds.mockup()
        // The approval's record comes from Go's case, so its card and buttons draw.
        let tower = frame == .approval ? try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
            : try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults,
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        switch frame {
        case .approval:
            await vm.selectListEntry("a1", byOwner: false)
        case .briefToday:
            await vm.selectListEntry("brief-2025-11-16", byOwner: false)
        case .briefHistory:
            await vm.selectListEntry("brief-2025-11-16", byOwner: false)
            vm.cardSegment = .history
        case .goneListHidden:
            await vm.selectListEntry("a3", byOwner: true)
            vm.listPanelHidden = true
            var after = feed
            after.cards.removeAll { $0.id == "a3" }
            vm.receiveTowerFeed(after)
            await vm.refresh()
        }
        var view = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        view.now = InboxListFeeds.now
        view.onOpenAutomation = { _ in }
        return AnyView(view.detailBackground())
    }
}
