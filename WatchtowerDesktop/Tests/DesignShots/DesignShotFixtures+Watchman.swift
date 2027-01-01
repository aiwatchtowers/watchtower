import AppKit
import DesignKit
import GRDB
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Design-only scenes for Watchman (#1824, spec
/// `docs/superpowers/specs/2026-11-16-watchman-design.md` §2, §10, §11).
/// The `journal-*` (the Correct… sheet too), `home-row`,
/// `setup-*`, `strip-*`, `target-panel-*` and `arm-first-time` frames draw
/// the real views on fixture data; `tray-menu` draws the native menu as it
/// reads, in the real copy; the rest are design-only (the strings are
/// `WatchmanMockCopy`).
/// Sample data only (`acme`, made-up ids).
@MainActor
enum WatchmanShotFixtures {
    /// One frame per mocked state; the shot is `watchman-<rawValue>`.
    enum Frame: String, CaseIterable {
        case journalNight = "journal-night"
        case journalEmpty = "journal-empty"
        case journalLoading = "journal-loading"
        case journalError = "journal-error"
        case journalBusy = "journal-busy"
        case journalNarrow = "journal-narrow"
        case journalCorrectSheet = "journal-correct-sheet"
        case homeRow = "home-row"
        case homeMerges = "home-merges"
        case legacyJournal = "legacy-journal"
        case stripArmed = "strip-armed"
        case stripUnarmed = "strip-unarmed"
        case stripArmedDouble = "strip-armed-double"
        case stripReached = "strip-reached"
        case armFirstTime = "arm-first-time"
        case trayMenu = "tray-menu"
        case targetPanelArmed = "target-panel-armed"
        case targetPanelUnarmed = "target-panel-unarmed"
        case journalNotRunning = "journal-not-running"
        case journalNightUnsure = "journal-night-unsure"
        case journalMerge = "journal-merge"
        /// Mockups watchman-sub-sessions 4a and 3d: merges the owner stopped with a line, and words Watchman could not read.
        case journalOwnerWrote = "journal-owner-wrote"
        case journalUnread = "journal-unread"
        case journalRelevance = "journal-relevance"
        case journalDrivePark = "journal-drive-park"
        case journalCommands = "journal-commands"
        case setupSection = "setup-section"
        case setupSectionNotLearning = "setup-section-not-learning"
        case setupSectionEditing = "setup-section-editing"

        /// A zero height means "as tall as the content".
        var size: NSSize {
            switch self {
            case .journalNight, .journalBusy, .journalNotRunning, .journalNightUnsure, .journalMerge, .journalRelevance,
                 .journalDrivePark, .journalCommands: NSSize(width: 1000, height: 0)
            case .journalEmpty, .journalLoading, .journalError: NSSize(width: 1000, height: 420)
            case .journalNarrow: NSSize(width: 360, height: 0)
            case .journalOwnerWrote, .journalUnread: NSSize(width: 480, height: 0)
            case .journalCorrectSheet: NSSize(width: 480, height: 0)
            case .homeRow: NSSize(width: 420, height: 0)
            // Home's narrow column at the 900 pt two-column breakpoint: the line wraps.
            case .homeMerges: NSSize(width: 352, height: 0)
            case .legacyJournal: NSSize(width: 420, height: 240)
            case .stripArmed, .stripUnarmed, .stripArmedDouble, .stripReached: NSSize(width: 760, height: 0)
            case .armFirstTime: NSSize(width: 460, height: 0)
            case .setupSection, .setupSectionNotLearning,
                 .setupSectionEditing: NSSize(width: 640, height: 0)
            case .trayMenu: NSSize(width: 340, height: 0)
            case .targetPanelArmed, .targetPanelUnarmed: NSSize(width: 380, height: 0)
            }
        }

        @MainActor @ViewBuilder var view: some View {
            switch self {
            case .journalNight:
                JournalShot(model: JournalFixture.model([JournalFixture.fullNight] + JournalFixture.older))
            case .journalEmpty: JournalShot(model: JournalFixture.model([]))
            case .journalLoading: JournalShot(model: JournalFixture.model(nil))
            case .journalError: JournalShot(model: JournalFixture.model(nil, failed: true))
            case .journalBusy:
                JournalShot(model: JournalFixture.model(
                    [JournalFixture.liveNight] + JournalFixture.older, now: JournalFixture.tonight,
                    deciding: [JournalFixture.deciding]))
            case .journalNarrow:
                JournalShot(model: JournalFixture.model([JournalFixture.fullNight] + JournalFixture.older, scope: 1))
            case .journalNotRunning:
                JournalShot(model: JournalFixture.model([JournalFixture.unsureNight] + JournalFixture.older,
                                                        daemon: .stopped))
            case .journalNightUnsure:
                JournalShot(model: JournalFixture.model([JournalFixture.unsureNight] + JournalFixture.older))
            case .journalMerge:
                JournalShot(model: JournalFixture.model([JournalFixture.mergeNight], merges: [JournalFixture.ownerMerge]))
            case .journalOwnerWrote:
                JournalShot(model: JournalFixture.model([], merges: JournalFixture.ownerWroteMerges))
            case .journalUnread: JournalShot(model: JournalFixture.model([JournalFixture.unreadNight]))
            case .journalRelevance: JournalShot(model: JournalFixture.model([JournalFixture.relevanceNight]))
            case .journalDrivePark: JournalShot(model: JournalFixture.model([JournalFixture.drivePark]))
            case .journalCommands:
                JournalShot(model: JournalFixture.model([JournalFixture.commandsOnly, JournalFixture.commandsNight],
                                                        now: JournalFixture.at("2026-11-17T15:00:00Z")))
            case .journalCorrectSheet: CorrectSheetShot()
            case .homeRow: HomeRowShot()
            case .homeMerges:
                HomeRowShot(counts: {
                    var counts = WatchmanNightCounts(start: JournalFixture.at("2026-11-16T12:00:00Z"),
                                                     decided: 4, unsure: 1, waiting: 0)
                    counts.merges = 2
                    return counts
                }())
            case .legacyJournal: LegacyJournalShot()
            case .stripArmed: WatchmanArmingShotFixture.strip(armed: true)
            case .stripUnarmed: WatchmanArmingShotFixture.strip(armed: false)
            case .stripArmedDouble: WatchmanArmingShotFixture.strip(armed: true, goal: .init(met: 1, total: 3, merged: 7, tasks: 10))
            case .stripReached:
                WatchmanArmingShotFixture.strip(armed: false, goal: .init(met: 3, total: 3, merged: 10, tasks: 10, isReached: true))
            case .armFirstTime: ArmSheetShot()
            case .trayMenu: TrayMenuShot()
            case .targetPanelArmed: WatchmanArmingShotFixture.targetPanel(armed: true)
            case .targetPanelUnarmed: WatchmanArmingShotFixture.targetPanel(armed: false)
            case .setupSection: WatchmanSetupShot.section(WatchmanStatusFixtures.results)
            case .setupSectionNotLearning: WatchmanSetupShot.section(WatchmanStatusFixtures.notLearned)
            case .setupSectionEditing:
                WatchmanSetupShot.section(
                    WatchmanStatusFixtures.results, editsGoal: true,
                    draft: WatchmanRuleDraft(key: "ux_text", text: WatchmanShotFixtures.ruleDraft))
            }
        }
    }

    static let goal = "Never touch billing without asking me. Prefer small PRs."
    /// The editing frame's draft: ux_text's learned lines and one more.
    static let ruleDraft = "Shipped button titles stay unless the guide page changes too.\n"
        + "Say what happened and what to do; no apologies, no exclamation marks.\n"
        + "Name the button after what it does."

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: "watchman-\(frame.rawValue)", size: frame.size) { AnyView(frame.view) }
        } + [
            // Undo pressed after the task moved: awaited, not spun.
            DesignShot(name: "watchman-journal-undo-nothing", prepare: {
                AnyView(JournalShot(model: try await JournalFixture.undoNothing()))
            }, size: NSSize(width: 1000, height: 0))
        ]
    }
}

private typealias Copy = WatchmanMockCopy

// MARK: - Inbox → Watchman (the real journal)

/// The journal's fixture nights (`acme`, made-up ids), read at a fixed
/// moment in UTC so the shots are stable.
@MainActor
private enum JournalFixture {
    static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    /// The morning after the night of 16 Nov.
    static let morning = at("2026-11-17T13:00:00Z")
    /// 03:00 inside the night of 16 Nov, while it runs.
    static let tonight = at("2026-11-17T03:00:00Z")

    static func at(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    static func item(
        _ id: Int64,
        _ created: String,
        workbench: (Int64, String) = (1, "acme-api"),
        session: Int64 = 3,
        target: Int64 = 0,
        kind: String = "ask",
        state: String = "done",
        outcome: String = "answered",
        question: String,
        choice: String = "",
        rationale: String = "",
        precedents: [Int64] = [],
        confidence: String = "",
        category: String = "",
        unsure: Bool = true,
        parkReason: String = "",
        cost: Double = 0
    ) -> WatchmanItem {
        WatchmanItem(
            id: id, workbenchID: workbench.0, workbenchName: workbench.1, sessionID: session, targetID: target,
            kind: kind, state: state,
            outcome: outcome, question: question, choice: choice, rationale: rationale, precedentIDs: precedents,
            confidence: confidence, category: category, unsure: unsure, parkReason: parkReason, costUSD: cost,
            createdAt: at(created), decidedAt: state == "done" ? at(created).addingTimeInterval(60) : nil)
    }

    static let parked = item(
        1830, "2026-11-17T05:12:00Z", session: 4, outcome: "parked", question: "Merge feature/store-window → main",
        parkReason: "the PR was closed")
    static let handed = item(
        1834, "2026-11-17T03:47:00Z", session: 5, outcome: "handed", question: "Rotate the deploy token",
        rationale: "issue a new token in the provider's console")
    static let unsure1 = item(
        1826, "2026-11-17T02:14:00Z", target: 1826, question: "Store the window per workbench or global?", choice: "Per workbench",
        rationale: "You split settings per workbench in #1201, #1288 and kept global only what every workbench "
            + "shares. A window's place differs per folder.",
        precedents: [1201, 1288], confidence: "low", category: "design", cost: 0.9)
    static let unsure2 = item(
        1829, "2026-11-17T03:40:00Z", workbench: (2, "acme-web"), session: 7,
        question: "Rename the \"Hold\" button to \"Pause\"?", choice: "Keep \"Hold\"",
        rationale: "You turned down renames of shipped buttons in #1144 unless the guide page changed in the same "
            + "PR. This one doesn't.",
        precedents: [1144], confidence: "low", category: "ux_text", cost: 0.7)
    static let sure = [
        item(1827, "2026-11-17T02:30:00Z", kind: "permission", question: "Allow go test ./internal/watchman",
             confidence: "high", category: "permission", unsure: false, cost: 0.3),
        item(1828, "2026-11-17T04:05:00Z", kind: "review_code", outcome: "approved",
             question: "Review round 2: Approve", confidence: "high", category: "review_code", unsure: false, cost: 0.8)
    ]
    static let check = item(
        1831, "2026-11-17T06:20:00Z", kind: "check", question: "Check the tray menu on a second display", cost: 0.1)
    /// A merge Watchman made itself (autofinish): the PR, its base.
    static let merged = item(
        1840, "2026-11-17T04:40:00Z", session: 4, kind: "merge", outcome: "merged",
        question: "Merge PR #12 feature/store-window", choice: "PR #12 into main",
        rationale: "Approved at 04:31, every check green, merged at the approved commit.", unsure: false)
    /// A task Watchman closed as already done; the owner can Undo.
    static let relevance = item(
        1841, "2026-11-17T05:05:00Z", target: 31, kind: "relevance", outcome: "answered",
        question: "Task #31 Rename the window title is done already", choice: "done",
        rationale: "main already renames the title (1f3a9c2); nothing is left to do.",
        unsure: true)
    /// A target stopped at the day's cap of automatic starts.
    static let driveCap = item(
        1842, "2026-11-17T06:50:00Z", session: 0, target: 40, kind: "drive", outcome: "parked",
        question: "Target #40 Store window per workbench",
        unsure: false,
        parkReason: "the target keeps restarting — last cause: the session ended without a finish")
    static let deciding = item(
        1835, "2026-11-17T02:58:00Z", state: "deciding", outcome: "", question: "Store window per workbench?")

    static let precedents: [Int64: String] = [
        1201: "#1201 Sidebar width per workbench", 1288: "#1288 Terminal font per workbench",
        1144: "#1144 Keep \"Archive\" on the board"
    ]

    static func night(
        _ start: String,
        waiting: [WatchmanItem] = [],
        checks: [WatchmanItem] = [],
        decided: [WatchmanItem],
        pending: [WatchmanItem] = []
    ) -> WatchmanNight {
        let items = waiting + checks + decided + pending
        return WatchmanNight(date: at(start), waiting: waiting, checks: checks, decided: decided, pending: pending,
                             costUSD: items.reduce(0) { $0 + $1.costUSD })
    }

    static let older = [
        night("2026-11-15T12:00:00Z", decided: (0..<3).map {
            item(1800 + Int64($0), "2026-11-16T0\($0 + 1):00:00Z", question: "Earlier \($0)", category: "scope")
        }),
        night("2026-11-13T12:00:00Z", decided: [item(1790, "2026-11-14T02:00:00Z", question: "Older", category: "tests")])
    ]

    /// The night of 16 Nov as the spec mocks it: sure lines included.
    static let fullNight = night(
        "2026-11-16T12:00:00Z", waiting: [parked, handed], checks: [check], decided: [unsure1, unsure2] + sure)
    /// A phase-2 night: every decision journalled unsure (D43).
    static let unsureNight = night(
        "2026-11-16T12:00:00Z", waiting: [parked], checks: [check],
        decided: [unsure1, unsure2] + sure.map { var item = $0; item.unsure = true; return item })
    /// A merge Watchman made, the merge that waits for the owner first under
    /// Waiting for you (#3058) and a parked question after it.
    static let mergeNight = night("2026-11-16T12:00:00Z", waiting: [parked], decided: [merged])
    /// A merge that is the owner's on this project: approved, green, into main.
    static let ownerMerge = WatchmanOwnerMerge(
        itemID: 1850, sessionID: 4, targetID: 0, workbenchID: 1, folder: "/repo/acme-api",
        since: at("2026-11-17T05:10:00Z"),
        card: .init(pr: 12, prURL: "https://github.com/acme/acme-api/pull/12", base: "main",
                    branch: "feature/store-window", title: "Store window", hasCI: true, notLandedAt: nil),
        ask: "")
    /// Merges Watchman left to the owner after a line of his: a PR, and a task under an umbrella.
    static let ownerWroteMerges = [
        WatchmanOwnerMerge.Card(
            pr: 12, prURL: "https://github.com/acme/acme-api/pull/12", base: "main", branch: "feature/quiet-start",
            title: "Quiet start", hasCI: true, notLandedAt: nil, reason: "owner_wrote"),
        WatchmanOwnerMerge.Card(
            pr: 0, prURL: nil, base: "feature/quiet-start", branch: "task/inbox-cleanup", title: "Inbox cleanup", hasCI: true,
            notLandedAt: nil, reason: "owner_wrote")
    ].enumerated().map { index, card in
        WatchmanOwnerMerge(itemID: 1870 + Int64(index), sessionID: 4, targetID: 0, workbenchID: 1, folder: "/repo/acme-api",
                           since: at("2026-11-17T05:10:00Z"), card: card, ask: "", workbenchName: "acme-api")
    }
    /// Items left to the owner because his own words in the session could not be read.
    static let unreadNight = night("2026-11-16T12:00:00Z", waiting: [
        item(1872, "2026-11-17T05:12:00Z", session: 4, outcome: "parked", question: "Archive or delete the old cards?",
             parkReason: "could not read what you wrote in this session"),
        item(1873, "2026-11-17T05:20:00Z", session: 5, kind: "review_code", outcome: "parked", question: "Review round 1: Inbox cleanup",
             parkReason: "the conversation of “Inbox cleanup of the old cards and their archive” is gone; "
                 + "check that you did not ask to wait")
    ], decided: [])
    static let relevanceNight = night("2026-11-16T12:00:00Z", decided: [{ var item = relevance; item.undoable = true; return item }()])
    static let drivePark = night("2026-11-16T12:00:00Z", waiting: [driveCap], decided: [])
    /// A command the guard stopped and what became of it.
    static func command(_ id: Int64, _ created: String, _ choice: String, reason: String = "", error: String = "") -> WatchmanItem {
        var command = item(id, created, session: 4, kind: "guard", question: "unreadable — Bash: make deploy ENV=staging",
                           choice: choice, rationale: reason, unsure: false, parkReason: "unreadable")
        command.errorText = error
        return command
    }
    /// A night with stopped commands under its decisions, each title once.
    static let commandsNight = WatchmanNight(
        date: at("2026-11-16T12:00:00Z"), decided: [unsure1],
        commands: [
            command(1860, "2026-11-17T02:20:00Z", "allow"),
            command(1861, "2026-11-17T02:40:00Z", "deny",
                    reason: "A deploy changes what others use, and the task asks only for a build. Build it and stop there."),
            command(1862, "2026-11-17T03:10:00Z", "deny", error: "the model did not answer"),
            command(1863, "2026-11-17T03:20:00Z", "rewrite")
        ], costUSD: 0.9)
    /// The afternoon after: a command alone, which opens no new night.
    static let commandsOnly = WatchmanNight(date: at("2026-11-17T12:00:00Z"),
                                            commands: [command(1864, "2026-11-17T14:00:00Z", "rewrite")])
    /// Tonight, still running.
    static let liveNight = night("2026-11-16T12:00:00Z", waiting: [parked], decided: [unsure1] + sure,
                                 pending: [deciding])

    static func model(
        _ nights: [WatchmanNight]?,
        now: Date = morning,
        deciding: [WatchmanItem] = [],
        failed: Bool = false,
        daemon: WatchmanDaemonState = .unknown,
        scope: Int64? = nil,
        merges: [WatchmanOwnerMerge] = []
    ) -> WatchmanJournalViewModel {
        let vm = WatchmanJournalViewModel(read: { throw CancellationError() }, now: { now }, calendar: calendar)
        if failed {
            vm.apply(.failure(CocoaError(.fileReadUnknown)))
        } else if let nights {
            vm.apply(.success(.init(nights: nights, deciding: deciding, precedents: precedents, merges: merges)))
        }
        vm.daemon = daemon
        vm.scope = scope
        return vm
    }

    /// Undo pressed on the relevance close after the task moved: Go wrote
    /// nothing, the action line says so, and the reread card has no Undo.
    static func undoNothing() async throws -> WatchmanJournalViewModel {
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = { _ in false }
        let reread = WatchmanJournalViewModel.Snapshot(
            nights: [night("2026-11-16T12:00:00Z", decided: [relevance])], deciding: [], precedents: precedents)
        let now = morning
        let vm = WatchmanJournalViewModel(read: { reread }, now: { now }, calendar: calendar, actions: actions)
        vm.apply(.success(.init(nights: [relevanceNight], deciding: [], precedents: precedents)))
        await vm.undo(relevance.id)
        guard vm.actionError == WatchmanJournalCopy.undoNothing, vm.page?.decided.first?.canUndo == false else {
            throw CocoaError(.featureUnsupported, userInfo: [NSDebugDescriptionErrorKey:
                "undo-nothing fixture: line \(vm.actionError ?? "nil"), Undo still offered"])
        }
        return vm
    }
}

/// The real journal (`WatchmanJournalContent`) on a fixture model.
private struct JournalShot: View {
    let model: WatchmanJournalViewModel

    var body: some View {
        WatchmanJournalContent(model: model, scrolls: false)
    }
}

/// The real Correct… sheet (`WatchmanCorrectSheet`) on the first unsure
/// decision, its session ended: a new session starts with the correction.
private struct CorrectSheetShot: View {
    var body: some View {
        WatchmanCorrectSheet(model: Self.model())
    }

    private static func model() -> WatchmanJournalViewModel {
        let vm = JournalFixture.model([JournalFixture.fullNight])
        vm.beginCorrect(JournalFixture.unsure1.id)
        vm.correcting?.text = Copy.correctDraft
        return vm
    }
}

// MARK: - Home

/// The real Home row (`WatchmanHomeRow`) on last night's counts.
private struct HomeRowShot: View {
    var counts = WatchmanNightCounts(JournalFixture.fullNight)

    var body: some View {
        WatchmanHomeRow(counts: counts) {}
            .controlSize(.small)
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground()
    }
}

/// The real goal-less session pane (`WatchmanLegacyPane`) with its Journal ›
/// to the Inbox's journal (#3058).
private struct LegacyJournalShot: View {
    var body: some View {
        WatchmanLegacyPane(state: WatchmanArmedState(arming: .viaTarget(since: JournalFixture.morning), targets: [412]),
                           openJournal: {}, showTarget: { _ in })
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .detailBackground()
    }
}

// MARK: - Arming (the real controls)

/// The arming controls' fixtures: a workbench `acme-api` with a session and
/// a group target, and a `WatchmanCenter` holding a status read before (so
/// the controls draw without calling the CLI). "since" is read in UTC.
@MainActor
enum WatchmanArmingShotFixture {
    private static var poolPaths: [String] = []
    /// What the views hold weakly (`WorkbenchesViewModel.watchman`).
    private static var kept: [AnyObject] = []

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        kept = []
    }

    /// `watchman status --json` with one arming row (none when not armed);
    /// `sessions` are the armed sessions, under the target when it is one,
    /// each with `instructions` as its own instruction; `workbenches` is the
    /// status's workbench rows (JSON).
    static func statusJSON(
        armed: Bool,
        scope: WatchmanArmedEntry.Scope,
        id: Int64,
        sessions: [Int64],
        instructions: String = "",
        workbenches: String = "[]"
    ) -> String {
        guard armed else {
            return #"{"ok":true,"workbenches":[],"mode":"off","mode_since":null,"armed":[],"armed_sessions":[],"daemon_running":true}"#
        }
        let since = "2026-11-17T01:40:00Z"
        let target = scope == .target ? id : 0
        let text = (try? JSONEncoder().encode(instructions)).flatMap { String(bytes: $0, encoding: .utf8) } ?? #""""#
        let entries = sessions.map {
            #"{"id":\#($0),"target":\#(target),"armed_at":"\#(since)","instructions":\#(text)}"#
        }
        return #"{"ok":true,"workbenches":\#(workbenches),"mode":"sleep","mode_since":"\#(since)","#
            + #""armed":[{"scope":"\#(scope.rawValue)","id":\#(id),"armed_at":"\#(since)"}],"#
            + #""armed_sessions":[\#(entries.joined(separator: ","))],"daemon_running":true}"#
    }

    static func status(armed: Bool, scope: WatchmanArmedEntry.Scope, id: Int64, sessions: [Int64]) -> WatchmanStatus {
        WatchmanStatusFixtures.status(statusJSON(armed: armed, scope: scope, id: id, sessions: sessions))
    }

    /// A center that holds the status and answers each reread with it.
    /// With `armings` the sessions stand as they say, six hours in.
    private static func center(
        _ json: String, armings: [Int64: WatchmanArmedState]? = nil, reached: Set<Int64> = []
    ) -> WatchmanCenter {
        let now = (armings?.values.compactMap(\.since).first ?? Date()).addingTimeInterval(6 * 3600)
        let center = WatchmanCenter(runner: FakeCLIRunner(stdout: Data(json.utf8)), clock: { now },
                                    status: WatchmanStatusFixtures.status(json), armings: armings, reached: reached)
        kept.append(center)
        return center
    }

    /// The real `WorkbenchSessionStrip` of an agent session; `instructions`
    /// is its stored instruction (the chip's tooltip); `learning` (written,
    /// estimated) has Watchman still learning its workbench; with `goal`
    /// the session is in Watchman mode.
    static func strip(
        armed: Bool,
        instructions: String = "",
        learning: (written: Int, estimated: Int)? = nil,
        goal: WatchmanArmedState.Progress? = nil
    ) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let (project, session) = try pool.write { db -> (Workbench, TerminalSession) in
                let id = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
                let session = try TerminalSessionQueries.create(db, .init(
                    projectID: id, kind: .claude, title: Copy.stripSession, folderPath: "/tmp/acme-api",
                    agentSessionID: "00000000-0000-4000-8000-000000001826"))
                let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
                return (project, session)
            }
            let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
            let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
            vm.selectedWorkbenchID = project.id
            vm.terminalSessions[project.id] = [session]
            let rows = learning.map { learning in
                #"[{"workbench":\#(project.id),"name":"acme-api","enabled_at":"2026-11-17T01:40:00Z","#
                    + #""analytics_on":true,"running":false,"#
                    + #""learning":{"written":\#(learning.written),"estimated":\#(learning.estimated),"done":false}}]"#
            } ?? "[]"
            // A branch to review: the mockup's strip has its Review button.
            if goal != nil { vm.gitStatus[project.id] = WorkbenchGitStatus(branch: "fix/login", dirty: true, changes: 3) }
            let armings = goal.map { goal in
                let since = AutomationDates.parse("2026-11-17T01:40:00Z")
                // Once the goal is reached the arming rows are gone.
                return armed ? [session.id: WatchmanArmedState(arming: .direct(since: since), ownRow: true, goal: goal)] : [:]
            }
            vm.watchman = center(statusJSON(armed: armed, scope: .session, id: session.id, sessions: [session.id],
                                            instructions: instructions, workbenches: rows),
                                 armings: armings, reached: goal?.isReached == true ? [session.id] : [])
            kept.append(vm)
            return AnyView(VStack(spacing: 0) {
                WorkbenchSessionStrip(vm: vm, project: project,
                                      pane: goal == nil ? .session(session.id) : .sessionWatchman(session.id),
                                      sessionID: session.id, isSplit: false, isExpanded: false)
                Rectangle().fill(.separator).frame(height: Stroke.hairline)
                Color.clear.frame(height: Spacing.hero)
            }
            .environment(\.calendar, JournalFixture.calendar)
            .padding(.top, Spacing.regular)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    /// The real `WorkbenchTargetPanel` of a blocked task, nobody's session handed over; `block` nil: Go's reply failed.
    static func blockedPanel(_ block: WatchmanBlock?, presses: (WatchmanBlockDesk, Int64) async -> Void = { _, _ in }) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let (projectID, task) = try await pool.write { db -> (Int64, Int64) in
            let pid = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "One-week trial run", status: "blocked",
                                                              priority: "high")
            try db.execute(sql: "UPDATE targets SET branch = 'feature/trial-run', intent = ? WHERE id = ?",
                           arguments: ["Run the export for a week on the test account and compare the sizes.", task])
            return (pid, task)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchBoardViewModel(dbPool: pool, projectID: projectID, defaults: defaults)
        vm.load()
        vm.select(Int(task))
        let node = try XCTUnwrap(vm.selectedNode)
        let watchman = center(statusJSON(armed: false, scope: .target, id: task, sessions: []))
        kept.append(vm)
        let hold = WorkbenchTargetHold()
        await Task {
            await hold.watch(task, .init(mayBeBlocked: { _ in true }, read: { _ in
                block.map { .success($0) } ?? .failure(WatchmanCenter.EditProblem(line: "busy"))
            }, tick: { withUnsafeCurrentTask { $0?.cancel() } }))
        }.value
        await presses(watchman.blocks, task)
        return AnyView(WorkbenchTargetPanel(
            vm: vm, node: node, findings: [], titleDraft: .constant("One-week trial run"),
            onShowAsk: { _, _ in false }, askOpenFailure: { nil }, onOpenGroup: { _ in }, onClose: {},
            watchman: watchman, workbenchName: "acme-api", hold: hold
        )
        .environment(\.calendar, JournalFixture.calendar)
        .environment(AppState())
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    /// The real `WorkbenchTargetPanel` of a group with four tasks.
    static func targetPanel(armed: Bool) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let (projectID, group) = try pool.write { db -> (Int64, Int64) in
                let pid = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
                let group = try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: Copy.targetTitle,
                                                                   status: "in_progress", priority: "high")
                for child in Copy.targetChildren {
                    let status = ["Done": "done", "In progress": "in_progress"][child.status] ?? "todo"
                    try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: child.title, status: status,
                                                           parentID: group)
                }
                return (pid, group)
            }
            let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
            let vm = WorkbenchBoardViewModel(dbPool: pool, projectID: projectID, defaults: defaults)
            vm.load()
            vm.select(Int(group))
            let node = try XCTUnwrap(vm.selectedNode)
            let watchman = center(statusJSON(armed: armed, scope: .target, id: group, sessions: []))
            kept.append(vm)
            return AnyView(WorkbenchTargetPanel(
                vm: vm, node: node, findings: [], titleDraft: .constant(Copy.targetTitle),
                onShowAsk: { _, _ in false }, askOpenFailure: { nil }, onOpenGroup: { _ in }, onClose: {},
                watchman: watchman, workbenchName: "acme-api"
            )
            .environment(\.calendar, JournalFixture.calendar)
            .environment(AppState())
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }
}

/// The real arm sheet of a first hand-over: `arm --check` said a first time
/// (with its estimate) and an unprotected main.
private struct ArmSheetShot: View {
    var body: some View {
        let reply = WatchmanArmReply(
            firstTime: true, estimate: WatchmanEstimate(decisions: 1850, needLabels: 1200, tokens: 1_600_000),
            protectionWarning: WatchmanArmingCopy.protectionWarning)
        WatchmanArmSheet(content: WatchmanArmSheetContent(workbench: "acme-api", reply: reply),
                         onCancel: {}, onConfirm: { _ in })
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground()
    }
}

// MARK: - Project setup

/// The real Watchman section on a model that has read acme-web.
private struct WatchmanSetupShot<Content: View>: View {
    let model: WatchmanProjectSetupModel
    let content: (WatchmanProjectSetupModel) -> Content

    init(
        settings json: String,
        rows: WatchmanProjectRows = WatchmanSetupFixtures.rows(),
        @ViewBuilder content: @escaping (WatchmanProjectSetupModel) -> Content
    ) {
        model = WatchmanProjectSetupModel(
            workbenchID: 1, runner: ScriptedSetupRunner(settings: json), rows: rows,
            settings: try? JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(json.utf8))
        ) { _ in rows }
        self.content = content
    }

    var body: some View {
        content(model)
            .padding(Spacing.page)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground()
    }
}

extension WatchmanSetupShot where Content == WatchmanProjectSettingsContent {
    /// The section of a set-up project, on the first workbench of `status`.
    static func section(_ status: String, editsGoal: Bool = false, draft: WatchmanRuleDraft? = nil) -> Self {
        let status = WatchmanStatusFixtures.status(status)
        let goal = WatchmanShotFixtures.goal
        return WatchmanSetupShot(
            settings: WatchmanSetupFixtures.settings(
                autoMerge: "umbrella", source: "project", learningLine: "Agrees with you on 86% · backtest 6 Dec",
                reviews: WatchmanSetupFixtures.mockupReviews),
            rows: WatchmanSetupFixtures.rows(autoMerge: "umbrella", goal: goal, reviews: WatchmanSetupFixtures.mockupReviews)
        ) { model in
            WatchmanProjectSettingsContent(
                model: model, row: status.workbenches.first,
                phase: status.workbenches.first.map { WatchmanWorkbenchPhase.of($0, learningHere: false, backtestHere: false) }
                    ?? .notLearned,
                editing: WatchmanStatusFixtures.editing(goals: [1: goal]),
                draft: draft, editsGoal: editsGoal)
        }
    }
}

// MARK: - Menu bar

/// The menu bar menu (`TrayMenuContent`, a native menu that cannot render
/// in a shot) drawn as it reads, with Watchman's section between Sync Now
/// and New Voice Idea in the real copy: its status line and Hand all running
/// sessions to Watchman. Phase 2 has no Going to sleep item (D47).
private struct TrayMenuShot: View {
    var body: some View {
        let status = WatchmanArmingShotFixture.status(armed: true, scope: .target, id: 1820, sessions: [3, 5, 7])
        VStack(alignment: .leading, spacing: Spacing.tight) {
            item(Copy.trayStatus, status: true)
            separator
            item(Copy.traySyncNow)
            separator
            item(WatchmanArmingCopy.trayStatus(status, calendar: JournalFixture.calendar) ?? "", status: true)
            item(WatchmanArmingCopy.trayHandAll)
            separator
            item(Copy.trayVoiceIdea, shortcut: Copy.trayVoiceShortcut)
            separator
            item(Copy.trayOpen)
            item(Copy.traySettings)
            separator
            item(Copy.trayQuit)
        }
        .padding(Spacing.small)
        .popoverSurface()
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .background(Surface.window)
    }

    private var separator: some View {
        Rectangle().fill(.separator).frame(height: Stroke.hairline).padding(.vertical, Spacing.small)
    }

    private func item(_ title: String, status: Bool = false, shortcut: String? = nil) -> some View {
        HStack(spacing: Spacing.compact) {
            Text(title).foregroundStyle(status ? .secondary : .primary).lineLimit(1)
            Spacer(minLength: Spacing.large)
            if let shortcut { Text(shortcut).foregroundStyle(.secondary) }
        }
        .font(.body)
        .padding(.horizontal, Spacing.regular)
        .padding(.vertical, Spacing.tight)
    }
}
