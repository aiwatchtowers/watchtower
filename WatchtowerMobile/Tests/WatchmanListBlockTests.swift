import SwiftUI
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// How a Watchman session looks on the phone (#3675 screens A–D and N): its own block in the workbench's sessions, the
/// session's panel, the journal before the first message, and the shield that opens the hand-over.
@MainActor
final class WatchmanListBlockTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))

    // MARK: - The With Watchman block

    func testSessionIsInOneSectionOnly() throws {
        var snapshot = try demoSnapshot(now: now)
        XCTAssertEqual(try menu(snapshot).watchman, [], "no Watchman record (an older Mac): no block")
        let plain = try sectionIDs(snapshot)
        XCTAssertTrue(plain.contains(10))

        snapshot.watchmanSessions = [record(armed: true)]
        let armed = try menu(snapshot)
        XCTAssertEqual(armed.watchman.map(\.id), [10])
        XCTAssertFalse(try sectionIDs(snapshot).contains(10), "never in its state's section too")
        XCTAssertEqual(try sectionIDs(snapshot).count, plain.count - 1, "the other sessions stay where they were")

        snapshot.watchmanSessions = [record(armed: false)]
        XCTAssertEqual(try menu(snapshot).watchman, [], "taken back: the block is gone")
        XCTAssertEqual(try sectionIDs(snapshot), plain)
    }

    func testARowCarriesTheGoalAndItsCounts() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [record(armed: true)]
        let row = try XCTUnwrap(try menu(snapshot).watchman.first)
        XCTAssertEqual(row.title, "Session report")
        XCTAssertEqual(row.goal, "Export settings")
        XCTAssertEqual([row.tasksMerged, row.tasksTotal], [1, 4])
        XCTAssertEqual(row.counts, "1 of 4 tasks")
        XCTAssertEqual(row.time, "6 h 25 m")
        XCTAssertEqual(row.state.map(\.text), ["running tests"], "what the Mac says beside the plain word")
        XCTAssertEqual(
            row.spoken, "Session report, With Watchman, Export settings, 1 of 4 tasks merged, running tests, 6 h 25 m",
            "the tasks come first of the numbers, and no count of criteria")

        // Armed without a goal or a published progress: no made-up counts.
        snapshot.watchmanSessions = [WatchmanSession(
            sessionID: 10, targetID: 430, armed: true, since: nil, goal: nil, merging: .notSet)]
        let bare = try XCTUnwrap(try menu(snapshot).watchman.first)
        XCTAssertEqual(bare.goal, "")
        XCTAssertEqual(bare.counts, "")
        XCTAssertNil(bare.time)
    }

    /// A published zero says so, as the session's panel does; a tower that sends no progress leaves the row blank.
    func testAGoalWithoutTasksSaysSo() throws {
        func row(_ progress: WatchmanProgress?, hasGoal: Bool = true) throws -> WatchmanListRow {
            let record = WatchmanSession(
                sessionID: 10, targetID: 430, armed: true, since: now.addingTimeInterval(-60),
                goal: hasGoal ? .init(targetID: 430, text: "Export settings", revision: 1, criteria: []) : nil,
                merging: .notSet, progress: progress)
            let session = try session(["state_kind": "working", "state_caption": "Working"])
            return WatchmanListRow(record, session: session, now: now, asOf: nil)
        }
        let empty = try row(WatchmanProgress(met: 0, total: 0, merged: 0, tasks: 0))
        XCTAssertEqual(empty.counts, WatchmanGoalProgress.noTasks)
        XCTAssertEqual(empty.spoken, "Session 10, With Watchman, Export settings, No tasks under the goal yet, 1 m")
        let unknown = try row(nil)
        XCTAssertEqual(unknown.counts, "")
        XCTAssertEqual(unknown.spoken, "Session 10, With Watchman, Export settings, 1 m")
        let goalless = try row(WatchmanProgress(met: 0, total: 0, merged: 0, tasks: 0), hasGoal: false)
        XCTAssertEqual(goalless.counts, "", "the tower publishes a zero for a session without a goal too")
        XCTAssertEqual(goalless.spoken, "Session 10, With Watchman, 1 m")
    }

    /// How long Watchman has had a session handed over 10 min ago, by the clock of the Progress rows.
    func testTheTimeStopsAtTheLaterOfTheHeartbeatAndTheRecord() throws {
        let record = WatchmanSession(sessionID: 10, targetID: 430, armed: true, since: now.addingTimeInterval(-600))
        let session = try session(["state_kind": "working", "state_caption": "Working"])
        func time(asOf: Double?, publishedAt: Double) -> String? {
            WatchmanListRow(
                record, session: session, now: now, asOf: asOf.map { now.addingTimeInterval(-$0 * 60) },
                publishedAt: now.addingTimeInterval(-publishedAt * 60)).time
        }
        XCTAssertEqual(time(asOf: 20, publishedAt: 3), "7 m", "handed over after the last heartbeat")
        XCTAssertEqual(time(asOf: 4, publishedAt: 9), "6 m", "an older record: the data's time")
        XCTAssertEqual(time(asOf: nil, publishedAt: 3), "10 m", "the Mac is online: live")
    }

    /// Only the plain word of a working session is left out: what stands beside it, a spec review and a state this app
    /// does not know keep the Mac's words, on the row and for VoiceOver.
    func testOnlyPlainWorkHidesTheStateWords() throws {
        for (kind, caption, words) in [
            ("working", "Working", []), ("running", "Running", []),
            ("working", "Working · 2 asks open", ["2 asks open"]), ("working", "Working · not watched", ["not watched"]),
            ("working", "Working · not watched · 1 ask open", ["not watched", "1 ask open"]),
            ("working", "Working · running tests", ["running tests"]), ("working", "Compacting", ["Compacting"]),
            ("spec_review", "Spec review · round 2", ["Spec review · round 2"]), ("napping", "Napping", ["Napping"])
        ] as [(String, String, [String])] {
            let row = WatchmanListRow(
                record(armed: true), session: try session(["state_kind": kind, "state_caption": caption]), now: now, asOf: nil)
            XCTAssertEqual(row.state.map(\.text), words, caption)
            let before = "Session 10, With Watchman, Export settings, 1 of 4 tasks merged, "
            XCTAssertEqual(row.spoken, before + (words + ["6 h 25 m"]).joined(separator: ", "), caption)
        }
    }

    /// The Mac's caption counts the open asks itself; one that does not gets the count from the record, never twice.
    func testAWorkingRowSaysItsOpenAsksOnce() throws {
        for caption in ["Working · 2 asks open", "Working"] {
            let row = WatchmanListRow(
                record(armed: true), session: try session(["state_kind": "working", "state_caption": caption, "open_asks": 2]),
                now: now, asOf: nil)
            XCTAssertEqual(row.state.map(\.text), ["2 asks open"], caption)
            XCTAssertTrue(row.toneUses.allSatisfy { $0.tone != .waitingForYou || $0.isWaitingOrAsk })
        }
    }

    /// The folder and `from #<id>` stay on the row while it works, as on an ordinary one (multi-folder workbench §6.14).
    func testARowKeepsItsFolderAndParent() throws {
        let row = WatchmanListRow(
            record(armed: true), session: try session(["state_kind": "working", "folder": "site", "parent_session_id": 30]),
            now: now, asOf: nil)
        XCTAssertEqual(row.state, [])
        XCTAssertEqual(row.labels.map(\.text), ["site", "from #30"])
        XCTAssertTrue(row.spoken.contains(", site, from #30, "), row.spoken)
    }

    /// Review Focus: an armed session that waits for the owner stays in the block, and its row says so.
    func testWatchmanSessionWaitingForTheOwnerShowsIt() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [record(session: 11, armed: true), record(session: 12, armed: true)]
        let menu = try menu(snapshot)
        XCTAssertEqual(menu.watchman.map(\.id), [11, 12])
        XCTAssertTrue(Set(try sectionIDs(snapshot)).isDisjoint(with: [11, 12]))
        XCTAssertEqual(menu.watchman[0].state.first?.text, "Waiting for you · ask #109 · 2 asks")
        XCTAssertEqual(menu.watchman[0].state.first?.tone, .waitingForYou)
        XCTAssertTrue(menu.watchman[0].spoken.contains("Waiting for you"))
        XCTAssertEqual(menu.watchman[1].state.map(\.text), ["Needs approval"])
        XCTAssertTrue(menu.toneUses.contains { $0.element == "session 12 label" && $0.tone == .waitingForYou })
    }

    // MARK: - One goal, one row (#1509)

    func testAGoalsOtherSessionsFoldUnderItsUmbrella() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [
            record(session: 11, armed: true, umbrella: 10), record(session: 10, armed: true),
            record(session: 12, armed: true, umbrella: 10, waits: true)
        ]
        let menu = try menu(snapshot)
        XCTAssertEqual(menu.watchman.map(\.id), [10], "the header counts the rows: 1")
        let row = try XCTUnwrap(menu.watchman.first)
        XCTAssertEqual(row.folded.map(\.id), [11, 12])
        XCTAssertEqual(row.foldWaiting, 1, "the tower's rule, not the state: 11 has an open ask Watchman is about to answer")
        XCTAssertEqual(row.goalTarget, 430)
        XCTAssertTrue(Set(try sectionIDs(snapshot)).isDisjoint(with: [10, 11, 12]), "no repeat in the sections")
        XCTAssertTrue(menu.toneUses.contains { $0.element == "session 10 fold waiting" && $0.isWaitingOrAsk })
        XCTAssertTrue(menu.toneUses.contains { $0.element == "session 12 label" })
        let anchor = try XCTUnwrap(WorkbenchView.openedAnchor(menu, detail: .session(SessionRoute(id: 12))))
        XCTAssertNil(anchor.fold)
        XCTAssertEqual(anchor.row, WorkbenchRowAnchor.session(12))
    }

    /// An umbrella this list does not show as a row of its own takes nothing in: each of its sessions keeps its row.
    func testASessionWhoseUmbrellaIsNotHereHasItsOwnRow() throws {
        let plain = try demoSnapshot(now: now)
        let elsewhere = try XCTUnwrap(plain.sessions.first { $0.workbenchID != DemoSeed.acmeID }).id
        let umbrellas: [(String, Int64, [WatchmanSession])] = [
            ("no session", 999, []),
            ("another workbench", elsewhere, [record(session: elsewhere, armed: true)]),
            ("no record", 10, []),
            ("given back", 10, [record(armed: false)]),
            ("under another one itself, while the umbrella moves", 10, [record(armed: true, umbrella: 9)])
        ]
        for (name, umbrella, records) in umbrellas {
            var snapshot = plain
            snapshot.watchmanSessions = records + [
                record(session: 11, armed: true, umbrella: umbrella), record(session: 12, armed: true, umbrella: umbrella)
            ]
            let rows = try menu(snapshot).watchman
            XCTAssertTrue(Set(rows.map(\.id)).isSuperset(of: [11, 12]), name)
            XCTAssertTrue(rows.allSatisfy { $0.folded.isEmpty && $0.foldWaiting == 0 }, name)
            let listed = rows.map(\.id) + (try sectionIDs(snapshot))
            XCTAssertEqual(listed.sorted(), plain.sessions.filter { $0.workbenchID == DemoSeed.acmeID }.map(\.id).sorted(), name)
        }
    }

    /// Two records that name each other, one of them from before the umbrella moved: a row each.
    func testSessionsThatNameEachOtherKeepTheirRows() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [record(session: 11, armed: true, umbrella: 12), record(session: 12, armed: true, umbrella: 11)]
        let rows = try menu(snapshot).watchman
        XCTAssertEqual(rows.map(\.id), [11, 12])
        XCTAssertTrue(rows.allSatisfy(\.folded.isEmpty))
    }

    /// An older tower names no umbrella: a row a session, as before.
    func testWithoutUmbrellasEverySessionHasItsRow() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [10, 11, 12].map { record(session: $0, armed: true) }
        let rows = try menu(snapshot).watchman
        XCTAssertEqual(rows.map(\.id), [10, 11, 12])
        XCTAssertTrue(rows.allSatisfy(\.folded.isEmpty))
    }

    func testTheFoldLinesWords() {
        XCTAssertEqual(WatchmanPhoneText.sessionsCount(1), "1 session")
        XCTAssertEqual(WatchmanPhoneText.sessionsCount(2), "2 sessions")
        XCTAssertEqual(WatchmanPhoneText.waitingCount(1), "1 waiting for you")
        XCTAssertEqual(WatchmanPhoneText.foldSpoken(count: 2, waiting: 0), "2 sessions")
        XCTAssertEqual(WatchmanPhoneText.foldSpoken(count: 2, waiting: 1), "2 sessions, 1 waiting for you")
    }

    func testAClosedFoldKeepsTheSessionOnScreen() throws {
        let row = try foldedRow([["id": 11], ["id": 12]])
        XCTAssertEqual(row.shownFolded(isOpen: false) { _ in false }.map(\.id), [])
        XCTAssertEqual(row.shownFolded(isOpen: false) { $0 == 12 }.map(\.id), [12])
        XCTAssertEqual(row.shownFolded(isOpen: true) { $0 == 12 }.map(\.id), [11, 12])
    }

    /// The row says the state, "Working" too, the folder and where it came from unless that is the umbrella above it.
    func testAFoldedRowsWords() throws {
        let row = try foldedRow([
            ["id": 11, "state_kind": "working", "state_caption": "Working", "state_tone": "green", "parent_session_id": 10],
            ["id": 12, "state_kind": "finished", "state_caption": "Idle", "state_tone": "gray", "open_asks": 1, "folder": "site",
             "parent_session_id": 11]
        ])
        let words = row.folded.map(row.foldedWords)
        XCTAssertEqual(words.map(\.waiting), [nil, "1 ask open"])
        XCTAssertEqual(words.map { $0.items.map(\.text) }, [["Working"], ["Idle", "site", "from #11"]])
    }

    /// Kept by the goal's target and the tower: the choice does not depend on which session is the umbrella.
    func testTheFoldIsRememberedPerGoal() throws {
        let defaults = try makeDefaults()
        let store = WatchmanFoldStore(defaults: defaults)
        XCTAssertFalse(store.isOpen(goalTarget: 430, hubID: "hub-a"), "folded by default")
        store.toggle(goalTarget: 430, hubID: "hub-a")
        store.toggle(goalTarget: 430, hubID: "hub-b")
        XCTAssertTrue(store.isOpen(goalTarget: 430, hubID: "hub-a"))

        let reopened = WatchmanFoldStore(defaults: defaults)
        XCTAssertTrue(reopened.isOpen(goalTarget: 430, hubID: "hub-a"), "after a restart")
        XCTAssertFalse(reopened.isOpen(goalTarget: 440, hubID: "hub-a"), "a second goal is unaffected")
        reopened.toggle(goalTarget: 430, hubID: "hub-a")
        XCTAssertFalse(WatchmanFoldStore(defaults: defaults).isOpen(goalTarget: 430, hubID: "hub-a"))

        store.forget(hubID: "hub-a")
        XCTAssertFalse(store.isOpen(goalTarget: 430, hubID: "hub-a"))
        XCTAssertTrue(store.isOpen(goalTarget: 430, hubID: "hub-b"), "another tower keeps its folds")
        DeviceSettings.removeChoices(of: "hub-b", defaults: defaults)
        XCTAssertFalse(WatchmanFoldStore(defaults: defaults).isOpen(goalTarget: 430, hubID: "hub-b"))
    }

    /// On the screen: one header count, the fold line, and the other sessions only once it is tapped.
    func testTheFoldOpensOnATap() async throws {
        let root = try await WorkbenchHostedDemo.root(self, extra: try underTheDemosGoal())
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(NavigationStack {
            WorkbenchView(replica: root.env.workbenchReplica, writer: root.env.boardWriter, workbenchID: DemoSeed.acmeID)
        }, env: root.env, linking: root.linking)
        defer { host.close() }
        let header = SectionHeader.spokenLabel(WatchmanPhoneText.withWatchman, count: 2)
        let fold = "2 sessions, 1 waiting for you"
        func labels() -> [String] { HostedStack.accessibilityLabels(in: host.window) }
        func rows() -> Int { labels().filter { $0.hasPrefix("Session report") }.count }
        try await host.settle { labels().contains(header) && labels().contains(fold) }
        XCTAssertEqual(rows(), 0, "folded, and not in Working either")
        XCTAssertEqual(HostedStack.accessibilityValues(in: host.window, labelled: fold), ["Collapsed"])

        XCTAssertTrue(WorkbenchHostedDemo.activate(fold))
        try await host.settle { rows() == 1 }
        XCTAssertEqual(HostedStack.accessibilityValues(in: host.window, labelled: fold), ["Expanded"])
        XCTAssertTrue(root.env.watchmanFolds.isOpen(goalTarget: 440, hubID: root.env.activeHubID))
    }

    /// Beside the detail (iPhone Duo) a closed fold still shows the session on screen, marked, and only that one.
    func testAClosedFoldShowsTheSessionTheDetailShows() async throws {
        let root = try await WorkbenchHostedDemo.root(self, extra: try underTheDemosGoal())
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(
            WorkbenchListView().measuresColumnMode(), env: root.env, linking: root.linking, size: DuoLayoutTests.landscape)
        defer { host.close() }
        root.env.navigation.tab = .workbench
        root.env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        try await DuoLayoutTests.turn(host, "the folded session's row is marked") {
            HostedStack.selectedAccessibilityLabels(in: host.window).contains { $0.hasPrefix("Session report") }
        }
        let fold = "2 sessions, 1 waiting for you"
        XCTAssertEqual(HostedStack.accessibilityValues(in: host.window, labelled: fold), ["Collapsed"])
        let other = try XCTUnwrap(root.env.workbenchReplica.snapshot.session(12)).title
        XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains { $0.hasPrefix(other) })
    }

    /// A session that ended while armed is not lost: the block keeps it, with its state.
    func testAnEndedArmedSessionStaysInTheBlock() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [record(session: 17, armed: true)]
        let menu = try menu(snapshot)
        XCTAssertEqual(menu.watchman.map(\.id), [17])
        XCTAssertFalse(menu.older.contains { $0.id == 17 })
        XCTAssertEqual(menu.watchman.first?.state.map(\.text), ["Not running"])
    }

    func testReachedGoalLeavesTheBlock() async throws {
        var snapshot = try demoSnapshot(now: now)
        let reached = record(armed: false, reachedAt: now)
        snapshot.watchmanSessions = [reached]
        let menu = try menu(snapshot)
        XCTAssertEqual(menu.watchman, [])
        XCTAssertTrue(try XCTUnwrap(menu.sections.first { $0.title == "Working" }).rows.contains { $0.id == 10 })

        let root = try await WorkbenchHostedDemo.root(self)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(NavigationStack {
            SessionScreenContent(
                model: model(reached), replica: root.env.workbenchReplica, store: root.env.store, requester: root.env.chatRequests)
        }, env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        try await host.settle {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return [WatchmanPhoneText.finish, WatchmanPhoneText.newGoal, WatchmanPhoneText.progress].allSatisfy(labels.contains)
        }
        XCTAssertTrue(labels.contains { $0.contains("Goal reached") }, "\(labels)")
        XCTAssertEqual(WatchmanReachedCard.tone, .green)
    }

    /// The block over the replica: the seed's armed session is drawn once, under its own header.
    func testTheBlockIsDrawnAboveTheStateSections() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let menu = try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: Date(), asOf: nil))
        XCTAssertEqual(menu.watchman.map(\.id), [24, 25], "the demo's armed sessions")
        XCTAssertNotNil(
            root.env.workbenchReplica.snapshot.watchmanSessions.first { $0.sessionID == 13 }?.goal?.reachedAt,
            "the demo's reached goal")
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(NavigationStack {
            WorkbenchView(replica: root.env.workbenchReplica, writer: root.env.boardWriter, workbenchID: DemoSeed.acmeID)
        }, env: root.env, linking: root.linking)
        defer { host.close() }
        let header = SectionHeader.spokenLabel(WatchmanPhoneText.withWatchman, count: 2)
        let waiting = try XCTUnwrap(menu.sections.first)
        let next = SectionHeader.spokenLabel(waiting.title, count: waiting.rows.count)
        var labels: [String] = []
        try await host.settle {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(header) && labels.contains(next)
        }
        XCTAssertLessThan(try XCTUnwrap(labels.firstIndex(of: header)), try XCTUnwrap(labels.firstIndex(of: next)))
        XCTAssertEqual(labels.filter { $0.hasPrefix("Settings export, With Watchman") }.count, 1)
    }

    // MARK: - The session screen

    func testJournalAbsentAndEmptyDiffer() {
        XCTAssertEqual(WatchmanLatestJournal(nil), .line("Journal unavailable"))
        XCTAssertEqual(WatchmanLatestJournal([]), .line("Nothing yet today"))
        let events = (1...5).map { minute in
            WatchmanProgress.Event(at: now.addingTimeInterval(Double(minute) * 60), kind: "watchman", text: "Line \(minute)", ref: "")
        }
        guard case let .events(shown) = WatchmanLatestJournal(events) else { return XCTFail("lines") }
        XCTAssertEqual(shown.map(\.text), ["Line 5", "Line 4", "Line 3"], "the newest, whatever order the tower sent")
    }

    /// The header's shield is a second way to today's ⋯ Hand to Watchman: shown exactly when that item is.
    func testHeaderShieldFollowsTheMenuItem() throws {
        let snapshot = try demoSnapshot(now: now)
        let records: [(String, WatchmanSession?, Bool)] = [
            ("an older Mac, no record", nil, false),
            ("not armed", record(armed: false), true),
            ("armed", record(armed: true), false),
            ("armed without a goal", WatchmanSession(
                sessionID: 10, targetID: 430, armed: true, since: now, goal: nil, merging: .notSet), false),
            ("a reached goal", record(armed: false, reachedAt: now), true)
        ]
        for id: Int64 in [10, 15] {
            let actions = SessionActionsModel(session: try XCTUnwrap(snapshot.session(id)), snapshot: snapshot, inFlight: [], now: now)
            for (name, record, offered) in records {
                let model = model(record)
                let items = WorkchatModel.menu(actions: actions, targetID: 430, handsOver: model.canHandOver)
                XCTAssertEqual(items.contains(.handToWatchman), offered, name)
                XCTAssertEqual(WorkchatModel.showsShield(items), offered, "\(name): the header button follows the item")
            }
        }
        XCTAssertEqual(WorkchatMenuItem.handToWatchman.systemImage, WatchmanShield.symbol)
    }

    /// The hand-over button is on the ordinary session's screen when the tower offers it, and only then.
    func testTheShieldIsInTheOrdinarySessionsHeader() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        for offered in [true, false] {
            let host = HostedStack(NavigationStack {
                SessionScreenContent(
                    model: model(offered ? record(session: 12, armed: false) : nil, session: 12),
                    replica: root.env.workbenchReplica, store: root.env.store, requester: root.env.chatRequests)
            }, env: root.env, linking: root.linking)
            var labels: [String] = []
            try await host.settle {
                labels = HostedStack.accessibilityLabels(in: host.window)
                return labels.contains("Session actions") && labels.contains(WatchmanPhoneText.handToWatchman) == offered
            }
            host.close()
        }
    }

    func testThePanelsBar() {
        let bar = WatchmanTasksBarModel(progress(items: true))
        XCTAssertEqual(bar.parts.map(\.text), ["1 merged", "2 coding", "1 blocked"])
        XCTAssertEqual(bar.parts.map(\.tone), [.green, .purple, .waitingForYou])
        XCTAssertEqual(bar.rest, 0)
        XCTAssertEqual(bar.percent, "25%")
        XCTAssertEqual(bar.spoken, "1 of 4 tasks merged, 2 coding, 1 blocked")
        // The Mac's number: `WatchmanGoalProgress.percent`.
        XCTAssertEqual(WatchmanTasksBarModel(.init(met: 0, total: 1, merged: 1, tasks: 6)).percent, "17%")
        // Rounded towards the truth: some are merged, not all.
        XCTAssertEqual(WatchmanTasksBarModel(.init(met: 0, total: 1, merged: 1, tasks: 300)).percent, "1%")
        XCTAssertEqual(WatchmanTasksBarModel(.init(met: 0, total: 1, merged: 299, tasks: 300)).percent, "99%")
        XCTAssertEqual(WatchmanTasksBarModel(.init(met: 0, total: 1, merged: 0, tasks: 0)).percent, "0%")
    }

    /// A task sent back from review is in code again (the tower's stage), and the legend has only the mockup's words: it
    /// is one of the coding ones. Its rounds are on its own screen.
    func testATaskSentBackIsCoding() {
        let round = { (sentBack: Bool) in WatchmanProgress.Round(start: self.now, end: self.now, sentBack: sentBack) }
        let bar = WatchmanTasksBarModel(WatchmanProgress(met: 0, total: 1, merged: 0, tasks: 3, items: [
            .init(targetID: 1, title: "Guide", stage: .code),
            .init(targetID: 2, title: "Menu", stage: .review, rounds: [round(false)]),
            .init(targetID: 3, title: "Apply", stage: .code, rounds: [round(true), round(true), round(true)])
        ]))
        XCTAssertEqual(bar.parts.map(\.text), ["1 in review", "2 coding"])
        XCTAssertEqual(bar.parts.map(\.tone), [.blue, .purple])
    }

    /// The panel's legend (watchman-manager mockup): every task has a word, a planned one too.
    func testTheLegendNamesEachStage() {
        let bar = WatchmanTasksBarModel(WatchmanProgress(met: 0, total: 3, merged: 1, tasks: 4, items: [
            .init(targetID: 1, title: "Format", stage: .merged), .init(targetID: 2, title: "Menu", stage: .review),
            .init(targetID: 3, title: "Apply", stage: .code), .init(targetID: 4, title: "Guide", stage: .plan)
        ]))
        XCTAssertEqual(bar.parts.map(\.text), ["1 merged", "1 in review", "1 coding", "1 planned"])
        XCTAssertEqual(bar.rest, 0)
        // A blocked task has its word; merged wins over blocked, as on the rows.
        let blocked = WatchmanTasksBarModel(WatchmanProgress(met: 0, total: 3, merged: 1, tasks: 2, items: [
            .init(targetID: 1, title: "Format", stage: .merged, blocked: true),
            .init(targetID: 2, title: "Menu", stage: .code, blocked: true)
        ]))
        XCTAssertEqual(blocked.parts.map(\.text), ["1 merged", "1 blocked"])
        XCTAssertEqual(blocked.rest, 0)
    }

    /// The panel counts tasks: with none it says so, and a rewrite that holds the goal takes the line over a full bar.
    func testThePanelCountsTasks() {
        func panel(_ progress: WatchmanProgress?) -> WatchmanStatusPanel {
            let base = record(armed: true)
            return WatchmanStatusPanel(record: WatchmanSession(
                sessionID: 10, targetID: 430, armed: true, since: base.since, goal: base.goal, merging: .notSet, progress: progress),
                session: nil) {}
        }
        let some = panel(progress(items: true))
        XCTAssertEqual(some.line, .tasks("1 of 4 tasks"))
        XCTAssertEqual(some.spoken, "1 of 4 tasks merged, 2 coding, 1 blocked, Export settings")
        // The tower publishes a zero for a session without a goal too: the panel says nothing of its tasks.
        let goalless = WatchmanStatusPanel(record: WatchmanSession(
            sessionID: 10, targetID: 0, armed: true, since: nil, goal: nil, merging: .notSet,
            progress: .init(met: 0, total: 0, merged: 0, tasks: 0)), session: nil) {}
        XCTAssertNil(goalless.line)
        let none = panel(.init(met: 0, total: 3, merged: 0, tasks: 0))
        XCTAssertEqual(none.line, .noTasks("No tasks under the goal yet"))
        XCTAssertEqual(none.spoken, "No tasks under the goal yet, Export settings")
        let rewrite = [WatchmanProgress.Criterion(id: 3, uncheckable: true)]
        let held = panel(.init(met: 2, total: 3, merged: 4, tasks: 4, criteria: rewrite, heldByRewrite: true))
        XCTAssertEqual(held.line, .held("All tasks merged · 1 criterion needs a rewrite"))
        XCTAssertEqual(held.spoken, "All tasks merged · 1 criterion needs a rewrite, Export settings")
        XCTAssertEqual(
            panel(.init(met: 2, total: 3, merged: 3, tasks: 4, criteria: rewrite, heldByRewrite: true)).line, .tasks("3 of 4 tasks"))
        XCTAssertNil(panel(nil).line, "the tower published no progress")
    }

    /// Open asks are added to a working chip only; every other state the Mac resolved keeps its own words. A session the
    /// replica does not have has no chip.
    func testOpenAsksDoNotChangeTheChip() throws {
        for (kind, caption, tone, chip) in [
            ("working", "Working", "green", WatchmanStateChip(text: "Working · 2 asks open", tone: .purple)),
            ("failed", "Error: rate limit", "red", .init(text: "Error: rate limit", tone: .red)),
            ("ready_to_check", "Ready to check", "blue", .init(text: "Ready to check", tone: .blue)),
            ("waiting_on_ask", "Waiting", "orange", .init(text: "Waiting for you", tone: .waitingForYou))
        ] {
            let session = try session(["state_kind": kind, "state_caption": caption, "state_tone": tone, "open_asks": 2])
            XCTAssertEqual(WatchmanStateChip(session), chip, kind)
            XCTAssertTrue(WatchmanStatusPanel(record: record(armed: true), session: session) {}.spoken.contains(chip.text), kind)
        }
        XCTAssertFalse(WatchmanStatusPanel(record: record(armed: true), session: nil) {}.spoken.contains("Working"))
    }

    /// A session with no goal and no tasks has no line: under its chip stands Progress, and with no chip either there
    /// is nothing to draw or tap.
    func testAPanelWithNoLineKeepsProgressOrDrawsNothing() throws {
        func panel(_ session: TerminalSessionState?, progress: WatchmanProgress?) -> WatchmanStatusPanel {
            WatchmanStatusPanel(record: WatchmanSession(
                sessionID: 10, targetID: 0, armed: true, since: nil, goal: nil, merging: .notSet, progress: progress),
                session: session) {}
        }
        let session = try session(["state_kind": "working", "state_caption": "Working", "state_tone": "purple"])
        let none = WatchmanProgress(met: 0, total: 0, merged: 0, tasks: 0)

        let chipped = panel(session, progress: none)
        XCTAssertTrue(chipped.isDrawn)
        XCTAssertTrue(chipped.opensProgress)
        XCTAssertTrue(chipped.linkUnderChip)
        XCTAssertFalse(chipped.spoken.isEmpty)

        let bare = panel(nil, progress: none)
        XCTAssertFalse(bare.isDrawn)
        XCTAssertFalse(bare.opensProgress)

        let unpublished = panel(session, progress: nil)
        XCTAssertTrue(unpublished.isDrawn)
        XCTAssertFalse(unpublished.opensProgress)
        XCTAssertFalse(unpublished.linkUnderChip)
        XCTAssertFalse(panel(nil, progress: nil).isDrawn)

        let goal = WatchmanStatusPanel(record: record(armed: true), session: nil) {}
        XCTAssertTrue(goal.isDrawn)
        XCTAssertFalse(goal.linkUnderChip, "its line carries Progress")
    }

    /// A working session's chip keeps what the list row keeps beside the plain word: open asks, "not watched".
    func testAWorkingChipKeepsTheRowsWords() throws {
        for (kind, caption, asks, text) in [
            ("working", "Working", 0, "Working"), ("running", "Running", 0, "Working"),
            ("working", "Working · 2 asks open", 2, "Working · 2 asks open"),
            ("working", "Working · not watched", 0, "Working · not watched"),
            ("running", "Running · not watched · 1 ask open", 1, "Working · not watched · 1 ask open"),
            ("working", "Compacting", 0, "Compacting")
        ] {
            let session = try session(["state_kind": kind, "state_caption": caption, "open_asks": asks])
            XCTAssertEqual(WatchmanStateChip(session), .init(text: text, tone: .purple), caption)
        }
    }

    /// The row's words on the purple panel: a wait for the owner is a pill of its own, the rest plain words.
    func testARowsWaitingWordsAreDrawnApart() throws {
        let waiting = MetaItem(text: "Needs approval", tone: .waitingForYou, role: .session(isWaiting: true))
        let working = MetaItem(text: "running tests", tone: .green, role: .session(isWaiting: false))
        let folder = MetaItem(text: "site", tone: .secondary, role: .info)
        let words = WatchmanStateWords(state: [working, waiting], labels: [folder])
        XCTAssertEqual(words.waiting, "Needs approval")
        XCTAssertEqual(words.items.map(\.text), ["running tests", "site"])
        XCTAssertEqual(words.items.map(\.tone), [.primary, .secondary])
        XCTAssertNil(WatchmanStateWords(state: [working], labels: []).waiting)
    }

    func testThePanelsStateChip() throws {
        let snapshot = try demoSnapshot(now: now)
        let chip = { snapshot.session($0).map(WatchmanStateChip.init) }
        XCTAssertEqual(chip(10), .init(text: "Working · running tests", tone: .purple))
        XCTAssertEqual(chip(11), .init(text: "Waiting for you", tone: .waitingForYou))
        XCTAssertEqual(chip(12), .init(text: "Needs approval", tone: .waitingForYou))
        XCTAssertEqual(chip(16), .init(text: "Error: rate limit", tone: .red))
        XCTAssertEqual(chip(15), .init(text: "Stopped", tone: .gray))
    }

    // MARK: - Fixtures

    private func menu(_ snapshot: WorkbenchReplicaSnapshot) throws -> WorkbenchMenuModel {
        try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
    }

    private func sectionIDs(_ snapshot: WorkbenchReplicaSnapshot) throws -> [Int64] {
        let menu = try menu(snapshot)
        return (menu.sections.flatMap(\.rows) + menu.older).map(\.id)
    }

    /// The demo's sessions 10 and 12 under the umbrella 24 and its goal; 12 waits for the owner.
    private func underTheDemosGoal() throws -> [CloudRecord] {
        try [Int64(10), 12].map { id in
            var json: [String: Any] = [
                "session_id": id, "target_id": 440, "armed": true, "armed_session_id": 24, "umbrella_session_id": 24,
                "goal": ["target_id": 440, "text": "Settings as one file", "revision": 1, "criteria": [[String: Any]]()]
            ]
            if id == 12 { json["waits_for_owner"] = true }
            return try DemoSeed.record(kind: .watchmanSession, id: id, json: json, modifiedAt: Date())
        }
    }

    /// The row of the umbrella 10 over sessions made of `fields`.
    private func foldedRow(_ fields: [[String: Any]]) throws -> WatchmanListRow {
        WatchmanListRow(
            record(armed: true), session: try session([:]), now: now, asOf: nil,
            folded: try fields.map { SessionRowModel(try session($0), now: now) })
    }

    private func record(
        session: Int64 = 10, armed: Bool, umbrella: Int64 = 0, waits: Bool = false, reachedAt: Date? = nil
    ) -> WatchmanSession {
        WatchmanSession(
            sessionID: session, targetID: 430, armed: armed, since: armed ? now.addingTimeInterval(-385 * 60) : nil,
            umbrellaSessionID: umbrella, waitsForOwner: waits,
            goal: .init(targetID: 430, text: "Export settings", revision: 1, reachedAt: reachedAt, criteria: [
                .init(id: 1, text: "One file", verdict: .met),
                .init(id: 2, text: "Older files import", verdict: reachedAt == nil ? .notMet : .met),
                .init(id: 3, text: "The guide says so", verdict: reachedAt == nil ? .open : .met)
            ]),
            merging: .stored(.umbrella), progress: progress(items: false))
    }

    private func session(_ fields: [String: Any]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, DemoSeed.JSON.session(10, workbench: 1, fields))
    }

    private func progress(items: Bool) -> WatchmanProgress {
        let round = { (sentBack: Bool) in WatchmanProgress.Round(start: self.now, end: self.now, sentBack: sentBack) }
        return WatchmanProgress(met: 1, total: 3, merged: 1, tasks: 4, items: items ? [
            .init(targetID: 1, title: "Format", stage: .merged),
            .init(targetID: 2, title: "Apply", stage: .code, sessionID: 10, rounds: [round(true), round(true), round(true)]),
            .init(targetID: 3, title: "Guide", stage: .code, sessionID: 11),
            .init(targetID: 4, title: "Menu", stage: .plan, blocked: true)
        ] : [])
    }

    private func model(_ record: WatchmanSession?, session: Int64 = 10) -> WatchmanSessionViewModel {
        let model = WatchmanSessionViewModel(
            sessionID: record?.sessionID ?? session,
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
            now: { Date() },
            wait: { _ in try await sleepUntilCancelled() })
        model.receive(agent: .claudeCode)
        model.receive(record: record)
        return model
    }
}
