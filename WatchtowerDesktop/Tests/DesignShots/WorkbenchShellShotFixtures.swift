import AppKit
import DesignKit
import GRDB
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The workbench terminal session's states (spec 2026-11-27
/// workbench-shell-session; mockup
/// docs/design/mockups/workbench-shell-session/states.html), on `acme`
/// sample data. The session strips are the production
/// `WorkbenchSessionStrip` over a fixture view model; the panel rows are the
/// production `TerminalSessionRow` fed by `SessionPanelSections.grouping`.
/// A SwiftUI `Menu` or a `Commands` menu does not render in a shot, so the
/// New session menus and the Workbench menu are static mocks: the New
/// session entries come in `NewSessionMenuItems`' order from its models
/// (`AgentChoicePresentation`, `SessionNestingPresentation.newSessionMenu`,
/// `SessionStartPlacementPresentation`), the menu bar's from
/// `WorkbenchCommands`' titles and shortcuts.
@MainActor
enum WorkbenchShellShotFixtures {
    static var shots: [DesignShot] {
        [
            shot("new-session-menu", width: 300) { ShellNewSessionMenu(folders: false) },
            shot("new-session-menu-folders", width: 540) { ShellNewSessionMenu(folders: true) },
            shot("workbench-menu", width: 320) { ShellWorkbenchMenu() },
            shot("panel-terminal-rows", width: 300) { ShellPanelRows() },
            DesignShot(name: "workbench-shell-strip-agent-vs-terminal", size: NSSize(width: 760, height: 0)) {
                stripsAgentVsTerminal()
            }
        ]
    }

    private static var poolPaths: [String] = []
    /// What the views hold weakly.
    private static var kept: [AnyObject] = []

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        kept = []
    }

    /// One `workbench-shell-<name>` shot, as tall as its content.
    private static func shot<V: View>(_ name: String, width: CGFloat, _ make: @escaping @MainActor () -> V) -> DesignShot {
        DesignShot(name: "workbench-shell-\(name)", size: NSSize(width: width, height: 0)) {
            AnyView(make().frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading))
        }
    }

    // MARK: - 5. Session strip: agent vs terminal

    private static func stripsAgentVsTerminal() -> AnyView {
        do {
            let agent = try strip(kind: .claude, title: "Fix login redirect", inSite: false, branch: "fix/login")
            let shell = try strip(kind: .shell, title: "zsh — acme-wt-login", inSite: true, branch: "fix/login")
            return AnyView(VStack(alignment: .leading, spacing: 0) {
                caption("Agent session")
                agent
                Rectangle().fill(.separator).frame(height: Stroke.hairline)
                caption("Terminal session")
                shell
                Rectangle().fill(.separator).frame(height: Stroke.hairline)
                Color.clear.frame(height: Spacing.large)
            }
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func caption(_ text: String) -> some View {
        Text(text).sidebarSectionLabel()
            .padding(.horizontal, Spacing.regular)
            .padding(.top, Spacing.regular)
    }

    /// The real strip of one session on the `acme` bench (folders acme and
    /// site), on screen alone, its folder's branch read as `branch`.
    private static func strip(kind: TerminalSession.Kind, title: String, inSite: Bool, branch: String) throws -> some View {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let (project, session, bench) = try pool.write { db -> (Workbench, TerminalSession, BenchFolders) in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let homeID = try XCTUnwrap(Int64.fetchOne(db, sql: "SELECT id FROM workbench_folders WHERE workbench_id = ?",
                                                      arguments: [id]))
            try db.execute(
                sql: "INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, 1, 'owner', ?)",
                arguments: [id, "/tmp/site", "site"]
            )
            let siteID = db.lastInsertedRowID
            let folderID = inSite ? siteID : homeID
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: id, kind: kind, title: title, folderPath: inSite ? "/tmp/site" : "/tmp/acme",
                claudeSessionID: kind.isAgent ? "00000000-0000-4000-8000-000000002527" : nil,
                workbenchFolderID: folderID))
            let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            let bench = BenchFolders(folders: [
                WorkbenchFolder(id: homeID, workbenchID: id, folderPath: "/tmp/acme", position: 0, name: "acme"),
                WorkbenchFolder(id: siteID, workbenchID: id, folderPath: "/tmp/site", position: 1, name: "site")
            ], homeID: homeID)
            return (project, session, bench)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        vm.selectedWorkbenchID = project.id
        vm.terminalSessions[project.id] = [session]
        vm.benchFolders[project.id] = bench
        var layout = WorkspaceLayout.default
        layout.show(.session(session.id))
        vm.setLayout(layout, projectID: project.id)
        vm.gitStatus[vm.activeCodeRoot(project: project)] = WorkbenchGitStatus(branch: branch)
        kept.append(vm)
        return WorkbenchSessionStrip(vm: vm, project: project, pane: .session(session.id), sessionID: session.id,
                                     isSplit: false, isExpanded: false)
    }
}

// MARK: - Menu mocks

/// A menu-like surface for a shot (a real menu does not render in a shot).
private extension View {
    func shellMockMenu() -> some View {
        padding(Spacing.small)
            .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.row))
            .card(fill: nil)
    }
}

private enum ShellMenuEntry: Hashable {
    case item(String, shortcut: String? = nil, new: Bool = false)
    case submenu(String, highlighted: Bool = false)
    case separator
}

private struct ShellMockMenu: View {
    let entries: [ShellMenuEntry]
    var width: CGFloat = 240

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(entries.enumerated()), id: \.offset) { _, entry in
                switch entry {
                case let .item(title, shortcut, new):
                    row(title, trailing: shortcut.map { Text($0).foregroundStyle(.secondary) }, highlighted: false, new: new)
                case let .submenu(title, highlighted):
                    row(title, trailing: Text(Image(systemName: "chevron.right")).font(.caption2), highlighted: highlighted,
                        new: false)
                case .separator:
                    Divider().padding(.vertical, Spacing.small)
                }
            }
        }
        .frame(width: width)
        .shellMockMenu()
    }

    private func row(_ title: String, trailing: Text?, highlighted: Bool, new: Bool) -> some View {
        HStack {
            Text(title).fontWeight(new ? .semibold : .regular)
            Spacer(minLength: Spacing.regular)
            if let trailing { trailing }
        }
        .foregroundStyle(highlighted ? Color.white : Color.primary)
        .padding(.horizontal, Spacing.regular)
        .frame(minHeight: 22)
        .background(highlighted ? Color.accentColor : Color.clear, in: RoundedRectangle(cornerRadius: Radius.mark))
    }
}

// MARK: - 1, 2. New session menu

/// `NewSessionMenuItems` in order: the agents, New Terminal, the
/// `in <folder>` submenus (several folders), the placement submenus; beside
/// it the open `in site` submenu (agents, New Terminal).
private struct ShellNewSessionMenu: View {
    let folders: Bool

    private var agents: [ShellMenuEntry] {
        AgentChoicePresentation.newSessionAgentChoices { _ in true }.map { .item($0.title) }
    }

    private var otherFolders: [SessionNestingPresentation.NewSessionMenu.FolderItem] {
        guard folders else { return [] }
        return SessionNestingPresentation.newSessionMenu(
            folders: BenchFolders(folders: ["acme", "hub", "site"].enumerated().map { index, name in
                WorkbenchFolder(id: Int64(index + 1), workbenchID: 1, folderPath: "~/code/\(name)", position: index, name: name)
            }, homeID: 1),
            contextFolderID: 1
        ).otherFolders
    }

    var body: some View {
        let others = otherFolders
        var top = agents + [.separator, .item("New Terminal", new: true)]
        if !others.isEmpty {
            top += [.separator] + others.map { .submenu($0.title, highlighted: $0.title.hasSuffix("site")) }
        }
        top += [.separator] + [WorktreeChoice.folder, .worktree].map { .submenu(SessionStartPlacementPresentation.menuTitle($0)) }
        return HStack(alignment: .top, spacing: Spacing.tight) {
            ShellMockMenu(entries: top)
            if !others.isEmpty {
                ShellMockMenu(entries: agents + [.separator, .item("New Terminal", new: true)])
                    .padding(.top, Spacing.hero + Spacing.hero)
            }
        }
        .padding(Spacing.cozy)
        .detailBackground()
    }
}

// MARK: - 3. Workbench menu (menu bar)

/// `WorkbenchCommands`' Workbench menu, every entry, with its shortcuts.
private struct ShellWorkbenchMenu: View {
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("Workbench").font(.body.weight(.semibold))
                .padding(.horizontal, Spacing.regular)
                .padding(.vertical, Spacing.tight)
                .background(Color.accentColor.opacity(0.25), in: RoundedRectangle(cornerRadius: Radius.mark))
            ShellMockMenu(entries: [
                .item("New Session", shortcut: "⌘T"),
                .item("New Terminal", shortcut: "⇧⌘T", new: true),
                .item("Go to…", shortcut: "⌘K"),
                .item("Show Sessions Panel", shortcut: "⌥⌘S"),
                .separator,
                .item("Show Waiting for You", shortcut: "⌃⌘A")
            ], width: 260)
        }
        .padding(Spacing.cozy)
        .detailBackground()
    }
}

// MARK: - 4. Sessions panel with a terminal

/// The panel's main list on `acme`: a working agent, a running shell and
/// an exited one, grouped and labelled as the panel does.
private struct ShellPanelRows: View {
    private var rows: [SessionSwitcherPresentation.Row] {
        let agent = session(1, kind: .claude, title: "Fix login redirect")
        let running = session(2, kind: .shell, title: "zsh — acme")
        let exited = session(3, kind: .shell, title: "zsh — acme-wt-login")
        let working = SessionAgentStatus(sessionID: 1, workbenchID: 1, workbenchName: "acme", title: agent.title,
                                         state: .live(.working), at: nil)
        return SessionPanelSections.grouping(
            sessions: [agent, running, exited], savedOrder: [1, 2, 3], statuses: [1: working], liveIDs: [1, 2],
            now: Date(), expanded: false, sticky: nil
        ).main
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("SESSIONS").sidebarSectionLabel()
                .padding(.horizontal, Spacing.medium)
                .padding(.bottom, Spacing.small)
            ForEach(rows, id: \.id) { row in
                TerminalSessionRow(row: row, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }))
                    .padding(.vertical, Spacing.small)
                    .panelTab(isSelected: row.id == 1)
            }
        }
        .padding(.vertical, Spacing.medium)
        .panelBackground()
    }

    /// Stamped now, so no row grows an age suffix ("· 3d").
    private func session(_ id: Int64, kind: TerminalSession.Kind, title: String) -> TerminalSession {
        let now = ISO8601DateFormatter().string(from: Date())
        return TerminalSession(
            id: id, projectID: 1, kind: kind, title: title, titleSource: .auto, targetID: nil, folderPath: "/tmp/acme",
            claudeSessionID: kind.isAgent ? "uuid" : nil, createdAt: now, lastActiveAt: now
        )
    }
}
