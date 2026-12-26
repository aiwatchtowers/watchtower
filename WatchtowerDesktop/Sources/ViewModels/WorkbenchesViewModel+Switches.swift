import Foundation
import WatchtowerCore

/// Ordering of the owner's session switches in a workbench (board #187).
extension WorkbenchesViewModel {
    /// Records that the owner just asked for something else on screen in
    /// `projectID` — a session switch, or a layout change of its own (a view
    /// button, a pane's picker, Split) — and returns its ticket. A switch
    /// takes it at its entry point, before its first await: switches finish
    /// out of order (a list load, the `touch` write behind another writer, a
    /// Start fresh waiting for its old process), and only the one asked for
    /// last may still focus its session, move the layout or report an error
    /// — else an earlier, slower click lands after a later one and puts its
    /// session back on screen (board #187). nil = standalone: its selection
    /// is set at once (`showStandalone`), nothing to order.
    /// The ticket also snapshots the start notice (`noticeSerialAtTicket`)
    /// for a start that takes it.
    @discardableResult
    func beginSwitch(projectID: Int64?) -> Int {
        let ticket = takeTicket()
        if let projectID { latestSwitch[projectID] = ticket }
        return ticket
    }

    /// A background start's ticket (automation, Ask Claude in the
    /// background, a background Work on it), taken at its entry point as a
    /// switch's is: it orders the start and snapshots the start notice. It
    /// is not a switch, so it never moves the layout or reports an error.
    func beginBackgroundStart() -> Int {
        takeTicket()
    }

    /// A start whose ticket was replaced after its first await (`startTarget`
    /// re-tickets for the target's own workbench) keeps the notice snapshot
    /// of the ticket it took first.
    func carryNoticeSnapshot(from old: Int?, to new: Int) {
        guard let old, let serial = noticeSerialAtTicket[old] else { return }
        noticeSerialAtTicket[new] = serial
    }

    private func takeTicket() -> Int {
        switchSerial += 1
        noticeSerialAtTicket[switchSerial] = startNoticeSerial
        // Tickets that never started a session (switches, layout changes)
        // are forgotten once far behind.
        if noticeSerialAtTicket.count > 2 * Self.ticketSnapshotsKept {
            noticeSerialAtTicket = noticeSerialAtTicket.filter { $0.key > switchSerial - Self.ticketSnapshotsKept }
        }
        return switchSerial
    }

    /// How many recent tickets keep their notice snapshot.
    static let ticketSnapshotsKept = 256

    /// Whether no later switch was asked for in `projectID` since `ticket`.
    func isLatestSwitch(_ ticket: Int, projectID: Int64?) -> Bool {
        projectID.map { latestSwitch[$0] == ticket } ?? true
    }

    /// Records a new session start of `projectID` and returns its ticket:
    /// its switch ticket (`beginSwitch`, taken at the start's entry point),
    /// or a fresh one for a background start, which has none. Starts finish
    /// out of order like switches do, so of a workbench's starts the one that
    /// began last (the highest ticket) is the latest, whichever records first.
    /// A layout change or a session switch does not count: it is not a start.
    /// The start also remembers what `startNotice` showed when its ticket
    /// was taken (`noticeSerialAtTicket`, now for a start without one): as
    /// the latest it replaces or clears only those lines (`setStartNotice`).
    func beginStart(projectID: Int64?, ticket: Int?) -> Int {
        let start = ticket ?? takeTicket()
        let shownAtTicket = noticeSerialAtTicket.removeValue(forKey: start) ?? startNoticeSerial
        guard let projectID else { return start }
        var begun = startsBegun[projectID] ?? [:]
        begun[start] = shownAtTicket
        // Only the highest tickets can still be the latest: an older one
        // matters only if every later start is withdrawn.
        if begun.count > Self.startsKept {
            for old in begun.keys.sorted().dropLast(Self.startsKept) { begun[old] = nil }
        }
        startsBegun[projectID] = begun
        return start
    }

    /// How many of a workbench's starts `beginStart` remembers.
    static let startsKept = 16

    /// A start refused before it did anything (no CLI, Go's refusal): it no
    /// longer counts, so the start that was latest before it is the latest
    /// again (v1: within `startsKept`; a finish that start already made as
    /// a superseded one is not replayed).
    func withdrawStart(_ start: Int, projectID: Int64?) {
        guard let projectID else { return }
        startsBegun[projectID]?[start] = nil
    }

    /// Whether `start` is the latest start of `projectID` still counted.
    func isLatestStart(_ start: Int, projectID: Int64) -> Bool {
        startsBegun[projectID]?.keys.max() == start
    }

    /// A start's lines on `startNotice` (#1190), joined as `StartFolder.joined`
    /// joins them. The latest start of the workbench replaces or clears only
    /// the lines that were shown when it began: lines added after that (by
    /// starts it superseded) stay, its own new lines follow them, and with
    /// nothing to say it removes only the lines shown at its begin.
    /// `appending` adds its lines to what is shown instead. A start that a
    /// later one superseded never erases or replaces what is shown: each of
    /// its lines not already shown (an exact line, not a part of one) is
    /// added after it; with nothing to say it changes nothing. Background
    /// starts follow the same rule.
    func setStartNotice(_ lines: String?..., projectID: Int64, start: Int, appending: Bool = false) {
        let new = lines.compactMap { $0 }.filter { !$0.isEmpty }
        var shown = shownStartLines(projectID: projectID)
        if !appending, isLatestStart(start, projectID: projectID) {
            let began = startsBegun[projectID]?[start] ?? 0
            shown = shown.filter { $0.serial > began && $0.start != start }
        } else if new.allSatisfy({ line in shown.contains { $0.text == line } }) {
            return
        }
        for line in new where !shown.contains(where: { $0.text == line }) {
            startNoticeSerial += 1
            shown.append(StartNoticeLine(text: line, serial: startNoticeSerial, start: start))
        }
        startNoticeLines[projectID] = shown
        startNotice[projectID] = shown.isEmpty ? nil : shown.map(\.text).joined(separator: " ")
    }

    /// Remembers the sentences (`HookNotice`) a Go start put into its notice,
    /// so the row's next launch here can replace them (`showLaunchNotice`).
    func noteHookSentence(of notice: String?, row id: Int64, agent: AgentKind, projectID: Int64) {
        guard agent.row?.perSessionLaunch == true else { return }
        let said = notice.map { HookNotice.sentences(in: $0, agent: agent.displayName) } ?? []
        launchNoticeLines[id] = said.isEmpty ? nil : LaunchNoticeLine(projectID: projectID, sentences: said)
    }

    /// What the last launch of `row` said (`AgentLaunchArgs.notice`), on
    /// `startNotice`: of the sentences the row's launch before it left there,
    /// those it does not say again go, and its own are shown once each. The
    /// rest of a line, other starts' lines, and a sentence another session of
    /// the same workbench still says, stay.
    func showLaunchNotice(_ notice: String?, of row: TerminalSession) {
        guard let projectID = row.projectID, let agent = row.kind.agent else { return }
        let old = launchNoticeLines[row.id]?.sentences ?? []
        var new = notice.map { HookNotice.sentences(in: $0, agent: agent.displayName) } ?? []
        let other = new.reduce(notice ?? "") { HookNotice.removing($1, from: $0) }
        if !other.isEmpty { new.append(other) }
        launchNoticeLines[row.id] = new.isEmpty ? nil : LaunchNoticeLine(projectID: projectID, sentences: new)
        let said = launchNoticeLines.values.filter { $0.projectID == projectID }.flatMap(\.sentences)
        let gone = old.filter { !said.contains($0) }
        if !gone.isEmpty {
            let kept = shownStartLines(projectID: projectID).compactMap { line -> StartNoticeLine? in
                let text = gone.filter(line.text.contains).reduce(line.text) { HookNotice.removing($1, from: $0) }
                return text.isEmpty ? nil : StartNoticeLine(text: text, serial: line.serial, start: line.start)
            }
            startNoticeLines[projectID] = kept
            startNotice[projectID] = kept.isEmpty ? nil : kept.map(\.text).joined(separator: " ")
        }
        for sentence in new where !shownStartLines(projectID: projectID).contains(where: { $0.text.contains(sentence) }) {
            setStartNotice(sentence, projectID: projectID, start: 0, appending: true)
        }
    }

    /// The lines of the shown start notice: as last written by
    /// `setStartNotice`, or the whole notice as one line, older than any
    /// start, once something else changed it (the panel's dismiss clears it).
    private func shownStartLines(projectID: Int64) -> [StartNoticeLine] {
        let shown = startNotice[projectID]
        if let lines = startNoticeLines[projectID],
           (lines.isEmpty ? nil : lines.map(\.text).joined(separator: " ")) == shown {
            return lines
        }
        return shown.map { [StartNoticeLine(text: $0, serial: 0, start: 0)] } ?? []
    }

    /// A new switch starts clean: the page's last error goes — unless a later
    /// switch is already under way, whose error it may be.
    func clearSwitchError(projectID: Int64?, ticket: Int) {
        if isLatestSwitch(ticket, projectID: projectID) { sessionActionErrors[projectID] = nil }
    }

    /// A switch's failure: on the page while it is the latest switch; a
    /// superseded one's is only logged, so it neither covers the latest
    /// switch's own error nor shows beside a session that is fine.
    func reportSwitchError(_ message: String, projectID: Int64?, ticket: Int) {
        guard isLatestSwitch(ticket, projectID: projectID) else {
            NSLog("WorkbenchesViewModel: superseded session switch failed: %@", message)
            return
        }
        sessionActionErrors[projectID] = message
    }

    /// Start fresh's launch is over. A run takes the row's hooks as it
    /// starts (`TerminalCenter.freshStartHooks`), so hooks still there mean
    /// that nothing started, whatever refused it: the row gets its replaced
    /// conversation and unsent prompt back. The undo itself leaves a row
    /// that was launched since (`launch_gen`), and the hooks of a later
    /// Start fresh are its own to take.
    func undoUnstartedFresh(_ row: TerminalSession, launchGen: Int64, ticket: Int) async {
        guard let hooks = terminalCenter?.freshStartHooks[row.id], hooks.launchGen == launchGen else { return }
        terminalCenter?.freshStartHooks[row.id] = nil
        do {
            try await hooks.undo()
        } catch {
            reportSwitchError("Could not give this session its earlier conversation back: \(error.localizedDescription)",
                              projectID: row.projectID, ticket: ticket)
        }
        await loadSessions(projectID: row.projectID)
    }
}

/// A session's launch sentences and the workbench whose start notice has them
/// (`launchNoticeLines`).
struct LaunchNoticeLine: Equatable {
    let projectID: Int64
    let sentences: [String]
}

/// One line of a workbench's start notice: the start that showed it and
/// when (`startNoticeSerial`), so a later latest start knows whether the
/// line was there when it began (`setStartNotice`).
struct StartNoticeLine: Equatable {
    let text: String
    let serial: Int
    let start: Int
}
