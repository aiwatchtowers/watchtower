import DesignKit
import SwiftUI
import WatchtowerCore

/// Project setup's Watchman section: who merges, the goal, the limits, the
/// learning and the learned rules of one workbench.
struct WatchmanProjectSettingsSection: View {
    let workbenchID: Int64
    @Environment(AppState.self) private var appState

    var body: some View {
        if let center = appState.watchmanCenter {
            let model = center.setup(workbench: workbenchID)
            let row = center.lastStatus?.workbench(workbenchID)
            let phase = row.map { center.phase(of: $0) }
            WatchmanProjectSettingsContent(
                model: model,
                row: row,
                phase: phase ?? .notLearned,
                notice: center.notices[workbenchID],
                readError: center.armingReadError,
                editing: center.editing,
                actions: WatchmanEditActions(
                    startLearning: { await center.startLearning(workbench: workbenchID) },
                    runBacktest: { await center.runBacktest(workbench: workbenchID) },
                    retry: { await center.refresh() },
                    saveProfile: { await center.saveProfile(workbench: workbenchID, key: $0, text: $1) },
                    unpin: { await center.unpin(workbench: workbenchID, key: $0) },
                    saveGoal: { await center.saveGoal($0) },
                    reloadGoal: { await center.reloadGoal(workbench: $0) },
                    clearError: { center.clearError($0) }
                )
            )
            .task(id: center.needsPolling) { await center.watch() }
            // Again when a learning pass or a backtest ends: its line changed.
            .task(id: Self.isBusy(row, phase)) { await model.load() }
            // Without the status (no CLI) too, and after a reread changed the goal.
            .task(id: model.rows?.goal) { await center.loadGoal(workbench: workbenchID) }
            .id(workbenchID)
        }
    }

    static func isBusy(_ row: WatchmanWorkbenchStatus?, _ phase: WatchmanWorkbenchPhase?) -> Bool {
        if row?.isRelabelling == true { return true }
        switch phase {
        case .learning, .running: return true
        default: return false
        }
    }
}

/// The section for given values, so the design shots and tests draw the real
/// rows on fixtures (`draft` and `editsGoal` open an editor).
struct WatchmanProjectSettingsContent: View {
    let model: WatchmanProjectSetupModel
    /// The workbench in the last status read; nil before one.
    var row: WatchmanWorkbenchStatus?
    var phase: WatchmanWorkbenchPhase = .notLearned
    var notice: String?
    /// The last status read failed; with no `row` it has nothing to show.
    var readError: String?
    var editing = WatchmanEditingData()
    var actions = WatchmanEditActions()
    @State var draft: WatchmanRuleDraft?
    @State var editsGoal = false
    /// The limit whose **Remove** waits for confirmation.
    @State private var removing: WatchmanProjectLimit?

    private typealias Copy = WatchmanSetupCopy
    private typealias Shared = WatchmanSettingsCopy

    var body: some View {
        SettingsSection(title: Copy.sectionTitle) {
            if model.isGone {
                small(Copy.workbenchGone)
            } else {
                ForEach([model.readError, model.settingsError].compactMap { $0 }, id: \.self) { error in
                    HStack(spacing: Spacing.regular) {
                        WatchmanErrorLine(text: error)
                        Spacer(minLength: Spacing.regular)
                        Button(Shared.retry) { Task { await model.load() } }
                            .buttonStyle(.kitSecondary)
                            .disabled(model.isLoading)
                    }
                }
                reviewsRow
                Divider()
                mergeRow
                Divider()
                checkinRow
                Divider()
                sessionsRow
                Divider()
                goalRow
                Divider()
                limitsRow
                Divider()
                learningRow
                if let row, row.isLearned {
                    Divider()
                    WatchmanRulesRow(workbench: row.workbench, editing: editing, actions: actions, draft: $draft)
                }
            }
        }
        .controlSize(.small)
        .confirmationDialog(
            removing.map(Shared.removeConfirmTitle) ?? "",
            isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
            presenting: removing
        ) { limit in
            Button(Shared.remove, role: .destructive) { Task { await model.removeLimit(id: limit.id) } }
            Button(Shared.cancel, role: .cancel) {}
        } message: { _ in
            Text(Shared.removeConfirmMessage)
        }
    }

    // MARK: - Who approves

    /// One save per pick: a change counts from the next review.
    private var reviewsRow: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            WatchmanSetupRow(title: Copy.whoApproves) {
                small(Copy.whoApprovesCaption)
                if let error = model.reviewError { WatchmanErrorLine(text: error) }
            } control: {
                if model.isSaving { ProgressView().controlSize(.small) }
            }
            WatchmanReviewRows(docs: WatchmanReviewDoc.allCases, selection: { model.reviewer($0) },
                               onPick: { doc, reviewer in Task { await model.setReview(doc, reviewer) } })
                .disabled(model.isSaving || model.rows == nil)
        }
    }

    // MARK: - Who merges

    private var mergeRow: some View {
        WatchmanSetupRow(title: Copy.whoMerges) {
            small(Copy.whoMergesCaption)
            small(Copy.whoMergesOffNote)
            if let error = model.mergeError { WatchmanErrorLine(text: error) }
        } control: {
            if model.isSaving { ProgressView().controlSize(.small) }
            WatchmanMergeMenu(choice: model.mergeChoice) { choice in Task { await model.setMerge(choice) } }
                .disabled(model.isSaving || model.rows == nil)
        }
    }

    // MARK: - Progress report

    private var checkinRow: some View {
        WatchmanSetupRow(title: Copy.progressReport) {
            small(Copy.progressReportCaption)
            if let error = model.checkinError { WatchmanErrorLine(text: error) }
        } control: {
            WatchmanCheckinMenu(value: model.checkinEvery) { value in Task { await model.setCheckinEvery(value) } }
                .disabled(model.isSaving || model.rows == nil)
        }
    }

    // MARK: - Sessions at once

    private var sessionsRow: some View {
        WatchmanSetupRow(title: Copy.sessionsAtOnce) {
            small(Copy.sessionsAtOnceCaption)
            if let error = model.sessionsError { WatchmanErrorLine(text: error) }
        } control: {
            WatchmanSessionsMenu(value: model.parallelSessions) { value in
                Task { await model.setParallelSessions(value) }
            }
            .disabled(model.isSaving || model.rows == nil)
        }
    }

    // MARK: - Goal

    private var goal: String? { editing.goals[model.workbenchID] ?? model.rows?.goal }

    @ViewBuilder
    private var goalRow: some View {
        if editsGoal {
            WatchmanSetupRow(title: Shared.goalTitle) {
                WatchmanGoalSection(
                    workbench: model.workbenchID, editing: editing, save: actions.saveGoal, reload: actions.reloadGoal
                ) { saved in
                    editsGoal = false
                    actions.clearError(.goal(workbench: model.workbenchID))
                    // The rows carry the goal too: read them again.
                    if saved { Task { await model.load() } }
                }
            } control: {
                EmptyView()
            }
        } else {
            WatchmanSetupRow(title: Shared.goalTitle) {
                if let readError = editing.goalReadErrors[model.workbenchID] {
                    WatchmanGoalReadError(message: readError, workbench: model.workbenchID, editing: editing,
                                          reload: actions.reloadGoal)
                }
                if let goal { small(goal.isEmpty ? Copy.goalQuestionCaption : goal) }
                if let savedAt = editing.goalSavedAt[model.workbenchID] { small(Shared.goalSaved(savedAt)) }
            } control: {
                Button(Shared.edit) { editsGoal = true }
                    .buttonStyle(.kitSecondary)
                    .disabled(editing.goals[model.workbenchID] == nil)
            }
        }
    }

    // MARK: - Limits

    private var limitsRow: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(Copy.limitsTitle).font(.body)
            ForEach(model.rows?.limits ?? []) { limit in
                HStack(spacing: Spacing.regular) {
                    (Text(limit.pattern).font(.caption.monospaced()) + Text(" · \(Copy.limitDetail(limit))").font(.caption))
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: Spacing.regular)
                    if model.removing.contains(limit.id) { ProgressView().controlSize(.small) }
                    Button(Shared.remove) { removing = limit }
                        .buttonStyle(.kitQuiet)
                        .disabled(model.removing.contains(limit.id))
                        .accessibilityLabel("\(Shared.remove) \(limit.kind) \(limit.pattern)")
                }
            }
            small(Copy.builtinLimits)
            Text(Shared.checkedTitle).font(.body)
            small(Shared.checkedLimits)
            switch model.limitNote {
            case let .error(text): WatchmanErrorLine(text: text)
            case let .warning(text): warning(text)
            case nil: EmptyView()
            }
        }
    }

    // MARK: - Learning

    @ViewBuilder
    private var learningRow: some View {
        if let row {
            WatchmanSetupRow(title: Copy.learningTitle) {
                learningDetail(row)
            } control: {
                learningButton(row)
            }
        } else if let readError {
            WatchmanSetupRow(title: Copy.learningTitle) {
                WatchmanErrorLine(text: Shared.readFailed(readError))
            } control: {
                Button(Shared.retry) { Task { await actions.retry() } }.buttonStyle(.kitSecondary)
            }
        } else {
            WatchmanSetupRow(title: Copy.learningTitle) {
                small(Shared.loading)
            } control: {
                ProgressView().controlSize(.small)
            }
        }
    }

    @ViewBuilder
    private func learningDetail(_ row: WatchmanWorkbenchStatus) -> some View {
        small(Copy.learningText(row: row, phase: phase, line: model.learningLine)).monospacedDigit()
        switch phase {
        case .notLearned:
            // What Start learning will cost.
            small(row.estimate.map(Shared.estimateLine) ?? Shared.estimateUnavailable).monospacedDigit()
        case let .running(progress):
            if let fraction = Shared.progressFraction(progress) {
                ProgressView(value: fraction).frame(width: ListLayout.progressBar)
            } else {
                ProgressView().progressViewStyle(.linear).frame(width: ListLayout.progressBar)
            }
        case let .failed(message):
            warning(Shared.failedLine(message, hasResults: row.lastDone != nil))
        case .learning, .neverRun, .results:
            EmptyView()
        }
        if phase != .learning, row.isRelabelling { small(Shared.relabelling(left: row.relabelLeft)).monospacedDigit() }
        if row.isLearned, !row.analyticsOn { small(Shared.analyticsOffNote(name: row.name)) }
        if let notice { warning(notice) }
        if let readError { warning(Shared.refreshFailed(readError)) }
    }

    @ViewBuilder
    private func learningButton(_ row: WatchmanWorkbenchStatus) -> some View {
        switch phase {
        case .notLearned:
            Button(Copy.startLearning) { Task { await actions.startLearning() } }.buttonStyle(.kitSecondary)
        case .learning:
            ProgressView().controlSize(.small)
        case .running:
            Button(Shared.runningButton) {}.buttonStyle(.kitSecondary).disabled(true)
        case .failed, .neverRun, .results:
            let isFailed = if case .failed = phase { true } else { false }
            Button(isFailed ? Shared.retry : Copy.runBacktest) { Task { await actions.runBacktest() } }
                .buttonStyle(.kitSecondary)
                .disabled(row.isRelabelling)
        }
    }

    private func small(_ text: String) -> some View {
        Text(text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
    }

    private func warning(_ text: String) -> some View {
        Text(text).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
    }
}

/// How often Watchman reports on a handed-over goal, as a menu pill. Picking
/// the checked one is a pick too: it gives a project on the default its own
/// value.
struct WatchmanCheckinMenu: View {
    let value: WatchmanCheckinEvery?
    let onPick: (WatchmanCheckinEvery) -> Void

    private typealias Copy = WatchmanSetupCopy

    var body: some View {
        Menu {
            ForEach(WatchmanCheckinEvery.allCases, id: \.self) { item in
                Toggle(Copy.checkin(item), isOn: Binding(get: { value == item }, set: { _ in onPick(item) }))
            }
        } label: {
            MenuLabel(text: value.map(Copy.checkinPill) ?? "—", systemImage: "clock", color: Tone.status("gray"))
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
        .accessibilityLabel(Copy.progressReport)
        .accessibilityValue(value.map(Copy.checkin) ?? "")
    }
}

/// How many sessions of one goal may run at once, as the same menu pill.
struct WatchmanSessionsMenu: View {
    let value: WatchmanParallelSessions?
    let onPick: (WatchmanParallelSessions) -> Void

    var body: some View {
        Menu {
            ForEach(WatchmanParallelSessions.allCases, id: \.self) { item in
                Toggle(item.rawValue, isOn: Binding(get: { value == item }, set: { _ in onPick(item) }))
            }
        } label: {
            MenuLabel(text: value?.rawValue ?? "—", systemImage: "square.stack", color: Tone.status("gray"))
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
        .accessibilityLabel(WatchmanSetupCopy.sessionsAtOnce)
        .accessibilityValue(value?.rawValue ?? "")
    }
}

/// A row of the section: its title over small lines, its controls trailing.
/// `SettingRow` is one accessibility element; these hold several.
struct WatchmanSetupRow<Detail: View, Control: View>: View {
    let title: String
    @ViewBuilder let detail: Detail
    @ViewBuilder let control: Control

    var body: some View {
        HStack(alignment: .center, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(title).font(.body)
                detail
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            HStack(spacing: Spacing.regular) { control }
        }
    }
}

/// Who merges, as a menu pill. Picking the checked one is a pick too: it
/// gives a project on the default its own value.
struct WatchmanMergeMenu: View {
    let choice: WatchmanMergeChoice?
    let onPick: (WatchmanMergeChoice) -> Void

    private typealias Copy = WatchmanSetupCopy

    var body: some View {
        Menu {
            ForEach(WatchmanMergeChoice.allCases, id: \.self) { item in
                Toggle(Copy.choice(item), isOn: Binding(get: { choice == item }, set: { _ in onPick(item) }))
            }
        } label: {
            MenuLabel(text: choice.map(Copy.pill) ?? "—",
                      systemImage: "arrow.triangle.merge", color: Tone.status("gray"))
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
        .accessibilityLabel(Copy.whoMerges)
        .accessibilityValue(choice.map(Copy.choice) ?? "")
    }
}
