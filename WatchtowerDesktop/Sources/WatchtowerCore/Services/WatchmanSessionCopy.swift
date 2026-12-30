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
    package static let report = "Report"
    package static let merging = "Merging"
    package static let project = "Project ›"
    package static let status = "Status"
    package static let chat = "Chat"
    package static let progress = "Progress ›"

    package static func criteriaCount(met: Int, total: Int) -> String { "\(met) of \(total) criteria" }
    package static func tasksCount(merged: Int, total: Int) -> String { "\(merged) of \(total) tasks" }

    /// The share of merged tasks; 0% and 100% only when none or every one is.
    package static func percent(_ merged: Int, of total: Int) -> String {
        guard total > 0, merged > 0 else { return "0%" }
        guard merged < total else { return "100%" }
        return "\(min(99, max(1, Int((Double(merged) / Double(total) * 100).rounded()))))%"
    }

    /// A stage in the legend and on a row's chip.
    package static func stageLabel(_ stage: WatchmanPanelStage) -> String {
        switch stage {
        case .merged: "merged"
        case .review: "in review"
        case .coding: "coding"
        case .needsYou: "needs you"
        case .waiting: "waiting"
        case .planned: "planned"
        }
    }

    /// The criteria bar for VoiceOver: "1 of 4 criteria met, 1 not met, 2 open".
    package static func criteriaSentence(_ criteria: [WatchmanGoalPanel.Criterion]) -> String {
        func count(_ verdict: WatchmanGoalPanel.Verdict) -> Int { criteria.count { $0.verdict == verdict } }
        let rest = [(count(.notMet), "not met"), (count(.open), "open")].filter { $0.0 > 0 }.map { "\($0.0) \($0.1)" }
        return (["\(criteriaCount(met: count(.met), total: criteria.count)) met"] + rest).joined(separator: ", ")
    }

    /// The task bar for VoiceOver: "22 of 46 tasks merged, 1 in review, 3 coding, …".
    package static func tasksSentence(_ plan: WatchmanPanelPlan) -> String {
        let rest = WatchmanPanelStage.allCases.filter { $0 != .merged }.compactMap { stage -> String? in
            guard let count = plan.counts[stage], count > 0 else { return nil }
            return "\(count) \(stageLabel(stage))"
        }
        return (["\(tasksCount(merged: plan.merged.count, total: plan.total)) merged"] + rest).joined(separator: ", ")
    }

    /// "In work · 6"; without the number until Progress was read.
    package static func inWork(_ count: Int?) -> String { count.map { "In work · \($0)" } ?? "In work" }
    package static let nothingInWork = "Nothing in work"
    package static func next(_ count: Int) -> String { "Next · \(count)" }
    package static func more(_ count: Int) -> String { "\(count) more ›" }
    package static let showLess = "Show less"
    package static func mergedCount(_ count: Int) -> String { "\(count) merged" }
    package static let show = "Show ›"
    package static let hide = "Hide ›"

    /// "Decisions · 9 · 2 new"; the new part left out at 0.
    package static func decisions(total: Int, new: Int) -> String {
        new > 0 ? "Decisions · \(total) · \(new) new" : "Decisions · \(total)"
    }

    package static let noDecisions = "Nothing decided yet"

    package static let noTasks = "No tasks under the goal yet"

    /// Who merges, in the panel's merging row and its menu.
    package static func merging(_ mode: WatchmanMergeChoice) -> String {
        switch mode {
        case .off: "I merge everything"
        case .umbrella: "Watchman merges tasks, I merge into main"
        case .all: "Watchman merges everything, main included"
        }
    }

    package static func mergingAsProject(_ project: WatchmanMergeChoice) -> String { "As the project: " + merging(project) }

    /// Under the merging row when this goal's own rule is narrower than the project's.
    package static let mergingByGoal = "Your rule for this goal. The project allows more."

    /// The rule was not saved; the row over it says the one that holds.
    package static let mergingNotSaved = "Couldn't save who merges."

    /// A criterion row's trailing meta: the verdict alone; its evidence is in the detail.
    package static func criterionMeta(_ criterion: WatchmanGoalPanel.Criterion) -> String {
        switch criterion.verdict {
        case .met: "met"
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

    /// A task's line in its detail: "merged", "#412 · review 3", "blocked".
    package static func taskMeta(_ item: WatchmanProgress.Item) -> String {
        if item.stage == .merged { return "merged" }
        let stage = item.blocked ? "blocked" : stageName(item.stage)
        let round = item.rounds.count > 1 && item.stage == .review && !item.blocked ? " \(item.rounds.count)" : ""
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

    // MARK: A blocked task

    package static let blockUnreadable = "Could not read what this task waits for."
    package static let runThisCommand = "Run this command?"
    package static let noPullRequest = "The agent did not say which pull request."
    package static let namePullRequest = "Name the pull request."
    package static let readingPullRequest = "Reading the pull request…"
    package static let sessionEndedNote = "The agent's session has ended. A new one will ask again."
    package static func pullRequestUnread(_ number: Int64, _ reason: String) -> String {
        "Could not read pull request #\(number): \(reason)"
    }
    package static func pullRequestMoved(_ number: Int64) -> String {
        "Pull request #\(number) has new commits. Merge it as it is now?"
    }

    package static func button(_ button: WatchmanBlock.Button) -> String {
        switch button {
        case .allow: "Allow"
        case .deny: "Don't allow…"
        case .answer: "Answer"
        case .decide: "Decide"
        case .done: "Done"
        case .cant: "Can't do it…"
        case .ask: "Ask the agent"
        case .goOn: "Go on"
        case .keep: "Keep waiting"
        case .send: "Send"
        case .retry: tryAgain
        case .unblock: "Unblock…"
        case .startAgain: "Start the agent again"
        }
    }

    /// The second press of a button that asks first.
    package static func confirm(_ button: WatchmanBlock.Button) -> String {
        switch button {
        case .allow: "Allow once"
        case .deny: "Don't allow"
        case .cant: "Can't do it"
        case .unblock: "Unblock"
        default: self.button(button)
        }
    }

    package static let tryAgain = "Try again"
    package static let cancel = "Cancel"
    package static let allowOnce = "The agent may do this once."
    package static let doInstead = "What should it do instead? (optional)"
    package static let writeToAgent = "Write to the agent"
    package static let writeToAgentOptional = "Write to the agent (optional)"
    package static let details = "Details"
    package static let copy = "Copy"
    package static let unblockAnyway = "Unblock anyway…"
    package static let saved = "Saved."
    package static let readLater = "The agent reads it when its session runs."
    package static let replyUnreadable = "no answer from the command line tool"
    package static let alreadySettled = "Already settled."

    /// A command with several questions; nil for one.
    package static func several(_ lines: Int) -> String? {
        switch lines {
        case ...1: nil
        case 2: "One command does both."
        default: "One command does all of them."
        }
    }

    /// "Could not do it: the database is busy"; what Go words for the panel about a pull request stands as it is.
    package static func actionFailed(_ reason: String) -> String {
        let isWhole = reason == noPullRequest || reason.hasPrefix("Could not read pull request")
            || reason.hasPrefix("Could not read the pull request")
        return isWhole ? reason : "Could not do it: \(reason)"
    }

    package static func agentWrote(_ words: String) -> String { "The agent wrote: “\(words)”" }

    /// "Blocked since 00:35", with the day when it is not today.
    package static func blockedSince(_ date: Date, now: Date, calendar: Calendar) -> String {
        let time = WatchmanJournalCopy.time(date, calendar: calendar)
        if calendar.isDate(date, inSameDayAs: now) { return "Blocked since \(time)" }
        return "Blocked since \(WatchmanJournalCopy.day(date, calendar: calendar)), \(time)"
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
    /// Under the goal: a session held through targets is taken back on their panels, one held through the session
    /// above it there, not here; nil without either.
    package static func handedThroughHelp(_ state: WatchmanArmedState) -> String? { WatchmanArmingCopy.throughHelp(state) }
    /// The row that names the covering session; it has no link. nil beside the targets' rows.
    package static func throughSession(_ state: WatchmanArmedState) -> String? {
        guard state.targets.isEmpty else { return nil }
        return state.through.map { "Session \($0.session)" }
    }
    package static let nothingLeft = "Nothing — every decision is settled"
    package static let finish = "Finish session"
    package static let newGoal = "New goal…"

    private static func plural(_ count: Int, _ noun: String) -> String {
        "\(count) \(noun)\(count == 1 ? "" : "s")"
    }
}

/// The panel's words of spec 2026-12-29-watchman-manager, part 5 (mockup `watchman-manager`).
extension WatchmanSessionCopy {
    // MARK: The goal

    package static func heldByRewrite(_ criteria: Int) -> String {
        "All tasks merged · " + (criteria == 1 ? "1 criterion needs a rewrite" : "\(criteria) criteria need a rewrite")
    }

    // MARK: Done when

    /// "Done when · 1 of 3"; the words alone without criteria.
    package static func doneWhen(_ criteria: [WatchmanGoalPanel.Criterion]) -> String {
        guard !criteria.isEmpty else { return WatchmanArmingCopy.criteriaLabel }
        return "\(WatchmanArmingCopy.criteriaLabel) · \(criteria.count { $0.verdict == .met }) of \(criteria.count)"
    }

    /// The Progress screen's line under its counters; nil without criteria.
    package static func doneWhenLine(met: Int, total: Int) -> String? {
        total > 0 ? "\(WatchmanArmingCopy.criteriaLabel): \(met) of \(total)" : nil
    }

    package static let rewriteMeta = "rewrite ›"
    package static let rewriteNote = "No test, review or task can show this. Watchman proposes a wording."
    package static let allTasksMerged = "all tasks merged ›"
    package static let beingChecked = "Being checked now"
    package static func notShownYet(_ why: String) -> String { "Not shown yet: \(why)" }

    /// "Waits for 7 · Start the export" for one task, "Waits for 8, 9" for several; nil for none.
    package static func waitsFor(_ rows: [WatchmanPanelPlan.Row]) -> String? {
        guard let first = rows.first, let number = first.number else { return nil }
        guard rows.count > 1 else { return "Waits for \(number) · \(first.item.title)" }
        return "Waits for " + rows.compactMap { $0.number.map(String.init) }.joined(separator: ", ")
    }

    // MARK: The tasks are elsewhere

    package static let tasksElsewhere = "The tasks are elsewhere"
    package static let elsewhereNote = "The session works there. Watchman moves it under the goal."
    package static func elsewhere(_ group: WatchmanProgress.Elsewhere) -> String {
        "#\(group.targetID) \(HiddenCharacters.visible(group.title)) · \(group.openLeaves) \(group.openLeaves == 1 ? "task" : "tasks")"
    }

    // MARK: A task's second line

    /// A line that waits is said from this long on.
    package static let lineWaitShown: TimeInterval = 5 * 60

    /// What is stuck, else since when the agent stands, else what it runs and since when; nil when none is known.
    package static func taskNote(_ item: WatchmanProgress.Item, now: Date, calendar: Calendar) -> String? {
        if let stuck = item.line.flatMap({ lineNote($0, now: now) }) { return stuck }
        if item.stalled { return stallNote(item, now: now, calendar: calendar) }
        guard let since = item.nowSince, let call = firstLine(item.now) else { return nil }
        let run = [call, minutes(now.timeIntervalSince(since))].compactMap(\.self).joined(separator: " · ")
        return item.longCall ? "\(run) · Watchman asked you whether to restart" : run
    }

    /// nil without the stall's start (an older tower) or under a minute. A restart that failed is not in the reply, so
    /// it is not said here.
    private static func stallNote(_ item: WatchmanProgress.Item, now: Date, calendar: Calendar) -> String? {
        guard let since = item.stalledSince, let stood = minutes(now.timeIntervalSince(since)) else { return nil }
        let stall = "Stalled: no step for \(stood)"
        guard let restarted = item.restartedAt else { return stall }
        return "\(stall) · restarted at \(WatchmanJournalCopy.time(restarted, calendar: calendar))"
    }

    /// The reasons are `AgentLineState`'s, as the chat's card says them. An unconfirmed delivery may have gone in, so
    /// it is never "not delivered".
    package static func lineNote(_ line: WatchmanProgress.Line, now: Date) -> String? {
        switch line.state {
        case "queued", "delivering":
            guard let queued = line.queuedAt else { return nil }
            let waited = now.timeIntervalSince(queued)
            guard waited >= lineWaitShown, let minutes = minutes(waited) else { return nil }
            let why = AgentLineState(state: line.state, holdReason: line.reason).text().dropFirst("waiting".count)
            return "Watchman’s line waits \(minutes)\(why)"
        case "failed":
            let state = AgentLineState(state: line.state, reason: line.reason).text()
            return state.hasPrefix("not delivered") ? "Watchman’s line was \(state)" : "Watchman’s line: \(state)"
        default: return nil
        }
    }

    /// "14 min", "2 h", "2 h 10 min"; nil under a minute.
    private static func minutes(_ seconds: TimeInterval) -> String? {
        let minutes = Int(seconds / 60)
        guard minutes > 0 else { return nil }
        if minutes < 60 { return "\(minutes) min" }
        return minutes.isMultiple(of: 60) ? "\(minutes / 60) h" : "\(minutes / 60) h \(minutes % 60) min"
    }

    /// nil for a blank text.
    package static func firstLine(_ text: String) -> String? {
        text.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
    }

    // MARK: Your decisions

    /// "You: do all tasks, keep task 8": a decision you said in the chat.
    package static func ownerDecision(_ decision: SessionDecision) -> String {
        "You: \(firstLine(decision.decision) ?? "")"
    }

    package static func decisionTitle(at date: Date?, calendar: Calendar) -> String {
        "Decision · \(date.map { WatchmanJournalCopy.time($0, calendar: calendar) } ?? "—")"
    }
}
