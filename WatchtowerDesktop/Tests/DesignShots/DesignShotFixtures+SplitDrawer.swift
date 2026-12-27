import AppKit
import DesignKit
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// An ask in a split takes the other pane's place (spec
/// 2026-12-27-ask-replaces-side-pane): the real workspace of an `acme`
/// workbench, its terminals standing in for a running agent. The ask over the
/// Board, the same split after it closes, and an ask of the session on the
/// right.
@MainActor
enum SplitDrawerShotFixtures {
    private enum Frame: String, CaseIterable {
        case ask, closed
        case hostOnTheRight = "host-on-the-right"
    }

    private static var kept: [(state: AppState, folder: URL, path: String)] = []

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: "split-drawer-\(frame.rawValue)", prepare: { try await scene(frame) }, size: NSSize(width: 1180, height: 640))
        }
    }

    static func cleanUp() {
        for (state, folder, path) in kept {
            state.workbenchNotificationCenter?.stop()
            state.sessionAgentStateCenter?.stop()
            try? FileManager.default.removeItem(at: folder.deletingLastPathComponent())
            TestDatabase.cleanup(path: path)
        }
        kept = []
    }

    private static func scene(_ frame: Frame) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("\(UUID().uuidString)/acme", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let state = AppState(workbenchDefaults: AppState.isolatedDefaults)
        kept.append((state, folder, path))
        let dir = folder.path
        let (project, session, ask) = try await pool.write { db in
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: dir)
            for title in ["Fix the login redirect", "Rate limits on the API", "Move the docs to the new site"] {
                _ = try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: title)
            }
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "Fix the login redirect", folderPath: dir,
                agentSessionID: "00000000-0000-4000-8000-000000001435"
            ))
            let ask = try TestDatabase.insertOwnerAsk(
                db, projectID: project, sessionID: session.id, title: "Where does an expired login go?",
                payload: """
                {"questions":[{"id":"a","question":"Where should a person land after an expired login?",\
                "options":[{"label":"The page they were on","description":"One more redirect"},\
                {"label":"The start page","description":"Simplest"}]}]}
                """
            )
            return (project, session, ask)
        }
        state.databaseManager = DatabaseManager(pool: pool) // The Board reads through it.
        state.terminalCenter.makeProcess = { FakeTerminalSession(pid: 0, view: terminal()) }
        state.terminalCenter.transcriptExists = { _ in true }
        state.workbenchDefaults.removeObject(forKey: WorkspaceLayout.key(workbenchID: project))
        state.initWorkbenches(dbPool: pool, cliRunner: nil, notifier: RecordingWorkbenchNotifier(),
                              sessionNotifier: RecordingSessionNotifier())
        let vm = try XCTUnwrap(state.workbenchesViewModel)
        await vm.reload()
        vm.selectedWorkbenchID = project
        await vm.showSession(id: session.id)
        let panes: (WorkspacePane, WorkspacePane) = frame == .hostOnTheRight
            ? (.board, .session(session.id)) : (.session(session.id), .board)
        vm.setLayout(.init(primary: panes.0, secondary: panes.1, expanded: nil, dividerFraction: 0.55), projectID: project)
        await vm.showAsk(ask, projectID: project)
        if frame == .closed { vm.asks.closeDrawer(projectID: project) }
        let bench = try XCTUnwrap(vm.selectedWorkbench)
        return AnyView(WorkbenchCoveredWorkspace(vm: vm, project: bench).environment(state).detailBackground())
    }

    /// What an agent's terminal shows.
    private static func terminal() -> NSView {
        let label = NSTextField(wrappingLabelWithString: """
        > Fix the login redirect

        The redirect drops the page the person came from.
        I filed ask #1 on where an expired login goes and
        go on with the tests that do not depend on it.
        """)
        label.font = .monospacedSystemFont(ofSize: NSFont.systemFontSize, weight: .regular)
        label.translatesAutoresizingMaskIntoConstraints = false
        let view = NSView()
        view.addSubview(label)
        NSLayoutConstraint.activate([
            label.topAnchor.constraint(equalTo: view.topAnchor),
            label.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            label.trailingAnchor.constraint(lessThanOrEqualTo: view.trailingAnchor)
        ])
        return view
    }
}
