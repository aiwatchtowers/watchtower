import SwiftUI
import WatchtowerCore

/// The decisions list's words (board #2640), one place for the views, the
/// shots and the tests.
enum SessionDecisionCopy {
    static let title = "Decisions"
    static let icon = "list.bullet.clipboard"
    static let allFilter = "All"
    static let withYouFilter = "With you"
    static let watchmanFilter = "Watchman"
    static let agentFilter = "Agent itself"
    static let allSessions = "All sessions"
    static let removedSession = "session removed"
    static let discuss = "Discuss"
    static let emptyTitle = "No decisions yet"
    static let emptyDetail = "When the agent picks something you did not spell out, it lands here with why "
        + "and what happens if it is wrong."
    static let noneOfKind = "No decisions of this kind."

    static func who(_ kind: SessionDecision.DecidedBy) -> String {
        switch kind {
        case .owner: "You"
        case .watchman: "Watchman"
        case .agent: "Agent"
        }
    }

    static func whoTone(_ kind: SessionDecision.DecidedBy) -> Color {
        switch kind {
        case .owner: Tone.status("blue")
        case .watchman: Tone.status("purple")
        case .agent: Tone.status("gray")
        }
    }

    /// The Session tab's line: "Decisions: 3 — agent 2".
    static func line(total: Int, agent: Int) -> String {
        "Decisions: \(total) — agent \(agent)"
    }

    /// "why: …" and "if wrong: …", each its own line; an empty one is left out.
    static func reasonLines(_ decision: SessionDecision) -> [String] {
        var lines: [String] = []
        if !decision.why.isEmpty { lines.append("why: \(decision.why)") }
        if !decision.ifWrong.isEmpty { lines.append("if wrong: \(decision.ifWrong)") }
        return lines
    }

    /// The clock time on the day it was made, else the date and time.
    static func time(_ createdAt: String, now: Date, calendar: Calendar = .current) -> String {
        guard let date = TimeFormatting.parseISO(createdAt) else { return "" }
        if calendar.isDate(date, inSameDayAs: now) {
            return date.formatted(date: .omitted, time: .shortened)
        }
        return date.formatted(date: .abbreviated, time: .shortened)
    }
}

/// What a decision row's links do; the place showing the list wires them.
struct SessionDecisionActions {
    /// "ask #N": the asks drawer on that ask; nil = plain text.
    var openAsk: ((Int64) -> Void)?
    /// The target chip: the Board with that target open; nil = plain chip.
    var openTarget: ((Int64) -> Void)?
    /// **Discuss**: the embedded chat on this decision
    /// (`discussing(in:center:)`). Nil = the button shows disabled (no CLI).
    var onDiscuss: ((SessionDecision) -> Void)?
}

/// One decision (mockup `session-decisions-*`): who chip, the decision and
/// its time, a muted "why" and "if wrong" line each, then the source (ask link or
/// the owner's words), the session (workbench list), the target chip and
/// a quiet **Discuss**. `compact`: the Discuss chat's card, without Discuss.
struct SessionDecisionRow: View {
    let decision: SessionDecision
    let showSession: Bool
    let showTarget: Bool
    let actions: SessionDecisionActions
    var compact = false
    var now = Date()

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Chip(text: SessionDecisionCopy.who(decision.decidedBy),
                     color: SessionDecisionCopy.whoTone(decision.decidedBy))
                Text(decision.decision)
                    .fontWeight(.medium)
                    .lineLimit(1)
                    .help(decision.decision)
                Spacer(minLength: Spacing.compact)
                Text(SessionDecisionCopy.time(decision.createdAt, now: now))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
            }
            // Each its own clamped line, so a long why never hides if-wrong;
            // the tooltip carries the whole text.
            ForEach(SessionDecisionCopy.reasonLines(decision), id: \.self) { line in
                Text(line)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .help(line)
            }
            HStack(spacing: Spacing.compact) {
                source
                if showSession { session }
                if showTarget, decision.targetTitle != nil, let targetID = decision.targetID {
                    target(targetID)
                }
                Spacer(minLength: Spacing.compact)
                if !compact {
                    Button(SessionDecisionCopy.discuss) {
                        actions.onDiscuss?(decision)
                    }
                    .buttonStyle(.kitQuiet)
                    .font(.caption)
                    .disabled(actions.onDiscuss == nil)
                    .help("Talk this decision over with the assistant")
                }
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .textSelection(.enabled)
    }

    @ViewBuilder
    private var source: some View {
        if let askID = decision.askID {
            let label = Text("ask #\(String(askID))").font(.caption).foregroundStyle(SyntaxTint.ref)
            if let openAsk = actions.openAsk {
                Button { openAsk(askID) } label: { label }
                    .buttonStyle(.plain)
                    .help("Open ask #\(String(askID))")
            } else {
                label
            }
        } else if !decision.ownerQuote.isEmpty {
            Text("\u{201C}\(decision.ownerQuoteLine)\u{201D}")
                .font(.caption)
                .italic()
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .help("Your words that settled it: \(decision.ownerQuote)")
        }
    }

    @ViewBuilder
    private var session: some View {
        if let title = decision.sessionTitle {
            OutlineTag(text: title)
        } else {
            Text(SessionDecisionCopy.removedSession)
                .font(.caption2)
                .italic()
                .foregroundStyle(.tertiary)
        }
    }

    @ViewBuilder
    private func target(_ id: Int64) -> some View {
        let chip = Chip(text: "#\(String(id))", color: Tone.status("gray"))
        let help = decision.targetTitle ?? ""
        if let openTarget = actions.openTarget {
            Button { openTarget(id) } label: { chip }
                .buttonStyle(.plain)
                .help("\(help)\nShow #\(String(id)) on the Board")
        } else {
            chip.help(help)
        }
    }
}
