import Foundation
import WatchtowerInterface

/// Every string of Watchman's arming controls (spec
/// `docs/superpowers/specs/2026-11-16-watchman-design.md` §2, §5, D21, D47):
/// the session strip, the target panel, the tray items and the arm sheet,
/// with the instruction field of the tuning spec
/// (`docs/superpowers/specs/2026-11-21-watchman-tuning-design.md` §2, D8).
/// The spec's verbatim copy is pinned by `WatchmanArmingCopyTests`.
package enum WatchmanArmingCopy {
    // MARK: Controls

    package static let handTo = "Watchman"
    package static let takeBack = "Take back"
    package static let handHelp = "Watchman answers for this session until you take it back; "
        + "every decision lands in the Inbox's Watchman journal"
    package static let takeBackHelp = "Take this session back from Watchman"
    /// "#4", "#4 and #7", "#4, #7 and #9".
    private static func names(_ targets: [Int64]) -> String {
        let names = targets.map { "#\($0)" }
        guard let last = names.last, names.count > 1 else { return names.first ?? "" }
        return "\(names.dropLast().joined(separator: ", ")) and \(last)"
    }

    /// "back on its panel", or "their panels" for several targets.
    private static func panels(_ targets: [Int64]) -> String {
        targets.count > 1 ? "their panels" : "its panel"
    }

    /// A session under armed targets, maybe also handed over itself: every
    /// source that keeps it Watchman's, and where each is taken back.
    package static func viaTargetHelp(targets: [Int64], direct: Bool) -> String {
        let takeBack = "take \(names(targets)) back on \(panels(targets))"
        guard direct else { return "Handed over through \(names(targets)) — \(takeBack)" }
        let listed = targets.map { "#\($0)" }.joined(separator: ", ")
        return "Handed over through \(listed) and directly — Take back here removes the direct hand-over; \(takeBack)"
    }

    /// Take back on a session also covered by armed targets.
    package static func takeBackDirectHelp(targets: [Int64]) -> String {
        "Takes back only this session's own hand-over; "
            + "\(names(targets)) still \(targets.count > 1 ? "hand" : "hands") it to Watchman"
    }

    /// The menu's line over Take back, for the same session.
    package static func alsoThroughTargets(_ targets: [Int64]) -> String {
        "Also handed over through \(names(targets)): take \(targets.count > 1 ? "them" : "it") back on \(panels(targets)) too"
    }

    /// After Take back of a finished session under armed targets: nothing
    /// else on the session shows that Watchman still acts for it. No word of
    /// merging: the project's `auto_merge` may leave that to the owner.
    package static func targetsStillArmed(_ targets: [Int64]) -> String {
        let (are, them) = targets.count > 1 ? ("are", "them") : ("is", "it")
        return "\(names(targets)) \(are) still handed over: take \(them) back on \(panels(targets)) too, "
            + "or Watchman keeps working on it"
    }

    /// A sub-session covered through the session above it: who keeps it
    /// Watchman's, and where that is taken back.
    package static func throughSessionHelp(_ through: WatchmanArmedState.Through, direct: Bool) -> String {
        let session = "session \(through.session)"
        if direct {
            return "Handed over through \(session) and directly — Take back here removes the direct hand-over; "
                + "take \(session) back there"
        }
        guard !through.targets.isEmpty else { return "Handed over through \(session) — take it back there" }
        let targets = names(through.targets)
        return "Handed over through \(session), under \(targets) — take \(targets) back on \(panels(through.targets))"
    }

    /// Take back on a session its parent covers as well.
    package static func takeBackDirectHelp(session: Int64) -> String {
        "Takes back only this session's own hand-over; session \(session) still hands it to Watchman"
    }

    /// The menu's line over Take back, for the same session.
    package static func alsoThroughSession(_ session: Int64) -> String {
        "Also handed over through session \(session): take it back there too"
    }

    /// What else hands this session over beside its own row, or instead of it;
    /// nil when nothing does.
    package static func throughHelp(_ state: WatchmanArmedState) -> String? {
        guard state.targets.isEmpty else { return viaTargetHelp(targets: state.targets, direct: state.ownRow) }
        return state.through.map { throughSessionHelp($0, direct: state.ownRow) }
    }

    /// Go's `watchmangoal.ReleasedLine`: the sessions a check-in had replaced,
    /// whose own hand-over went with this Take back.
    package static func releasedLine(_ sessions: [Int64]) -> String {
        "Released with it: \(sessionList(sessions))"
    }

    /// Go's `watchmangoal.RestoredLine`: the same sessions after Undo.
    package static func restoredLine(_ sessions: [Int64]) -> String {
        "Back with Watchman too: \(sessionList(sessions))"
    }

    private static func sessionList(_ sessions: [Int64]) -> String {
        sessions.map { "session \($0)" }.joined(separator: ", ")
    }

    /// The Watchman view's link to a covering target.
    package static func openTarget(_ target: Int64) -> String { "Open #\(target) on the board" }

    /// "since 01:40"; just "on" without a time. No mode word (tuning D8:
    /// "Sleep" meant nothing to the owner).
    package static func since(_ since: Date?, calendar: Calendar = .current) -> String {
        guard let since else { return "on" }
        return "since \(clock(since, calendar))"
    }

    /// What a split pane's strip leaves out of the texts below.
    package static let stripPrefix = "Watchman · "

    /// The strip's chip: "Watchman · since 01:40", "Watchman · on".
    package static func stripArmed(since: Date?, calendar: Calendar = .current) -> String {
        "\(stripPrefix)\(self.since(since, calendar: calendar))"
    }

    /// The strip's chip while the session's workbench is still learning
    /// (tuning spec §3): "Watchman · learning 42%".
    package static func stripLearning(percent: Int) -> String {
        "\(stripPrefix)learning \(percent)%"
    }

    /// The strip's button once the goal is reached.
    package static let stripReached = stripPrefix + "goal reached"
    /// The same in the one place it takes beside the mode button; the help and VoiceOver say `stripReached`.
    package static let stripReachedShort = "Goal reached"

    /// The strip's button while Watchman has the session with its goal: "Watchman · 7/10 tasks · 10 h". Without tasks
    /// only the time, without a time only the count.
    package static func stripGoal(_ goal: WatchmanArmedState.Progress, since: Date?, now: Date) -> String {
        guard !goal.isReached else { return stripReached }
        let count = goal.tasks > 0 ? "\(goal.merged)/\(goal.tasks) tasks" : nil
        let parts = [count, since.map { elapsed(since: $0, now: now) }].compactMap(\.self)
        return stripPrefix + (parts.isEmpty ? "on" : parts.joined(separator: " · "))
    }

    /// "12 min", "6 h", "3 d": whole units, never negative.
    package static func elapsed(since: Date, now: Date) -> String {
        let minutes = max(0, Int(now.timeIntervalSince(since) / 60))
        if minutes < 60 { return "\(minutes) min" }
        let hours = minutes / 60
        return hours < 48 ? "\(hours) h" : "\(hours / 24) d"
    }

    package static let menuGoal = "Goal and criteria…"
    package static let goalTitle = "Goal and criteria"
    package static let goalLabel = "Goal"
    package static let criteriaLabel = WatchmanGoalProgress.doneWhen
    package static let addCriterion = "Add"
    package static let removeCriterion = "Remove"
    package static let criterionPlaceholder = "What must be true"
    package static let drafting = "Drafting…"
    package static let draftFailed = "Couldn't draft — write them yourself"
    /// Go's `watchmangoal.ErrEmpty` and `ErrStale`.
    package static let needsGoal = "Hand over needs a goal and a criterion"
    package static let changedElsewhere = "Changed elsewhere — reload"
    package static let reload = "Reload"
    package static let reloadHelp = "Shows the goal stored now in place of what is typed here"
    package static let sessionGone = "the session is gone"
    package static let targetGone = "the target is gone"
    /// The choice was stored and reset elsewhere before the arm.
    package static let mergingUnset = "Who merges was reset elsewhere. Check it, then hand over again."
    /// The project got its own choice, and not the one picked here.
    package static let mergingSetElsewhere = "Who merges is already set on this project, as shown. Check it, then confirm again."
    /// The setting was read only at the confirm, and nobody chose yet.
    package static let mergingToChoose = "Choose who merges on this project, then confirm again."
    /// Go's `ErrReviewsChanged`: the project stored another approver than
    /// the one picked here.
    package static let reviewsSetElsewhere = "Who approves was set elsewhere. Check it, then hand over again."
    /// Go's `ErrReviewsUnset`: the choice was removed before the arm.
    package static let reviewsToChoose = "Choose who approves the design, the spec and the plan, then hand over again."
    /// The block above the merging row on a first hand-over.
    package static let reviewsQuestion = "Who approves on this project"
    /// How Go's `ErrTakenBack` begins.
    package static let takenBackRefusal = "This session was taken back after this"
    package static let goalTakenBack = "Not saved: this session was taken back. Reload to keep a goal on its target without handing it over."
    /// The same for a session without a target: nowhere to keep a goal.
    package static let goalTakenBackNoTarget = "Not saved: this session was taken back. Hand it over again to give it a goal."
    package static let mergingQuestion = "Who merges on this project"
    package static let projectSettings = "Project settings"
    /// An SF Symbol name: the merging line.
    package static let mergingIcon = "arrow.triangle.merge"

    package static func goalReadFailed(_ error: String) -> String { "Could not read the goal: \(error)" }
    package static func mergingUnread(_ error: String) -> String { "Could not read who merges on this project: \(error)" }
    package static func reviewsUnread(_ error: String) -> String {
        "Could not read who approves on this project: \(error)"
    }
    package static func criterionRepeats(_ text: String) -> String { "Criterion repeats: \(text)" }
    package static func goalTooLong(_ count: Int) -> String {
        "The goal has \(count) characters, at most \(WatchmanArmSheetModel.maxGoal) are kept"
    }
    package static func criterionTooLong(_ count: Int) -> String {
        "A criterion has \(count) characters, at most \(WatchmanArmSheetModel.maxCriterion) are kept"
    }
    package static func tooManyCriteria(_ count: Int) -> String {
        "\(count) criteria, at most \(WatchmanArmSheetModel.maxCriteria) are kept"
    }

    package static func mergingChoice(_ choice: WatchmanMergeChoice) -> String {
        switch choice {
        case .off: "I merge — Watchman stops at a reviewed, green branch"
        case .umbrella: "Watchman merges tasks into the umbrella; I merge into main"
        case .all: "Watchman merges everything, main included"
        }
    }

    package static func mergingLine(_ choice: WatchmanMergeChoice) -> String {
        switch choice {
        case .off: "Merging on this project: you merge; Watchman stops at a reviewed, green branch."
        case .umbrella:
            "Merging on this project: Watchman merges tasks into the umbrella; the umbrella into main stays yours."
        case .all: "Merging on this project: Watchman merges everything, main included."
        }
    }

    package static let menuJournal = "Journal"
    package static let sessionIsYours = "Session is yours"
    package static let undo = "Undo"
    package static let toggleHeldHelp = "Watchman has this session — Take back to switch"
    /// What gives the terminal of a session Watchman has back to the owner:
    /// the session's own Take back, its targets', its parent's, or all of them. With
    /// `note`, the line left for the owner in that terminal; without, why ⌃` is off.
    package static func takeBackFirst(_ state: WatchmanArmedState, note: String? = nil) -> String {
        let targets = state.ownRow || !state.targets.isEmpty ? state.targets : state.through?.targets ?? []
        guard !targets.isEmpty || state.through != nil else {
            return note.map { "Take back first. \($0)" } ?? toggleHeldHelp
        }
        let way = if targets.isEmpty, let through = state.through {
            state.ownRow ? "Take back both this session and session \(through.session) first."
                : "Take session \(through.session) back first."
        } else if !state.ownRow {
            "Take \(names(targets)) back on \(panels(targets)) first."
        } else if targets.count > 1 {
            "Take back this session, \(names(targets)) (on their panels) first."
        } else {
            "Take back both this session and \(names(targets)) (on its panel) first."
        }
        return note.map { "\(way) \($0)" } ?? way
    }

    package static let paneTitle = "Watchman has this session"

    /// What Go refuses an Undo with: whole sentences, shown as they are.
    private static let undoRefusals: Set = [
        "Too late to undo", "Already with Watchman", "The session is finished", "Not an agent session"
    ]

    package static func undoFailed(_ reason: String) -> String {
        undoRefusals.contains(reason) ? reason : "Undo did not run: \(reason)"
    }

    /// The target panel's line: "Watchman has this target · since 01:40";
    /// without a time just "Watchman has this target".
    package static func targetArmed(since: Date?, calendar: Calendar = .current) -> String {
        guard let since else { return "Watchman has this target" }
        return "Watchman has this target · \(self.since(since, calendar: calendar))"
    }

    package static func targetArmedCaption(target: Int64) -> String {
        "Answers for you in every session under #\(target): the running ones and the ones started under it."
    }

    package static func targetUnarmedCaption(target: Int64) -> String {
        "Watchman answers for you in every session under #\(target) until you take it back."
    }

    package static func armFailed(_ message: String) -> String {
        "Couldn't hand it to Watchman: \(message)"
    }

    package static func takeBackFailed(_ message: String) -> String {
        "Couldn't take it back: \(message)"
    }

    /// `sidecar_error`: the arming is written; the guard's fallback file
    /// follows at the daemon's next cycle.
    package static let sidecarNote = "Handed to Watchman; its guard file is rewritten at the daemon's next cycle"
    /// `disarm`'s `sidecar_error`.
    package static let takeBackSidecarNote = "Taken back; its guard file is rewritten at the daemon's next cycle"
    /// A verb's stdout that is not its JSON reply.
    package static let replyUnreadable = "the reply could not be read"
    /// `arm` exited 0 but its reply could not be read: the status says.
    package static let rereading = "Watchman's reply could not be read; rereading its state"
    package static let retry = "Retry"

    /// The controls could not read `watchman status`.
    package static func statusReadFailed(_ message: String) -> String {
        "Couldn't read Watchman's state: \(message)"
    }

    package static func acceptRisk(repos: Int) -> String {
        repos > 1 ? "Accept for these repositories" : "Accept for this repository"
    }
    package static let acceptRiskHelp = "Stops this warning for good. Watchman's own guard on this Mac still blocks an agent's merge."
    package static func acceptFailed(_ message: String) -> String { "Could not accept: \(message)" }
    package static let showNotices = "Show the whole text"

    /// What stays under a control after a successful arm: the D21 line when
    /// analytics was turned on, the warnings, the sidecar note.
    package static func armedNotice(_ reply: WatchmanArmReply) -> String? {
        var lines: [String] = []
        if reply.analyticsTurnedOn { lines.append(analyticsLine) }
        if !reply.restored.isEmpty { lines.append(restoredLine(reply.restored)) }
        lines += reply.warnings
        if !reply.sidecarError.isEmpty { lines.append(sidecarNote) }
        return lines.isEmpty ? nil : lines.joined(separator: "\n")
    }

    // MARK: Menu bar

    package static let trayHandAll = "Hand all running sessions to Watchman"
    /// Shown while the daemon is stopped (the journal's line).
    package static let daemonStopped = "Watchman is not running — the daemon is stopped"

    /// The tray's Watchman status line; nil before a status was read.
    /// "Watchman · since 01:40 · 3 sessions", "Watchman · Off". A session whose goal another one shows (`umbrella` in
    /// `armings`) is not counted; before the arming was read (nil) every session is.
    package static func trayStatus(
        _ status: WatchmanStatus?, armings: [Int64: WatchmanArmedState]? = nil, calendar: Calendar = .current
    ) -> String? {
        guard let status else { return nil }
        guard status.mode != .off else { return "Watchman · Off" }
        if status.daemon == .stopped { return daemonStopped }
        let count = status.armedSessions.keys.count { armings?[$0]?.umbrella == nil }
        let sessions = count == 1 ? "1 session" : "\(count) sessions"
        return "Watchman · \(since(status.modeSince, calendar: calendar)) · \(sessions)"
    }

    // MARK: Instruction (tuning spec §2)

    /// The most the field keeps: Go clips the stored text to as many runes.
    package static let instructionMaxCharacters = 2000
    /// The count shows past this many characters.
    package static let instructionCounterFrom = 1800
    /// The most UTF-8 bytes a text may have before any trim or clip: Go's
    /// `db.WatchmanInstructionMaxBytes` refuses a bigger instruction file, and
    /// the Settings Goal Save refuses the same text (#2727).
    package static let instructionMaxBytes = 64 << 10
    /// The blanks Go trims (`strings.TrimSpace`, `unicode.IsSpace`), so a
    /// text trims here as it trims there: U+200B and U+FEFF are not among them.
    package static let goSpace: CharacterSet = {
        var set = CharacterSet(charactersIn: "\t\n\u{0B}\u{0C}\r \u{85}\u{A0}\u{1680}\u{2028}\u{2029}\u{202F}\u{205F}\u{3000}")
        set.insert(charactersIn: "\u{2000}"..."\u{200A}")
        return set
    }()

    /// `text` trimmed as Go's `strings.TrimSpace` trims it.
    package static func goTrimmed(_ text: String) -> String {
        text.trimmingCharacters(in: goSpace)
    }
    package static let fieldLabel = "Instruction for Watchman (optional)"
    package static let placeholder = "What this session is for, what to prefer, what to leave to you — "
        + "e.g. \"ship task 3 only; ask me before touching the schema\""
    /// The short sheet's and the tray sheet's title and confirm.
    package static let shortTitle = "Hand to Watchman"
    package static let handOver = "Hand over"
    package static let cancel = "Cancel"
    /// The edit sheet's title (from Instruction… on the chip or the panel).
    package static let editTitle = "Instruction for Watchman"
    package static let save = "Save"
    package static let instructionButton = "Instruction…"
    /// An SF Symbol name: the Instruction… button.
    package static let instructionIcon = "text.quote"

    package static func saveFailed(_ error: String) -> String {
        "Could not save: \(error)"
    }

    /// "1912 / 2000".
    package static func counter(_ count: Int) -> String {
        "\(count) / \(instructionMaxCharacters)"
    }

    /// The counter under the field: only past `instructionCounterFrom`
    /// characters of the text as Go stores it (trimmed, counted in runes).
    package static func counter(for text: String) -> String? {
        let count = goTrimmed(text).unicodeScalars.count
        return count > instructionCounterFrom ? counter(count) : nil
    }

    /// The text the field keeps: at most `instructionMaxCharacters` runes
    /// counted as the counter and Go count them (after the leading blanks;
    /// the trailing ones go with the cut).
    package static func clipped(_ text: String) -> String {
        guard goTrimmed(text).unicodeScalars.count > instructionMaxCharacters
        else { return text }
        let lead = text.unicodeScalars.prefix { goSpace.contains($0) }.count
        var scalars = String.UnicodeScalarView()
        scalars.append(contentsOf: text.unicodeScalars.prefix(lead + instructionMaxCharacters))
        return String(scalars)
    }

    /// Save on an empty field while the stored text could not be read: an
    /// empty file would clear a text the owner never saw.
    package static let instructionUnread = "Watchman's stored instruction could not be read, so an empty one "
        + "would erase it unseen — type the new instruction, or Cancel"
    /// Save on an empty field, the stored text read again and found: the
    /// sheet now shows it, so emptying it clears a text the owner saw.
    package static let instructionShown = "Watchman's stored instruction is in the field now — "
        + "empty it and Save to clear it"
    /// A confirm while the same scope's hand-over or Take back still runs.
    package static let armInProgress = "Watchman is still handing this over or taking it back — try again in a moment"

    /// The chip's tooltip: the instruction's first non-blank line; nil
    /// without one.
    package static func instructionHelp(_ text: String) -> String? {
        text.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
    }

    /// The sheet's subject: "#41 Ship task 3 of the billing plan"; a target
    /// or session the app has no title for by its id.
    package static func subject(_ scope: WatchmanArmScope, title: String?) -> String {
        let id: Int64
        switch scope {
        case let .session(sessionID): id = sessionID
        case let .target(targetID): id = targetID
        case .allRunning: return ""
        }
        if let title, !title.isEmpty { return "#\(id) \(title)" }
        if case .target = scope { return "Target #\(id)" }
        return sessionFallback(id)
    }

    // MARK: Arm sheet

    /// D21, verbatim.
    package static let analyticsLine = "Agent analytics turned on — Watchman learns from your sessions"
    /// The first-time sheet's learning line (tuning spec §3): how much
    /// Watchman learns first and what happens to questions asked meanwhile —
    /// the sheet's one line about learning.
    package static func learningLine(_ estimate: WatchmanEstimate?) -> String {
        let first = estimate.map {
            "Watchman learns this workbench first (about \(WatchmanSettingsCopy.count($0.decisions)) decisions)."
        } ?? "Watchman learns this workbench first."
        return first + " Questions asked meanwhile wait and are decided once it finishes — or answer them yourself."
    }

    package static let limitsLine = "Merging to main, messages to people and releases stay yours: Watchman parks them."
    /// The same on a project where Watchman merges into main too.
    package static let limitsLineMergesMain = "Messages to people and releases stay yours: Watchman parks them."
    /// The accepted residual risks of spec §5 item 4: the spec's two
    /// examples, then a pointer to the guide's full list.
    package static let residualRisk = "Not caught: deleting files outside the worktree from a script, "
        + "or messaging people from a script with its own token; more in Hand a session to Watchman in the guide."
    /// The branch-protection check's line as the CLI prints it (spec §5 item 2).
    package static let protectionWarning = "main is not protected on GitHub — an agent's gh pr merge cannot be stopped here"
    package static let sheetBody = "Watchman answers for you in the sessions you hand it, whether you are here or "
        + "not, until you take them back. Every decision lands in the Inbox's Watchman journal with its reason."

    /// `name`: the session's number, or a target's workbench.
    package static func sheetTitle(_ name: String) -> String {
        "Hand \(name) to Watchman?"
    }

    /// The tray found no running agent session.
    package static let nothingToHandOver = "Nothing to hand over: no agent session is running"
    /// Agent sessions run, and Watchman has each of them.
    package static let allHeld = "Nothing to hand over: Watchman already has every running session"
    /// The CLI did not list the running sessions, so the set cannot be confirmed.
    package static let updateCLI = "Update Watchtower's command-line tool to hand every running session to Watchman"
    /// `--only` ids that were not armed.
    package static func droppedLine(_ ids: [Int64]) -> String {
        "Not handed over (no longer running): " + ids.map { "#\($0)" }.joined(separator: ", ")
    }

    /// The sheet's list header: "Hands over 2 sessions:".
    package static func sessionsHeader(_ count: Int) -> String {
        count == 1 ? "Hands over 1 session:" : "Hands over \(count) sessions:"
    }

    /// The tray's running sessions whose target has no goal.
    package static func leftOutLine(_ count: Int) -> String {
        count == 1
            ? "1 running session has no goal yet, so it is left out. Hand it over from the session itself."
            : "\(count) running sessions have no goal yet, so they are left out. Hand each over from the session itself."
    }

    /// The tray's running sessions with a goal, in projects where nobody
    /// chose who merges.
    package static func leftOutMergingLine(_ count: Int) -> String {
        count == 1
            ? "1 running session is left out: who merges on its project is not chosen yet. Hand it over from the session itself."
            : "\(count) running sessions are left out: who merges on their project is not chosen yet. "
                + "Hand each over from the session itself."
    }

    /// The tray's running sessions with a goal, in projects where nobody
    /// chose who approves. Under the no-goal line.
    package static func leftOutReviewsLine(_ count: Int) -> String {
        count == 1
            ? "1 running session is on a project where you have not chosen who approves, so it is left out. "
                + "Hand it over from the session itself."
            : "\(count) running sessions are on projects where you have not chosen who approves, so they are left out. "
                + "Hand each over from the session itself."
    }

    /// The instruction typed before Project settings, over one stored since:
    /// its beginning is enough to know it.
    package static func instructionChanged(_ stored: String) -> String {
        let text = goTrimmed(stored)
        if text.isEmpty { return "The stored instruction was cleared elsewhere. Hand over stores the one typed here." }
        let shown = text.count > 300 ? text.prefix(300) + "…" : text[...]
        return "The stored instruction was changed elsewhere to “\(shown)”. Hand over replaces it with the one typed here."
    }

    /// A session the app has no title for.
    package static func sessionFallback(_ id: Int64) -> String { "Session \(id)" }

    /// The tray's sheet after the running set changed while it was open.
    /// The tray's confirm found Watchman merging into main on another set of
    /// projects than the sheet said.
    package static let mergingChanged = "Who merges changed on a project since this opened — check what stays yours, then hand over again."
    /// An instruction typed before Project settings, the stored one unread
    /// on return.
    package static let instructionNotRead = "The stored instruction could not be read, so it may have changed elsewhere. "
        + "Hand over replaces it with the one typed here."
    package static let sessionsChanged = "The sessions to hand over changed since this opened — this is the new set."

    private static func clock(_ date: Date, _ calendar: Calendar) -> String {
        let parts = calendar.dateComponents([.hour, .minute], from: date)
        return String(format: "%02d:%02d", parts.hour ?? 0, parts.minute ?? 0)
    }
}

/// The running sessions the tray leaves out, each counted once.
package struct WatchmanLeftOut: Equatable, Sendable {
    package var noGoal: Int
    package var mergingUnset: Int
    /// With a goal and a merge choice, but who approves is not chosen.
    package var reviewsUnset: Int

    package init(noGoal: Int = 0, mergingUnset: Int = 0, reviewsUnset: Int = 0) {
        (self.noGoal, self.mergingUnset, self.reviewsUnset) = (noGoal, mergingUnset, reviewsUnset)
    }

    package var isEmpty: Bool { noGoal == 0 && mergingUnset == 0 && reviewsUnset == 0 }

    package var lines: [String] {
        (noGoal > 0 ? [WatchmanArmingCopy.leftOutLine(noGoal)] : [])
            + (reviewsUnset > 0 ? [WatchmanArmingCopy.leftOutReviewsLine(reviewsUnset)] : [])
            + (mergingUnset > 0 ? [WatchmanArmingCopy.leftOutMergingLine(mergingUnset)] : [])
    }
}

/// An unprotected main branch the owner may accept: the warning's text and
/// the repositories it is about.
package struct WatchmanProtectionRisk: Equatable, Sendable {
    package let warning: String
    package let repos: [String]
}

extension WatchmanArmReply {
    package var protectionRisk: WatchmanProtectionRisk? {
        protectionWarning.isEmpty || protectionRepos.isEmpty
            ? nil : WatchmanProtectionRisk(warning: protectionWarning, repos: protectionRepos)
    }
}

/// What the arm sheet shows: a hand-over after its `watchman arm --check`
/// reply, or the instruction's edit sheet. Every hand-over opens it, so the
/// owner can give the session an instruction (tuning spec §2).
package struct WatchmanArmSheetContent: Equatable, Sendable {
    package enum Mode: Equatable, Sendable {
        /// A first hand-over on a workbench, or one the check warns about:
        /// what turns on, the limits and the warnings, then the field.
        case firstTime
        /// Every later hand-over of a session or a target: its subject and
        /// the field.
        case short
        /// Instruction… on an armed chip or panel: the field and Save.
        case edit
        /// Goal and criteria… on an armed session: the goal's fields and
        /// Save, no instruction.
        case goal
        /// The tray's every running session: the list and the field; an
        /// empty field keeps each session's stored instruction.
        case tray
    }

    package struct Line: Equatable, Hashable, Sendable {
        /// An SF Symbol name.
        package let icon: String
        package let text: String
    }

    package let mode: Mode
    package let title: String
    /// What Watchman does: a first time only.
    package let body: String?
    package let lines: [Line]
    /// Above the body: why the sheet asks again.
    package let notice: String?
    /// The one session or target the short and edit sheets name
    /// ("#41 Ship task 3"); nil on the first-time and tray sheets.
    package let subject: String?
    /// The sessions it hands over, by title ("#12 Fix login"): the
    /// first-time and tray sheets.
    package let sessions: [String]
    /// The tray's: the running sessions that stay out.
    package let leftOut: WatchmanLeftOut
    /// The tray's: Watchman merges into main for one of its sessions.
    package let mergesMain: Bool
    /// Branch protection first, then one line per repository the git guard
    /// cannot be installed in.
    package private(set) var warnings: [String]
    /// The protection warning among `warnings` and its repositories; nil
    /// without one the owner can accept.
    package private(set) var protection: WatchmanProtectionRisk?
    package let cancel = WatchmanArmingCopy.cancel
    package let fieldLabel = WatchmanArmingCopy.fieldLabel
    package let placeholder = WatchmanArmingCopy.placeholder

    package var confirm: String {
        mode == .edit || mode == .goal ? WatchmanArmingCopy.save : WatchmanArmingCopy.handOver
    }

    /// False on the tray's sheet when every running session is left out: it
    /// only says so.
    package var canConfirm: Bool { mode != .tray || !sessions.isEmpty }

    /// `lines` with what stays the owner's as the sheet's choice of who
    /// merges has it.
    package func lines(mergesMain: Bool) -> [Line] {
        lines.map { $0.icon == Self.limitsIcon ? Self.limits(mergesMain: mergesMain) : $0 }
    }

    private static let limitsIcon = "hand.raised"

    private static func limits(mergesMain: Bool) -> Line {
        Line(icon: limitsIcon, text: mergesMain ? WatchmanArmingCopy.limitsLineMergesMain : WatchmanArmingCopy.limitsLine)
    }

    /// The first-time sheet of a workbench (the check's reply decides the
    /// lines); `title` defaults to the workbench's.
    package init(workbench: String, reply: WatchmanArmReply, sessions: [String] = [], notice: String? = nil) {
        self.init(mode: .firstTime, title: WatchmanArmingCopy.sheetTitle(workbench), reply: reply,
                  subject: nil, sessions: sessions, notice: notice)
    }

    /// A hand-over's sheet: the tray's for every running session; the
    /// first-time one when the check says a first time or a warning;
    /// otherwise the short one naming `subject`. `mergesMain`: the tray's, for
    /// any of its sessions.
    package static func handOver(
        _ scope: WatchmanArmScope,
        workbench: String?,
        reply: WatchmanArmReply,
        subject: String,
        sessions: [String],
        leftOut: WatchmanLeftOut = WatchmanLeftOut(),
        mergesMain: Bool = false,
        notice: String? = nil
    ) -> Self {
        if scope == .allRunning {
            return Self(mode: .tray, title: WatchmanArmingCopy.shortTitle, reply: reply, subject: nil,
                        sessions: sessions, leftOut: leftOut, mergesMain: mergesMain, notice: notice)
        }
        if reply.needsSheet {
            var name = workbench
            if case let .session(id) = scope { name = "#\(id)" }
            return Self(mode: .firstTime, title: name.map(WatchmanArmingCopy.sheetTitle(_:))
                ?? WatchmanArmingCopy.shortTitle, reply: reply, subject: nil, sessions: sessions, notice: notice)
        }
        return Self(mode: .short, title: WatchmanArmingCopy.shortTitle, reply: reply, subject: subject,
                    sessions: [], notice: notice)
    }

    /// Instruction… on an armed chip or panel; `notice` when it reopens
    /// with the stored text read again.
    package static func edit(subject: String, notice: String? = nil) -> Self {
        Self(mode: .edit, title: WatchmanArmingCopy.editTitle, reply: WatchmanArmReply(), subject: subject,
             sessions: [], notice: notice)
    }

    /// Goal and criteria… on an armed session. `reply`: the arm check a
    /// hand-over save ran after a workbench merge; what turns on and its
    /// warnings show above the goal's fields when it asks for them.
    package static func goal(subject: String, reply: WatchmanArmReply = WatchmanArmReply(), notice: String? = nil) -> Self {
        Self(mode: .goal, title: WatchmanArmingCopy.goalTitle, reply: reply, subject: subject,
             sessions: [], notice: notice)
    }

    private init(
        mode: Mode,
        title: String,
        reply: WatchmanArmReply,
        subject: String?,
        sessions: [String],
        leftOut: WatchmanLeftOut = WatchmanLeftOut(),
        mergesMain: Bool = false,
        notice: String?
    ) {
        typealias Copy = WatchmanArmingCopy
        self.mode = mode
        self.title = title
        self.notice = notice
        self.subject = subject
        self.sessions = sessions
        self.leftOut = leftOut
        self.mergesMain = mergesMain
        // The tray's and the goal editor's sheets show what turns on and the
        // warnings only when their check asks for them, as a first time does.
        let full = mode == .firstTime
            || ((mode == .tray && !sessions.isEmpty) || mode == .goal) && reply.needsSheet
        body = full ? Copy.sheetBody : nil
        var lines: [Line] = []
        if full {
            if reply.firstTime {
                lines.append(Line(icon: "chart.bar.xaxis", text: Copy.analyticsLine))
                lines.append(Line(icon: WatchmanStyle.icon, text: Copy.learningLine(reply.estimate)))
            }
            lines.append(Self.limits(mergesMain: mergesMain))
            lines.append(Line(icon: "eye.slash", text: Copy.residualRisk))
        }
        self.lines = lines
        warnings = full ? reply.warnings : []
        protection = full ? reply.protectionRisk : nil
    }

    /// The sheet once the owner accepted `protection`: its line goes.
    package func acceptingProtection() -> Self {
        var content = self
        content.warnings.removeAll { $0 == protection?.warning }
        content.protection = nil
        return content
    }
}
