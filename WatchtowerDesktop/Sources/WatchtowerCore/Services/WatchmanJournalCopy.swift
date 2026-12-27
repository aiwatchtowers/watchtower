import Foundation

/// Every string of the morning journal, its Inbox entry and the Home row
/// (spec §10; the verbatim lines of the phase-2 plan's Global Constraints).
/// UI text is English only.
package enum WatchmanJournalCopy {
    // MARK: The journal

    package static let title = "Watchman"
    package static let scopeAll = "All workbenches"
    package static let waitingTitle = "WAITING FOR YOU"
    /// Waiting for you with no merge and no card: the pre-#3058 line, kept.
    package static let nothingWaiting = "Nothing waits for you."
    package static let decidedTitle = "Decided"
    package static let checksTitle = "Checks nobody ran"
    package static let tonight = "Tonight"
    package static let unsureBadge = "Unsure"
    package static let choseLabel = "Chose"
    package static let leanedOn = "Leaned on"
    package static let checkLine = "Not run by you — Watchman continued"
    package static let daemonStopped = "Watchman is not running — the daemon is stopped"
    package static let ownerFirst = "the owner answered first"
    /// An ask withdrawn or replaced by the agent after the twin decided it.
    package static let superseded = "The ask was withdrawn before the answer"
    package static let sessionEnded = "session ended"
    package static let stayedAwake = "the Mac stayed awake"

    // MARK: States

    /// The `EmptyStateCopyTable` key of the journal with no night (C1).
    package static let emptyCopyKey = "inboxWatchman"
    package static let emptyHint = "Use Watchman on a session strip, or Hand all running sessions to Watchman "
        + "in the menu bar."
    /// The journal narrowed to a session Watchman did nothing in.
    package static let emptySession = "Watchman has decided nothing in this session yet."
    package static let emptySessionHint = "Pick \(scopeAll) above to see every session."
    package static let loading = "Reading the journal…"
    package static let readFailed = "Couldn't read the journal. The decisions are stored; nothing was lost."
    /// Decide on a blocked task opened the whole journal instead of its question.
    package static func questionUnreadable(_ reason: String) -> String { "Could not open the question: \(reason)" }
    package static let retry = "Retry"

    package static func deciding(_ question: String) -> String {
        "Deciding: \(oneLine(question))"
    }

    /// The busy line while questions wait for their workbench's learning to
    /// end (tuning spec §3, D5): "Waiting for learning (42%): 3 questions";
    /// "Waiting for learning: 3 questions" while no percent is known yet
    /// (before the first status read).
    package static func waitingForLearning(percent: Int?, count: Int) -> String {
        let questions = "\(count) \(count == 1 ? "question" : "questions")"
        guard let percent else { return "Waiting for learning: \(questions)" }
        return "Waiting for learning (\(percent)%): \(questions)"
    }

    /// The busy line while they wait and background AI is paused: learning
    /// does not run then.
    package static let waitingForLearningPaused = "Waiting for learning — background AI is paused"

    // MARK: Home

    /// Home's one line (Home switches spec §5): "Night: 4 decisions · 1
    /// unsure · 2 merges wait for you"; "1 decision" in the singular; the
    /// unsure and merges parts left out at 0.
    package static func homeRow(_ counts: WatchmanNightCounts) -> String {
        let parts = homeRowParts(counts)
        return ([parts.decisions] + [parts.unsure, parts.merges].compactMap { $0 }).joined(separator: " · ")
    }

    /// `homeRow`'s parts, so the view can draw the unsure and merges parts amber.
    package static func homeRowParts(
        _ counts: WatchmanNightCounts
    ) -> (decisions: String, unsure: String?, merges: String?) {
        let decisions = "Night: \(counts.decided) \(counts.decided == 1 ? "decision" : "decisions")"
        let merges: String? = switch counts.merges {
        case ...0: nil
        case 1: "1 merge waits for you"
        default: "\(counts.merges) merges wait for you"
        }
        return (decisions, counts.unsure > 0 ? "\(counts.unsure) unsure" : nil, merges)
    }

    // MARK: Nights

    /// "Tonight" for the night now runs in, else "Night of 16 Nov".
    package static func nightTitle(_ start: Date, now: Date, calendar: Calendar) -> String {
        if start == WatchmanNight.start(of: now, calendar: calendar) { return tonight }
        return "Night of \(format(start, "d MMM", calendar))"
    }

    /// The night list's second line.
    package static func nightListLine(_ night: WatchmanNight, live: Bool) -> String {
        if night.hasOnlyCommands { return "\(night.items.count) \(night.items.count == 1 ? "command" : "commands")" }
        let counts = WatchmanNightCounts(night)
        if live { return "In progress · \(counts.decided) decided so far" }
        var parts = ["\(counts.decided) decided"]
        if counts.unsure > 0 {
            parts.append("\(counts.unsure) unsure")
        } else if counts.decided > 0 {
            parts.append("all sure")
        }
        if counts.waiting > 0 { parts.append("\(counts.waiting) waiting") }
        return parts.joined(separator: " · ")
    }

    /// The header's span: "01:40–07:30 · the Mac stayed awake" (no gap),
    /// "Since 01:40 · Watchman is on" (live), "01:40–07:30" otherwise.
    package static func nightSpan(_ night: WatchmanNight, live: Bool, calendar: Calendar) -> String {
        let items = night.items
        guard let first = items.first?.createdAt else { return "" }
        let from = format(first, "HH:mm", calendar)
        if live { return "Since \(from) · Watchman is on" }
        let last = items.map { $0.decidedAt ?? $0.createdAt }.max() ?? first
        let span = "\(from)–\(format(last, "HH:mm", calendar))"
        return night.gaps.isEmpty ? "\(span) · \(stayedAwake)" : span
    }

    package static func gapLine(_ gap: ClosedRange<Date>, calendar: Calendar) -> String {
        "the Mac slept from \(format(gap.lowerBound, "HH:mm", calendar)) to "
            + "\(format(gap.upperBound, "HH:mm", calendar)), nothing ran"
    }

    /// "Cost tonight $3.40" for tonight, else "Cost $3.40".
    package static func cost(_ usd: Double, tonight: Bool) -> String {
        let amount = String(format: "$%.2f", locale: Locale(identifier: "en_US_POSIX"), usd)
        return tonight ? "Cost tonight \(amount)" : "Cost \(amount)"
    }

    /// "2 unsure · 12 sure"; a part with nothing is left out.
    package static func decidedSummary(unsure: Int, sure: Int) -> String {
        var parts: [String] = []
        if unsure > 0 { parts.append("\(unsure) unsure") }
        if sure > 0 { parts.append("\(sure) sure") }
        return parts.joined(separator: " · ")
    }

    // MARK: Cards

    /// "acme-api · session 4 · 05:12".
    package static func place(_ item: WatchmanItem, calendar: Calendar) -> String {
        var parts: [String] = []
        if !item.workbenchName.isEmpty { parts.append(item.workbenchName) }
        if item.sessionID > 0 { parts.append("session \(item.sessionID)") }
        parts.append(format(item.decidedAt ?? item.createdAt, "HH:mm", calendar))
        return parts.joined(separator: " · ")
    }

    /// A waiting card's reason: "Parked: …", "Handed to you: …", or the
    /// failed step's error of a handover whose next session did not start.
    package static func waitingReason(_ item: WatchmanItem) -> String {
        if item.hasFailedStep { return oneLine(item.errorText) }
        if item.outcome == "handed" {
            return "Handed to you: \(oneLine(item.rationale.isEmpty ? item.choice : item.rationale))"
        }
        if item.isGuard { return guardReason(item) }
        return item.parkReason.isEmpty ? "Parked" : "Parked: \(oneLine(item.parkReason))"
    }

    /// What each limit of the guard is about, by the name `park_reason` stores: Go's `watchmanblock.limitWords`
    /// (`WatchmanJournalCopyTests` compares them), and the two that are Watchman's own to check.
    package static let limitWords = [
        "main_ref": "a change of the main branch or a merge",
        "tag": "a change of a version tag",
        "release": "a change of a release",
        "testflight": "a build sent to TestFlight",
        "force_push": "a change of a branch's history",
        "reset_shared": "a change of a branch's history",
        "send_pack": "a push that skips the checks",
        "delete_outside": "a delete outside the project",
        "outward": "something other people see",
        "standing_grant": "a change of the agent's own permissions",
        "key_files": "a file with keys or passwords",
        "system_files": "a change of a system file",
        "owner": "a command on your stop list",
        "unreadable": "a command that could not be read",
        "outside_folder": "a file outside the project"
    ]
    package static let stoppedByGuard = "Stopped by the guard"

    /// A stopped command's reason in plain words, never a limit's stored name.
    private static func guardReason(_ item: WatchmanItem) -> String {
        let reason = oneLine(item.parkReason)
        if let words = limitWords[reason] { return "Parked: \(words)" }
        // A sentence is Watchman's own ("Watchman cannot check commands"), and its title may say it already.
        guard reason.contains(" ") else { return stoppedByGuard }
        return oneLine(item.question).hasPrefix(reason) ? stoppedByGuard : "Parked: \(reason)"
    }

    /// The call of a guard's input it could not read, as Go stores it (`runWatchmanGuard`).
    package static let unreadInput = "the hook input or the owner's limits could not be read"

    /// A stop that waits, without Go's "<limit> — " before the call.
    private static func waitingGuardTitle(_ item: WatchmanItem, _ line: String) -> String {
        guard !item.parkReason.isEmpty, line.hasPrefix("\(item.parkReason) — ") else { return line }
        let call = String(line.dropFirst(item.parkReason.count + 3))
        return call.hasSuffix(unreadInput) ? "Watchman could not read a command or your limits" : call
    }

    /// A stall card's title (tuning spec §4b): the session, "#41 Ship task 3
    /// of the billing plan" ("Session 41" when it has no title).
    package static func stallTitle(_ item: WatchmanItem) -> String {
        let title = oneLine(item.sessionTitle)
        return title.isEmpty ? "Session \(item.sessionID)" : "#\(item.sessionID) \(title)"
    }

    /// A stall card's reason: the park reason Go stored, as written (either
    /// stall reason — 3 pings, or a ping not through for 9 minutes).
    package static func stallReason(_ item: WatchmanItem) -> String {
        let reason = oneLine(item.parkReason)
        return reason.isEmpty ? stalled : reason
    }

    /// A stall card's meta: "acme-api · 02:14 · stopped".
    package static func stallMeta(_ item: WatchmanItem, calendar: Calendar) -> String {
        var parts: [String] = []
        if !item.workbenchName.isEmpty { parts.append(item.workbenchName) }
        parts.append(format(item.decidedAt ?? item.createdAt, "HH:mm", calendar))
        parts.append(stopped)
        return parts.joined(separator: " · ")
    }

    /// The stall meta's last part.
    package static let stopped = "stopped"
    /// A stall item Go stored no reason for.
    package static let stalled = "The agent stopped"

    /// "confidence low · design"; the parts Watchman left empty are left out.
    package static func meta(_ item: WatchmanItem) -> String {
        var parts: [String] = []
        if !item.confidence.isEmpty { parts.append("confidence \(item.confidence)") }
        parts.append(item.category.isEmpty || item.category == item.kind ? kindName(item.kind) : item.category)
        return parts.joined(separator: " · ")
    }

    /// What became of the decision (phase 2 tracks the decision only, not
    /// a merge: a v1 limit).
    package static func outcome(_ item: WatchmanItem) -> String {
        if let title = item.guardTitle { return title }
        if item.delivery == "no_session" { return sessionEnded }
        if let line = lineOutcome(item) { return line }
        switch item.outcome {
        case "owner_first": return ownerFirst
        case "superseded": return superseded
        case "approved": return "Approved the review round"
        case "changes": return "Asked for changes in the review round"
        case "merged": return item.choice.isEmpty ? "Merged" : "Merged \(item.choice)"
        case "deferred_to_end": return "Waits for the last task"
        case "overridden": return "Reopened after Watchman closed it"
        case "parked", "handed": return waitingReason(item)
        default:
            if item.kind == "relevance" { return closedTask(item) }
            return item.kind == "drive" ? "Target finished" : "Answered in the session"
        }
    }

    /// The Mac journal's line on a stopped command: what became of it and,
    /// refused or not checked, why. Only there: the reason may quote the
    /// command, so the phone, the goal chat and the timeline have the title
    /// alone.
    package static func commandNote(_ item: WatchmanItem) -> String {
        let title = outcome(item)
        guard item.isGuard, item.choice == "deny" else { return title }
        let reason = oneLine(item.errorText.isEmpty ? item.rationale : item.errorText)
        return reason.isEmpty ? title : "\(title): \(reason)"
    }

    /// An answer or a review round whose line has not reached the session
    /// for sure (`delivery` `unknown` or `held`, P18/P25); nil for any other
    /// outcome — a parked or handed item keeps its reason.
    private static func lineOutcome(_ item: WatchmanItem) -> String? {
        let review: Bool
        switch item.outcome {
        case "answered": review = false
        case "approved", "changes": review = true
        default: return nil
        }
        switch item.delivery {
        case "unknown": return mayNotHaveReached
        case "held": return review ? reviewedWaiting : answeredWaiting
        default: return nil
        }
    }

    /// Delivery `unknown`: the line went through the session's channel,
    /// which did not confirm it; it is not sent again.
    package static let mayNotHaveReached = "may not have reached the session"
    /// Delivery `held`: answered, the line not in the session yet.
    package static let answeredWaiting = "Answered, waiting to reach the session"
    /// Delivery `held` of a review round.
    package static let reviewedWaiting = "Reviewed, waiting to reach the session"

    /// A task check that closed a task: what it was before.
    private static func closedTask(_ item: WatchmanItem) -> String {
        switch item.choice {
        case "done": "Closed the task — marked done"
        case "obsolete": "Closed the task — obsolete"
        default: "Closed the task"
        }
    }

    package static func kindName(_ kind: String) -> String {
        switch kind {
        case "ask": "ask"
        case "review_doc": "spec review"
        case "review_code": "code review"
        case "permission": "permission"
        case "handover": "handover"
        case "check": "check"
        case "guard": "finish"
        case "merge": "Merge"
        case "relevance": "Task check"
        case "drive": "Target"
        default: kind
        }
    }

    /// The card's question line: its first line, or the kind when Watchman stored none.
    package static func question(_ item: WatchmanItem) -> String {
        let line = oneLine(item.question)
        if line.isEmpty { return kindName(item.kind).capitalizedFirst }
        // A stopped command's names the command.
        guard item.isGuard else { return line }
        return HiddenCharacters.visible(item.waitsForOwner ? waitingGuardTitle(item, line) : line)
    }

    // MARK: Feedback (OK, Correct…, Open session, check done)

    package static let ok = "OK"
    package static let correct = "Correct…"
    package static let openSession = "Open session"
    package static let markDone = "Mark done"
    package static let okGiven = "You marked this OK — Watchman learns from it"
    package static let undo = "Undo"
    /// The card's line once the owner reopened a task Watchman closed.
    package static let undone = "You reopened this task — Watchman will not close it again"
    /// The action line when Undo found the close no longer standing.
    package static let undoNothing = "This task changed after Watchman closed it, so there is nothing to undo."
    package static let sending = "Sending your correction…"

    /// The card's line once the owner corrected it.
    package static func corrected(_ text: String) -> String {
        "You corrected: \(oneLine(text))"
    }

    /// Where the correction went (`SessionLineDelivery.Delivery`).
    package static func sentToSession(_ sessionID: Int64) -> String {
        "Sent to session \(sessionID)"
    }

    package static func typedIntoSession(_ sessionID: Int64, lookFirst: String? = nil) -> String {
        if let lookFirst { return "Typed into session \(sessionID), not sent. \(lookFirst)" }
        return "Typed into session \(sessionID) — press Return there to send it"
    }

    package static func returnHeldInSession(_ sessionID: Int64) -> String {
        "Typed into session \(sessionID) — \(WorkchatOutgoing.goesByItself)"
    }

    package static func ownerReturnedInSession(_ sessionID: Int64) -> String {
        "Typed into session \(sessionID) — \(WorkchatOutgoing.ownerPressedReturn)"
    }

    /// Nobody here saw whether the line went: never "Not sent", never sent again.
    package static func mayHaveReached(_ sessionID: Int64) -> String {
        "Session \(sessionID) did not confirm it: it may have been sent"
    }

    package static func copiedForSession(_ sessionID: Int64) -> String {
        "On the clipboard — paste it into session \(sessionID)"
    }

    package static func heldForSession(_ sessionID: Int64) -> String {
        "Waiting to go into session \(sessionID) — it is on a permission prompt"
    }

    /// The courier's line, held by its session (a permission prompt, the owner's text in the prompt): it goes on a
    /// later sweep.
    package static func waitingForSession(_ sessionID: Int64) -> String {
        "Waiting to go into session \(sessionID)"
    }

    package static func startedSession(_ sessionID: Int64) -> String {
        "Started session \(sessionID) with your correction"
    }

    /// A phone's correction found unsent past the day the app sends one in on its own.
    package static let waitedTooLong = "it waited over a day for this Mac"
    /// A correction written on this Mac found unsent on a fresh read (never sent on its own, #2732 H2).
    package static let appQuit = "the app quit before it went"
    /// Why the courier did not type a phone's correction (#2732 H2, H3); the owner's Retry sends it.
    package static let phoneMayNotType = "this iPhone may not type into sessions"
    package static let grantsUnread = "this Mac could not read the iPhone's permissions"
    package static let sessionNotRunning = "its session is not running on this Mac"
    package static let noPaste = "its session cannot take a pasted line"
    /// The courier's line was cut off mid-way (the session host lost): it may or may not be in the prompt.
    package static func cutOff(_ sessionID: Int64) -> String {
        "the line to session \(sessionID) was cut off and may be in its prompt"
    }
    /// Correct… lost to another judgement of the same decision.
    package static let alreadyJudged = "This decision was already judged; your text is kept here."
    /// OK lost to another judgement of the same decision.
    package static let judgedElsewhere = "This decision was already judged."

    /// A held correction's session stopped before it went.
    package static let sessionStopped = "the session stopped before it went"

    /// An OK, Mark done or correction the database refused.
    package static func saveFailed(_ reason: String) -> String {
        "Couldn't save: \(reason)"
    }

    /// A correction stored but not delivered; the card offers `retry`.
    package static func notSent(_ reason: String) -> String {
        "Not sent — \(reason)"
    }

    // MARK: The Correct… sheet

    package static let correctTitle = "Correct this decision"
    package static let correctQuestion = "What would you have decided?"
    package static let cancel = "Cancel"
    package static let sendCorrection = "Send Correction"
    package static let teaches = "Your answer also teaches Watchman."

    /// Where the correction goes: the live session, else a new one on the
    /// item's target (or its workbench) — in the owner's name, not armed.
    package static func correctNote(_ item: WatchmanItem, sessionAlive: Bool) -> String {
        if sessionAlive, item.sessionID > 0 {
            return "Your correction goes to session \(item.sessionID) as a typed line. \(teaches)"
        }
        let place = item.targetID > 0 ? "#\(item.targetID)" : (item.workbenchName.isEmpty ? "the workbench" : item.workbenchName)
        let ended = item.sessionID > 0 ? "Session \(item.sessionID) has ended" : "No session is running"
        return "\(ended), so a new session starts on \(place) with your correction. \(teaches)"
    }

    /// The line the session gets: what was decided, then the owner's words
    /// (one line, as every delivered line).
    package static func correctionLine(_ item: WatchmanItem, text: String) -> String {
        let words = text.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
            .joined(separator: " ")
        var context = "Watchman decided \"\(question(item))\""
        if !item.choice.isEmpty { context += " as \"\(oneLine(item.choice))\"" }
        return "\(context) while I was away. My correction: \(words)"
    }

    /// "14:10" in `calendar`'s zone.
    package static func time(_ date: Date, calendar: Calendar) -> String {
        format(date, "HH:mm", calendar)
    }

    /// "9 Dec".
    package static func day(_ date: Date, calendar: Calendar) -> String { format(date, "d MMM", calendar) }

    // MARK: - Private

    private static func oneLine(_ text: String) -> String {
        text.split(whereSeparator: \.isNewline).first.map { $0.trimmingCharacters(in: .whitespaces) } ?? ""
    }

    /// One formatter per pattern, calendar and zone, made once.
    nonisolated(unsafe) private static var formatters: [String: DateFormatter] = [:]
    private static let formattersLock = NSLock()

    private static func format(_ date: Date, _ pattern: String, _ calendar: Calendar) -> String {
        formattersLock.lock()
        defer { formattersLock.unlock() }
        let key = "\(pattern)|\(calendar.identifier)|\(calendar.timeZone.identifier)"
        if let formatter = formatters[key] { return formatter.string(from: date) }
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = pattern
        formatters[key] = formatter
        return formatter.string(from: date)
    }
}

private extension String {
    var capitalizedFirst: String { prefix(1).uppercased() + dropFirst() }
}
