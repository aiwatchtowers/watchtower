import Foundation
import WatchtowerKit

/// The Watchman mode's words on the phone (watchman-mode mockup 7); the sheet's own sentences are the Kit's
/// `WatchmanText`, the Mac's.
enum WatchmanPhoneText {
    static let placeholder = "Message Watchman…"
    static let handToWatchman = "Hand to Watchman"
    // Start Watchman (#3675, mockup E to M, O to R).
    static func startDraftedFrom(_ target: Int64) -> String { "Drafted from #\(target)" }
    static let newSession = "New session"
    static let whoRuns = "Who runs it"
    static let runnerMe = "Me"
    static let task = "Task"
    static let startWithWatchman = "Start with Watchman"
    static let draftGoal = "Draft goal and criteria"
    static let chooseMerging = "Choose who merges on this project."
    static let needsGoalAndCriterion = "Hand over needs a goal and a criterion"
    static let startFooter =
        "Watchman answers for you until you take it back. Merging to main, messages to people and releases stay yours."
    static let reachedGoal = "This goal is reached. Write a new one."
    static let goalPlaceholder = "What must be true at the end"
    static let clippedDraft = "Drafted from the first part of the text"
    static let waitingForSetup = "Waiting for this project's Watchman settings from your tower"
    static let setupUnreadable = "This project's Watchman settings can't be read. Update Watchtower on this iPhone."
    static let goalChanged = "The goal changed on your tower. Check it and start again."
    static let updateHub = "Update Watchtower on your tower"
    static let alreadyWorks = "Watchman already works on this task."
    static let openIt = "Open it"
    static let stepStarted = "Session started"
    static let stepHanding = "Handing to Watchman"
    static let stepWorks = "Watchman works on it"
    static let canLeave = "You can leave this screen."
    static let openWatchman = "Open Watchman"
    static let sentWaits = WatchmanText.sentWaits
    static let notHanded = "Not handed to Watchman"
    static let runsWithout =
        "The session runs without Watchman and waits for you. Your goal and criteria are saved here."
    static func throughTarget(_ target: Int64) -> String {
        "Watchman has this session through target #\(target), but not with this goal."
    }
    static func throughSession(_ session: Int64) -> String {
        "Watchman has this session through session \(session), but not with this goal."
    }
    static let sessionOver = "That session is over. Your goal and criteria are saved here."
    static let startNew = "Start with a new session"
    static let tryAgain = "Try again"
    static let openTheSession = "Open the session"
    static let notConfirmed = "Not confirmed by your tower"
    static let restartedAfter = "Your tower restarted before it confirmed the hand-over."
    static let mayHaveStarted = "Session may have started"
    static let restartedDuring = "Your tower restarted during the start. Look in the sessions before you start again."
    static let savedHere = "Saved here"
    static let tapTheShield = "If the session is there, open it and tap the shield: the goal is filled in."
    static let showSessions = "Show sessions"
    static func criteriaCount(_ count: Int) -> String { count == 1 ? "1 criterion" : "\(count) criteria" }
    static func missingGrant(_ what: [String]) -> String {
        "This iPhone may not hand sessions to Watchman. Allow \(what.formatted(.list(type: .and).locale(Locale(identifier: "en_GB")))) "
            + "for it on your tower."
    }
    static let progress = "Progress"
    static let goalAndCriteria = "Goal and criteria…"
    static let instruction = "Instruction…"
    static let journal = "Journal for this session"
    static let takeBack = "Take back"
    static let handOver = "Hand over"
    static let save = "Save"
    static let cancel = "Cancel"
    static let reload = "Reload"
    static let add = "Add"
    static let remove = "Remove"
    static let doneWhen = "Done when"
    static let goal = "Goal"
    static let criterionPlaceholder = "What must be true"
    static let instructionTitle = "Instruction"
    static let instructionPlaceholder = "How Watchman should work on this session"
    static let goalTitle = "Goal and criteria"
    static let savedElsewhere = "Saved elsewhere meanwhile:"
    static let sessionYours = "Session is yours"
    static let undo = "Undo"
    static let dismiss = "Dismiss"
    static let tasks = "Tasks"
    static let today = "Today"
    static let now = "Now"
    static let nothingNow = "Nothing running"
    static let rounds = "Rounds"
    static let why = "Why"
    static let evidence = "Evidence"
    static let gone = "No longer in Watchman's progress"
    static let goneDetail = "It was taken back or replaced on your tower."
    static let finish = "Finish"
    static let newGoal = "New goal…"
    static let noEvents = "Nothing yet today"
    static let journalUnavailable = "Journal unavailable"
    static let watchmanAccessibility = "Watchman"
    static let withWatchman = "With Watchman"
    static let latestInJournal = "Latest in the journal"
    static let chatHint = "Ask Watchman, correct it, or change the goal.\nIt answers the agent for you."
    static let goalReached = "Goal reached"
    static let stateWorking = "Working"
    static let waitingForYou = "Waiting for you"
    static let needsApproval = "Needs approval"

    static func handOverTitle(_ session: Int64) -> String { "Hand #\(session) to Watchman?" }

    static func criteria(met: Int, total: Int) -> String { "\(met)/\(total)" }

    static func tasks(merged: Int, total: Int) -> String { "\(merged)/\(total) tasks" }

    static func criteriaOf(met: Int, total: Int) -> String { "\(met) of \(total) criteria" }

    static func tasksOf(merged: Int, total: Int) -> String { "\(merged) of \(total) tasks" }

    /// The criteria bar's value for VoiceOver: "2 of 5 criteria met, 1 not met, 2 open".
    static func criteriaValue(_ criteria: [WatchmanSession.Criterion]) -> String {
        let met = criteria.filter { $0.verdict == .met }.count
        let notMet = criteria.filter { $0.verdict == .notMet }.count
        let open = criteria.count - met - notMet
        var parts = ["\(criteriaOf(met: met, total: criteria.count)) met"]
        if notMet > 0 { parts.append("\(notMet) not met") }
        if open > 0 { parts.append("\(open) open") }
        return parts.joined(separator: ", ")
    }

    static func tasksValue(merged: Int, total: Int) -> String { "\(tasksOf(merged: merged, total: total)) merged" }

    /// "#10 Session report · 6 h 25 m": the Watchman screen's second header line.
    static func sessionLine(_ session: Int64, title: String?, since: Date?, now: Date) -> String {
        let name = title.map { "#\(session) \($0)" } ?? "#\(session)"
        return since.map { "\(name) · \(duration(now.timeIntervalSince($0)))" } ?? name
    }

    /// " · 14:10 · decided", after Watchman's name over a message.
    static func messageFacts(at: Date, isDecision: Bool) -> String {
        " · \(at.formatted(date: .omitted, time: .shortened))" + (isDecision ? " · decided" : "")
    }

    static func working(_ since: Date?, criteria: String, tasks: String, now: Date) -> String {
        let parts = [since.map { "Working \(duration(now.timeIntervalSince($0)))" }, "criteria \(criteria)", tasks]
        return parts.compactMap { $0 }.joined(separator: " · ")
    }

    static func duration(_ seconds: TimeInterval) -> String {
        let minutes = max(0, Int(seconds) / 60)
        return minutes >= 60 ? "\(minutes / 60) h \(minutes % 60) m" : "\(minutes) m"
    }

    static func stage(_ item: WatchmanProgress.Item) -> String {
        if item.blocked { return "waits" }
        switch item.stage {
        case .review: return reviewRound(item)
        case .code: return "coding"
        case .plan: return "planning"
        case .merged: return "merged"
        default: return item.stage.rawValue
        }
    }

    /// "review 3": the review round the task is in, or came back from.
    static func reviewRound(_ item: WatchmanProgress.Item) -> String { "review \(max(1, item.rounds.count))" }

    static func verdict(_ verdict: WatchmanSession.Verdict) -> String {
        switch verdict {
        case .met: "Met"
        case .notMet: "Not met"
        default: "Open"
        }
    }

    static func criterionTitle(_ number: Int) -> String { "Criterion \(number)" }

    static func taskTitle(_ item: WatchmanProgress.Item) -> String {
        item.sessionID == 0 ? "Task #\(item.targetID)" : "Task #\(item.targetID) · #\(item.sessionID)"
    }

    static func round(_ number: Int, _ round: WatchmanProgress.Round) -> String {
        let outcome = round.end == nil ? "running" : round.sentBack ? "sent back" : "passed"
        return "\(number) · \(outcome)"
    }

    /// The reached card's facts: "5 of 5 criteria · 4 tasks · the session is yours again".
    static func reached(_ goal: WatchmanSession.Goal, progress: WatchmanProgress?) -> String {
        let met = goal.criteria.filter { $0.verdict == .met }.count
        var facts = [criteriaOf(met: met, total: goal.criteria.count)]
        if let progress, progress.tasks > 0 { facts.append(progress.tasks == 1 ? "1 task" : "\(progress.tasks) tasks") }
        return (facts + [reachedHeader]).joined(separator: " · ")
    }

    static let reachedHeader = "the session is yours again"

    // MARK: - Decisions, Serves, Changes, History (task 10b)

    static let ok = "OK"
    static let correct = "Correct…"
    static let inChat = "In chat"
    static let asked = "Asked"
    static let answered = "Answered"
    static let new = "● new"
    static let decision = "Decision"
    static let correctTitle = "Correct Watchman"
    static let correctPlaceholder = "What it should have done"
    static let send = "Send"
    static let serves = "Serves"
    static let changes = "Changes"
    static let history = "History"
    static let okGiven = "You said OK"

    static func decisionTitle(_ decision: WatchmanSession.Decision) -> String {
        decision.decidedAt.map { "\(Self.decision) · \($0.formatted(date: .omitted, time: .shortened))" } ?? Self.decision
    }

    static func corrected(_ text: String) -> String { "You corrected: \(text)" }

    static let correctionSent = "Sent to the session"
    static let correctionOnItsWay = "Saved. Your tower sends it to the session when it can."
    static func correctionNotSent(_ problem: String) -> String { "Not sent — \(problem). Retry it in the journal on your tower." }
    static let correctionUnconfirmed = "The session did not confirm it: it may have been sent. Look at its terminal on your tower."
    static let correctionTooLong = "Keep it under 4,000 characters"
    static let otherDecision = "A Watchman decision no longer shown here"

    /// Where a correction the tower stored stands: sent to a session; maybe sent, with nothing to confirm it
    /// (never sent again, #3033); Not sent, with the reason the Mac gave; or saved, with no promise (an older Mac never says, H7). Nil for an OK, and while the judgement is on its way.
    static func correctionDelivery(_ decision: WatchmanSession.Decision, verdict: String) -> String? {
        guard verdict == "corrected" else { return nil }
        if decision.correctionSentAt != nil { return correctionSent }
        if decision.correctionUnconfirmed { return correctionUnconfirmed }
        return decision.correctionProblem.isEmpty ? correctionOnItsWay : correctionNotSent(decision.correctionProblem)
    }

    /// The stored judgement, as the decision shows it.
    static func judgement(verdict: String, text: String) -> String {
        verdict == "corrected" ? corrected(text) : okGiven
    }

    /// "PR #42 · open · +212 −38 · 3 commits": what is stored of a task's changes (file and test counts are not).
    static func changes(_ changes: WatchmanProgress.Changes) -> String {
        var parts: [String] = []
        if changes.pr > 0 {
            parts.append(changes.prState.isEmpty ? "PR #\(changes.pr)" : "PR #\(changes.pr) · \(changes.prState.lowercased())")
        } else if !changes.branch.isEmpty {
            parts.append(changes.branch)
        }
        if let additions = changes.additions, let deletions = changes.deletions { parts.append("+\(additions) −\(deletions)") }
        if !changes.commits.isEmpty { parts.append(changes.commits.count == 1 ? "1 commit" : "\(changes.commits.count) commits") }
        return parts.joined(separator: " · ")
    }

    /// A criterion's history row: "Drafted from target #318", "Met — why", "Not met", "Edited".
    static func history(_ event: WatchmanSession.HistoryEvent) -> String {
        if event.draftedFrom > 0 { return "Drafted from target #\(event.draftedFrom)" }
        if event.by == "owner_edit" { return "Written by you" }
        return event.why.isEmpty ? verdict(event.verdict) : "\(verdict(event.verdict)) — \(event.why)"
    }

    static func draftedFrom(_ target: Int64) -> String { "drafted from #\(target)" }
}
