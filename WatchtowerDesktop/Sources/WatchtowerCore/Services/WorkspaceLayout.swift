import Foundation

/// One pane of a project workspace: a terminal session, a session's report
/// (the Session view), the Board, or the code editor with its file tabs
/// (POC). A saved pane that is gone (`documents`, spec 2026-10-03 Part 8;
/// the project console, #3058) or that this build does not know decodes to
/// the Board (`init(from:)`).
package enum WorkspacePane: Codable, Hashable, Sendable {
    case session(Int64)
    /// The Session view of a `claude` session (spec
    /// 2026-10-03-workbench-session-report Part 7). It follows the session
    /// put on screen (`show`, `reveal`, `replace`, `openBeside`).
    case sessionReport(Int64)
    case board
    case files
    /// The workbench's agent analytics: time, cost and hints (#298).
    case analytics
    /// The diff reviewer of a session's changes (board #328).
    case changes(Int64)
    /// The Workchat of a session: its dialog as a chat, the session's second
    /// mode beside the terminal (#711). The raw name predates Workchat;
    /// persisted, so kept.
    case sessionChat(Int64)
    /// The Watchman view of a session Watchman has, with its goal: it takes
    /// the place of the terminal and the Workchat until Take back (spec
    /// 2026-12-09-watchman-mode §4, `WorkspaceLayout.reconcile`).
    case sessionWatchman(Int64)

    /// The persisted names, as the synthesized coding wrote them
    /// (`{"board":{}}`, `{"session":{"_0":3}}`); saved layouts depend on them.
    private enum CodingKeys: String, CodingKey {
        case session, sessionReport, board, files, analytics, changes, sessionChat, sessionWatchman
    }

    private enum IDKeys: String, CodingKey {
        case id = "_0"
    }

    /// Reads the single key as the synthesized coding did. A pane this build
    /// does not know — the removed project console (`{"console":{}}`, #3058)
    /// among them — is the Board, so the rest of a saved layout survives.
    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        guard let key = c.allKeys.first else {
            self = .board
            return
        }
        guard c.allKeys.count == 1 else {
            throw DecodingError.dataCorruptedError(forKey: key, in: c, debugDescription: "a pane names one case")
        }
        let id = { try c.nestedContainer(keyedBy: IDKeys.self, forKey: key).decode(Int64.self, forKey: .id) }
        switch key {
        case .session: self = try .session(id())
        case .sessionReport: self = try .sessionReport(id())
        case .board: self = .board
        case .files: self = .files
        case .analytics: self = .analytics
        case .changes: self = try .changes(id())
        case .sessionChat: self = try .sessionChat(id())
        case .sessionWatchman: self = try .sessionWatchman(id())
        }
    }
}

extension WorkspacePane {
    /// A session's Workchat (#711).
    package var isWorkchat: Bool {
        if case .sessionChat = self { true } else { false }
    }
}

/// What kind of view a pane shows: a session's terminal, report, Changes
/// or Workchat, the Board, the Files or the Analytics — what the title
/// row's tabs and the session strip's toggles show and hide.
package enum WorkspaceView: CaseIterable, Sendable {
    case terminal
    /// A session's report (the Session view).
    case report
    case board
    /// The code editor's file tabs (POC).
    case files
    /// The workbench's agent analytics (#298), project-wide like the Board.
    case analytics
    /// A session's changes under review (board #328).
    case changes
    /// A session's Workchat (#711); the raw name predates it.
    case chat
    /// A session's Watchman view.
    case watchman

    /// What `pane` shows.
    package init(_ pane: WorkspacePane) {
        switch pane {
        case .session: self = .terminal
        case .sessionReport: self = .report
        case .board: self = .board
        case .files: self = .files
        case .analytics: self = .analytics
        case .changes: self = .changes
        case .sessionChat: self = .chat
        case .sessionWatchman: self = .watchman
        }
    }

    package func matches(_ pane: WorkspacePane) -> Bool {
        Self(pane) == self
    }
}

/// Which panes a project page shows, persisted per project under
/// `WorkspaceLayout.key(workbenchID:)`. Pure value type: the view owns the
/// storage, this owns the rules.
package struct WorkspaceLayout: Codable, Equatable, Sendable {
    package static let dividerRange: ClosedRange<Double> = 0.2...0.8

    package var primary: WorkspacePane
    /// nil = single pane.
    package var secondary: WorkspacePane?
    /// Non-nil = that pane alone; the split is remembered underneath.
    package var expanded: WorkspacePane?
    package var dividerFraction: Double
    /// The sessions last shown in Workchat (#711); every other session opens
    /// in its terminal. Absent from a layout saved before Workchat.
    package var workchatSessions: Set<Int64> = []
    /// The sessions Watchman has with a goal, as the last `reconcile` gave
    /// them: each opens only in its Watchman view. Never saved — the
    /// database says who has a session.
    package private(set) var watchmanSessions: Set<Int64> = []
    /// Sessions whose goal Watchman reached, as the last `reconcile` gave
    /// them: a Watchman view already on screen stays there (the report is
    /// in its chat), though the session is the owner's again. Never saved.
    package private(set) var reachedSessions: Set<Int64> = []
    /// What each session Watchman has showed before its Watchman view took
    /// its place: the slots that held its terminal or Workchat. Take back
    /// puts exactly those back (a split of both modes included); saved, so a
    /// restart in between keeps them. Absent from a layout saved before it.
    package private(set) var handedPanes: [Int64: HandedPanes] = [:]

    /// A session's terminal or Workchat panes in each slot, as the hand-over
    /// found them; nil: the slot held something else.
    package struct HandedPanes: Codable, Equatable, Sendable {
        var primary: WorkspacePane?
        var secondary: WorkspacePane?
        var expanded: WorkspacePane?
    }

    private enum CodingKeys: String, CodingKey {
        case primary, secondary, expanded, dividerFraction, workchatSessions, handedPanes
    }

    package static let `default` = Self(primary: .board, secondary: nil, expanded: nil, dividerFraction: 0.5)

    package var isSplit: Bool { secondary != nil }

    /// The panes in the two slots, whatever is expanded.
    package var slots: [WorkspacePane] { [primary] + (secondary.map { [$0] } ?? []) }

    package var visiblePanes: [WorkspacePane] {
        if let expanded { return [expanded] }
        return [primary] + (secondary.map { [$0] } ?? [])
    }

    package mutating func split(with pane: WorkspacePane) {
        let pane = offered(pane)
        guard pane != primary else { return }
        secondary = pane
        expanded = nil
    }

    /// Keeps the primary pane, or `pane` when it is the secondary; clears
    /// the split and any expansion.
    package mutating func unsplit(keeping pane: WorkspacePane? = nil) {
        if let pane, pane == secondary { primary = pane }
        secondary = nil
        expanded = nil
    }

    /// Only a split has something to expand; a single pane is a no-op.
    package mutating func toggleExpand(_ pane: WorkspacePane) {
        guard isSplit else { return }
        if expanded == pane {
            expanded = nil
        } else if pane == primary || pane == secondary {
            expanded = pane
        }
    }

    /// Panel click: an expansion is dropped first; then a pane already in a
    /// slot stays as is, otherwise it replaces the primary (single) or the
    /// secondary (split) — in a split a session never replaces the Session
    /// view: it takes the other slot, and the Session view follows it. Both
    /// slots never hold the same pane.
    package mutating func show(_ pane: WorkspacePane) {
        let pane = offered(pane)
        expanded = nil
        defer { follow(pane) }
        if pane == primary || pane == secondary { return }
        if isSplit {
            if Self.sessionID(of: pane) != nil, case .sessionReport? = secondary {
                primary = pane
            } else {
                secondary = pane
            }
        } else {
            primary = pane
        }
    }

    /// A pane's own picker: `slot` shows `pane` instead. A pane already in
    /// the other slot swaps places with it; an expansion follows its slot.
    /// Returns false when `slot` is in neither slot (nothing changes).
    @discardableResult
    package mutating func replace(_ slot: WorkspacePane, with pane: WorkspacePane) -> Bool {
        let pane = offered(pane)
        guard slot != pane else { return primary == slot || secondary == slot }
        let wasExpanded = expanded == slot
        if primary == slot {
            if secondary == pane { secondary = slot }
            primary = pane
        } else if secondary == slot {
            if primary == pane { primary = slot }
            secondary = pane
        } else {
            return false
        }
        if wasExpanded { expanded = pane }
        follow(pane)
        return true
    }

    /// A split pane's close button: the other pane stays, alone. A single
    /// pane cannot be removed.
    package mutating func remove(_ pane: WorkspacePane) {
        guard isSplit else { return }
        if secondary == pane {
            unsplit()
        } else if primary == pane, let next = secondary {
            primary = next
            unsplit()
        }
    }

    /// The Terminal toggle and Work on it: puts `pane` on screen without
    /// hiding `kept` (the pane the owner acted from). Visible already → nothing moves; a split
    /// replaces the other pane; a single pane switches to it.
    package mutating func reveal(_ pane: WorkspacePane, keeping kept: WorkspacePane) {
        let pane = offered(pane)
        defer { follow(pane) }
        if visiblePanes.contains(pane) { return }
        if pane == primary || pane == secondary {
            expanded = nil
        } else if isSplit {
            expanded = nil
            replace(primary == kept ? secondary ?? primary : primary, with: pane)
        } else {
            primary = pane
        }
    }

    /// ⌘↵ in the go-to palette: `pane` on screen beside `kept`. A single
    /// pane splits with it second; a split replaces the pane that is not
    /// `kept` (`reveal`); on screen already → nothing moves.
    package mutating func openBeside(_ pane: WorkspacePane, keeping kept: WorkspacePane) {
        defer { follow(pane) }
        if isSplit {
            reveal(pane, keeping: kept)
        } else {
            split(with: pane)
        }
    }

    /// Whether that kind of pane is on screen, under a split's drawer or not
    /// (the title row lights `WorkbenchesViewModel.uncoveredPanes`).
    package func isShowing(_ view: WorkspaceView) -> Bool {
        visiblePanes.contains(where: view.matches)
    }

    /// The header's Board / Files button: puts `pane` on screen without
    /// hiding a terminal — a split keeps its session and swaps the other
    /// pane; a single pane switches to it (`reveal`).
    package mutating func showWorkbenchView(_ pane: WorkspacePane) {
        let session = [primary, secondary].compactMap(\.self).first { Self.sessionID(of: $0) != nil }
        reveal(pane, keeping: session ?? primary)
    }

    /// A header view button turned off: in a split on screen, the pane it
    /// names closes and the other stays alone. One pane on screen (single
    /// or expanded) is never removed.
    package mutating func hide(_ view: WorkspaceView) {
        guard visiblePanes.count == 2, let pane = visiblePanes.first(where: view.matches) else { return }
        remove(pane)
    }

    /// The last open file closed (#2731 §4.1): Files leaves the page with
    /// its tab. A split keeps the other pane; a lone Files pane gives its
    /// place to `fallback`; an expansion on Files goes.
    package mutating func closeFiles(fallback: WorkspacePane) {
        if expanded == .files { expanded = nil }
        if isSplit {
            remove(.files)
        } else if primary == .files {
            primary = fallback
        }
    }

    /// The Session tab turned off: in a split with exactly one pane that is
    /// not a session's, that pane stays alone (an expansion goes with the
    /// split). Otherwise nothing moves, so the page never empties.
    package mutating func hideSessionViews() {
        let slots = [primary, secondary].compactMap(\.self)
        let sessionPanes = slots.filter { Self.sessionID(ofAny: $0) != nil }
        guard isSplit, sessionPanes.count == 1 else { return }
        remove(sessionPanes[0])
    }

    package mutating func setDividerFraction(_ fraction: Double) {
        dividerFraction = min(max(fraction, Self.dividerRange.lowerBound), Self.dividerRange.upperBound)
    }

    /// The sessions in either slot, primary first.
    package var sessionIDs: [Int64] {
        [primary, secondary].compactMap { pane in
            if case let .session(id)? = pane { return id }
            return nil
        }
    }

    // MARK: - Terminal or Workchat (#711)

    /// The sessions in either slot, in their terminal, their Workchat or
    /// their Watchman view, primary first.
    package var shownSessionIDs: [Int64] {
        [primary, secondary].compactMap { $0.flatMap(Self.sessionID(of:)) }
    }

    /// Whether session `id` is on screen, in its terminal, its Workchat or
    /// its Watchman view: they count alike for its asks and the owner's presence.
    package func showsSession(_ id: Int64) -> Bool {
        visiblePanes.contains { Self.sessionID(of: $0) == id }
    }

    /// Whether another view of `pane`'s session — its terminal, Workchat or
    /// Watchman view — is on screen. A session pane leaving the screen then
    /// keeps the session's room for an ask drawer: the other one holds it
    /// now (a swap, or an expansion).
    package func showsOtherMode(of pane: WorkspacePane) -> Bool {
        guard let id = Self.sessionID(of: pane) else { return false }
        return visiblePanes.contains { $0 != pane && Self.sessionID(of: $0) == id }
    }

    /// Whether `toggleMode` changes what is on screen: not while both modes
    /// sit side by side in a split, unless one of them is expanded, and not
    /// while Watchman has the session.
    package func togglesVisibly(sessionID id: Int64) -> Bool {
        guard !isWithWatchman(id) else { return false }
        let slots = [primary, secondary].compactMap(\.self)
        guard slots.contains(.session(id)), slots.contains(.sessionChat(id)) else { return true }
        return expanded == .session(id) || expanded == .sessionChat(id)
    }

    /// Every session the layout names: one in a slot, or one whose
    /// Workchat mode it remembers. A session gone from the list leaves all.
    package var referencedSessionIDs: Set<Int64> {
        Set(shownSessionIDs).union(workchatSessions)
    }

    /// The session of a terminal, Workchat or Watchman pane; nil for any other pane.
    package static func sessionID(of pane: WorkspacePane) -> Int64? {
        switch pane {
        case let .session(id), let .sessionChat(id), let .sessionWatchman(id): id
        default: nil
        }
    }

    /// The session of any session-family pane — terminal, Workchat, Watchman
    /// view, report or changes; nil for the Board, Files and Analytics.
    package static func sessionID(ofAny pane: WorkspacePane) -> Int64? {
        switch pane {
        case let .session(id), let .sessionChat(id), let .sessionWatchman(id), let .sessionReport(id), let .changes(id): id
        case .board, .files, .analytics: nil
        }
    }

    /// Records the mode session `id` opens in next: Workchat (`workchat`)
    /// or its terminal. A new session records the terminal: a fresh agent
    /// may stop at a trust or login prompt only the terminal shows. While
    /// Watchman has the session nothing is recorded: Take back returns to
    /// the mode it had before.
    package mutating func setMode(_ workchat: Bool, sessionID id: Int64) {
        guard !isWithWatchman(id) else { return }
        if workchat { workchatSessions.insert(id) } else { workchatSessions.remove(id) }
    }

    /// The pane session `id` opens in: its Watchman view while Watchman has
    /// it, its Workchat when it was last shown there, else its terminal.
    package func pane(forSession id: Int64) -> WorkspacePane {
        if watchmanSessions.contains(id) { return .sessionWatchman(id) }
        return workchatSessions.contains(id) ? .sessionChat(id) : .session(id)
    }

    /// ⌃` and the header's twin switch: the slot holding session `id`
    /// shows its other mode instead — same session, same slot — and that
    /// mode is recorded. With both modes side by side in a split nothing
    /// moves; an expansion moves to the other mode. Neither on screen:
    /// only the mode flips. While Watchman has the session nothing changes.
    package mutating func toggleMode(sessionID id: Int64) {
        guard !isWithWatchman(id) else { return }
        // A reached goal's Watchman view kept on screen gives way to the
        // session's remembered mode.
        let kept = WorkspacePane.sessionWatchman(id)
        if primary == kept || secondary == kept {
            replace(kept, with: pane(forSession: id))
            return
        }
        let terminal = WorkspacePane.session(id)
        let chat = WorkspacePane.sessionChat(id)
        let toChat = !workchatSessions.contains(id)
        let slots = [primary, secondary].compactMap(\.self)
        let from: WorkspacePane, to: WorkspacePane
        if slots.contains(terminal), slots.contains(chat) {
            setMode(toChat, sessionID: id)
            if let shown = expanded, shown == terminal || shown == chat { expanded = shown == terminal ? chat : terminal }
            return
        } else if slots.contains(chat) {
            (from, to) = (chat, terminal)
        } else if slots.contains(terminal) {
            (from, to) = (terminal, chat)
        } else {
            setMode(toChat, sessionID: id)
            return
        }
        replace(from, with: to)
        setMode(to == chat, sessionID: id)
    }

    // MARK: - Watchman (spec 2026-12-09-watchman-mode §4)

    /// Whether session `id` shows only its Watchman view. A saved Watchman
    /// pane counts before the first `reconcile` says who has the session.
    package func isWithWatchman(_ id: Int64) -> Bool {
        if watchmanSessions.contains(id) { return true }
        return !reachedSessions.contains(id) && (primary == .sessionWatchman(id) || secondary == .sessionWatchman(id))
    }

    /// What goes on screen for `pane`: the Watchman view in place of the
    /// terminal or Workchat of a session Watchman has.
    package func offered(_ pane: WorkspacePane) -> WorkspacePane {
        guard let id = Self.sessionID(of: pane), watchmanSessions.contains(id) else { return pane }
        return .sessionWatchman(id)
    }

    /// `sessions` is what Watchman has now: a terminal or Workchat of one of
    /// them becomes its Watchman view, and a Watchman view of any other
    /// session goes back to the mode that session was last shown in. Slots
    /// and an expansion stay; a split whose two panes became one closes.
    /// A Watchman view of a session in `reached` stays as it is. `moved`: sessions still Watchman's whose goal's view
    /// another session shows now, each with that one; an open view goes on showing its goal (`followed`).
    package mutating func reconcile(
        watchmanSessions sessions: Set<Int64>,
        reached: Set<Int64> = [],
        moved: [Int64: Int64] = [:]
    ) {
        for id in sessions.union(moved.keys) {
            let own = { (pane: WorkspacePane?) in pane == .session(id) || pane == .sessionChat(id) ? pane : nil }
            let found = HandedPanes(primary: own(primary), secondary: own(secondary), expanded: own(expanded))
            if found != HandedPanes() { handedPanes[id] = found }
        }
        if !moved.isEmpty { followGoals(moved) }
        for id in Set(handedPanes.keys).subtracting(sessions) {
            // Reached: the view stays with its report and opens anew in the remembered mode (D12).
            if !reached.contains(id) { giveBack(id) }
            handedPanes[id] = nil
        }
        watchmanSessions = sessions
        reachedSessions = reached.subtracting(sessions)
        primary = settled(primary)
        secondary = secondary.map(settled)
        expanded = expanded.map(settled)
        if secondary == primary { unsplit() }
    }

    /// `pane`, or the goal's Watchman view at its new session when `pane` stands for the view of one in `moved`: that
    /// session had no other pane, so its terminal or Workchat still saved in the slot stands for it too.
    package static func followed(_ pane: WorkspacePane, _ moved: [Int64: Int64]) -> WorkspacePane {
        sessionID(of: pane).flatMap { moved[$0] }.map(WorkspacePane.sessionWatchman) ?? pane
    }

    /// Each view on screen follows its goal, all at once: two goals may trade sessions. The sessions they leave open
    /// next in the mode the hand-over found; with both modes on screen then, in the remembered one.
    private mutating func followGoals(_ moved: [Int64: Int64]) {
        primary = Self.followed(primary, moved)
        secondary = secondary.map { Self.followed($0, moved) }
        expanded = expanded.map { Self.followed($0, moved) }
        for id in moved.keys {
            guard let found = handedPanes.removeValue(forKey: id) else { continue }
            let modes = Set([found.primary, found.secondary].compactMap(\.self))
            guard modes.count == 1, let mode = modes.first else { continue }
            if mode.isWorkchat { workchatSessions.insert(id) } else { workchatSessions.remove(id) }
        }
    }

    /// Take back: the slots the hand-over found go back as they were — both
    /// modes side by side again when they were — wherever the Watchman view
    /// still is.
    private mutating func giveBack(_ id: Int64) {
        guard let saved = handedPanes[id] else { return }
        let view = WorkspacePane.sessionWatchman(id)
        if let first = saved.primary, let second = saved.secondary, primary == view, secondary == nil {
            (primary, secondary, expanded) = (first, second, saved.expanded)
            return
        }
        let fallback = saved.primary ?? saved.secondary ?? saved.expanded ?? pane(forSession: id)
        let wasExpanded = expanded == view
        var back: WorkspacePane?
        if primary == view { primary = saved.primary ?? fallback; back = primary }
        if secondary == view { secondary = saved.secondary ?? fallback; back = back ?? secondary }
        guard wasExpanded else { return }
        // The expansion names a pane in a slot: the saved one when it came back into one, else the pane that
        // replaced the Watchman view.
        let slots = [primary, secondary].compactMap(\.self)
        expanded = saved.expanded.flatMap { slots.contains($0) ? $0 : nil } ?? back
    }

    private func settled(_ pane: WorkspacePane) -> WorkspacePane {
        if case let .sessionWatchman(id) = pane {
            return reachedSessions.contains(id) ? pane : self.pane(forSession: id)
        }
        return offered(pane)
    }

    /// The Session view tracks the selected session: once `pane`, a
    /// session's terminal or Workchat, is put on screen, a Session view in
    /// either slot shows its report.
    private mutating func follow(_ pane: WorkspacePane) {
        guard let id = Self.sessionID(of: pane) else { return }
        let report = WorkspacePane.sessionReport(id)
        if case .sessionReport = primary { primary = report }
        if case .sessionReport? = secondary { secondary = report }
        if case .sessionReport? = expanded { expanded = report }
        if secondary == primary { unsplit() }
    }

    /// A deleted session never stays in the layout; a Session view on its
    /// report stays, with no session to show until another one is picked.
    /// Its Changes, Workchat and Watchman panes go with it — its round has no session
    /// to review — and so does its remembered mode.
    package mutating func forgetSession(_ id: Int64, fallback: WorkspacePane) {
        workchatSessions.remove(id)
        handedPanes[id] = nil
        for gone in [WorkspacePane.changes(id), .sessionWatchman(id), .sessionChat(id), .session(id)] {
            if expanded == gone { expanded = nil }
            if secondary == gone { secondary = nil }
            if primary == gone {
                if let next = secondary {
                    primary = next
                    secondary = nil
                } else {
                    primary = fallback
                }
            }
        }
    }

    /// The `projects.` prefix predates the Workbench rename; persisted, so kept (spec 2026-10-02 A1).
    package static func key(workbenchID: Int64) -> String { "projects.layout.\(workbenchID)" }

    /// Bad or missing data → `.default`; the divider is clamped to its range,
    /// a secondary equal to the primary and an expansion naming neither slot
    /// are dropped.
    package static func decode(_ data: Data?) -> Self {
        guard let data, var layout = try? JSONDecoder().decode(Self.self, from: data) else { return .default }
        if layout.secondary == layout.primary { layout.secondary = nil }
        if let expanded = layout.expanded, !layout.isSplit || (expanded != layout.primary && expanded != layout.secondary) {
            layout.expanded = nil
        }
        layout.setDividerFraction(layout.dividerFraction)
        return layout
    }
}

extension WorkspaceLayout {
    /// `workchatSessions` is optional: a layout saved before Workchat has none.
    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        primary = try c.decode(WorkspacePane.self, forKey: .primary)
        secondary = try c.decodeIfPresent(WorkspacePane.self, forKey: .secondary)
        expanded = try c.decodeIfPresent(WorkspacePane.self, forKey: .expanded)
        dividerFraction = try c.decode(Double.self, forKey: .dividerFraction)
        workchatSessions = try c.decodeIfPresent(Set<Int64>.self, forKey: .workchatSessions) ?? []
        handedPanes = try c.decodeIfPresent([Int64: HandedPanes].self, forKey: .handedPanes) ?? [:]
    }
}
