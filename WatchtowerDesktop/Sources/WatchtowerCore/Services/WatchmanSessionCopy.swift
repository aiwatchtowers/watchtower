import Foundation

/// The words of a session's Watchman view (spec 2026-12-09-watchman-mode §4,
/// D6/D7/D12): the side panel, its drill-ins, Progress and the goal-reached
/// report. Times are "HH:mm" in the calendar's zone.
package enum WatchmanSessionCopy {
    // MARK: Side panel

    package static let goal = "Goal"
    package static func goalLink(_ target: Int64) -> String { "#\(target) ›" }
    package static let working = "Working"
    package static let reached = "Goal reached"
    package static let edit = "Edit"
    package static let journal = "Journal ›"
    package static let report = "Report ›"
    package static let merging = "Merging"
    package static let project = "Project ›"
    package static let status = "Status"
    package static let chat = "Chat"
    package static let progress = "Progress ›"

    /// "2/5" and, once Progress was read, "· 4/7 tasks".
    package static func counts(met: Int, total: Int, merged: Int?, tasks: Int?) -> String {
        var parts = ["\(met)/\(total)"]
        if let merged, let tasks, tasks > 0 { parts.append("\(merged)/\(tasks) tasks") }
        return parts.joined(separator: " · ")
    }

    package static func doneWhen(met: Int, total: Int) -> String {
        "\(WatchmanArmingCopy.criteriaLabel) · \(met)/\(total)"
    }

    /// "Decisions · 9 · 2 new"; the new part left out at 0.
    package static func decisions(total: Int, new: Int) -> String {
        new > 0 ? "Decisions · \(total) · \(new) new" : "Decisions · \(total)"
    }

    package static let noDecisions = "Nothing decided yet"

    /// "Plan · 4/7"; "Plan" until Progress was read.
    /// The Plan header, which opens Progress (spec §6, "from the bar or Plan ›").
    package static func plan(merged: Int?, tasks: Int?) -> String {
        guard let merged, let tasks else { return "Plan ›" }
        return "Plan · \(merged)/\(tasks) ›"
    }

    package static let noTasks = "No tasks under the goal yet"

    /// The panel's merging line, by the project's `auto_merge` (nil: Go's default, all).
    package static func merging(_ value: String?) -> String {
        switch WatchmanMergeChoice(rawValue: value ?? "all") ?? .all {
        case .off: "You merge; Watchman stops at a reviewed, green branch"
        case .umbrella: "Tasks → umbrella by Watchman; main is yours"
        case .all: "Watchman merges everything, main included"
        }
    }

    /// A criterion row's trailing meta: what the judge last said.
    package static func criterionMeta(_ criterion: WatchmanGoalPanel.Criterion) -> String {
        switch criterion.verdict {
        case .met: criterion.evidence?.first?.label ?? "met"
        case .notMet: "not met"
        case .open: "open"
        }
    }

    package static func verdict(_ verdict: WatchmanGoalPanel.Verdict) -> String {
        switch verdict {
        case .met: "✓ met"
        case .notMet: "✗ not met"
        case .open: "○ open"
        }
    }

    /// One line of a decision: what was asked, then what Watchman did.
    package static func decisionLine(_ item: WatchmanItem) -> String {
        "\(WatchmanJournalCopy.question(item)) — \(WatchmanJournalCopy.outcome(item))"
    }

    package static let new = "● new"
    package static let okGiven = "✓ OK'd"
    package static let corrected = "✎ corrected"

    /// A task row's trailing meta: "merged", "#412 · review 3", "coding".
    package static func taskMeta(_ item: WatchmanProgress.Item) -> String {
        if item.stage == .merged { return "merged" }
        let stage = item.blocked ? "blocked" : stageName(item.stage)
        let round = item.rounds.count > 1 && item.stage == .review ? " \(item.rounds.count)" : ""
        return item.sessionID > 0 ? "#\(item.sessionID) · \(stage)\(round)" : "\(stage)\(round)"
    }

    package static func stageName(_ stage: WatchmanProgress.Stage?) -> String {
        switch stage {
        case .plan: "planning"
        case .code: "coding"
        case .review: "review"
        case .merged: "merged"
        case nil: "—"
        }
    }

    // MARK: Drill-ins

    package static func criterionTitle(index: Int, total: Int) -> String { "Criterion \(index) of \(total)" }
    package static let why = "Why"
    package static let evidence = "Evidence"
    package static let history = "History"
    package static let editCriterion = "Edit…"
    package static let notJudged = "Not judged yet"
    package static let noEvidence = "Nothing yet"
    package static let evidenceUnreadable = "Stored, but it does not read"
    package static let byOwner = "you"

    package static func historyLine(_ event: WatchmanGoalPanel.Event, calendar: Calendar) -> String {
        let when = event.at.map { WatchmanJournalCopy.time($0, calendar: calendar) } ?? "—"
        let who = event.byOwner ? " · \(byOwner)" : ""
        return "\(when) · \(verdict(event.verdict))\(who)"
    }

    package static func decisionTitle(_ item: WatchmanItem, calendar: Calendar) -> String {
        "Decision · \(WatchmanJournalCopy.time(item.decidedAt ?? item.createdAt, calendar: calendar))"
    }

    /// A decision's drill-in line: what became of it. A row Left for you says why it waits — a handover whose
    /// next session did not start names the start's error, never "Answered in the session".
    package static func outcome(_ item: WatchmanItem) -> String {
        if item.hasFailedStep { return "\(nextSessionNotStarted): \(WatchmanJournalCopy.waitingReason(item))" }
        return WatchmanJournalCopy.outcome(item)
    }

    package static let nextSessionNotStarted = "The next session did not start"
    package static let asked = "Asked"
    package static let answered = "Answered"
    package static let sure = "Sure"
    package static let inChat = "In chat ›"

    /// How sure Watchman was: its confidence and category, or "unsure".
    package static func sureLine(_ item: WatchmanItem) -> String {
        let meta = WatchmanJournalCopy.meta(item)
        if item.unsure { return meta.isEmpty ? "unsure" : "unsure · \(meta)" }
        return meta.isEmpty ? "sure" : meta
    }

    package static func taskTitle(index: Int, total: Int, session: Int64) -> String {
        let place = "Task \(index) of \(total)"
        return session > 0 ? "\(place) · session #\(session)" : place
    }

    package static let open = "Open ›"
    package static let now = "Now"
    package static let rounds = "Rounds"
    package static let changes = "Changes"
    package static let diff = "Diff ›"

    /// "Round 2 · sent back · 14:10–15:02".
    package static func roundLine(_ round: WatchmanProgress.Round, number: Int, calendar: Calendar) -> String {
        let span = [round.start, round.end].map { $0.map { WatchmanJournalCopy.time($0, calendar: calendar) } ?? "…" }
        return "Round \(number)\(round.sentBack ? " · sent back" : "") · \(span.joined(separator: "–"))"
    }

    // MARK: Progress

    package static let tasks = "Task"
    package static let nowColumn = "Now"
    package static let session = "Session"
    package static let blocked = "Blocked"
    package static let timeline = "Timeline · today"
    package static let quietDay = "Nothing moved today"
    package static let progressLoading = "Reading the progress…"
    package static let progressUnreadable = "Couldn't read the progress"
    package static let retry = "Retry"

    package static func stage(_ stage: WatchmanProgress.Stage) -> String {
        switch stage {
        case .plan: "Plan"
        case .code: "Code"
        case .review: "Review"
        case .merged: "Merged"
        }
    }

    package static func snoozed(until: Date, calendar: Calendar) -> String {
        "Snoozed until \(WatchmanJournalCopy.time(until, calendar: calendar))"
    }

    /// "Working · 6 h 25 m".
    package static func workingFor(since: Date?, now: Date) -> String {
        guard let since else { return working }
        return "\(working) · \(duration(now.timeIntervalSince(since)))"
    }

    /// "2/5 criteria · 4/7 tasks merged · 2 running · 3 rounds today · 9 decisions · 1 correction".
    package static func counters(_ progress: WatchmanProgress) -> String {
        [
            "\(progress.met)/\(progress.total) criteria",
            "\(progress.merged)/\(progress.tasks) tasks merged",
            "\(progress.running) running",
            plural(progress.roundsToday, "round") + " today",
            plural(progress.decisions, "decision"),
            plural(progress.corrections, "correction")
        ].joined(separator: " · ")
    }

    /// "6 h 25 m", "12 m", "3 d 4 h": never negative.
    package static func duration(_ seconds: TimeInterval) -> String {
        let minutes = max(0, Int(seconds / 60))
        if minutes < 60 { return "\(minutes) m" }
        let hours = minutes / 60
        if hours < 48 { return "\(hours) h \(minutes % 60) m" }
        return "\(hours / 24) d \(hours % 24) h"
    }

    // MARK: Feed

    package static func header(_ date: Date, calendar: Calendar) -> String {
        "Watchman · \(WatchmanJournalCopy.time(date, calendar: calendar))"
    }

    /// The line over the composer while the agent works; nil when nobody knows what it does.
    package static func liveLine(_ now: String) -> String? {
        let line = now.split(whereSeparator: \.isNewline).first.map { $0.trimmingCharacters(in: .whitespaces) } ?? ""
        return line.isEmpty ? nil : "Agent: \(line)"
    }

    // MARK: Banners and states

    package static let judgingPaused = "Judging paused until tomorrow"
    package static let judgingPausedNote = "Watchman judged the criteria \(WatchmanGoalPanel.maxJudgeRuns) times today."
    package static let couldntJudge = "Couldn't judge · retry"
    package static let couldntJudgeNote = "The last checks failed; Watchman tries again by itself."
    package static let loading = "Reading the goal…"
    package static let readFailed = "Couldn't read the goal. Nothing was lost."
    /// A reread failed while the view showed the goal: it stays, maybe old.
    package static let stale = "Couldn't read the goal again — this may be out of date"
    package static let noChat = "The chat is off: the app could not open it"

    // MARK: Goal reached

    package static func reachedLine(_ date: Date, calendar: Calendar, report: WatchmanReachedReport) -> String {
        "Watchman · \(WatchmanJournalCopy.time(date, calendar: calendar)) · goal reached — \(report.headline)"
    }

    /// "6 h 25 m · 7 tasks merged · 9 decisions"; the parts not known left out.
    package static func reachedStats(lasted: TimeInterval?, progress: WatchmanProgress?, decisions: Int) -> String {
        var parts: [String] = []
        if let lasted { parts.append(duration(lasted)) }
        if let progress { parts.append("\(progress.merged) tasks merged") }
        parts.append(plural(decisions, "decision"))
        return parts.joined(separator: " · ")
    }

    package static let leftForYou = "Left for you"
    package static let handedThrough = "Handed over through"
    /// Under the goal: a session held through targets is taken back on their panels, not here; nil without one.
    package static func handedThroughHelp(_ state: WatchmanArmedState) -> String? {
        state.targets.isEmpty ? nil : WatchmanArmingCopy.viaTargetHelp(targets: state.targets, direct: state.ownRow)
    }
    package static let nothingLeft = "Nothing — every decision is settled"
    package static let finish = "Finish session"
    package static let newGoal = "New goal…"

    private static func plural(_ count: Int, _ noun: String) -> String {
        "\(count) \(noun)\(count == 1 ? "" : "s")"
    }
}
