import ChatUI
import SwiftUI
import WatchtowerCore

/// The arm sheet (spec 2026-11-16 §2, §5, D21; tuning spec 2026-11-21 §2):
/// every hand-over opens it so the owner can give the session an
/// instruction. A first hand-over shows what turns on and what learning
/// costs, what stays the owner's, what is not caught and the warnings to arm
/// knowing; later ones only the session and the field; the tray's lists the
/// sessions; Instruction… edits the text (Save). The field has focus,
/// Return confirms, ⌥Return adds a line. A session's or a target's has its goal,
/// its criteria and who merges (`WatchmanGoalFields`; Goal and criteria… only
/// those), and confirms once the goal and a criterion are there. A short
/// blocking flow, so a sheet.
struct WatchmanArmSheet: View {
    let content: WatchmanArmSheetContent
    /// The confirm runs (the check again, the arm, the save): the field and
    /// the buttons wait, the confirm shows a spinner.
    var busy = false
    /// The last confirm's failure: `Could not save: …` with Retry.
    var error: String?
    /// The goal's fields; nil on the tray's and Instruction….
    var goal: WatchmanArmSheetModel?
    var onReload: () -> Void = {}
    /// Reads who approves again after it failed.
    var onRetryReviews: () -> Void = {}
    /// Leaves for the project's Project setup at Watchman with the instruction typed so
    /// far; nil: no link.
    var onProjectSettings: ((String) -> Void)?
    /// Accepts an unprotected main branch; nil: no button.
    var onAcceptRisk: ((WatchmanProtectionRisk) -> Void)?
    /// `onAcceptRisk` runs, and its last failure.
    var accepting = false
    var acceptError: String?
    let onCancel: () -> Void
    let onConfirm: (String) -> Void

    @State private var text: String
    @FocusState private var focus: WatchmanSheetField?

    init(
        content: WatchmanArmSheetContent,
        instruction: String = "",
        busy: Bool = false,
        error: String? = nil,
        goal: WatchmanArmSheetModel? = nil,
        onReload: @escaping () -> Void = {},
        onRetryReviews: @escaping () -> Void = {},
        onProjectSettings: ((String) -> Void)? = nil,
        onAcceptRisk: ((WatchmanProtectionRisk) -> Void)? = nil,
        accepting: Bool = false,
        acceptError: String? = nil,
        onCancel: @escaping () -> Void,
        onConfirm: @escaping (String) -> Void
    ) {
        self.content = content
        self.busy = busy
        self.error = error
        self.goal = goal
        self.onReload = onReload
        self.onRetryReviews = onRetryReviews
        self.onProjectSettings = onProjectSettings
        self.onAcceptRisk = onAcceptRisk
        self.accepting = accepting
        self.acceptError = acceptError
        self.onCancel = onCancel
        self.onConfirm = onConfirm
        _text = State(initialValue: WatchmanArmingCopy.clipped(instruction))
    }

    /// At most six rows show; more scroll.
    static let visibleRows = 6

    static func listHeight(rows: Int) -> CGFloat {
        CGFloat(min(rows, visibleRows)) * ListLayout.lineMinHeight
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(content.title).font(.title3.weight(.semibold))
                if let notice = content.notice {
                    line(icon: "arrow.triangle.2.circlepath", tone: Tone.warning, text: notice)
                }
                if let body = content.body {
                    Text(body).font(.callout).fixedSize(horizontal: false, vertical: true)
                }
                if let subject = content.subject {
                    Label(subject, systemImage: "terminal").font(.callout).foregroundStyle(.secondary).lineLimit(1)
                }
                if !content.sessions.isEmpty { sessionList }
                ForEach(content.leftOut.lines, id: \.self) { line(icon: "minus.circle", tone: .secondary, text: $0) }
            }
            if let goal { WatchmanGoalFields(model: goal, busy: busy, focus: $focus, onSubmit: confirm) }
            if !lines.isEmpty || showsChoices {
                VStack(alignment: .leading, spacing: Spacing.medium) {
                    ForEach(lines.dropLast(), id: \.self) { line(icon: $0.icon, tone: .secondary, text: $0.text) }
                    if let goal {
                        WatchmanSheetReviews(model: goal, busy: busy,
                                             onProjectSettings: onProjectSettings.map { open in { open(text) } },
                                             onRetry: onRetryReviews)
                        WatchmanMergingRow(model: goal, busy: busy,
                                           onProjectSettings: onProjectSettings.map { open in { open(text) } })
                    }
                    // What is not caught stays last.
                    if let last = lines.last { line(icon: last.icon, tone: .secondary, text: last.text) }
                }
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity, alignment: .leading)
                .card()
            }
            ForEach(content.warnings, id: \.self) { warning in
                VStack(alignment: .leading, spacing: Spacing.small) {
                    line(icon: "exclamationmark.triangle.fill", tone: Tone.warning, text: warning)
                    if let risk = content.protection, risk.warning == warning, let onAcceptRisk {
                        WatchmanAcceptRiskButton(risk: risk, busy: accepting || busy, error: acceptError) { onAcceptRisk(risk) }
                            .padding(.leading, IconSize.composer + Spacing.regular)
                    }
                }
                    .padding(Spacing.medium)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Tone.warning.opacity(ChipTint.fillOpacity), in: RoundedRectangle(cornerRadius: Radius.row))
            }
            if content.mode != .goal, content.canConfirm { field }
            if let error { errorLine(error) }
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button(content.cancel, action: onCancel)
                    .buttonStyle(.kitSecondary)
                    .keyboardShortcut(.cancelAction)
                    .disabled(busy)
                if content.canConfirm { confirmButton }
            }
        }
        .controlSize(.small)
        .padding(Spacing.page)
        .frame(width: PaneWidth.narrowPage + Spacing.hero, alignment: .topLeading)
        .interactiveDismissDisabled(busy)
        .onAppear { focus = firstField }
        // A failed save gives the field back (it was disabled while busy).
        .onChange(of: busy) { _, running in if !running, error != nil { focus = firstField } }
    }

    private var confirmButton: some View {
        Button { ComposedText.commit(then: confirm) } label: {
            HStack(spacing: Spacing.small) {
                if busy { ProgressView().controlSize(.mini) }
                Text(content.confirm)
            }
        }
        .buttonStyle(.kitPrimary)
        // Return in a criterion goes to the next one.
        .keyboardShortcut(inCriterion ? nil : .defaultAction)
        .disabled(busy || goal?.canSave == false)
        .help(goal?.isFilled == false ? WatchmanArmingCopy.needsGoal : "")
    }

    /// What stays the owner's follows the choice of who merges.
    private var lines: [WatchmanArmSheetContent.Line] {
        goal.map { content.lines(mergesMain: $0.mergesMain) } ?? content.lines
    }

    private var showsChoices: Bool { goal.map { $0.merging != .none || $0.reviews != .none } ?? false }

    private var inCriterion: Bool {
        if case .criterion = focus { true } else { false }
    }

    /// The instruction, once there is nothing left to write above it.
    private var firstField: WatchmanSheetField {
        content.mode == .goal || goal?.isFilled == false ? .goal : .instruction
    }

    private var sessionList: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(WatchmanArmingCopy.sessionsHeader(content.sessions.count)).font(.callout.weight(.semibold))
            // A long list scrolls (about six rows); the buttons stay on screen.
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(content.sessions, id: \.self) { session in
                        Text(session).font(.callout).lineLimit(1).frame(minHeight: ListLayout.lineMinHeight)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(height: Self.listHeight(rows: content.sessions.count))
        }
    }

    /// The instruction: Return confirms, ⌥Return adds a line; at most 2000
    /// characters, the count past 1800; the failure line with Retry.
    private var field: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(content.fieldLabel).font(.headline)
            ZStack(alignment: .topLeading) {
                TextField("", text: Binding(get: { text }, set: { text = WatchmanArmingCopy.clipped($0) }),
                          axis: .vertical)
                    .textFieldStyle(.kit)
                    .lineLimit(3...8)
                    .focused($focus, equals: .instruction)
                    .onSubmit(confirm)
                    .disabled(busy)
                EditorPlaceholder(content.placeholder, isEmpty: text.isEmpty)
                    .font(.body)
                    .foregroundStyle(.tertiary)
                    .padding(.horizontal, Spacing.compact)
                    .padding(.vertical, Spacing.small)
            }
            if let counter = WatchmanArmingCopy.counter(for: text) {
                Text(counter)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .trailing)
            }
        }
    }

    /// The failure with Retry, or with Reload when the goal or the target
    /// changed elsewhere; with neither when both would fail again.
    private func errorLine(_ error: String) -> some View {
        HStack(spacing: Spacing.small) {
            Label(error, systemImage: "exclamationmark.triangle.fill")
                .font(.caption)
                .foregroundStyle(Tone.warning)
                .lineLimit(2)
                .help(error)
            if goal?.canReload == true {
                Button(WatchmanArmingCopy.reload, action: onReload)
                    .buttonStyle(.kitQuiet)
                    .fixedSize()
                    .help(WatchmanArmingCopy.reloadHelp)
                    .disabled(busy)
            } else if goal?.isStale != true {
                Button(WatchmanArmingCopy.retry, action: confirm)
                    .buttonStyle(.kitQuiet)
                    .fixedSize()
                    .disabled(busy || goal?.canSave == false)
            }
        }
    }

    private func confirm() {
        guard !busy, goal?.canSave != false else { return }
        onConfirm(text)
    }

    private func line(icon: String, tone: Color, text: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Image(systemName: icon).foregroundStyle(tone).frame(width: IconSize.composer)
            Text(text).font(.callout).fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Accept for this repository under an unprotected-main warning, with its
/// failure beside it.
struct WatchmanAcceptRiskButton: View {
    let risk: WatchmanProtectionRisk
    let busy: Bool
    let error: String?
    let action: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Button(WatchmanArmingCopy.acceptRisk(repos: risk.repos.count), action: action)
                .buttonStyle(.kitSecondary)
                .fixedSize()
                .help(WatchmanArmingCopy.acceptRiskHelp)
                .disabled(busy)
            if let error {
                Text(error).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}

/// Presents the arm sheet over the main window, whichever screen is on it:
/// a strip, a target panel or the tray asked for it (`WatchmanCenter.sheet`).
struct WatchmanArmSheetHost: ViewModifier {
    let center: WatchmanCenter?

    func body(content: Content) -> some View {
        content.sheet(item: Binding(get: { center?.sheet }, set: { if $0 == nil { center?.sheet = nil } })) { request in
            WatchmanArmSheet(
                content: request.content,
                instruction: request.instruction,
                busy: center?.confirming ?? false,
                error: center?.sheetError,
                goal: request.goal,
                onReload: { [token = request.token] in Task { await center?.reloadSheet(token: token) } },
                onRetryReviews: { [token = request.token] in Task { await center?.retryReviews(token: token) } },
                onProjectSettings: center?.openProjectSettings == nil ? nil : { [token = request.token] text in
                    center?.leaveForProjectSettings(token: token, instruction: text)
                },
                onAcceptRisk: { [scope = request.scope] risk in Task { await center?.acceptRisk(risk, scope: scope) } },
                accepting: center?.acceptingRisk.contains(request.scope) ?? false,
                acceptError: center?.acceptErrors[request.scope],
                onCancel: { center?.sheet = nil },
                onConfirm: { [token = request.token] text in
                    Task { await center?.confirmSheet(token: token, instruction: text) }
                }
            )
        }
    }
}
