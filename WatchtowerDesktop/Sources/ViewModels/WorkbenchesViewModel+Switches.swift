import Foundation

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
    @discardableResult
    func beginSwitch(projectID: Int64?) -> Int {
        switchSerial += 1
        if let projectID { latestSwitch[projectID] = switchSerial }
        return switchSerial
    }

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
    /// The start also remembers what `startNotice` shows now: as the latest
    /// it replaces or clears only those lines (`setStartNotice`).
    func beginStart(projectID: Int64?, ticket: Int?) -> Int {
        let start = ticket ?? {
            switchSerial += 1
            return switchSerial
        }()
        guard let projectID else { return start }
        var begun = startsBegun[projectID] ?? [:]
        begun[start] = startNoticeSerial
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
    /// longer counts, so the start that was latest before it stays latest.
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
}

/// One line of a workbench's start notice: the start that showed it and
/// when (`startNoticeSerial`), so a later latest start knows whether the
/// line was there when it began (`setStartNotice`).
struct StartNoticeLine: Equatable {
    let text: String
    let serial: Int
    let start: Int
}
