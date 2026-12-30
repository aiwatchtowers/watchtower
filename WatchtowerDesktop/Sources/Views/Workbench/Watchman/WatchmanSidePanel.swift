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
    /// The presses on a blocked task; nil: its card is not drawn.
    var blocks: WatchmanBlockDesk?
    var openAsk: (Int64) -> Void = { _ in }
    /// Opens the journal at one item.
    var openItem: (Int64) -> Void = { _ in }
    /// The board's Work on It: a blocked task whose session ended.
    /// Why nobody started, nil once somebody works on it.
    var startAgain: (_ task: Int64, _ title: String) async -> String? = { _, _ in nil }
    /// The journal lists the same stopped commands.
    var rereadJournal: () async -> Void = {}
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

/// The side panel of the Watchman view (spec 2026-12-09-watchman-mode §4): a dense status list — the goal with
/// its progress, criteria, the plan (in work, next, merged), decisions, merging (spec 2026-12-25-watchman-fewer-handoffs,
/// part 2); a row opens its detail in the panel, ‹ Status comes back.
struct WatchmanSidePanel: View {
    let model: WatchmanSessionViewModel
    let actions: WatchmanSessionActions
    /// How the session stands with Watchman now: every target it is handed over through keeps its link.
    let state: WatchmanArmedState

    /// The decisions the panel lists; the journal has the rest.
    static let decisionRows = 8
    /// The planned tasks listed before "15 more ›".
    static let nextRows = 3

    /// Kept here, not in the lists, so a drill-in and back leaves them as they were; the shots pass theirs.
    @State var folds = WatchmanPanelFolds()

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                switch model.route {
                case .status: status
                case let .criterion(id): WatchmanCriterionDetail(model: model, criterionID: id, actions: actions)
                case let .decision(id): WatchmanDecisionDetail(model: model, itemID: id, actions: actions)
                case let .ownerDecision(id): WatchmanOwnerDecisionDetail(model: model, decisionID: id)
                case let .task(id): WatchmanTaskDetail(model: model, targetID: id, actions: actions)
                }
            }
            .padding(Spacing.regular)
        }
        .onChange(of: model.panel?.targetID) { folds = WatchmanPanelFolds() }
    }

    @ViewBuilder private var status: some View {
        if let panel = model.panel {
            let plan = model.plan
            goal(panel, plan: plan)
            criteria(panel, plan: plan)
            if let plan { elsewhere(plan) }
            inWork(plan)
            if let plan {
                next(plan, goal: panel.targetID)
                merged(plan, goal: panel.targetID)
            }
            decisions
            WatchmanPanelHeader(title: WatchmanSessionCopy.merging, link: WatchmanSessionCopy.project,
                                action: actions.openProject)
            WatchmanMergeRow(model: model, target: panel.targetID, menu: panel.merge)
        }
    }

    @ViewBuilder private func goal(_ panel: WatchmanGoalPanel, plan: WatchmanPanelPlan?) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.goal, link: WatchmanSessionCopy.goalLink(panel.targetID)) {
            actions.showTarget(panel.targetID)
        }
        Text(panel.goal)
            .font(.callout.weight(.medium))
            .lineLimit(4)
            .padding(.horizontal, Spacing.regular)
        WatchmanProgressBars(criteria: panel.criteria, isReached: model.isReached, plan: plan,
                             error: model.progressError, openProgress: model.openProgress)
        if let help = WatchmanSessionCopy.handedThroughHelp(state) {
            WatchmanPanelHeader(title: WatchmanSessionCopy.handedThrough)
            Text(help)
                .font(.caption)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.regular)
            ForEach(state.targets, id: \.self) { target in
                WatchmanPanelRow(mark: "◈", text: WatchmanArmingCopy.openTarget(target)) { actions.showTarget(target) }
            }
            if let session = WatchmanSessionCopy.throughSession(state) { WatchmanPanelRow(mark: "◈", text: session) }
        }
    }

    @ViewBuilder private func criteria(_ panel: WatchmanGoalPanel, plan: WatchmanPanelPlan?) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.doneWhen(panel.criteria),
                            spoken: WatchmanSessionCopy.doneWhenSpoken(panel.criteria),
                            link: WatchmanSessionCopy.edit, action: actions.editGoal)
        ForEach(panel.criteria) { criterion in
            let line = (plan ?? WatchmanPanelPlan(tasks: [])).line(of: criterion)
            let mark = WatchmanMarks.criterion(line.mark)
            WatchmanPanelRow(mark: mark.0, tone: mark.1, text: criterion.text, meta: line.meta,
                             note: line.note.map(HiddenCharacters.visible)) {
                model.open(.criterion(criterion.id))
            }
        }
    }

    @ViewBuilder private func elsewhere(_ plan: WatchmanPanelPlan) -> some View {
        if !plan.elsewhere.isEmpty {
            WatchmanPanelHeader(title: WatchmanSessionCopy.tasksElsewhere)
            ForEach(plan.elsewhere) { group in
                WatchmanPanelRow(mark: "◈", tone: WatchmanMarks.stage(.planned).1,
                                 text: WatchmanSessionCopy.elsewhere(group), meta: "›",
                                 note: WatchmanSessionCopy.elsewhereNote) { actions.showTarget(group.targetID) }
            }
        }
    }

    @ViewBuilder private var decisions: some View {
        let decisions = model.snapshot?.decisions ?? WatchmanDecisions()
        WatchmanPanelHeader(title: WatchmanSessionCopy.decisions(total: decisions.total, new: decisions.new),
                            link: WatchmanSessionCopy.journal, action: actions.openJournal)
        let rows = decisions.rows
        if rows.isEmpty {
            WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.noDecisions)
        }
        ForEach(rows.prefix(Self.decisionRows)) { row in
            let meta = row.date.map { WatchmanJournalCopy.time($0, calendar: model.calendar) + " ›" } ?? "›"
            switch row {
            case let .watchman(item):
                let mark = WatchmanMarks.decision(item, new: model.offersFeedback(item))
                WatchmanPanelRow(mark: mark.0, tone: mark.1, text: WatchmanSessionCopy.decisionLine(item), meta: meta) {
                    model.open(.decision(item.id))
                }
            case let .owner(decision):
                WatchmanPanelRow(mark: "✓", tone: Tone.success,
                                 text: HiddenCharacters.visible(WatchmanSessionCopy.ownerDecision(decision)), meta: meta) {
                    model.open(.ownerDecision(decision.id))
                }
            }
        }
    }

    /// What moves now. Report stays reachable while Progress is read; the count comes with it.
    @ViewBuilder private func inWork(_ plan: WatchmanPanelPlan?) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.inWork(plan?.inWork.count), link: WatchmanSessionCopy.report,
                            action: actions.openReport)
        if let plan {
            if plan.inWork.isEmpty {
                WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.nothingInWork)
            }
            ForEach(plan.inWork) { task($0, chip: true) }
        }
    }

    @ViewBuilder private func next(_ plan: WatchmanPanelPlan, goal: Int64) -> some View {
        if !plan.next.isEmpty {
            let isOpen = folds.isOpen(.next, goal: goal)
            WatchmanPanelHeader(title: WatchmanSessionCopy.next(plan.next.count))
            ForEach(isOpen ? plan.next : Array(plan.next.prefix(Self.nextRows))) { task($0) }
            if plan.next.count > Self.nextRows {
                WatchmanPanelRow(mark: "", text: isOpen ? WatchmanSessionCopy.showLess
                                    : WatchmanSessionCopy.more(plan.next.count - Self.nextRows), style: .link) {
                    folds.toggle(.next, goal: goal)
                }
            }
        }
    }

    @ViewBuilder private func merged(_ plan: WatchmanPanelPlan, goal: Int64) -> some View {
        if !plan.merged.isEmpty {
            let isOpen = folds.isOpen(.merged, goal: goal)
            let mark = WatchmanMarks.stage(.merged)
            WatchmanPanelRow(mark: mark.0, tone: mark.1, text: WatchmanSessionCopy.mergedCount(plan.merged.count),
                             style: .strong, meta: isOpen ? WatchmanSessionCopy.hide : WatchmanSessionCopy.show) {
                folds.toggle(.merged, goal: goal)
            }
            .padding(.top, Spacing.compact)
            if isOpen { ForEach(plan.merged) { task($0) } }
        }
    }

    private func task(_ row: WatchmanPanelPlan.Row, chip: Bool = false) -> some View {
        WatchmanPanelRow(row, chip: chip) { model.open(.task(row.id)) }
    }
}

/// A section title of the panel with its link at the trailing edge ("Done when" … "Edit").
struct WatchmanPanelHeader: View {
    let title: String
    /// What VoiceOver reads in place of the title; nil reads the title.
    var spoken: String?
    var link: String?
    var action: (() -> Void)?

    var body: some View {
        HStack(spacing: Spacing.compact) {
            Text(title)
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .accessibilityLabel(spoken ?? title)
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
}

/// One row of the panel: a mark, the text cut with …, a trailing meta or stage chip, and a second line when there is a
/// note; with an action the whole row opens it.
struct WatchmanPanelRow: View {
    enum Style { case plain, strong, link }

    let mark: String
    var tone: Color = .secondary
    let text: String
    var style: Style = .plain
    var meta: String = ""
    /// A task's stage, as a chip in place of the meta.
    var chip: WatchmanPanelStage?
    var note: String?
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
        VStack(alignment: .leading, spacing: Spacing.tight) {
            WatchmanRowLayout(spacing: Spacing.compact) {
                Text(mark)
                    .font(.caption)
                    .foregroundStyle(tone)
                    .frame(width: IconSize.header)
                Text(text)
                    .font(style == .strong ? .callout.weight(.semibold) : .callout)
                    .foregroundStyle(style == .link ? AnyShapeStyle(.link) : AnyShapeStyle(.primary))
                    .lineLimit(1)
                    .truncationMode(.tail)
                if let chip {
                    Chip(text: WatchmanSessionCopy.stageLabel(chip), color: WatchmanMarks.stage(chip).1)
                        .lineLimit(1)
                } else if !meta.isEmpty {
                    Text(meta)
                        .font(.caption.monospacedDigit())
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
            }
            if let note {
                Text(note)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    // Two lines: a stall's restart time comes at the end.
                    .lineLimit(2)
                    .truncationMode(.tail)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, IconSize.header + Spacing.compact)
            }
        }
        .kitRow(isSelected: false)
    }
}

/// A row's mark, title and, when there is one, its trailing note. The note takes at most `trailingShare` of the row and
/// is cut there; the title keeps the rest. The row is exactly as wide as it is offered, so no text widens the panel.
struct WatchmanRowLayout: Layout {
    let spacing: CGFloat

    static let trailingShare: CGFloat = 0.4

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let widths = widths(in: proposal.width, subviews)
        let heights = zip(subviews, widths).map { $0.sizeThatFits(.init(width: $1, height: nil)).height }
        let used = widths.reduce(0, +) + spacing * CGFloat(max(subviews.count - 1, 0))
        let offered = proposal.width.flatMap { $0.isFinite ? $0 : nil }
        return CGSize(width: offered ?? used, height: heights.max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        var left = bounds.minX
        for (subview, width) in zip(subviews, widths(in: bounds.width, subviews)) {
            subview.place(at: CGPoint(x: left, y: bounds.midY), anchor: .leading,
                          proposal: .init(width: width, height: nil))
            left += width + spacing
        }
    }

    private func widths(in row: CGFloat?, _ subviews: Subviews) -> [CGFloat] {
        Self.widths(ideal: subviews.map { $0.sizeThatFits(.unspecified).width }, row: row, spacing: spacing)
    }

    /// Mark, title, note; each at its own width while the row's is not known.
    static func widths(ideal: [CGFloat], row: CGFloat?, spacing: CGFloat) -> [CGFloat] {
        var widths = ideal
        guard let row, row.isFinite, widths.count > 1 else { return widths }
        if widths.count > 2 { widths[2] = min(widths[2], row * trailingShare) }
        let others = widths.reduce(0, +) - widths[1]
        widths[1] = max(0, row - others - spacing * CGFloat(widths.count - 1))
        return widths
    }
}

extension WatchmanPanelRow {
    /// A task of the plan under its plan number.
    init(_ row: WatchmanPanelPlan.Row, chip: Bool, action: (() -> Void)? = nil) {
        let mark = WatchmanMarks.stage(row.stage)
        self.init(mark: mark.0, tone: mark.1, text: row.number.map { "\($0) · \(row.item.title)" } ?? row.item.title,
                  chip: chip ? row.stage : nil, note: row.note.map(HiddenCharacters.visible), action: action)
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

    static func criterion(_ mark: WatchmanPanelPlan.CriterionLine.Mark) -> (String, Color) {
        switch mark {
        case let .verdict(verdict): (self.verdict(verdict), tone(verdict))
        case .rewrite: ("!", Tone.warning)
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

    /// One entry of the merging menu.
    static func choice(_ isCurrent: Bool) -> (String, Color) { isCurrent ? stage(.merged) : stage(.planned) }

    /// A task's mark by its stage: the row, its chip and the legend share the tone.
    static func stage(_ stage: WatchmanPanelStage) -> (String, Color) {
        switch stage {
        case .merged: ("✓", Tone.success)
        case .review: ("◐", Tone.status("blue"))
        case .coding: ("●", Tone.status("purple"))
        case .needsYou: ("!", Tone.error)
        case .waiting: ("◌", Tone.warning)
        case .planned: ("○", Tone.status("gray"))
        }
    }

    /// What is still ahead is a light grey in a bar, so the coloured parts stand out.
    static let restFill = Tone.status("gray").opacity(ChipTint.strokeOpacity)
    static func barFill(_ stage: WatchmanPanelStage) -> Color { stage == .planned ? restFill : self.stage(stage).1 }
}
