import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Board #1716 (spec 2026-11-10-auto-cleanup-on-session-delete §7): the nine
/// states of `docs/design/mockups/session-auto-cleanup/states.html`, and as
/// states 10–15 the six of `docs/design/mockups/stop-and-clean-up/`, on
/// fixture data. The notice and the marks come from the real model
/// (`SessionCleanupNotice`, `SessionAutoCleanupOutcome`) over sample plans.
@MainActor
enum AutoCleanupShotFixtures {
    private static var poolPaths: [String] = []
    static let workbenchID: Int64 = 1
    static let panelWidth: CGFloat = 300

    static var shots: [DesignShot] {
        deleteShots + stopShots
    }

    private static var deleteShots: [DesignShot] {
        [
            DesignShot(name: "auto-cleanup-1-delete-dialog", size: NSSize(width: 440, height: 150)) {
                deleteDialog()
            },
            DesignShot(name: "auto-cleanup-2-undo-window", size: NSSize(width: panelWidth, height: 64)) {
                undoWindow()
            },
            DesignShot(name: "auto-cleanup-3-cleaning-header", size: NSSize(width: panelWidth, height: 96)) {
                cleaningHeader()
            },
            DesignShot(name: "auto-cleanup-4-clean-notice", size: NSSize(width: panelWidth, height: 90)) {
                notice([("Fix login flow", cleanPlan)])
            },
            DesignShot(name: "auto-cleanup-5-clean-with-kept", size: NSSize(width: panelWidth, height: 90)) {
                notice([("Plan run 1527", keptPlan)])
            },
            DesignShot(name: "auto-cleanup-6-joined-notice", size: NSSize(width: panelWidth, height: 90)) {
                notice([
                    ("Fix login flow", cleanPlan), ("Plan run 1527", keptPlan),
                    ("Spec review", cleanPlan), ("Review payments PR", keptPlan)
                ])
            },
            DesignShot(
                name: "auto-cleanup-6b-subagent-records-unreadable", size: NSSize(width: panelWidth, height: 130)
            ) {
                notice([("Plan run 1527", unreadPlan)])
            },
            DesignShot(name: "auto-cleanup-7a-process-running", size: NSSize(width: panelWidth, height: 130)) {
                markedRow(title: "Fix login flow", mark: mark(result: plan([worktree("a", reason: "process_running")])))
            },
            DesignShot(name: "auto-cleanup-7b-git-refused", size: NSSize(width: panelWidth, height: 130)) {
                markedRow(title: "Plan run 1527", mark: mark(result: plan([
                    worktree("a", reason: "git_refused"), worktree("b", reason: "git_refused")
                ])))
            },
            DesignShot(name: "auto-cleanup-7c-cleanup-failed", size: NSSize(width: panelWidth, height: 130)) {
                markedRow(title: "Spec review", mark: mark(result: nil, runError: "watchtower exited with code 1"))
            },
            DesignShot(name: "auto-cleanup-8-clean-up-again-running", size: NSSize(width: panelWidth, height: 130)) {
                markedRow(title: "Fix login flow", mark: nil, cleaningAgain: true)
            },
            DesignShot(name: "auto-cleanup-9-narrow-panel", size: NSSize(width: 210, height: 80)) {
                markedRow(
                    title: "Fix login flow",
                    mark: mark(result: plan([worktree("a", reason: "process_running")])), width: 210
                )
            }
        ]
    }

    static func cleanUp() {
        for path in poolPaths { TestDatabase.cleanup(path: path) }
        poolPaths = []
    }

    // MARK: States

    /// State 1: the plain Delete confirmation of a live row.
    static func deleteDialog() -> AnyView {
        withVM { vm in
            AnyView(SessionDeleteConfirmSheet(vm: vm, session: session(1, "Fix login flow"))
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .panelBackground())
        }
    }

    /// State 2: the Undo window, unchanged.
    static func undoWindow() -> AnyView {
        withVM { vm in
            vm.pendingDeletes.enqueueSessionDelete(
                .init(sessionID: 1, workbenchID: workbenchID, title: "Fix login flow"),
                now: Date(timeIntervalSince1970: 1_790_000_000)
            )
            return panel(AnyView(SessionDeleteToast(vm: vm)))
        }
    }

    /// State 3: two deleted sessions cleaning up; the panel header says so,
    /// the finished row below is an ordinary one.
    static func cleaningHeader() -> AnyView {
        withVM { vm in
            vm.autoCleanupQueue[workbenchID] = [11, 12]
            let finished = session(2, "Review payments PR")
            let row = SessionSwitcherPresentation.Row(
                session: finished, state: .notStarted, caption: "Finished · 2 h", badge: nil, shortcut: nil
            )
            return panel(AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
                SessionsPanelSectionLabel(vm: vm, projectID: workbenchID)
                TerminalSessionRow(row: row, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }))
            }
            .padding(Spacing.medium)))
        }
    }

    /// States 4–6: the clean notice on the Undo bar's place.
    static func notice(_ entries: [(title: String, result: SessionCleanupPlan)]) -> AnyView {
        withVM { vm in
            guard let notice = SessionCleanupNotice.joined(entries) else {
                return DesignShotFixtures.failure(FixtureError.noNotice)
            }
            vm.cleanupNotice = notice
            return panel(AnyView(SessionDeleteToast(vm: vm)))
        }
    }

    /// States 7–9: a Not fully cleaned row in the finished group, its
    /// actions shown as on hover.
    static func markedRow(title: String, mark: NotFullyCleanedMark?, cleaningAgain: Bool = false, width: CGFloat = panelWidth) -> AnyView {
        withVM { vm in
            let row = session(3, title)
            vm.notFullyCleanedRows[workbenchID] = [row]
            if let mark { vm.notFullyCleaned[row.id] = mark }
            if cleaningAgain { vm.cleaningAgain.insert(row.id) }
            // Its actions show as on hover (the mockup shows them always).
            return AnyView(NotFullyCleanedSessionRow(
                vm: vm, projectID: workbenchID, session: row, hoveredRow: .constant(row.id)
            )
                .padding(Spacing.medium)
                .frame(width: width)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .panelBackground())
        }
    }

    // MARK: Stop and Clean Up

    private static var stopShots: [DesignShot] {
        [
            DesignShot(name: "auto-cleanup-10-stop-rows", size: NSSize(width: panelWidth, height: 230)) {
                finishedPanel([
                    (3, "Fix the payments webhook", mark(result: plan([worktree("a", reason: "process_running")])), false),
                    (4, "Review the export job", mark(result: plan([worktree("b", reason: "git_refused")])), false)
                ])
            },
            DesignShot(name: "auto-cleanup-11-stop-sheet", size: NSSize(width: 440, height: 250)) {
                stopSheet("Fix the payments webhook", paymentsHolders)
            },
            DesignShot(name: "auto-cleanup-12-stop-sheet-one-refused", size: NSSize(width: 440, height: 250)) {
                stopSheet("Split the importer", importerHolders)
            },
            DesignShot(name: "auto-cleanup-13-stop-running-and-left", size: NSSize(width: panelWidth, height: 230)) {
                finishedPanel([
                    (3, "Fix the payments webhook", nil, true),
                    (4, "Split the importer", mark(result: plan(
                        [worktree("a", reason: "process_running")],
                        stopped: [StoppedProcess(key: "process:5410:x", pid: 5410, name: "zsh", outcome: "survived")]
                    )), false)
                ])
            },
            DesignShot(name: "auto-cleanup-14-stop-sheet-many", size: NSSize(width: 440, height: 520)) {
                stopSheet("Rework the search page", searchHolders)
            },
            DesignShot(name: "auto-cleanup-15-stop-sheet-nothing", size: NSSize(width: 440, height: 250)) {
                stopSheet("Tidy the changelog", changelogHolders)
            },
            // Few rows, each of many lines: the list scrolls all the same.
            DesignShot(name: "auto-cleanup-16-stop-sheet-tall-rows", size: NSSize(width: 440, height: 560)) {
                stopSheet("Move the billing service to the new queue", tallHolders)
            },
            DesignShot(name: "auto-cleanup-17-stop-sheet-one-row", size: NSSize(width: 440, height: 250)) {
                stopSheet("Fix the payments webhook", Array(paymentsHolders.prefix(1)))
            }
        ]
    }

    /// The finished group, open, its rows' actions shown as on hover. A row
    /// `stopping` is the one whose stop is running: no mark, "Cleaning up…".
    private static func finishedPanel(_ rows: [(Int64, String, NotFullyCleanedMark?, Bool)]) -> AnyView {
        withVM { vm in
            let sessions = rows.map { session($0.0, $0.1) }
            vm.notFullyCleanedRows[workbenchID] = sessions
            for (id, _, mark, stopping) in rows {
                if let mark { vm.notFullyCleaned[id] = mark }
                if stopping {
                    vm.cleaningAgain.insert(id)
                    vm.cleaningAfterStop.insert(id)
                }
            }
            return panel(AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
                PanelFoldHeader(count: sessions.count, label: "finished", itemName: "session", expanded: true) {}
                ForEach(sessions) { session in
                    NotFullyCleanedSessionRow(
                        vm: vm, projectID: workbenchID, session: session, hoveredRow: .constant(session.id)
                    )
                }
            }
            .padding(Spacing.medium)))
        }
    }

    private static let shotNow = Date(timeIntervalSince1970: 1_800_000_000)
    private static let treesRoot = "/tmp/acme/.claude/worktrees/"

    private static func stopSheet(_ title: String, _ holders: [SessionHolder]) -> AnyView {
        withVM { vm in
            let confirmation = StopConfirmation(sessionID: 3, workbenchID: workbenchID, title: title, processes: holders)
            return AnyView(StopAndCleanUpSheet(vm: vm, confirmation: confirmation, now: shotNow)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .panelBackground())
        }
    }

    /// `at` is "worktree" or "worktree/sub/folder"; empty = a folder that
    /// could not be read.
    private static func holder(
        _ pid: Int,
        _ name: String,
        at: String,
        worktree: String = "",
        sessionID: Int64 = 0,
        session: String = "",
        finishedDays: Int? = nil,
        leftover: Bool = false,
        stays: SessionCleanupReason? = nil,
        refusal: SessionHolder.Refusal? = nil,
        keptBy: String = "",
        programs: [String] = []
    ) -> SessionHolder {
        let tree = worktree.isEmpty ? String(at.prefix { $0 != "/" }) : worktree
        return SessionHolder(
            key: "process:\(pid):x", pid: pid, name: name, worktree: treesRoot + tree,
            folder: at.isEmpty ? "" : treesRoot + at, worktreeStays: stays, sessionID: sessionID,
            sessionTitle: session, finishedAt: finishedDays.map { shotNow.addingTimeInterval(-Double($0) * 86_400) },
            stoppable: refusal == nil, leftover: leftover, refusal: refusal, keptBy: keptBy,
            programs: programs.enumerated().map {
                SessionHolder.Program(key: "process:\(pid + $0.offset + 1):x", pid: pid + $0.offset + 1, name: $0.element)
            }
        )
    }

    private static var paymentsHolders: [SessionHolder] {
        [
            holder(4101, "claude", at: "session-12-1", sessionID: 12, session: "Fix the payments webhook", finishedDays: 8),
            holder(4188, "node", at: "session-12-1/web")
        ]
    }

    private static var importerHolders: [SessionHolder] {
        [
            holder(5230, "claude", at: "importer-a", sessionID: 20, session: "Importer: lane A", finishedDays: 5),
            holder(
                5377, "claude", at: "importer-b", sessionID: 21, session: "Importer: lane B",
                refusal: .sessionUnfinished
            )
        ]
    }

    private static var searchHolders: [SessionHolder] {
        [
            holder(
                6120, "claude", at: "search-a", sessionID: 30, session: "Rework the search page",
                programs: ["node", "watchtower"]
            ),
            holder(6188, "zsh", at: "search-e/web", stays: .known(.unpushedCommits)),
            holder(6195, "zsh", at: "search-g", leftover: true),
            holder(6201, "claude", at: "search-b", sessionID: 31),
            holder(6240, "claude", at: "search-c", refusal: .otherWorkspace),
            holder(6255, "node", at: "search-c/web", refusal: .worktreeKept, keptBy: "claude (pid 6240)"),
            holder(6302, "codex", at: "search-d", refusal: .unknownOwner),
            holder(6371, "watchtower", at: "search-d", refusal: .watchtower),
            holder(6409, "make", at: "search-f", refusal: .otherUser)
        ]
    }

    private static var tallHolders: [SessionHolder] {
        (0..<6).map { index in
            holder(
                7100 + index * 20, "claude", at: "billing-queue-\(index)/services/billing/internal/consumer",
                sessionID: Int64(40 + index), session: "Billing queue: lane \(index) with a long session title",
                finishedDays: 3, stays: .known(.unpushedCommits),
                programs: ["node", "watchtower", "python3", "make", "typescript-language-server", "postgres", "redis-server"]
            )
        }
    }

    private static var changelogHolders: [SessionHolder] {
        [
            holder(6355, "python3", at: "", worktree: "changelog", refusal: .unknownFolder),
            holder(6380, "node", at: "changelog", refusal: .worktreeKept, keptBy: "python3 (pid 6355)")
        ]
    }

    // MARK: Fixture data

    private enum FixtureError: Error { case noNotice, notMarked }

    private static func withVM(_ make: (WorkbenchesViewModel) -> AnyView) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
            return make(WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func panel(_ content: AnyView) -> AnyView {
        AnyView(content
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .panelBackground())
    }

    private static func session(_ id: Int64, _ title: String) -> TerminalSession {
        TerminalSession(
            id: id, projectID: workbenchID, kind: .claude, title: title,
            titleSource: .user, folderPath: "/tmp/acme",
            createdAt: "2026-11-10T09:00:00Z", lastActiveAt: "2026-11-10T10:00:00Z"
        )
    }

    private static func mark(result: SessionCleanupPlan?, runError: String? = nil) -> NotFullyCleanedMark? {
        guard case let .notFullyCleaned(mark) = SessionAutoCleanupOutcome.evaluate(
            result: result, title: "T", runError: runError
        ) else {
            XCTFail("design shot fixture failed: \(FixtureError.notMarked)")
            return nil
        }
        return mark
    }

    /// 3 worktrees (~2.1 GB) and 12 branches removed.
    private static var cleanPlan: SessionCleanupPlan {
        plan([
            worktree("a", bytes: 700_000_000, done: true), worktree("b", bytes: 700_000_000, done: true),
            worktree("c", bytes: 700_000_000, done: true)
        ] + (1...12).map { branch("b\($0)", done: true) })
    }

    /// 2 worktrees (~1.4 GB) removed, 1 branch kept with unpushed commits.
    private static var keptPlan: SessionCleanupPlan {
        plan([
            worktree("d", bytes: 700_000_000, done: true), worktree("e", bytes: 700_000_000, done: true),
            branch("kept", reason: "unpushed_commits")
        ])
    }

    /// 1 worktree (~600 MB) removed; Claude Code's subagent records could
    /// not be read (spec §2a).
    private static var unreadPlan: SessionCleanupPlan {
        var plan = plan([worktree("f", bytes: 600_000_000, done: true)])
        plan.notes = [SessionCleanupPlan.subagentRecordsUnreadableNote]
        return plan
    }

    private static func worktree(_ name: String, bytes: Int64 = 0, done: Bool = false, reason: String? = nil) -> SessionCleanupItem {
        SessionCleanupItem(
            key: "worktree:/tmp/acme/\(name)", kind: .worktree, name: name,
            bytes: bytes, bytesKnown: true, action: done || reason == nil ? .remove : .keep,
            reason: reason.map(SessionCleanupReason.init(code:)), done: done
        )
    }

    private static func branch(_ name: String, done: Bool = false, reason: String? = nil) -> SessionCleanupItem {
        SessionCleanupItem(
            key: "branch:\(name)", kind: .branch, name: name,
            action: done || reason == nil ? .remove : .keep,
            reason: reason.map(SessionCleanupReason.init(code:)), done: done
        )
    }

    private static func plan(_ items: [SessionCleanupItem], stopped: [StoppedProcess] = []) -> SessionCleanupPlan {
        let removed = items.filter { $0.done && $0.kind == .worktree }.reduce(Int64(0)) { $0 + $1.bytes }
        return SessionCleanupPlan(
            mode: "apply", items: items, removedBytes: removed, removedBytesKnown: true, stopped: stopped
        )
    }
}
