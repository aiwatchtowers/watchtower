import Foundation

/// The workbench sessions panel split into the main list and the "▸ N
/// finished" group (board #480, spec 2026-10-12-sessions-panel-design §3):
/// a session that finished with no open ask folds into the group, live or
/// not; every other row stays in the main list in the saved drag order.
/// Pure, so the panel, the switcher, ⌘1…⌘9 and ⌘K read one split.
package struct SessionPanelSections: Equatable, Sendable {
    package enum SessionSection: Equatable, Sendable { case main, finished }

    /// The on-screen session's section, kept while it stays on screen so a
    /// row never jumps under the owner's eyes (§3.3).
    package struct Sticky: Equatable, Sendable {
        package let sessionID: Int64
        package let section: SessionSection

        package init(sessionID: Int64, section: SessionSection) {
            self.sessionID = sessionID
            self.section = section
        }
    }

    /// The main list, in the saved drag order.
    package let main: [SessionSwitcherPresentation.Row]
    /// The group's rows, most recently finished first; empty while folded.
    package let finished: [SessionSwitcherPresentation.Row]
    /// The group's size, folded or not — the header's "N finished".
    package let finishedCount: Int
    /// Folded, with the on-screen session in the group: that one row shows
    /// under the header without changing the remembered fold.
    package let pinned: SessionSwitcherPresentation.Row?
    /// Whether the group is open (the remembered fold).
    package let expanded: Bool
    /// Every group row, folded or not (numbered only while open): the
    /// session switcher and ⌘K list them all — they are search surfaces.
    package let groupRows: [SessionSwitcherPresentation.Row]
    /// Watchman's goals with more than one live session, by the id of the
    /// session that shows the goal's view: that row is in `main`, the goal's
    /// other sessions are in the fold under it and not in `main`.
    package let folds: [Int64: GoalFold]

    /// The group header's scroll id in the panel's list (a session id is a
    /// rowid, never negative), so the selection scroll (#561) can bring the
    /// header into view with the group row under it.
    package static let groupHeaderScrollID: Int64 = -1

    /// The switcher's and ⌘K's order: the main list with every folded row
    /// under its umbrella, then every group row.
    package var searchRows: [SessionSwitcherPresentation.Row] {
        mainRows(folds.mapValues(\.rows)) + groupRows
    }

    /// ⌘1…⌘9 follow this: the main ids, a goal's folded ones under its
    /// umbrella only while that fold is open, then the group's only while
    /// open (the pinned row and the one shown under a closed fold get no
    /// number).
    package var shortcutOrder: [Int64] {
        mainRows(folds.filter(\.value.expanded).mapValues(\.rows)).map(\.id) + finished.map(\.id)
    }

    /// Every session row the panel shows, top to bottom: main with the rows
    /// its folds show, then the open group or the pinned row — the ↑ ↓
    /// cursor's order and the ids the panel's selection scroll
    /// (`PanelSelectionScrollPolicy`, #561) finds listed. The group header and a fold's line are not session rows; the
    /// panel lists the header under `finishedCount > 0`.
    package var visibleOrder: [Int64] {
        mainRows(folds.mapValues(\.shown)).map(\.id) + finished.map(\.id) + (pinned.map { [$0.id] } ?? [])
    }

    /// The panel list's scroll ids top to bottom: the main rows with the
    /// ones their folds show, the group header (while the group has rows),
    /// then the open group or the pinned row.
    package var panelScrollIDs: [Int64] {
        let header = finishedCount > 0 ? [Self.groupHeaderScrollID] : []
        return mainRows(folds.mapValues(\.shown)).map(\.id) + header + finished.map(\.id) + (pinned.map { [$0.id] } ?? [])
    }

    /// What the panel scrolls to, in turn, to show `id` (a
    /// `PanelSelectionScrollPolicy` target): a row under the group header
    /// (open group or pinned) brings the header in first, so the row is
    /// never shown cut off from its group; a row of a goal's fold brings its
    /// umbrella in the same way; any other id alone.
    package func panelScrollPath(to id: Int64?) -> [Int64] {
        guard let id else { return [] }
        if let fold = folds.values.first(where: { $0.shown.contains { $0.id == id } }) { return [fold.umbrella, id] }
        let underHeader = finished.contains { $0.id == id } || pinned?.id == id
        return underHeader ? [Self.groupHeaderScrollID, id] : [id]
    }

    /// One line of the panel's main list.
    package enum MainLine: Identifiable, Equatable, Sendable {
        case session(SessionSwitcherPresentation.Row)
        /// The line that folds a goal's other sessions, under its umbrella.
        case fold(GoalFold)
        case folded(SessionSwitcherPresentation.Row, in: GoalFold)

        package var id: Int64 {
            switch self {
            case let .session(row), let .folded(row, _): row.id
            case let .fold(fold): GoalFold.lineID(goalTarget: fold.goalTarget)
            }
        }
    }

    /// The main list as the panel draws it, top to bottom.
    package var mainLines: [MainLine] {
        main.flatMap { row -> [MainLine] in
            guard let fold = folds[row.id] else { return [.session(row)] }
            return [.session(row), .fold(fold)] + fold.shown.map { .folded($0, in: fold) }
        }
    }

    /// The main list with `under` (rows by umbrella) each after its umbrella.
    private func mainRows(_ under: [Int64: [SessionSwitcherPresentation.Row]]) -> [SessionSwitcherPresentation.Row] {
        main.flatMap { [$0] + (under[$0.id] ?? []) }
    }

    /// The split of a workbench's `sessions` (pending deletes already
    /// dropped). `savedOrder` is the panel's saved drag order; `sticky` the
    /// on-screen session's kept section, if any; `places` labels the agent
    /// rows (`Row.place`, #565). Only rows that are really
    /// finished fold, so `finishedCount` counts finished sessions only.
    /// `umbrellas` names, for each session another one shows the Watchman
    /// view for, that one; `goals` the goal's target of each; `waiting` who
    /// waits for the owner; `openGoals` the goals whose fold is open. With
    /// no `umbrellas` nothing of this plays a part.
    package static func grouping(
        sessions: [TerminalSession],
        savedOrder: [Int64],
        statuses: [Int64: SessionAgentStatus],
        liveIDs: Set<Int64>,
        now: Date,
        expanded: Bool,
        sticky: Sticky?,
        places: [Int64: SessionPlacePresentation.PlaceLabel] = [:],
        umbrellas: [Int64: Int64] = [:],
        goals: [Int64: Int64] = [:],
        waiting: Set<Int64> = [],
        openGoals: Set<Int64> = []
    ) -> Self {
        let ordered = TerminalSessionOrder.apply(sessions, saved: savedOrder)
        var mainSessions: [TerminalSession] = []
        var groupSessions: [TerminalSession] = []
        for session in ordered {
            let section = panelSection(of: session.id, liveIDs: liveIDs, statuses: statuses)
            if heldInGroup(session.id, section: section, sticky: sticky) { groupSessions.append(session) } else { mainSessions.append(session) }
        }
        let folded = goalSessions(mainSessions, umbrellas: umbrellas, goals: goals)
        let foldedIDs = Set(folded.values.joined().map(\.id))
        mainSessions.removeAll { foldedIDs.contains($0.id) }
        // A finished sub-session of a main-list parent stays under it (spec
        // 2026-11-18 §6.5), drawn finished, never folded away from its
        // parent. Under an umbrella it goes to the group: the goal's sessions
        // at work are folded there, a finished one must not stand out.
        var mainIDs = Set(mainSessions.map(\.id)).subtracting(folded.keys)
        while let index = groupSessions.firstIndex(where: { $0.parentSessionID.map(mainIDs.contains) ?? false }) {
            let child = groupSessions.remove(at: index)
            mainSessions.append(child)
            mainIDs.insert(child.id)
        }
        groupSessions.sort { finishedFirst($0, $1, statuses: statuses) }
        // Sub-sessions under their parent within each list; a child of a
        // folded parent stays at the top of the main list.
        let nestedMain = SessionNestingPresentation.nest(mainSessions)
        let nestedGroup = SessionNestingPresentation.nest(groupSessions)
        let isOpen = { (umbrella: Int64) in goals[umbrella].map(openGoals.contains) ?? false }
        let numbered = nestedMain.flatMap { [$0.row.id] + (isOpen($0.row.id) ? folded[$0.row.id] ?? [] : []).map(\.id) }
            + (expanded ? nestedGroup.map(\.row.id) : [])
        func rows(_ nested: [(row: TerminalSession, depth: Int)]) -> [SessionSwitcherPresentation.Row] {
            var rows = SessionSwitcherPresentation.rows(
                nested.map(\.row), liveIDs: liveIDs, statuses: statuses, now: now, shortcutOrder: numbered, places: places
            )
            for index in rows.indices { rows[index].depth = nested[index].depth }
            return rows
        }
        var folds: [Int64: GoalFold] = [:]
        for (umbrella, depth) in nestedMain.map({ ($0.row.id, $0.depth) }) {
            guard let sessions = folded[umbrella], let goal = goals[umbrella] else { continue }
            let under = rows(sessions.map { ($0, depth + 1) })
            folds[umbrella] = GoalFold(
                umbrella: umbrella, goalTarget: goal, rows: under,
                shown: isOpen(umbrella) ? under : under.filter { $0.id == sticky?.sessionID },
                waiting: under.count { waiting.contains($0.id) }, expanded: isOpen(umbrella)
            )
        }
        let groupRows = rows(nestedGroup)
        let pinned = expanded ? nil : groupRows.first { $0.id == sticky?.sessionID }
        return Self(
            main: rows(nestedMain), finished: expanded ? groupRows : [], finishedCount: groupRows.count,
            pinned: pinned, expanded: expanded, groupRows: groupRows, folds: folds
        )
    }

    /// The sessions of `main` another listed one shows the Watchman view for,
    /// by that one, each goal's in the order nesting gives them. One whose
    /// umbrella is not in `main` (deleted with Undo, just finished) is in
    /// none: it keeps a row of its own.
    private static func goalSessions(
        _ main: [TerminalSession], umbrellas: [Int64: Int64], goals: [Int64: Int64]
    ) -> [Int64: [TerminalSession]] {
        guard !umbrellas.isEmpty else { return [:] }
        let heads = Set(main.map(\.id).filter { umbrellas[$0] == nil && goals[$0] != nil })
        let under = Dictionary(grouping: main.filter { umbrellas[$0.id].map(heads.contains) ?? false }) { umbrellas[$0.id] ?? 0 }
        return under.mapValues { SessionNestingPresentation.nest($0).map(\.row) }
    }

    /// Whether a row folds into the group. Its real section decides, except
    /// that the on-screen session which finished in front of the owner keeps
    /// its main-list slot (sticky `.main`). A session resumed from the group
    /// (a new prompt, no longer finished) always returns to the main list:
    /// the sticky section never holds a row that is not finished (owner
    /// brief #480 §1).
    private static func heldInGroup(_ id: Int64, section: SessionSection, sticky: Sticky?) -> Bool {
        guard section == .finished else { return false }
        return !(sticky?.sessionID == id && sticky?.section == .main)
    }

    /// A row's real section: finished with no open ask → the group;
    /// everything else (a finished session with an open ask included) waits
    /// for the owner in the main list.
    package static func panelSection(of state: SessionSwitcherPresentation.State) -> SessionSection {
        state.kind == .finished && state.openAsks == 0 ? .finished : .main
    }

    /// A session's section by its last read state: the process starting or
    /// exiting before the states are read again moves no row (a finished
    /// session opened from the group stays there until its agent takes a
    /// new prompt). With no state read yet, the liveness decides.
    package static func panelSection(
        of id: Int64, liveIDs: Set<Int64>, statuses: [Int64: SessionAgentStatus]
    ) -> SessionSection {
        panelSection(of: statuses[id]?.state ?? SessionSwitcherPresentation.state(of: id, liveIDs: liveIDs, statuses: statuses))
    }

    /// Where the panel cursor goes after `id` leaves `visible`: the next
    /// row, else the previous one, else nil (also nil when `id` is not
    /// listed).
    package static func panelNeighbour(of id: Int64, in visible: [Int64]) -> Int64? {
        guard let index = visible.firstIndex(of: id) else { return nil }
        if index + 1 < visible.count { return visible[index + 1] }
        return index > 0 ? visible[index - 1] : nil
    }

    /// The group's order: `finished_at` newest first (Go writes one UTC
    /// format, so the strings sort as times), then the id newest first.
    private static func finishedFirst(
        _ lhs: TerminalSession, _ rhs: TerminalSession, statuses: [Int64: SessionAgentStatus]
    ) -> Bool {
        let left = statuses[lhs.id]?.finishedAt ?? ""
        let right = statuses[rhs.id]?.finishedAt ?? ""
        return left != right ? left > right : lhs.id > rhs.id
    }
}
