import AppKit
import DesignKit
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The compact session strip's popovers (spec 2026-12-09
/// workbench-header-compact §2–§3; mockups
/// docs/design/mockups/workbench-header-compact/E.html, E2.html), on `acme`
/// sample data: the status chip's popover with background agents, asks and
/// sub-sessions, the same popover on an error, and the folder popover's
/// header over the branch list.
@MainActor
enum WorkbenchStripChipShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "workbench-strip-status-chips", size: NSSize(width: 260, height: 0)) { chips() },
            DesignShot(name: "workbench-strip-status-popover", size: NSSize(width: 340, height: 0)) { statusPopover() },
            DesignShot(name: "workbench-strip-status-popover-asks", size: NSSize(width: 340, height: 0)) {
                popover(Pop.content(state: State(kind: .waitingOnAsk, live: true, openAsks: 2, oldestAskID: 101),
                                    asks: [Pop.Ask(id: 101, title: "Header: take variant E?"),
                                           Pop.Ask(id: 104, title: "Spec review: relay")],
                                    children: []))
            },
            DesignShot(name: "workbench-strip-status-popover-sub-sessions", size: NSSize(width: 340, height: 0)) {
                popover(Pop.content(state: .live(.subSessionsWorking, liveSubSessions: 2), asks: [],
                                    children: [Pop.Child(id: 9, title: "lane-1 · Task 2 — migration", state: .live(.working)),
                                               Pop.Child(id: 10, title: "lane-2 · Task 3 — guide", state: .live(.needsApproval))]))
            },
            DesignShot(name: "workbench-strip-status-popover-error", size: NSSize(width: 340, height: 0)) {
                popover(Pop.content(state: .live(.failed, error: "rate_limit"), asks: [], children: [],
                                    failedAt: Date(timeIntervalSince1970: 1_765_000_000)))
            },
            DesignShot(name: "workbench-strip-status-popover-not-watched", size: NSSize(width: 340, height: 0)) {
                popover(Pop.content(state: State(kind: .working, live: true, watchIssue: "compressed"), asks: [], children: []))
            },
            DesignShot(name: "workbench-strip-status-popover-background", size: NSSize(width: 340, height: 0)) {
                popover(Pop.content(state: .live(.background, backgroundAgents: 1, backgroundShells: 2), asks: [], children: []))
            },
            DesignShot(name: "workbench-strip-folder-chips", size: NSSize(width: 260, height: 0)) { folderChips() },
            DesignShot(name: "workbench-strip-folder-popover-header", size: NSSize(width: 340, height: 0)) { folderHeader() }
        ]
    }

    private typealias State = SessionSwitcherPresentation.State

    /// Every chip face the strip draws, one per state, the chevron on those
    /// whose popover has something in it.
    private static func chips() -> AnyView {
        let states: [State] = [
            .live(.working),
            .live(.background, backgroundAgents: 2, backgroundShells: 1),
            .live(.background, openAsks: 1, oldestAskID: 101, backgroundAgents: 1),
            State(kind: .waitingOnAsk, live: true, openAsks: 1, oldestAskID: 101),
            .live(.subSessionsWorking, liveSubSessions: 2),
            .live(.needsApproval),
            .live(.specReview, openAsks: 1, oldestAskID: 101, specReviewRound: 2),
            .live(.readyToCheck),
            .live(.failed, error: "rate_limit"),
            State(kind: .working, live: true, watchIssue: "compressed"),
            .live(.stopped)
        ]
        let asks = [Pop.Ask(id: 101, title: "Header: take variant E?")]
        let kids = [Pop.Child(id: 9, title: "lane-1", state: .live(.working))]
        return AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(Array(states.enumerated()), id: \.offset) { _, state in
                let content = Pop.content(state: state, asks: state.openAsks > 0 ? asks : [],
                                          children: state.kind == .subSessionsWorking ? kids : [])
                SessionStatusChipLabel(state: state, opens: !content.isEmpty)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .background(Surface.window))
    }

    private static func popover(_ content: Pop.Content) -> AnyView {
        do {
            let (vm, project) = try bench()
            return surface(SessionStatusPopover(vm: vm, project: project, sessionID: 1, pane: .session(1), content: content) {})
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static var poolPaths: [String] = []
    /// What the views hold weakly.
    private static var kept: [AnyObject] = []

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        kept = []
    }

    private typealias Pop = SessionStatusPopoverPresentation

    private static func statusPopover() -> AnyView {
        do {
            let (vm, project) = try bench()
            let now = Date()
            let content = Pop.content(
                state: .live(.background, openAsks: 2, oldestAskID: 101, backgroundAgents: 2, backgroundShells: 1),
                asks: [Pop.Ask(id: 101, title: "Header: take variant E?"), Pop.Ask(id: 104, title: "Spec review: relay")],
                children: [Pop.Child(id: 9, title: "lane-1 · Task 2 — migration", state: .live(.working))]
            )
            let agents = [
                Pop.Agent(id: "a", name: "review the diff", doing: "go test ./internal/db", startedAt: now.addingTimeInterval(-240)),
                Pop.Agent(id: "b", name: "find guard tests", doing: nil, startedAt: now.addingTimeInterval(-60))
            ]
            return surface(SessionStatusPopover(vm: vm, project: project, sessionID: 1, pane: .session(1),
                                                content: content, dismiss: {}, agents: agents))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func folderHeader() -> AnyView {
        do {
            let status = WorkbenchGitStatus(branch: "fix/login-redirect", upstream: "origin/fix/login-redirect",
                                            ahead: 2, behind: 1, dirty: true, changes: 3)
            let root = URL(fileURLWithPath: "/tmp/acme-login-redirect")
            let label = SessionPlacePresentation.placeLabel(
                .worktree(name: "login-redirect", root: root, status: status), mainStatus: nil, stale: false
            )
            return surface(WorkbenchFolderPopoverHeader(status: status, place: (label, root)).padding(Spacing.medium))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func surface(_ view: some View) -> AnyView {
        AnyView(view
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .background(Surface.window))
    }

    /// An empty `acme` bench over a fresh database; the popovers only read it.
    private static func bench() throws -> (WorkbenchesViewModel, Workbench) {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let project = try pool.write { db -> Workbench in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            return try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        vm.selectedWorkbenchID = project.id
        kept.append(vm)
        return (vm, project)
    }

    /// The folder chip's signals, one real chip per row: clean, uncommitted
    /// changes, a switch waiting for confirmation, a status that failed to
    /// read, a switch running, no git at all, and a folder Go did not place
    /// (the ℹ︎ of a scope note).
    private static func folderChips() -> AnyView {
        enum Signal: CaseIterable { case clean, dirty, confirm, stale, switching, noGit, scopeNote }
        do {
            let rows = try Signal.allCases.map { signal -> AnyView in
                let (vm, project) = try bench()
                let session = try vm.dbPool.write { d in
                    try TerminalSessionQueries.create(d, .init(projectID: project.id, kind: .claude, title: "Fix login",
                                                               folderPath: "/tmp/acme",
                                                               claudeSessionID: "00000000-0000-4000-8000-000000002527"))
                }
                vm.terminalSessions[project.id] = [session]
                let root = vm.activeCodeRoot(project: project)
                if signal != .noGit, signal != .scopeNote {
                    vm.gitStatus[root] = WorkbenchGitStatus(branch: "fix/login", dirty: signal == .dirty, changes: signal == .dirty ? 3 : 0)
                }
                switch signal {
                case .confirm:
                    vm.pendingBranchConfirmation[root] = BranchSwitchConfirmation(
                        branch: "main", title: "Switch to main?", message: "Uncommitted changes.",
                        primaryLabel: "Stash and switch", stash: true, confirmAgent: false)
                case .stale: vm.gitStatusErrors[root] = "git status timed out"
                case .switching: vm.switchingBranch[root] = "main"
                case .noGit: vm.gitStatusErrors[root] = "not a git repository"
                case .scopeNote: vm.gitScopeNotes[root] = "This folder is not a git repository."
                case .clean, .dirty: break
                }
                return AnyView(WorkbenchFolderChip(vm: vm, project: project, sessionID: session.id, ownsCodeRoot: true))
            }
            return AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
                ForEach(Array(rows.enumerated()), id: \.offset) { _, row in row }
            }
            .padding(Spacing.medium)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .background(Surface.window))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }
}
