import XCTest
@testable import WatchtowerCore

final class SessionPanelSectionsTests: XCTestCase {
    private let now = Date()
    private typealias State = SessionSwitcherPresentation.State

    private func session(_ id: Int64) -> TerminalSession {
        let stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-60))
        return TerminalSession(
            id: id, projectID: 1, kind: .claude, title: "Session \(id)", titleSource: .auto, targetID: nil,
            folderPath: "/tmp/acme", agentSessionID: "uuid", createdAt: stamp, lastActiveAt: stamp
        )
    }

    private func status(_ id: Int64, _ state: State, finishedAt: String? = nil) -> SessionAgentStatus {
        SessionAgentStatus(sessionID: id, workbenchID: 1, workbenchName: "acme", title: "Session \(id)",
                           state: state, at: nil, finishedAt: finishedAt)
    }

    private func finished(_ id: Int64, at stamp: String = "2026-10-12T10:00:00.000Z") -> SessionAgentStatus {
        status(id, State(kind: .finished, live: false), finishedAt: stamp)
    }

    private func sections(
        _ ids: [Int64],
        saved: [Int64] = [],
        statuses: [SessionAgentStatus],
        live: Set<Int64> = [],
        expanded: Bool = false,
        sticky: SessionPanelSections.Sticky? = nil
    ) -> SessionPanelSections {
        SessionPanelSections.grouping(
            sessions: ids.map(session), savedOrder: saved,
            statuses: Dictionary(uniqueKeysWithValues: statuses.map { ($0.sessionID, $0) }),
            liveIDs: live, now: now, expanded: expanded, sticky: sticky
        )
    }

    func testFinishedWithoutAsksGoesToTheGroup() {
        let live = status(2, .live(.finished), finishedAt: "2026-10-12T10:00:00.000Z")
        let result = sections([1, 2, 3], saved: [1, 2, 3], statuses: [finished(1), live], live: [2], expanded: true)
        XCTAssertEqual(result.main.map(\.id), [3])
        XCTAssertEqual(result.finished.map(\.id), [2, 1], "live or not; a finish-time tie: newest id first")
        XCTAssertEqual(result.finishedCount, 2)
    }

    func testFinishedWithAnAskReadyAndStoppedStayInMain() {
        let withAsk = status(1, State(kind: .finished, live: false, openAsks: 1, oldestAskID: 5),
                             finishedAt: "2026-10-12T10:00:00.000Z")
        let waiting = status(2, State(kind: .waitingOnAsk, live: false, openAsks: 1, oldestAskID: 6))
        let stopped = status(3, .live(.stopped))
        let result = sections([1, 2, 3], saved: [1, 2, 3], statuses: [withAsk, waiting, stopped], live: [3],
                              expanded: true)
        XCTAssertEqual(result.main.map(\.id), [1, 2, 3])
        XCTAssertTrue(result.finished.isEmpty)
        XCTAssertEqual(result.finishedCount, 0)
        XCTAssertEqual(SessionPanelSections.panelSection(of: withAsk.state), .main)
    }

    func testGroupOrderedByFinishTimeNewestFirst() {
        let statuses = [
            finished(1, at: "2026-10-12T09:00:00.000Z"), finished(2, at: "2026-10-12T11:00:00.000Z"),
            finished(3, at: "2026-10-12T10:00:00.000Z"), finished(4, at: "2026-10-12T10:00:00.000Z")
        ]
        let result = sections([1, 2, 3, 4], saved: [1, 2, 3, 4], statuses: statuses, expanded: true)
        XCTAssertEqual(result.finished.map(\.id), [2, 4, 3, 1], "a tie falls back to the id, newest first")
    }

    func testFoldedGroupHasACountButNoRows() {
        let result = sections([1, 2, 3], saved: [1, 2, 3], statuses: [finished(1), finished(2)])
        XCTAssertFalse(result.expanded)
        XCTAssertTrue(result.finished.isEmpty)
        XCTAssertEqual(result.finishedCount, 2)
        XCTAssertNil(result.pinned)
        XCTAssertEqual(result.visibleOrder, [3])
    }

    func testStickyKeepsAJustFinishedOnScreenRowInMain() {
        let sticky = SessionPanelSections.Sticky(sessionID: 2, section: .main)
        let result = sections([1, 2, 3], saved: [1, 2, 3], statuses: [finished(2)], expanded: true, sticky: sticky)
        XCTAssertEqual(result.main.map(\.id), [1, 2, 3], "keeps its main-list slot")
        XCTAssertTrue(result.finished.isEmpty)
        XCTAssertEqual(result.finishedCount, 0)
        let unstuck = sections([1, 2, 3], saved: [1, 2, 3], statuses: [finished(2)], expanded: true)
        XCTAssertEqual(unstuck.main.map(\.id), [1, 3], "another session on screen: its real section")
    }

    func testStickyGroupRowIsPinnedUnderAFoldedHeader() {
        let sticky = SessionPanelSections.Sticky(sessionID: 1, section: .finished)
        let statuses = [finished(1), finished(2)]
        let folded = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, sticky: sticky)
        XCTAssertEqual(folded.pinned?.id, 1)
        XCTAssertNil(folded.pinned?.shortcut, "a pinned row gets no number")
        XCTAssertTrue(folded.finished.isEmpty)
        XCTAssertEqual(folded.finishedCount, 2)
        XCTAssertEqual(folded.visibleOrder, [3, 1])
        let open = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, expanded: true, sticky: sticky)
        XCTAssertNil(open.pinned, "an open group lists the row itself")
    }

    /// Owner brief #480 §1: a new prompt lifts `finished` and the session
    /// returns to its place in the main list, even while it is on screen
    /// with a sticky `.finished` section.
    func testSessionResumedFromTheGroupReturnsToMain() {
        let sticky = SessionPanelSections.Sticky(sessionID: 1, section: .finished)
        let statuses = [status(1, .live(.working)), finished(2)]
        for expanded in [false, true] {
            let result = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, live: [1],
                                  expanded: expanded, sticky: sticky)
            XCTAssertEqual(result.main.map(\.id), [1, 3], "back in its saved slot (expanded: \(expanded))")
            XCTAssertNil(result.pinned, "not pinned under the header (expanded: \(expanded))")
            XCTAssertEqual(result.finished.map(\.id), expanded ? [2] : [])
            XCTAssertEqual(result.finishedCount, 1, "only the really finished row counts (expanded: \(expanded))")
        }
    }

    func testShortcutsNumberMainFirstGroupOnlyWhenOpen() {
        let statuses = [finished(1, at: "2026-10-12T09:00:00.000Z"), finished(2, at: "2026-10-12T10:00:00.000Z")]
        let folded = sections([1, 2, 3, 4], saved: [1, 2, 3, 4], statuses: statuses)
        XCTAssertEqual(folded.main.map(\.shortcut), [1, 2])
        XCTAssertEqual(folded.shortcutOrder, [3, 4])
        let open = sections([1, 2, 3, 4], saved: [1, 2, 3, 4], statuses: statuses, expanded: true)
        XCTAssertEqual(open.main.map(\.shortcut), [1, 2], "folding never renumbers the main list")
        XCTAssertEqual(open.finished.map(\.shortcut), [3, 4])
        XCTAssertEqual(open.shortcutOrder, [3, 4, 2, 1])
        XCTAssertEqual(open.visibleOrder, [3, 4, 2, 1])
    }

    func testNeighbourIsNextThenPreviousThenNil() {
        XCTAssertEqual(SessionPanelSections.panelNeighbour(of: 2, in: [1, 2, 3]), 3)
        XCTAssertEqual(SessionPanelSections.panelNeighbour(of: 3, in: [1, 2, 3]), 2)
        XCTAssertNil(SessionPanelSections.panelNeighbour(of: 1, in: [1]))
        XCTAssertNil(SessionPanelSections.panelNeighbour(of: 9, in: [1, 2]), "not listed")
    }

    func testMainKeepsTheSavedDragOrder() {
        let result = sections([1, 2, 3, 4, 5], saved: [3, 5, 1, 4], statuses: [finished(5)], expanded: true)
        XCTAssertEqual(result.main.map(\.id), [2, 3, 1, 4], "never placed on top, then the saved order")
        XCTAssertEqual(result.finished.map(\.id), [5])
    }

    /// The switcher and ⌘K list every group row even while the panel's
    /// group is folded; their shortcuts still follow the fold.
    func testSearchRowsListEveryGroupRowEvenFolded() {
        let statuses = [finished(1, at: "2026-10-12T09:00:00.000Z"), finished(2, at: "2026-10-12T10:00:00.000Z")]
        let folded = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses)
        XCTAssertEqual(folded.searchRows.map(\.id), [3, 2, 1], "main, then the group newest first")
        XCTAssertEqual(folded.searchRows.map(\.shortcut), [1, nil, nil], "a folded group's rows get no number")
        let open = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, expanded: true)
        XCTAssertEqual(open.searchRows.map(\.shortcut), [1, 2, 3])
    }

    /// #561's scroll covers the group: the header has its own scroll id,
    /// listed between the main rows and the group's.
    func testScrollIDsListTheHeaderBetweenMainAndGroup() {
        let header = SessionPanelSections.groupHeaderScrollID
        let statuses = [finished(1), finished(2)]
        let open = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, expanded: true)
        XCTAssertEqual(open.panelScrollIDs, [3, header, 2, 1])
        let pinned = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses,
                              sticky: .init(sessionID: 1, section: .finished))
        XCTAssertEqual(pinned.panelScrollIDs, [3, header, 1])
        let none = sections([1, 2], saved: [1, 2], statuses: [])
        XCTAssertEqual(none.panelScrollIDs, [1, 2], "no group, no header")
    }

    /// A row under the header (open group or pinned) scrolls the header in
    /// first; a main row, alone; nothing for no target.
    func testScrollPathBringsTheHeaderInForAGroupRow() {
        let header = SessionPanelSections.groupHeaderScrollID
        let statuses = [finished(1), finished(2)]
        let pinned = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses,
                              sticky: .init(sessionID: 1, section: .finished))
        XCTAssertEqual(pinned.panelScrollPath(to: 1), [header, 1])
        XCTAssertEqual(pinned.panelScrollPath(to: 3), [3])
        XCTAssertEqual(pinned.panelScrollPath(to: nil), [])
        let open = sections([1, 2, 3], saved: [1, 2, 3], statuses: statuses, expanded: true)
        XCTAssertEqual(open.panelScrollPath(to: 2), [header, 2])
    }

    /// A finished session launched before the states are read again keeps
    /// its stored section: a launch alone is not a resume (#480).
    func testLaunchBeforeTheStatesAreReadMovesNoRow() {
        let result = sections([1, 2], saved: [1, 2], statuses: [finished(1)], live: [1], expanded: true)
        XCTAssertEqual(result.main.map(\.id), [2])
        XCTAssertEqual(result.finished.map(\.id), [1])
        let statuses = [Int64(1): finished(1)]
        XCTAssertEqual(SessionPanelSections.panelSection(of: 1, liveIDs: [1], statuses: statuses), .finished)
        XCTAssertEqual(SessionPanelSections.panelSection(of: 2, liveIDs: [2], statuses: statuses), .main,
                       "no state read yet: a running row")
    }

    // MARK: - A goal's sessions under its umbrella

    /// A workbench with a goal of Watchman's: 1 shows its view (target 70), 2 and 3 work on it under 1, 4 is the
    /// owner's own. Saved order 4, 1, 2, 3.
    private func goal(
        statuses: [SessionAgentStatus] = [],
        umbrellas: [Int64: Int64] = [2: 1, 3: 1],
        goals: [Int64: Int64] = [1: 70, 2: 70, 3: 70],
        waiting: Set<Int64> = [],
        openGoals: Set<Int64> = [],
        expanded: Bool = false,
        onScreen: SessionPanelSections.Sticky? = nil,
        ids: [Int64] = [1, 2, 3, 4],
        parents: [Int64: Int64] = [2: 1, 3: 1],
        saved: [Int64] = [4, 1, 2, 3]
    ) -> SessionPanelSections {
        SessionPanelSections.grouping(
            sessions: ids.map { id in
                var row = session(id)
                row.parentSessionID = parents[id]
                return row
            },
            savedOrder: saved, statuses: Dictionary(uniqueKeysWithValues: statuses.map { ($0.sessionID, $0) }),
            liveIDs: [], now: now, expanded: expanded, sticky: onScreen,
            umbrellas: umbrellas, goals: goals, waiting: waiting, openGoals: openGoals
        )
    }

    private func main(_ id: Int64) -> SessionPanelSections.Sticky { .init(sessionID: id, section: .main) }

    func testAGoalsOtherSessionsFoldUnderTheUmbrella() throws {
        let folded = goal()
        XCTAssertEqual(folded.main.map(\.id), [4, 1])
        let fold = try XCTUnwrap(folded.folds[1])
        XCTAssertEqual(folded.folds.count, 1)
        XCTAssertEqual([fold.umbrella, fold.goalTarget], [1, 70])
        XCTAssertEqual(fold.rows.map(\.id), [2, 3])
        XCTAssertEqual(fold.rows.map(\.depth), [1, 1])
        XCTAssertFalse(fold.expanded)
        XCTAssertTrue(fold.shown.isEmpty)

        let open = try XCTUnwrap(goal(openGoals: [70]).folds[1])
        XCTAssertTrue(open.expanded)
        XCTAssertEqual(open.shown, open.rows)
        XCTAssertEqual(goal(openGoals: [71]).folds[1]?.expanded, false, "another goal's choice")
    }

    /// The goal's sessions are flat under the umbrella: a session of a session, and one that is nobody's sub-session.
    func testEverySessionOfTheGoalIsOneStepIn() {
        let result = goal(umbrellas: [2: 1, 3: 1, 4: 1], goals: [1: 70, 2: 70, 3: 70, 4: 70], openGoals: [70],
                          parents: [2: 1, 3: 2])
        XCTAssertEqual(result.main.map(\.id), [1])
        XCTAssertEqual(result.folds[1]?.rows.map(\.id), [4, 2, 3])
        XCTAssertEqual(result.folds[1]?.rows.map(\.depth), [1, 1, 1])
    }

    func testTheFoldCountsItsSessionsThatWait() {
        XCTAssertEqual(goal().folds[1]?.waiting, 0)
        for openGoals: Set<Int64> in [[], [70]] {
            XCTAssertEqual(goal(waiting: [1, 3, 4], openGoals: openGoals).folds[1]?.waiting, 1, "the fold's own rows only")
            XCTAssertEqual(goal(waiting: [2, 3], openGoals: openGoals).folds[1]?.waiting, 2)
        }
    }

    func testTheSessionOnScreenStaysUnderAClosedFold() {
        let shown = goal(onScreen: main(3))
        XCTAssertEqual(shown.folds[1]?.shown.map(\.id), [3])
        XCTAssertEqual(shown.folds[1]?.expanded, false, "the remembered fold does not change")
        XCTAssertEqual(shown.visibleOrder, [4, 1, 3])
        XCTAssertEqual(shown.panelScrollIDs, [4, 1, 3])
        XCTAssertEqual(shown.panelScrollPath(to: 3), [1, 3], "its umbrella comes into view with it")
        XCTAssertEqual(shown.panelScrollPath(to: 1), [1])
        XCTAssertEqual(goal(onScreen: main(2)).folds[1]?.shown.map(\.id), [2])
        for other: Int64 in [1, 4] { XCTAssertEqual(goal(onScreen: main(other)).folds[1]?.shown, [], "\(other) on screen") }
    }

    func testFoldedRowsAreNumberedOnlyWhileTheFoldIsOpen() {
        let closed = goal(onScreen: main(3), saved: [1, 2, 3, 4])
        XCTAssertEqual(closed.shortcutOrder, [1, 4])
        XCTAssertEqual(closed.main.map(\.shortcut), [1, 2])
        XCTAssertEqual(closed.folds[1]?.rows.map(\.shortcut), [nil, nil], "the shown one gets no number")
        XCTAssertEqual(closed.searchRows.map(\.id), [1, 2, 3, 4], "the switcher and Go to… list every session")
        XCTAssertEqual(closed.searchRows.map(\.shortcut), [1, nil, nil, 2])

        let open = goal(openGoals: [70], saved: [1, 2, 3, 4])
        XCTAssertEqual(open.shortcutOrder, [1, 2, 3, 4], "top to bottom, as the panel shows them")
        XCTAssertEqual(open.visibleOrder, [1, 2, 3, 4])
        XCTAssertEqual(open.panelScrollIDs, [1, 2, 3, 4])
        XCTAssertEqual(open.searchRows.map(\.shortcut), [1, 2, 3, 4])
        XCTAssertEqual(open.folds[1]?.shown.map(\.shortcut), [2, 3])
    }

    func testNoUmbrellasGivesTodaysSections() {
        let statuses = [finished(3)]
        for expanded in [false, true] {
            let result = goal(statuses: statuses, umbrellas: [:], goals: [:], waiting: [2], openGoals: [70],
                              expanded: expanded)
            XCTAssertTrue(result.folds.isEmpty)
            XCTAssertEqual(result.main.map(\.id), [4, 1, 2, 3], "nested, the finished one too")
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 1, 1])
            XCTAssertEqual(result.main.map(\.shortcut), [1, 2, 3, 4])
            XCTAssertEqual(result.searchRows, result.main)
            XCTAssertEqual(result.visibleOrder, result.shortcutOrder)
            XCTAssertEqual(result.panelScrollIDs, [4, 1, 2, 3])
        }
    }

    /// The agent's state is read before the arming drops the finished session: its row goes to the finished group at
    /// once, whether its parent is the umbrella, a folded session or none.
    func testFinishedSessionGoesToTheFinishedGroupNotTheFold() {
        for parents: [Int64: Int64] in [[2: 1, 3: 1], [2: 1, 3: 2], [2: 1]] {
            for umbrellas: [Int64: Int64] in [[2: 1, 3: 1], [2: 1]] {
                let result = goal(statuses: [finished(3)], umbrellas: umbrellas, expanded: true, parents: parents)
                XCTAssertEqual(result.main.map(\.id), [4, 1], "\(parents) \(umbrellas)")
                XCTAssertEqual(result.folds[1]?.rows.map(\.id), [2])
                XCTAssertEqual(result.finished.map(\.id), [3])
                XCTAssertEqual(result.finishedCount, 1)
            }
        }
    }

    /// The goal's last other session ends: no fold any more, and none of the finished ones jumps back under the umbrella.
    /// Without an umbrella (taken back) they stand under their parent, as today.
    func testFinishedSessionsStayInTheGroupWhileTheGoalHasAnUmbrella() {
        let ended = [finished(2), finished(3)]
        for openGoals: Set<Int64> in [[], [70]] {
            let last = goal(statuses: ended, umbrellas: [:], goals: [1: 70], openGoals: openGoals, expanded: true)
            XCTAssertTrue(last.folds.isEmpty)
            XCTAssertEqual(last.main.map(\.id), [4, 1])
            XCTAssertEqual(last.finished.map(\.id), [3, 2])
        }
        let takenBack = goal(statuses: ended, umbrellas: [:], goals: [:], expanded: true)
        XCTAssertEqual(takenBack.main.map(\.id), [4, 1, 2, 3])
        XCTAssertEqual(takenBack.finishedCount, 0)
        let umbrellaEnded = goal(statuses: ended + [finished(1)], umbrellas: [:], goals: [:], expanded: true)
        XCTAssertEqual(umbrellaEnded.main.map(\.id), [4])
        XCTAssertEqual(Set(umbrellaEnded.finished.map(\.id)), [1, 2, 3])
    }

    /// 5 is a sub-session of the folded 2 and has no goal: it stands under 2's umbrella, not at its own place.
    func testAChildOfAFoldedSessionStandsUnderTheUmbrella() {
        for openGoals: Set<Int64> in [[], [70]] {
            let result = goal(openGoals: openGoals, ids: [1, 2, 3, 4, 5, 6], parents: [2: 1, 3: 1, 5: 2, 6: 5], saved: [5, 6, 4, 1, 2, 3])
            XCTAssertEqual(result.main.map(\.id), [4, 1, 5, 6], "\(openGoals)")
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 1, 2])
            XCTAssertEqual(result.visibleOrder, openGoals.isEmpty ? [4, 1, 5, 6] : [4, 1, 2, 3, 5, 6])
            XCTAssertEqual(result.main[2].session.parentSessionID, 2, "its real parent is not rewritten")
        }
    }

    /// 2 finished in the fold and 5 still works under it: 5 stays under the umbrella, before and after the arming is read
    /// again, with a fold (3 works) and without one.
    func testAWorkingChildOfASessionThatFinishedInTheFoldStaysUnderTheUmbrella() {
        for umbrellas: [Int64: Int64] in [[2: 1, 3: 1], [3: 1], [:]] {
            let result = goal(statuses: [finished(2)], umbrellas: umbrellas, goals: [1: 70, 3: 70], expanded: true,
                              ids: [1, 2, 4, 5] + (umbrellas.isEmpty ? [] : [3]), parents: [2: 1, 3: 1, 5: 2], saved: [5, 4, 1, 2, 3])
            XCTAssertEqual(result.main.map(\.id), [4, 1, 5], "\(umbrellas)")
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 1])
            XCTAssertEqual(result.finished.map(\.id), [2])
        }
    }

    /// The same with 5 the umbrella of a goal inside the first one: its fold goes with it.
    func testANestedGoalOfASessionThatFinishedInTheFoldStaysUnderTheUmbrella() {
        let result = goal(
            statuses: [finished(2)], umbrellas: [3: 1, 6: 5], goals: [1: 70, 3: 70, 5: 80, 6: 80], openGoals: [80],
            ids: [1, 2, 3, 4, 5, 6], parents: [2: 1, 3: 1, 5: 2, 6: 5], saved: [5, 6, 4, 1, 2, 3])
        XCTAssertEqual(result.main.map(\.id), [4, 1, 5])
        XCTAssertEqual(result.main.map(\.depth), [0, 0, 1])
        XCTAssertEqual(result.folds[5]?.rows.map(\.depth), [2])
        XCTAssertEqual(result.visibleOrder, [4, 1, 5, 6])
    }

    /// 6 works under 5, which finished under 2. 2 finished under the umbrella, or still works in its fold.
    func testFinishedSessionsInARowLeadUpToTheUmbrella() {
        for (ended, umbrellas) in [([2, 5], [3: 1]), ([5], [2: 1, 3: 1])] as [([Int64], [Int64: Int64])] {
            let result = goal(statuses: ended.map { finished($0) }, umbrellas: umbrellas, expanded: true,
                              ids: [1, 2, 3, 4, 5, 6], parents: [2: 1, 3: 1, 5: 2, 6: 5], saved: [6, 5, 4, 1, 2, 3])
            XCTAssertEqual(result.main.map(\.id), [4, 1, 6], "\(ended)")
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 1])
            XCTAssertEqual(Set(result.finished.map(\.id)), Set(ended))
        }
    }

    /// As today: a working child of a finished session stands at the top when no umbrella is above it, a loop included.
    func testAChildOfAFinishedSessionWithNoUmbrellaStandsAtTheTop() {
        for parents: [Int64: Int64] in [[3: 1, 5: 2], [3: 1, 5: 2, 2: 6, 6: 2]] {
            let result = goal(statuses: [finished(2), finished(6)], umbrellas: [3: 1], ids: [1, 2, 3, 4, 5, 6],
                              parents: parents, saved: [5, 4, 1, 2, 3, 6])
            XCTAssertEqual(result.main.map(\.id), [5, 4, 1])
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 0])
        }
    }

    /// 5 is a sub-session of the folded 2 and the umbrella of a goal inside the first one, with 6 under it.
    func testANestedGoalOfAFoldedSessionGoesWithItsFold() {
        for openGoals: Set<Int64> in [[], [70], [80], [70, 80]] {
            let result = goal(
                umbrellas: [2: 1, 3: 1, 6: 5], goals: [1: 70, 2: 70, 3: 70, 5: 80, 6: 80], openGoals: openGoals,
                ids: [1, 2, 3, 4, 5, 6], parents: [2: 1, 3: 1, 5: 2, 6: 5], saved: [5, 6, 4, 1, 2, 3])
            XCTAssertEqual(result.main.map(\.id), [4, 1, 5], "\(openGoals)")
            XCTAssertEqual(result.main.map(\.depth), [0, 0, 1])
            XCTAssertEqual(result.folds[5]?.rows.map(\.depth), [2])
            XCTAssertEqual(result.visibleOrder,
                           [4, 1] + (openGoals.contains(70) ? [2, 3] : []) + [5] + (openGoals.contains(80) ? [6] : []))
        }
    }

    /// The umbrella was handed over itself and is a sub-session of one it folds: every row once.
    func testAnUmbrellaUnderItsOwnFoldedSessionIsListedOnce() {
        let result = goal(openGoals: [70], parents: [1: 2, 3: 1])
        XCTAssertEqual(result.visibleOrder, [4, 1, 2, 3])
        XCTAssertEqual(result.main.map(\.depth), [0, 0])
    }

    /// The fold is flat: a sub-session dragged over its parent stays there.
    func testAFoldKeepsTheSavedOrder() {
        let result = goal(openGoals: [70], parents: [2: 1, 3: 2], saved: [4, 1, 3, 2])
        XCTAssertEqual(result.folds[1]?.rows.map(\.id), [3, 2])
    }

    /// The fold counts the umbrella's sessions, its row does not count them again; any other parent still does.
    func testOnlyAnUmbrellaWithAFoldLeavesItsSubSessionsUncounted() {
        XCTAssertEqual(goal().main.map(\.countsSubSessions), [true, false])
        XCTAssertEqual(goal(openGoals: [70]).folds[1]?.rows.map(\.countsSubSessions), [true, true])
        XCTAssertEqual(goal(umbrellas: [:], goals: [1: 70]).main.map(\.countsSubSessions), [true, true, true, true])
    }

    /// It finished in front of the owner: still on the panel, in the fold or under the umbrella.
    func testASessionThatFinishesOnScreenStaysOnThePanel() {
        for umbrellas: [Int64: Int64] in [[2: 1, 3: 1], [2: 1]] {
            let result = goal(statuses: [finished(3)], umbrellas: umbrellas, onScreen: main(3))
            XCTAssertEqual(result.visibleOrder, [4, 1, 3], "\(umbrellas)")
            XCTAssertEqual(result.finishedCount, 0)
        }
        let back = goal(statuses: [finished(3)], onScreen: .init(sessionID: 3, section: .finished))
        XCTAssertEqual(back.pinned?.id, 3, "opened from the finished group")
    }

    /// An umbrella without a row in the main list (deleted with Undo, finished) folds nobody.
    func testASessionWhoseUmbrellaIsNotListedKeepsItsOwnRow() {
        let deleted = goal(ids: [2, 3, 4])
        XCTAssertTrue(deleted.folds.isEmpty)
        XCTAssertEqual(deleted.main.map(\.id), [4, 2, 3])
        let ended = goal(statuses: [finished(1)])
        XCTAssertTrue(ended.folds.isEmpty)
        XCTAssertEqual(ended.main.map(\.id), [4, 2, 3])
        let loop = goal(umbrellas: [1: 2, 2: 1])
        XCTAssertEqual(Set(loop.searchRows.map(\.id)), [1, 2, 3, 4], "never lost")
        XCTAssertEqual(loop.searchRows.count, 4)
    }

    /// 2 has a goal of its own inside the first one, with 3 under it: each goal has its fold.
    func testAGoalInsideAGoalHasItsOwnFold() {
        let result = goal(umbrellas: [3: 2, 4: 1], goals: [1: 70, 4: 70, 2: 80, 3: 80], openGoals: [80], saved: [1, 4, 2, 3])
        XCTAssertEqual(result.main.map(\.id), [1, 2])
        XCTAssertEqual(result.main.map(\.depth), [0, 1])
        XCTAssertEqual(result.folds[1]?.expanded, false)
        XCTAssertEqual(result.folds[2]?.goalTarget, 80)
        XCTAssertEqual(result.folds[2]?.rows.map(\.depth), [2])
        XCTAssertEqual(result.visibleOrder, [1, 2, 3])
        XCTAssertEqual(result.searchRows.map(\.id), [1, 4, 2, 3])
    }

    /// The panel's list, one element for each line: the fold's line has an id no session has.
    func testThePanelsLinesTopToBottom() {
        let result = goal(onScreen: main(3), saved: [1, 2, 3, 4])
        XCTAssertEqual(result.mainLines.map(\.id).count, 4)
        XCTAssertEqual(result.mainLines.map(\.id).filter { $0 > 0 }, [1, 3, 4])
        XCTAssertEqual(result.mainLines.map(\.id)[1], GoalFold.lineID(goalTarget: 70))
        XCTAssertLessThan(GoalFold.lineID(goalTarget: 1), SessionPanelSections.groupHeaderScrollID)
        XCTAssertEqual(goal(umbrellas: [:]).mainLines.map(\.id), [4, 1, 2, 3])
    }
}
