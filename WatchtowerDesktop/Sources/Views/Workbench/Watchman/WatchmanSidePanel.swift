import DesignKit
import SwiftUI
import WatchtowerCore

/// Where the rows of the Watchman view lead (mockup §1b "Where each row goes"); the session view fills them in.
struct WatchmanSessionActions {
    var showTarget: (Int64) -> Void = { _ in }
    var editGoal: () -> Void = {}
    var openJournal: () -> Void = {}
    var openReport: () -> Void = {}
    var openProject: () -> Void = {}
    var openSession: (Int64) -> Void = { _ in }
    var openChanges: (Int64) -> Void = { _ in }
    var finish: () -> Void = {}
    /// Opens the arm sheet; nil when the session cannot be handed over (no button then).
    var newGoal: (() -> Void)?
    /// Scrolls the chat to a decision's line; nil when the chat has none for it.
    var inChat: (WatchmanItem) -> (() -> Void)? = { _ in nil }
    /// Where the decision's correction went (the journal's send line); failed: Retry is offered.
    var delivery: (WatchmanItem) -> (line: String, failed: Bool)? = { _ in nil }
    /// Retry: the journal sends the stored correction again.
    var retrySend: (WatchmanItem) -> Void = { _ in }
}

/// The side panel of the Watchman view (spec 2026-12-09-watchman-mode §4): a dense status list — goal, criteria,
/// decisions, plan, merging — one line per row; a row opens its detail in the panel, ‹ Status comes back.
struct WatchmanSidePanel: View {
    let model: WatchmanSessionViewModel
    let actions: WatchmanSessionActions
    /// How the session stands with Watchman now: every target it is handed over through keeps its link.
    let state: WatchmanArmedState

    /// The decisions the panel lists; the journal has the rest.
    static let decisionRows = 8

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                switch model.route {
                case .status: status
                case let .criterion(id): WatchmanCriterionDetail(model: model, criterionID: id, actions: actions)
                case let .decision(id): WatchmanDecisionDetail(model: model, itemID: id, actions: actions)
                case let .task(id): WatchmanTaskDetail(model: model, targetID: id, actions: actions)
                }
            }
            .padding(Spacing.regular)
        }
    }

    @ViewBuilder private var status: some View {
        if let panel = model.panel {
            goal(panel)
            criteria(panel)
            decisions
            plan
            WatchmanPanelHeader(title: WatchmanSessionCopy.merging, link: WatchmanSessionCopy.project,
                                action: actions.openProject)
            WatchmanPanelRow(mark: "⤳", text: WatchmanSessionCopy.merging(panel.autoMerge))
        }
    }

    @ViewBuilder private func goal(_ panel: WatchmanGoalPanel) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.goal, link: WatchmanSessionCopy.goalLink(panel.targetID),
                            action: { actions.showTarget(panel.targetID) }, open: nil)
        Text(panel.goal)
            .font(.callout.weight(.medium))
            .lineLimit(4)
            .padding(.horizontal, Spacing.regular)
        Button(action: model.openProgress) {
            HStack(spacing: Spacing.compact) {
                if model.isReached {
                    Chip(text: WatchmanSessionCopy.reached, color: Tone.success)
                } else {
                    Chip(text: WatchmanSessionCopy.working, color: Tone.status("purple"))
                }
                ProgressView(value: Double(panel.met), total: Double(max(panel.criteria.count, 1)))
                    .progressViewStyle(.linear)
                    .frame(maxWidth: ListLayout.markColumn * 2)
                Text(WatchmanSessionCopy.counts(met: panel.met, total: panel.criteria.count,
                                                merged: model.progress?.merged, tasks: model.progress?.tasks))
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            .kitRow(isSelected: false)
        }
        .buttonStyle(.plain)
        if let help = WatchmanSessionCopy.handedThroughHelp(state) {
            WatchmanPanelHeader(title: WatchmanSessionCopy.handedThrough)
            Text(help)
                .font(.caption)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.regular)
            ForEach(state.targets, id: \.self) { target in
                WatchmanPanelRow(mark: "◈", text: WatchmanArmingCopy.openTarget(target)) { actions.showTarget(target) }
            }
        }
    }

    @ViewBuilder private func criteria(_ panel: WatchmanGoalPanel) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.doneWhen(met: panel.met, total: panel.criteria.count),
                            link: WatchmanSessionCopy.edit, action: actions.editGoal)
        ForEach(panel.criteria) { criterion in
            WatchmanPanelRow(mark: WatchmanMarks.verdict(criterion.verdict), tone: WatchmanMarks.tone(criterion.verdict),
                             text: criterion.text, meta: WatchmanSessionCopy.criterionMeta(criterion) + " ›") {
                model.open(.criterion(criterion.id))
            }
        }
    }

    @ViewBuilder private var decisions: some View {
        let decisions = model.snapshot?.decisions ?? WatchmanDecisions()
        WatchmanPanelHeader(title: WatchmanSessionCopy.decisions(total: decisions.total, new: decisions.new),
                            link: WatchmanSessionCopy.journal, action: actions.openJournal)
        if decisions.items.isEmpty {
            WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.noDecisions)
        }
        ForEach(decisions.items.prefix(Self.decisionRows)) { item in
            let mark = WatchmanMarks.decision(item, new: model.offersFeedback(item))
            WatchmanPanelRow(mark: mark.0, tone: mark.1, text: WatchmanSessionCopy.decisionLine(item),
                             meta: WatchmanJournalCopy.time(item.decidedAt ?? item.createdAt, calendar: model.calendar)
                                 + " ›") {
                model.open(.decision(item.id))
            }
        }
    }

    @ViewBuilder private var plan: some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.plan(merged: model.progress?.merged, tasks: model.progress?.tasks),
                            link: WatchmanSessionCopy.report, action: actions.openReport, open: model.openProgress)
        if model.progress == nil {
            WatchmanPanelRow(mark: "○", text: model.progressError ?? WatchmanSessionCopy.progressLoading)
        } else if model.tasks.isEmpty {
            WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.noTasks)
        }
        ForEach(Array(model.tasks.enumerated()), id: \.element.id) { index, item in
            let mark = WatchmanMarks.task(item)
            WatchmanPanelRow(mark: mark.0, tone: mark.1, text: "\(index + 1) · \(item.title)",
                             meta: WatchmanSessionCopy.taskMeta(item) + " ›") {
                model.open(.task(item.targetID))
            }
        }
    }
}

/// A section title of the panel with its link at the trailing edge ("Done when · 2/5" … "Edit").
struct WatchmanPanelHeader: View {
    let title: String
    var link: String?
    var action: (() -> Void)?
    /// The title itself opens something (Plan › opens Progress). A call site with a link names `action:` and
    /// `open:` both, so a closure never lands on the wrong one.
    var open: (() -> Void)?

    var body: some View {
        HStack(spacing: Spacing.compact) {
            if let open {
                Button(action: open) { titleText }.buttonStyle(.plain)
            } else {
                titleText
            }
            Spacer(minLength: Spacing.small)
            if let link, let action {
                Button(link, action: action)
                    .buttonStyle(.link)
                    .font(.caption)
            }
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.top, Spacing.medium)
        .padding(.bottom, Spacing.tight)
        .accessibilityAddTraits(.isHeader)
    }

    private var titleText: some View {
        Text(title)
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .lineLimit(1)
    }
}

/// One line of the panel: a mark, the text cut with …, a trailing meta; with an action the whole row opens it.
struct WatchmanPanelRow: View {
    let mark: String
    var tone: Color = .secondary
    let text: String
    var meta: String = ""
    var action: (() -> Void)?

    var body: some View {
        if let action {
            Button(action: action) { line }
                .buttonStyle(.plain)
        } else {
            line
        }
    }

    private var line: some View {
        HStack(spacing: Spacing.compact) {
            Text(mark)
                .font(.caption)
                .foregroundStyle(tone)
                .frame(width: IconSize.header)
            Text(text)
                .font(.callout)
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: .infinity, alignment: .leading)
            if !meta.isEmpty {
                Text(meta)
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .fixedSize()
            }
        }
        .kitRow(isSelected: false)
    }
}

/// The marks and tones of the panel's rows.
enum WatchmanMarks {
    static func verdict(_ verdict: WatchmanGoalPanel.Verdict) -> String {
        switch verdict {
        case .met: "✓"
        case .notMet: "✗"
        case .open: "○"
        }
    }

    static func tone(_ verdict: WatchmanGoalPanel.Verdict) -> Color {
        switch verdict {
        case .met: Tone.success
        case .notMet: Tone.error
        case .open: .secondary
        }
    }

    /// New (yours to judge), OK'd, corrected, or simply done.
    static func decision(_ item: WatchmanItem, new: Bool) -> (String, Color) {
        if new { return ("●", Tone.status("blue")) }
        switch item.feedback {
        case "corrected": return ("✎", Tone.warning)
        default: return ("✓", Tone.success)
        }
    }

    /// A review round still open runs (the phone's blue dot); a closed one passed or sent the task back (#2811).
    static func round(_ round: WatchmanProgress.Round) -> (String, Color) {
        if round.end == nil { return ("●", Tone.status("blue")) }
        return round.sentBack ? ("✗", Tone.error) : ("✓", Tone.success)
    }

    static func task(_ item: WatchmanProgress.Item) -> (String, Color) {
        if item.stage == .merged { return ("✓", Tone.success) }
        if item.blocked { return ("✗", Tone.error) }
        if item.sessionID > 0 { return ("●", Tone.status("purple")) }
        return ("○", .secondary)
    }
}
