import DesignKit
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The real strip of a session whose goal another session shows (mockup
/// docs/design/mockups/watchman-sub-sessions, 2a–2c), on `acme` sample data. A `Menu` does not render in a shot: 2c draws
/// its items under the strip, in the real copy.
@MainActor
enum WithWatchmanLineShotFixtures {
    private enum Frame: String, CaseIterable {
        case line, split
        case menu = "own-row"
        /// Beside the mockup: a parent that is not the umbrella, a long title, and both where there is little room.
        case parent
        case long
        case narrow
        case narrowBoth = "narrow-both"
        /// What the Watchman button would warn of, beside the line.
        case notice

        var width: CGFloat {
            switch self {
            case .line, .long, .menu, .notice: 760
            case .parent: 900
            case .split: 560
            case .narrow: 480
            case .narrowBoth: 520
            }
        }
    }

    private static var kept: [AnyObject] = []
    private static var paths: [String] = []

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: "strip-with-watchman-\(frame.rawValue)", prepare: { try await strip(frame) },
                       size: NSSize(width: frame.width, height: 0))
        }
    }

    /// The control's own read: nothing to warn of while the daemon runs.
    private static func status(running: Bool) -> String {
        #"{"ok":true,"workbenches":[],"mode":"off","mode_since":null,"armed":[],"armed_sessions":[],"daemon_running":\#(running)}"#
    }

    static func cleanUp() {
        paths.forEach(TestDatabase.cleanup(path:))
        (paths, kept) = ([], [])
    }

    private static func strip(_ frame: Frame) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let isLong = [.long, .narrow, .narrowBoth].contains(frame)
        let title = isLong ? "Quiet start for every workspace without the morning noise of yesterday" : "Quiet start"
        let hasOtherParent = [.parent, .narrowBoth].contains(frame)
        let (project, ids) = try await pool.write { db -> (Workbench, [Int64]) in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let ids = try [title, "Inbox cleanup", "Export reports to PDF"].map { title in
                try TerminalSessionQueries.create(db, .init(
                    projectID: id, kind: .claude, title: title, folderPath: "/tmp/acme",
                    agentSessionID: UUID().uuidString.lowercased())).id
            }
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?",
                           arguments: [ids[hasOtherParent ? 2 : 0], ids[1]])
            let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            return (project, ids)
        }
        let (umbrella, session) = (ids[0], ids[1])
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil,
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite)))
        vm.selectedWorkbenchID = project.id
        await vm.loadSessions(projectID: project.id)
        let since = Date(timeIntervalSince1970: 1_796_000_000)
        let armings = Dictionary(uniqueKeysWithValues: [umbrella, session].map { id in
            (id, WatchmanArmedState(arming: .viaTarget(since: since), ownRow: frame == .menu, targets: [70],
                                    goal: .init(met: 1, total: 3, merged: 7, tasks: 10), goalTarget: 70,
                                    umbrella: id == umbrella ? nil : umbrella, workbench: project.id))
        })
        let runner = FakeCLIRunner(stdout: Data(status(running: frame != .notice).utf8))
        let watchman = WatchmanCenter(runner: runner, clock: { since.addingTimeInterval(6 * 3600) }, armings: armings)
        vm.watchman = watchman
        let pane = WorkspacePane.sessionChat(session)
        var layout = WorkspaceLayout.default
        layout.show(pane)
        if frame == .split { layout.split(with: .board) }
        vm.setLayout(layout, projectID: project.id)
        kept += [vm, watchman]
        return AnyView(VStack(alignment: .trailing, spacing: 0) {
            WorkbenchSessionStrip(vm: vm, project: project, pane: pane, sessionID: session, isSplit: frame == .split,
                                  isExpanded: false)
            Divider()
            if frame == .menu { menu(umbrella: title) }
            Color.clear.frame(height: Spacing.large)
        }
        .detailBackground())
    }

    private static func menu(umbrella: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(SessionNestingPresentation.withWatchman(title: umbrella))
            Divider()
            ForEach([WatchmanArmingCopy.menuGoal, WatchmanArmingCopy.instructionButton, WatchmanArmingCopy.menuJournal], id: \.self) {
                Text($0)
            }
            Divider()
            Text(WatchmanArmingCopy.alsoThroughTargets([70])).foregroundStyle(.secondary)
            Text(WatchmanArmingCopy.takeBack)
        }
        .padding(Spacing.medium)
        .fixedSize()
        .card()
        .padding(Spacing.regular)
    }
}
