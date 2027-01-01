import DesignKit
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// A goal's sessions folded under its umbrella in the real sessions panel (mockup
/// docs/design/mockups/watchman-sub-sessions, 1a–1d), on `acme` sample data: the agents are stand-ins.
@MainActor
enum GoalFoldShotFixtures {
    private enum Frame: String, CaseIterable {
        case folded, waiting, open
        case onScreen = "on-screen"
        /// Beside the mockup: the narrowest panel, where the line has the least room.
        case narrow
    }

    private static var kept: [(vm: WorkbenchesViewModel, states: SessionAgentStateCenter, others: [AnyObject], path: String)] = []

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: "sessions-goal-fold-\(frame.rawValue)", prepare: { try await panel(frame) },
                       size: NSSize(width: frame == .narrow ? 200 : 320, height: 420))
        }
    }

    static func cleanUp() {
        for item in kept {
            item.states.stop()
            TestDatabase.cleanup(path: item.path)
        }
        kept = []
    }

    private static func panel(_ frame: Frame) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        let (project, ids) = try await pool.write { db -> (Int64, [Int64]) in
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: NSTemporaryDirectory())
            // The newest is listed first.
            let ids = try ["Fix the login form", "Documents", "Inbox cleanup", "Quiet start"].map { title in
                try TerminalSessionQueries.create(db, .init(
                    projectID: project, kind: .claude, title: title, folderPath: NSTemporaryDirectory(),
                    agentSessionID: UUID().uuidString.lowercased())).id
            }
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id IN (?, ?)",
                           arguments: [ids[3], ids[1], ids[2]])
            return (project, ids)
        }
        let (login, documents, inbox, umbrella) = (ids[0], ids[1], ids[2], ids[3])
        let terminals = TerminalCenter { FakeTerminalSession(pid: 0) }
        terminals.shell = { "/bin/zsh" }
        terminals.transcriptExists = { _ in true }
        let asks = frame == .waiting || frame == .narrow ? 1 : 0
        let states = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: terminals, interval: .seconds(3600),
            notifier: RecordingSessionNotifier(), notificationCenter: NotificationCenter()
        ) { _ in
            let stamp = Date().formatted(Date.ISO8601FormatStyle(includingFractionalSeconds: true))
            return [(login, "working"), (documents, "waiting"), (inbox, "working"), (umbrella, "waiting")].map { id, state in
                var row = SessionAgentStateRow(id: id, projectID: project, title: "", agentState: state, agentStateAt: stamp,
                                               workbenchName: "acme", openAsks: id == documents ? asks : 0)
                row.parentSessionID = id == inbox || id == documents ? umbrella : nil
                return row
            }
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: terminals, agentStates: states)
        vm.titleService = { _ in .init(title: "", written: false) }
        await vm.reload()
        vm.drill(into: project)
        vm.selectedWorkbenchID = project
        await vm.loadSessions(projectID: project)
        let onScreen = [.open, .onScreen].contains(frame) ? inbox : frame == .folded ? umbrella : login
        for id in ids where id != onScreen { await vm.showSession(id: id) }
        await vm.showSession(id: onScreen)
        await states.poll()
        let armings = Dictionary(uniqueKeysWithValues: [umbrella, inbox, documents].map { id in
            (id, WatchmanArmedState(arming: .viaTarget(since: Date()), targets: [70], goal: .init(met: 0, total: 1),
                                    goalTarget: 70, umbrella: id == umbrella ? nil : umbrella, workbench: project))
        })
        let watchman = WatchmanCenter(runner: FakeCLIRunner(), armings: armings, waiting: asks > 0 ? [documents] : [])
        vm.watchman = watchman
        vm.setGoalFoldExpanded(frame == .open, goalTarget: 70, projectID: project)
        kept.append((vm, states, [watchman, terminals], path))
        let bench = try XCTUnwrap(vm.drilledWorkbench)
        return AnyView(WorkbenchSessionsPanel(
            vm: vm, project: bench, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }),
            switcherActions: WorkbenchSwitcherActions(openFolder: {}, showAll: {})
        )
        .panelSurface())
    }
}
